package server

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/mail"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
	"podlevskikh/awesomeProject/internal/photostore"
	"podlevskikh/awesomeProject/internal/scheduler"
	"podlevskikh/awesomeProject/internal/support"
	"podlevskikh/awesomeProject/internal/support/tgfake"
)

// Чат поддержки «Написать нам» (internal/support, docs/чат-поддержки/prd.md) на заглушке Telegram.

type supportEnv struct {
	*env
	tg     *tgfake.Server
	chat   *support.Service
	photos *photostore.Fake
	agent  int64
}

func newSupport(t *testing.T) *supportEnv {
	t.Helper()
	e := newEnv(t, 1000)
	// Группа и отвечающий — свои у каждого теста: база общая.
	n := time.Now().UnixNano()
	se := &supportEnv{env: e, tg: tgfake.New(-n, n), photos: photostore.NewFake(), agent: n}
	// Очередь прошлых тестов не наша.
	for _, q := range []string{"DELETE FROM support_jobs", "UPDATE support_agents SET active = false"} {
		if err := e.db.Exec(q).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := e.db.Create(&models.SupportAgent{TelegramID: n, DisplayName: "Таня", Active: true}).Error; err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(se.tg)
	t.Cleanup(srv.Close)
	t.Setenv("ANTHROPIC_API_KEY", "test")
	t.Setenv("SUPPORT_AI_MONTHLY_USD", "1000000")
	old := support.Ask
	t.Cleanup(func() { support.Ask = old })
	// Перевод заглушки: «[en] текст»; исходный язык — английский, если латиница.
	support.Ask = func(_ context.Context, _, text, to string) (support.Translated, int64, int64, error) {
		lang := "ru"
		if strings.ContainsAny(text, "abcdefghijklmnopqrstuvwxyz") {
			lang = "en"
		}
		return support.Translated{Lang: lang, Text: "[" + to + "] " + text}, 10, 10, nil
	}
	se.chat = support.New(e.db, support.Config{Token: "123:secret-token", ChatID: -n, API: srv.URL}, se.photos)
	se.env.r = NewRouter(Deps{DB: e.db, Sched: scheduler.NewScheduler(e.db), Support: se.chat, Photos: se.photos})
	return se
}

func (e *supportEnv) tick() { e.t.Helper(); e.chat.Tick(context.Background()) }

func (e *supportEnv) send(a acct, body map[string]any, code int) map[string]any {
	e.t.Helper()
	w := e.do(req{method: "POST", path: "/me/support/messages", token: a.Token, org: a.Org, body: body})
	e.expect("отправка", w, code)
	return e.json(w)
}

func (e *supportEnv) hook(u map[string]any) string {
	e.t.Helper()
	w := e.do(req{method: "POST", path: "/telegram/support/" + e.chat.HookPath(), body: u,
		headers: map[string]string{"X-Telegram-Bot-Api-Secret-Token": e.chat.HookHeader()}})
	e.expect("вебхук", w, 200)
	return w.Body.String()
}

func (e *supportEnv) thread(a acct) []map[string]any {
	e.t.Helper()
	w := e.do(req{method: "GET", path: "/me/support/thread", token: a.Token})
	e.expect("переписка", w, 200)
	var out []map[string]any
	for _, m := range e.json(w)["messages"].([]any) {
		out = append(out, m.(map[string]any))
	}
	return out
}

func (e *supportEnv) row(a acct) models.SupportThread {
	e.t.Helper()
	var t models.SupportThread
	if err := e.db.Where("user_id = ?", a.UserID).First(&t).Error; err != nil {
		e.t.Fatal(err)
	}
	return t
}

// ripe — минута прошла.
func (e *supportEnv) ripe(a acct) {
	e.t.Helper()
	e.db.Exec("UPDATE support_messages SET deliver_at = now() - interval '1 second' WHERE state = 'pending' AND thread_id = ?", e.row(a).ID)
}

func (e *supportEnv) last() tgfake.Msg {
	_, ms := e.tg.State()
	return ms[len(ms)-1]
}

func (e *supportEnv) unread(a acct) float64 {
	return e.json(e.do(req{method: "GET", path: "/me/support", token: a.Token}))["unread"].(float64)
}

func (e *supportEnv) press(m tgfake.Msg, title string) string {
	e.t.Helper()
	for _, b := range m.Buttons {
		if strings.HasPrefix(b.Text, title) {
			return e.hook(e.tg.Press(e.agent, m.ID, b.Data))
		}
	}
	e.t.Fatalf("нет кнопки «%s»: %+v", title, m)
	return ""
}

func TestSupportOffByDefault(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("sup-off")
	w := e.do(req{method: "GET", path: "/me/support", token: o.Token})
	if m := e.json(w); w.Code != 200 || m["on"] != false {
		t.Errorf("выключенный чат: %d %s", w.Code, w.Body)
	}
	e.expect("отправка в выключенный", e.do(req{method: "POST", path: "/me/support/messages", token: o.Token, body: map[string]any{"text": "x"}}), 404)
	e.expect("вебхук без токена", e.do(req{method: "POST", path: "/telegram/support/", body: map[string]any{}}), 404)
	e.expect("вебхук без токена", e.do(req{method: "POST", path: "/telegram/support/x", body: map[string]any{}}), 404)
}

// Весь путь: сообщение → тема → ответ → минута → чат, пуш, прочитано.
func TestSupportRoundTrip(t *testing.T) {
	e := newSupport(t)
	o := e.owner("sup")
	h := e.member(o, "helper", "sup")
	e.db.Exec("UPDATE users SET locale = 'en' WHERE id = ?", h.UserID)
	first := e.send(h, map[string]any{"client_id": "client-0001", "text": "Hello, where is the language?", "screens": []string{"/today", "/task/12"},
		"platform": "android", "os": "Android 15", "app_version": "1.14"}, 201)
	if again := e.send(h, map[string]any{"client_id": "client-0001", "text": "Hello, where is the language?"}, 200); again["id"] != first["id"] {
		t.Errorf("повтор создал второе сообщение: %v %v", first["id"], again["id"])
	}
	e.tick()
	topics, msgs := e.tg.State()
	if len(topics) != 1 || topics[0].Name != "helper sup · помощник" || len(msgs) != 2 || topics[0].Pinned != msgs[0].ID {
		t.Fatalf("тема: %+v %+v", topics, msgs)
	}
	if c := msgs[0].Text; !strings.Contains(c, "Помощник · пишет по-английски · Android (Android 15) · версия 1.14") || strings.Contains(c, "@") || strings.Contains(c, "Дом") {
		t.Errorf("карточка: %s", c)
	}
	if msgs[1].Text != "Hello, where is the language?\n\nПеревод: [ru] Hello, where is the language?\n\nэкран: Задача" {
		t.Errorf("сообщение: %s", msgs[1].Text)
	}
	if ms := e.thread(h); len(ms) != 1 || ms[0]["read"] != false {
		t.Errorf("до ответа: %v", ms)
	}
	// Реакция — прочитано.
	e.hook(e.tg.React(e.agent, msgs[1].ID))
	if ms := e.thread(h); ms[0]["read"] != true {
		t.Error("реакция не отметила прочитанным")
	}

	topic := topics[0].ID
	_, up := e.tg.Say(e.agent, topic, "Аккаунт → Язык")
	e.hook(up)
	e.hook(up) // Telegram повторил
	e.tick()
	if n := e.tg.Count("sendMessage"); n != 3 {
		t.Errorf("отправок %d, ждали 3 (карточка, сообщение, подтверждение)", n)
	}
	conf := e.last()
	if conf.Text != "✓ Отправлено: helper sup, по-английски\nДоставлю через минуту" || len(conf.Buttons) != 3 {
		t.Errorf("подтверждение: %+v", conf)
	}
	if len(e.thread(h)) != 1 || e.unread(h) != 0 {
		t.Error("ответ виден до доставки")
	}
	e.press(conf, "Показать перевод")
	e.tick()
	if m := e.last(); !strings.Contains(m.Text, "[en] Аккаунт → Язык") {
		t.Errorf("перевод не показан: %+v", m)
	}
	e.ripe(h)
	e.tick()
	ms := e.thread(h)
	if len(ms) != 2 || ms[1]["text"] != "[en] Аккаунт → Язык" || ms[1]["original"] != "Аккаунт → Язык" || ms[1]["author"] != "agent" {
		t.Fatalf("ответ у человека: %v", ms)
	}
	if e.unread(h) != 1 {
		t.Error("нет непрочитанного")
	}
	if !strings.HasPrefix(e.last().Text, "✓ Доставлено") {
		t.Errorf("подтверждение после доставки: %+v", e.last())
	}
	var ns []models.Notification
	e.db.Where("user_id = ? AND kind = ?", h.UserID, notify.KindSupportReply).Find(&ns)
	if len(ns) != 1 || ns[0].URL != "/write-us" {
		t.Errorf("пуш: %+v", ns)
	}
	// Пуш несёт число для иконки приложения. Полдень следующего дня: тихие часы не мешают.
	e.db.Create(&models.PushDevice{UserID: h.UserID, Token: "ExponentPushToken[" + uniq() + "]", Platform: "ios", LastSeenAt: time.Now()})
	e.db.Where("status = ? AND kind <> ?", models.NotificationQueued, notify.KindSupportReply).Delete(&models.Notification{})
	was, noon := notify.Now, time.Now().UTC().Truncate(24*time.Hour).Add(34*time.Hour)
	notify.Now = func() time.Time { return noon }
	push := &recordSender{}
	(&notify.Worker{DB: e.db, Sender: push}).SendDue()
	notify.Now = was
	if len(push.msgs) != 1 || push.msgs[0].Badge != 1 || push.msgs[0].Title != "Tanya" {
		t.Errorf("пуш об ответе: %+v", push.msgs)
	}
	w := e.do(req{method: "POST", path: "/me/support/seen", token: h.Token, body: map[string]any{"last_id": ms[1]["id"]}})
	e.expect("прочитано", w, 200)
	if e.unread(h) != 0 {
		t.Error("непрочитанное не погасло")
	}
	var ev int64
	e.db.Model(&models.AppEvent{}).Where("user_id = ? AND name IN ?", h.UserID, []string{"support_message_sent", "support_reply_seen"}).Count(&ev)
	if ev != 2 {
		t.Errorf("событий %d", ev)
	}
}

// Отмена, правка, опоздавшая правка, заметка, фото, чужие люди.
func TestSupportAgentForks(t *testing.T) {
	e := newSupport(t)
	o := e.owner("forks")
	e.send(o, map[string]any{"text": "Привет, не вижу меню"}, 201)
	e.tick()
	topics, _ := e.tg.State()
	topic := topics[0].ID
	say := func(text string) int64 { id, u := e.tg.Say(e.agent, topic, text); e.hook(u); e.tick(); return id }

	say("Первый ответ")
	if !strings.Contains(e.last().Text, "✓ Отправлено: Без имени\n") { // русский: без языка; имени нет — почту не показываем
		t.Errorf("подтверждение: %q", e.last().Text)
	}
	conf := e.last()
	if out := e.press(conf, "Отменить"); !strings.Contains(out, "Отменено") {
		t.Errorf("ответ на кнопку: %s", out)
	}
	if out := e.press(conf, "Отменить"); !strings.Contains(out, "Уже отменено") {
		t.Errorf("вторая отмена: %s", out)
	}
	e.ripe(o)
	e.tick()
	if len(e.thread(o)) != 1 || !strings.HasPrefix(e.last().Text, "Отменено.") {
		t.Errorf("отменённое дошло: %v", e.thread(o))
	}

	id := say("Второй ответ")
	e.hook(e.tg.Edit(e.agent, topic, id, "Второй, исправленный"))
	e.ripe(o) // срок старого текста вышел: уйти он не должен
	e.tick()
	if len(e.thread(o)) != 1 {
		t.Error("ушёл текст до правки")
	}
	e.ripe(o)
	e.tick()
	if ms := e.thread(o); len(ms) != 2 || ms[1]["text"] != "Второй, исправленный" {
		t.Errorf("правка: %v", ms)
	}
	e.hook(e.tg.Edit(e.agent, topic, id, "Поздно"))
	e.tick()
	if !strings.Contains(e.last().Text, "Уже доставлено") || e.thread(o)[1]["text"] != "Второй, исправленный" {
		t.Errorf("поздняя правка: %q", e.last().Text)
	}

	_, before := e.tg.State()
	say("// Саша, глянь")
	_, u := e.tg.Say(e.agent+1, topic, "я не из списка")
	e.hook(u)
	_, u = e.tg.Say(e.agent, 0, "в общей теме")
	e.hook(u)
	_, u = e.tg.Say(e.agent, topic, "из чужой группы")
	u["message"].(map[string]any)["chat"] = map[string]any{"id": -5, "type": "supergroup"}
	e.hook(u)
	if out := e.hook(e.tg.Press(e.agent+1, conf.ID, conf.Buttons[0].Data)); !strings.Contains(out, "только люди из списка") {
		t.Errorf("чужая кнопка: %s", out)
	}
	e.tick()
	e.ripe(o)
	e.tick()
	if _, after := e.tg.State(); len(after) != len(before)+4 || len(e.thread(o)) != 2 {
		t.Errorf("бот ответил на чужое или заметку: было %d, стало %d", len(before), len(after))
	}
	for i := 0; i < 2; i++ { // альбом из двух фото — один ответ
		_, u = e.tg.Say(e.agent, topic, "")
		m := u["message"].(map[string]any)
		m["photo"], m["media_group_id"] = []any{map[string]any{"file_id": "x"}}, fmt.Sprint("g", e.agent)
		e.hook(u)
	}
	n := e.tg.Count("sendMessage")
	e.tick()
	if e.tg.Count("sendMessage") != n+1 || !strings.Contains(e.last().Text, "Фото пока не отправляю") {
		t.Errorf("фото от отвечающего: %q", e.last().Text)
	}

	// Решено → закрыта; новое сообщение открывает.
	e.press(conf, "Решено")
	e.tick()
	if ts, _ := e.tg.State(); !ts[0].Closed {
		t.Error("тема не закрылась")
	}
	e.send(o, map[string]any{"text": "Ещё вопрос"}, 201)
	e.tick()
	if ts, _ := e.tg.State(); ts[0].Closed || len(ts) != 1 || e.last().Text != "Ещё вопрос" {
		t.Errorf("тема не открылась: %+v %q", ts, e.last().Text)
	}
	// Тему удалили руками — новая.
	e.tg.DropTopic(topic)
	e.send(o, map[string]any{"text": "И ещё"}, 201)
	e.tick()
	e.db.Exec("UPDATE support_jobs SET run_at = now() WHERE done_at IS NULL")
	e.tick()
	if ts, _ := e.tg.State(); len(ts) != 1 || ts[0].ID == topic || e.last().Text != "И ещё" {
		t.Errorf("после удаления темы: %+v %q", ts, e.last().Text)
	}
}

func TestSupportTranslationFails(t *testing.T) {
	e := newSupport(t)
	o := e.owner("trfail")
	e.db.Exec("UPDATE users SET locale = 'en' WHERE id = ?", o.UserID)
	e.send(o, map[string]any{"text": "hello"}, 201)
	e.tick()
	t.Setenv("SUPPORT_AI_MONTHLY_USD", "0")
	topics, _ := e.tg.State()
	_, u := e.tg.Say(e.agent, topics[0].ID, "Здравствуйте")
	e.hook(u)
	e.tick()
	if m := e.last(); m.Text != "Перевод не получился. Без имени пишет по-английски" || len(m.Buttons) != 2 {
		t.Fatalf("нет перевода: %+v", m)
	}
	e.ripe(o)
	e.tick()
	if len(e.thread(o)) != 1 {
		t.Error("без перевода ушло само")
	}
	e.press(e.last(), "Отправить как есть")
	e.tick()
	e.ripe(o)
	e.tick()
	if ms := e.thread(o); len(ms) != 2 || ms[1]["text"] != "Здравствуйте" || ms[1]["original"] != nil {
		t.Errorf("как есть: %v", ms)
	}
	e.send(o, map[string]any{"text": "thanks"}, 201)
	e.tick()
	if !strings.Contains(e.last().Text, "Перевод не получился") {
		t.Errorf("входящее без перевода: %q", e.last().Text)
	}
}

func TestSupportPhotosAndPrivacy(t *testing.T) {
	e := newSupport(t)
	a, b := e.owner("pa"), e.owner("pb")
	upload := func(who acct, w, h int) string {
		w1 := e.do(req{method: "POST", path: "/me/support/photos", token: who.Token, body: map[string]any{"bytes": 1000}})
		e.expect("загрузка", w1, 200)
		m := e.json(w1)
		key := strings.TrimPrefix(strings.Split(m["url"].(string), "?")[0], "https://bucket.fake.test/")
		e.photos.Put(key, 1000, "image/jpeg")
		e.photos.SetHead(key, photostore.FakeJPEG(w, h))
		return m["token"].(string)
	}
	tok := upload(a, 1600, 1200)
	e.send(b, map[string]any{"text": "чужое фото", "photos": []string{tok}}, 400)
	m := e.send(a, map[string]any{"photos": []string{tok}}, 201)
	if len(m["photos"].([]any)) != 1 {
		t.Errorf("фото: %v", m)
	}
	e.send(a, map[string]any{"photos": []string{tok}}, 400) // второй раз
	e.send(a, map[string]any{"photos": []string{upload(a, 4000, 3000)}}, 413)
	e.send(a, map[string]any{"photos": []string{"1", "2", "3", "4"}}, 400)
	e.send(a, map[string]any{"text": " \n "}, 400)
	e.send(a, map[string]any{"text": strings.Repeat("я", 2001)}, 400)
	e.expect("большой файл", e.do(req{method: "POST", path: "/me/support/photos", token: a.Token, body: map[string]any{"bytes": 6 << 20}}), 413)
	e.tick()
	if p := e.last(); p.Photos == 0 || e.tg.Count("sendPhoto") != 1 {
		t.Errorf("фото в теме: %+v", p)
	}
	// Чужая переписка: не видно и не отметить.
	id := m["id"]
	if ms := e.thread(b); len(ms) != 0 {
		t.Errorf("чужие сообщения: %v", ms)
	}
	w := e.do(req{method: "GET", path: fmt.Sprintf("/me/support/thread?before=%v", id), token: b.Token})
	if len(e.json(w)["messages"].([]any)) != 0 {
		t.Error("чужие сообщения по before")
	}
	topics, _ := e.tg.State()
	_, u := e.tg.Say(e.agent, topics[0].ID, "Ответ для А")
	e.hook(u)
	e.tick()
	e.ripe(a)
	e.tick()
	ms := e.thread(a)
	e.do(req{method: "POST", path: "/me/support/seen", token: b.Token, body: map[string]any{"last_id": ms[len(ms)-1]["id"]}})
	if e.unread(a) != 1 {
		t.Error("чужой человек погасил непрочитанное")
	}

	// Удаление аккаунта: переписки, фото и темы нет.
	e.expect("удаление", e.do(req{method: "DELETE", path: "/auth/me", token: a.Token, body: map[string]any{"password": a.Password}}), 204)
	e.tick()
	if ts, _ := e.tg.State(); len(ts) != 0 {
		t.Errorf("тема осталась: %+v", ts)
	}
	for _, k := range e.photos.Keys() {
		if strings.HasPrefix(k, "support/") {
			t.Errorf("файл остался: %s", k)
		}
	}
}

// Telegram лежит: сообщение не теряется, уходит письмом один раз и потом приходит в тему; 429 — ждём сколько просят.
func TestSupportTelegramDown(t *testing.T) {
	e := newSupport(t)
	t.Setenv("MAIL_DEV_LOG", "1")
	var mu sync.Mutex
	var sent []mail.Message
	mail.TestHook = func(m mail.Message) { mu.Lock(); sent = append(sent, m); mu.Unlock() }
	t.Cleanup(func() { mail.TestHook = nil })
	o := e.owner("down")
	sent = nil
	e.tg.SetDown(true)
	e.send(o, map[string]any{"text": "Привет"}, 201)
	again := func() { e.db.Exec("UPDATE support_jobs SET run_at = now() WHERE done_at IS NULL"); e.tick() }
	for i := 0; i < 5; i++ {
		again()
	}
	if len(sent) != 1 || !strings.Contains(sent[0].Text, "Привет") || strings.Contains(sent[0].Text, "@") || sent[0].To != "support@helperday.app" {
		t.Errorf("запасное письмо: %+v", sent)
	}
	e.tg.SetDown(false)
	again()
	if e.last().Text != "Привет" {
		t.Errorf("не дошло после сбоя: %q", e.last().Text)
	}
	e.tg.Fail("sendMessage", 429, "Too Many Requests", 1)
	e.send(o, map[string]any{"text": "Ещё"}, 201)
	e.tick()
	if e.last().Text == "Ещё" {
		t.Error("429 не остановил очередь")
	}
	time.Sleep(2100 * time.Millisecond)
	e.tick()
	if e.last().Text != "Ещё" {
		t.Errorf("после 429: %q", e.last().Text)
	}
}

func TestSupportWebhookSecretsAndSetup(t *testing.T) {
	e := newSupport(t)
	_, u := e.tg.Say(e.agent, 5, "x")
	for _, c := range [][2]string{{"wrong", e.chat.HookHeader()}, {e.chat.HookPath(), "wrong"}, {e.chat.HookPath(), ""}, {e.chat.HookHeader(), e.chat.HookPath()}} {
		w := e.do(req{method: "POST", path: "/telegram/support/" + c[0], body: u, headers: map[string]string{"X-Telegram-Bot-Api-Secret-Token": c[1]}})
		e.expect("неверный секрет", w, 404)
	}
	priv := map[string]any{"message": map[string]any{"message_id": 1, "from": map[string]any{"id": 77}, "chat": map[string]any{"id": 77, "type": "private"}, "text": "/start"}}
	e.hook(priv)
	e.hook(priv)
	e.tick()
	if e.tg.Count("sendMessage") != 1 || !strings.Contains(e.last().Text, "служебный бот") {
		t.Errorf("чужому: %+v", e.last())
	}
	_, u = e.tg.Say(e.agent+9, 0, "/id@helper_bot")
	e.hook(u)
	e.tick()
	if want := fmt.Sprintf("Группа: %d\nВы: %d", -e.agent, e.agent+9); e.last().Text != want {
		t.Errorf("/id: %q", e.last().Text)
	}
}

// Форма сбоя из нового приложения — в ту же переписку; старое приложение — письмом, как раньше.
func TestSupportFromCrashForm(t *testing.T) {
	e := newSupport(t)
	o := e.owner("crash")
	e.expect("сбой", e.do(req{method: "POST", path: "/me/feedback", token: o.Token, body: map[string]any{"text": "Упало", "chat": true, "client_id": "crash-0001"}}), 204)
	e.tick()
	if e.last().Text != "С экрана сбоя:\nУпало" {
		t.Errorf("тема: %q", e.last().Text)
	}
	if len(e.thread(o)) != 1 {
		t.Error("в чате нет сообщения с экрана сбоя")
	}
}
