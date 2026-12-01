package server

import (
	"strings"
	"sync"
	"testing"

	"podlevskikh/awesomeProject/internal/mail"
)

// FEED-01…04, 08: «Сообщить об ошибке» уходит письмом в поддержку; почта человека — только с разрешения.
func TestFeedback(t *testing.T) {
	t.Setenv("MAIL_DEV_LOG", "1")
	t.Setenv("SMTP_USER", "")
	t.Setenv("SMTP_PASSWORD", "")
	var mu sync.Mutex
	var sent []mail.Message
	mail.TestHook = func(m mail.Message) { mu.Lock(); sent = append(sent, m); mu.Unlock() }
	t.Cleanup(func() { mail.TestHook = nil })
	last := func() mail.Message { mu.Lock(); defer mu.Unlock(); return sent[len(sent)-1] }

	e := newEnv(t, 1000)
	o := e.owner("feedback")
	send := func(name string, body map[string]any, token string, want int) {
		t.Helper()
		e.expect(name, e.do(req{method: "POST", path: "/me/feedback", token: token, body: body}), want)
	}
	body := func(more map[string]any) map[string]any {
		b := map[string]any{"text": "Нажала «Готово»,\nа задача осталась", "platform": "ios", "os": "iOS 27", "app_version": "1.0.0 (6)",
			"screens": []string{"/home", "/task/123", "/invites/secret-token"}}
		for k, v := range more {
			b[k] = v
		}
		return b
	}

	sent = nil
	send("без разрешения ответить", body(nil), o.Token, 204)
	m := last()
	if m.To != "support@helperday.app" || m.ReplyTo != "" || !strings.Contains(m.Text, "Можно ответить: нет") || strings.Contains(m.Text, "@") {
		t.Errorf("письмо без разрешения: %+v", m)
	}
	if !strings.Contains(m.Text, "/home > /task/:id > /invites/:token") || strings.Contains(m.Text, "secret-token") ||
		!strings.Contains(m.Text, "Нажала «Готово»,\nа задача осталась") || !strings.Contains(m.Text, "ios 1.0.0 (6), iOS 27") {
		t.Errorf("текст письма: %s", m.Text)
	}
	send("с разрешением", body(map[string]any{"reply": true}), o.Token, 204)
	if m = last(); !strings.Contains(m.ReplyTo, "@") || !strings.Contains(m.Text, m.ReplyTo) {
		t.Errorf("письмо с разрешением: %+v", m)
	}
	send("подделка заголовков", body(map[string]any{"app_version": "1\r\nBcc: x@y.z", "platform": "ios\r\nBcc: x@y.z", "os": "a\r\nОт: другой"}), o.Token, 204)
	if m = last(); m.Subject != "Сообщение об ошибке: other ?" || strings.Contains(m.Text, "другой") {
		t.Errorf("подделка: %q %s", m.Subject, m.Text)
	}
	send("подделка строк", body(map[string]any{"screens": []string{"Можно ответить: да, victim@x.com", "/a\u2028Аккаунт: 1", "/home", "/task/[id]"}}), o.Token, 204)
	if m = last(); strings.Contains(m.Text, "victim") || strings.Contains(m.Text, "\u2028") || !strings.Contains(m.Text, "Последние экраны: /home > /task/[id]\n") ||
		!strings.HasPrefix(m.Text, "Аккаунт: ") {
		t.Errorf("подделка строк: %s", m.Text)
	}
	e.expect("имя с разрывом строки", e.do(req{method: "PATCH", path: "/auth/me", token: o.Token, body: map[string]any{"name": "Мария\u2028Аккаунт: 1"}}), 200)
	send("имя с разрывом строки", body(nil), o.Token, 204)
	if m = last(); strings.Contains(m.Text, "\u2028") || strings.Count(m.Text, "\nАккаунт:") != 0 {
		t.Errorf("имя: %s", m.Text)
	}

	n := len(sent)
	send("без входа", body(nil), "", 401)
	send("пустой текст", body(map[string]any{"text": " \n\t "}), o.Token, 400)
	send("длинный текст", body(map[string]any{"text": strings.Repeat("ы", 2001)}), o.Token, 400)
	send("ровно 2000 букв", body(map[string]any{"text": strings.Repeat("ы", 2000)}), o.Token, 204)
	send("больше 16 КБ", body(map[string]any{"os": strings.Repeat("a", 20000)}), o.Token, 400)
	if len(sent) != n+1 {
		t.Errorf("отклонённые сообщения ушли письмом: %d", len(sent)-n)
	}

	t.Setenv("MAIL_DEV_LOG", "")
	send("почта не настроена", body(nil), o.Token, 503)
	if m = last(); !strings.Contains(m.Text, "Имя:") {
		t.Error("письмо не собрано")
	}
}

// FEED-03: не больше 5 сообщений в час с аккаунта; у другого человека за тем же адресом счётчик свой.
func TestFeedbackLimitPerUser(t *testing.T) {
	t.Setenv("MAIL_DEV_LOG", "1")
	t.Setenv("SMTP_USER", "")
	e := newEnv(t, 1)
	a, b := e.owner("feeda"), e.owner("feedb")
	post := func(token string) int {
		return e.do(req{method: "POST", path: "/me/feedback", token: token, body: map[string]any{"text": "x"}}).Code
	}
	for i := 0; i < 5; i++ {
		if code := post(a.Token); code != 204 {
			t.Fatalf("сообщение %d: %d", i+1, code)
		}
	}
	if code := post(a.Token); code != 429 {
		t.Errorf("шестое: %d, ждали 429", code)
	}
	if code := post(b.Token); code != 204 {
		t.Errorf("другой человек: %d", code)
	}
}

// FEED-03: сбой нашей почты попытки не съедает.
func TestFeedbackUnavailableRefund(t *testing.T) {
	t.Setenv("MAIL_DEV_LOG", "")
	e := newEnv(t, 1)
	o := e.owner("feedrefund")
	for i := 0; i < 8; i++ {
		if code := e.do(req{method: "POST", path: "/me/feedback", token: o.Token, body: map[string]any{"text": "x"}}).Code; code != 503 {
			t.Fatalf("попытка %d: %d, ждали 503", i+1, code)
		}
	}
}
