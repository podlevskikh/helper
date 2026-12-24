package support

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// client — Bot API. Токен есть только в адресе запроса, поэтому адрес в ошибки не попадает.
type client struct {
	base, token string
	http        *http.Client
}

func newClient(c Config) *client {
	return &client{base: c.API, token: c.Token, http: &http.Client{Timeout: 25 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// tgError — отказ Telegram.
type tgError struct {
	Code       int
	Text       string
	RetryAfter time.Duration
}

func (e *tgError) Error() string { return fmt.Sprintf("telegram %d: %s", e.Code, e.Text) }

// topicGone — тему удалили руками: создаём новую.
func topicGone(err error) bool {
	var e *tgError
	if !errors.As(err, &e) {
		return false
	}
	t := strings.ToLower(e.Text)
	return strings.Contains(t, "message thread not found") || strings.Contains(t, "topic_deleted") || strings.Contains(t, "topic_id_invalid")
}

// harmless — уже так и есть: тема открыта или закрыта, текст тот же, сообщение удалили.
func harmless(err error) bool {
	var e *tgError
	if !errors.As(err, &e) {
		return false
	}
	t := strings.ToLower(e.Text)
	for _, s := range []string{"not modified", "topic_not_modified", "message to edit not found", "message can't be edited", "message_id_invalid"} {
		if strings.Contains(t, s) {
			return true
		}
	}
	return false
}

func (c *client) call(ctx context.Context, method string, in map[string]any, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return c.post(ctx, method, "application/json", body, out)
}

func (c *client) post(ctx context.Context, method, contentType string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/bot"+c.token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return errors.New("telegram: неверный адрес или токен")
	}
	req.Header.Set("Content-Type", contentType)
	res, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // в url.Error — адрес с токеном
		}
		return fmt.Errorf("telegram %s: %w", method, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("telegram %s: ответ не прочитан", method)
	}
	var ans struct {
		OK          bool            `json:"ok"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	_ = json.Unmarshal(raw, &ans)
	if !ans.OK {
		return &tgError{Code: res.StatusCode, Text: strings.ReplaceAll(ans.Description, c.token, "***"),
			RetryAfter: time.Duration(ans.Parameters.RetryAfter) * time.Second}
	}
	if out != nil {
		if err := json.Unmarshal(ans.Result, out); err != nil {
			return fmt.Errorf("telegram %s: непонятный ответ", method)
		}
	}
	return nil
}

type sentMessage struct {
	MessageID int64 `json:"message_id"`
}

type button struct {
	Text string `json:"text"`
	Data string `json:"callback_data"`
}

// send — обычный текст без разметки: чужой текст ничего не оформит. Ссылки не разворачиваем в картинки.
func (c *client) send(ctx context.Context, chat, topic int64, text string, kb [][]button) (int64, error) {
	in := map[string]any{"chat_id": chat, "text": text, "link_preview_options": map[string]any{"is_disabled": true}}
	if topic != 0 {
		in["message_thread_id"] = topic
	}
	if len(kb) > 0 {
		in["reply_markup"] = map[string]any{"inline_keyboard": kb}
	}
	var m sentMessage
	err := c.call(ctx, "sendMessage", in, &m)
	return m.MessageID, err
}

func (c *client) edit(ctx context.Context, chat, id int64, text string, kb [][]button) error {
	if kb == nil {
		kb = [][]button{}
	}
	return c.call(ctx, "editMessageText", map[string]any{"chat_id": chat, "message_id": id, "text": text,
		"link_preview_options": map[string]any{"is_disabled": true}, "reply_markup": map[string]any{"inline_keyboard": kb}}, nil)
}

// photos — фото байтами (не ссылкой: ссылка на бакет ушла бы наружу). Одно — sendPhoto, несколько — альбом.
func (c *client) photos(ctx context.Context, chat, topic int64, files [][]byte) ([]int64, error) {
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	_ = w.WriteField("chat_id", strconv.FormatInt(chat, 10))
	_ = w.WriteField("message_thread_id", strconv.FormatInt(topic, 10))
	method, media := "sendPhoto", []map[string]string{}
	if len(files) > 1 {
		method = "sendMediaGroup"
	}
	for i, f := range files {
		name := "photo"
		if len(files) > 1 {
			name = fmt.Sprintf("p%d", i)
			media = append(media, map[string]string{"type": "photo", "media": "attach://" + name})
		}
		p, err := w.CreateFormFile(name, name+".jpg")
		if err != nil {
			return nil, err
		}
		_, _ = p.Write(f)
	}
	if len(files) > 1 {
		raw, _ := json.Marshal(media)
		_ = w.WriteField("media", string(raw))
	}
	_ = w.Close()
	if len(files) > 1 {
		var ms []sentMessage
		if err := c.post(ctx, method, w.FormDataContentType(), b.Bytes(), &ms); err != nil {
			return nil, err
		}
		ids := []int64{}
		for _, m := range ms {
			ids = append(ids, m.MessageID)
		}
		return ids, nil
	}
	var m sentMessage
	if err := c.post(ctx, method, w.FormDataContentType(), b.Bytes(), &m); err != nil {
		return nil, err
	}
	return []int64{m.MessageID}, nil
}
