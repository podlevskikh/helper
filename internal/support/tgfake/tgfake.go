// Package tgfake — заглушка Telegram Bot API в памяти: для тестов и cmd/tgstub. Настоящей группы и токена не нужно.
package tgfake

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// Msg — сообщение в группе.
type Msg struct {
	ID      int64  `json:"id"`
	Topic   int64  `json:"topic"`
	Text    string `json:"text"`
	Buttons []Btn  `json:"buttons,omitempty"`
	Photos  int    `json:"photos,omitempty"` // байт фото
	FromBot bool   `json:"from_bot"`
	Edits   int    `json:"edits,omitempty"`
}

type Btn struct {
	Text string `json:"text"`
	Data string `json:"data"`
}

type Topic struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Closed bool   `json:"closed"`
	Pinned int64  `json:"pinned"`
}

type Server struct {
	Chat, Agent int64

	mu      sync.Mutex
	next    int64
	edits   int64 // время правок: каждая следующая позже
	Topics  []*Topic
	Msgs    []*Msg
	Calls   []string // методы по порядку
	hook    string
	secret  string
	fail    map[string][]string // метод → готовые ответы с отказом, по одному на вызов
	Down    bool                // не отвечает: 502
	allowed string
}

func New(chat, agent int64) *Server {
	return &Server{Chat: chat, Agent: agent, next: 100, fail: map[string][]string{}}
}

// Fail — следующий вызов method ответит отказом code с описанием; retryAfter > 0 — секунд ждать.
func (s *Server) Fail(method string, code int, description string, retryAfter int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail[method] = append(s.fail[method], fmt.Sprintf(`{"ok":false,"error_code":%d,"description":%q,"parameters":{"retry_after":%d}}`, code, description, retryAfter))
}

func (s *Server) SetDown(v bool) { s.mu.Lock(); s.Down = v; s.mu.Unlock() }

// DropTopic — тему удалили руками.
func (s *Server) DropTopic(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropTopic(id)
}

func (s *Server) dropTopic(id int64) {
	for i, t := range s.Topics {
		if t.ID == id {
			s.Topics = append(s.Topics[:i:i], s.Topics[i+1:]...)
			return
		}
	}
}

// State — копия тем и сообщений.
func (s *Server) State() (topics []Topic, msgs []Msg) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.Topics {
		topics = append(topics, *t)
	}
	for _, m := range s.Msgs {
		msgs = append(msgs, *m)
	}
	return topics, msgs
}

func (s *Server) Count(method string) (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.Calls {
		if c == method {
			n++
		}
	}
	return n
}

func (s *Server) topic(id int64) *Topic {
	for _, t := range s.Topics {
		if t.ID == id {
			return t
		}
	}
	return nil
}

func (s *Server) id() int64 { s.next++; return s.next }

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	method := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
	in := map[string]any{}
	photos, size := 0, 0
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		if r.ParseMultipartForm(32<<20) == nil {
			for k, v := range r.MultipartForm.Value {
				in[k] = v[0]
			}
			for _, fs := range r.MultipartForm.File {
				for _, f := range fs {
					photos++
					size += int(f.Size)
				}
			}
		}
	} else {
		d := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
		d.UseNumber()
		_ = d.Decode(&in)
	}
	num := func(k string) int64 { n, _ := strconv.ParseInt(fmt.Sprint(in[k]), 10, 64); return n }
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Calls = append(s.Calls, method)
	w.Header().Set("Content-Type", "application/json")
	bad := func(code int, text string) {
		w.WriteHeader(code)
		fmt.Fprintf(w, `{"ok":false,"error_code":%d,"description":%q}`, code, text)
	}
	if s.Down {
		bad(502, "Bad Gateway")
		return
	}
	if q := s.fail[method]; len(q) > 0 {
		s.fail[method] = q[1:]
		var e struct {
			Code int `json:"error_code"`
		}
		_ = json.Unmarshal([]byte(q[0]), &e)
		w.WriteHeader(e.Code)
		_, _ = io.WriteString(w, q[0])
		return
	}
	ok := func(v any) { _ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": v}) }
	tid := num("message_thread_id")
	switch method {
	case "setWebhook":
		s.hook, s.secret = fmt.Sprint(in["url"]), fmt.Sprint(in["secret_token"])
		raw, _ := json.Marshal(in["allowed_updates"])
		s.allowed = string(raw)
		ok(true)
	case "createForumTopic":
		t := &Topic{ID: s.id(), Name: fmt.Sprint(in["name"])}
		s.Topics = append(s.Topics, t)
		ok(map[string]any{"message_thread_id": t.ID, "name": t.Name})
	case "closeForumTopic", "reopenForumTopic", "deleteForumTopic":
		t := s.topic(tid)
		if t == nil {
			bad(400, "Bad Request: message thread not found")
			return
		}
		if method == "deleteForumTopic" {
			s.dropTopic(tid)
		} else {
			want := method == "closeForumTopic"
			if t.Closed == want {
				bad(400, "Bad Request: TOPIC_NOT_MODIFIED")
				return
			}
			t.Closed = want
		}
		ok(true)
	case "sendMessage", "sendPhoto", "sendMediaGroup":
		if num("chat_id") == s.Chat && tid != 0 && s.topic(tid) == nil {
			bad(400, "Bad Request: message thread not found")
			return
		}
		m := &Msg{ID: s.id(), Topic: tid, FromBot: true, Photos: size, Buttons: buttons(in["reply_markup"])}
		if t, isText := in["text"].(string); isText {
			m.Text = t
		}
		s.Msgs = append(s.Msgs, m)
		if method == "sendMediaGroup" {
			list := []map[string]any{{"message_id": m.ID}}
			for i := 1; i < photos; i++ {
				list = append(list, map[string]any{"message_id": s.id()})
			}
			ok(list)
			return
		}
		ok(map[string]any{"message_id": m.ID})
	case "editMessageText":
		for _, m := range s.Msgs {
			if m.ID == num("message_id") {
				b := buttons(in["reply_markup"])
				if m.Text == fmt.Sprint(in["text"]) && fmt.Sprint(m.Buttons) == fmt.Sprint(b) {
					bad(400, "Bad Request: message is not modified")
					return
				}
				m.Text, m.Buttons = fmt.Sprint(in["text"]), b
				m.Edits++
				ok(true)
				return
			}
		}
		bad(400, "Bad Request: message to edit not found")
	case "pinChatMessage":
		for _, m := range s.Msgs {
			if t := s.topic(m.Topic); m.ID == num("message_id") && t != nil {
				t.Pinned = m.ID
			}
		}
		ok(true)
	default:
		bad(404, "Not Found")
	}
}

func buttons(v any) (out []Btn) {
	raw, _ := json.Marshal(v)
	var k struct {
		Rows [][]struct {
			Text string `json:"text"`
			Data string `json:"callback_data"`
		} `json:"inline_keyboard"`
	}
	_ = json.Unmarshal(raw, &k)
	for _, r := range k.Rows {
		for _, b := range r {
			out = append(out, Btn{b.Text, b.Data})
		}
	}
	return out
}

// ── Действия отвечающего: обновления, как их прислал бы Telegram ────────────

func user(id int64) map[string]any {
	return map[string]any{"id": id, "is_bot": false, "first_name": "Т"}
}

func (s *Server) chat() map[string]any {
	return map[string]any{"id": s.Chat, "type": "supergroup", "is_forum": true}
}

// Say — сообщение от from в тему; возвращает номер и обновление.
func (s *Server) Say(from, topic int64, text string) (int64, map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.id()
	s.Msgs = append(s.Msgs, &Msg{ID: id, Topic: topic, Text: text})
	return id, map[string]any{"message": map[string]any{"message_id": id, "message_thread_id": topic, "is_topic_message": topic != 0,
		"from": user(from), "chat": s.chat(), "text": text}}
}

// Edit — правка своего сообщения.
func (s *Server) Edit(from, topic, id int64, text string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.Msgs {
		if m.ID == id {
			m.Text = text
		}
	}
	s.edits++
	return map[string]any{"edited_message": map[string]any{"message_id": id, "edit_date": s.edits, "message_thread_id": topic, "is_topic_message": true,
		"from": user(from), "chat": s.chat(), "text": text}}
}

// Press — нажатие кнопки.
func (s *Server) Press(from, message int64, data string) map[string]any {
	return map[string]any{"callback_query": map[string]any{"id": "cb", "from": user(from), "data": data,
		"message": map[string]any{"message_id": message, "chat": s.chat()}}}
}

// React — реакция на сообщение.
func (s *Server) React(from, message int64) map[string]any {
	return map[string]any{"message_reaction": map[string]any{"chat": s.chat(), "message_id": message, "user": user(from),
		"new_reaction": []any{map[string]any{"type": "emoji", "emoji": "👍"}}}}
}

// Push — отправить обновление на подключённый вебхук (cmd/tgstub).
func (s *Server) Push(update map[string]any) (string, error) {
	s.mu.Lock()
	hook, secret := s.hook, s.secret
	s.mu.Unlock()
	if hook == "" {
		return "", fmt.Errorf("вебхук ещё не подключён: запустите сервер")
	}
	raw, _ := json.Marshal(update)
	req, err := http.NewRequest(http.MethodPost, hook, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Telegram-Bot-Api-Secret-Token", secret)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	return fmt.Sprintf("%d %s", res.StatusCode, b), nil
}
