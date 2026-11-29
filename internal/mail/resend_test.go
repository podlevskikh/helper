package mail

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// MAIL-04: при smtp.resend.com письмо уходит по HTTPS (SMTP на Railway закрыт): поля, ключ, Reply-To;
// временный сбой — повтор с тем же Idempotency-Key, ошибка запроса или ключа — без повторов.
func TestSendResend(t *testing.T) {
	oldDelays, oldURL := retryDelays, resendURL
	t.Cleanup(func() { retryDelays, resendURL = oldDelays, oldURL })
	retryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	t.Setenv("SMTP_HOST", "smtp.resend.com")
	t.Setenv("SMTP_PORT", "587")
	t.Setenv("SMTP_USER", "resend")
	t.Setenv("SMTP_PASSWORD", "re_test")
	t.Setenv("MAIL_FROM", "no-reply@helperday.app")
	t.Setenv("MAIL_FROM_NAME", "")
	t.Setenv("MAIL_REPLY_TO", "")

	var codes []int
	var keys []string
	var got map[string]any
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		b, _ := io.ReadAll(r.Body)
		got = nil
		_ = json.Unmarshal(b, &got)
		code := codes[0]
		if len(codes) > 1 {
			codes = codes[1:]
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"id":"1"}`))
	}))
	defer srv.Close()
	resendURL = srv.URL

	msg := Message{To: "anna@example.com", Subject: "Тема", Text: "текст", HTML: "<p>текст</p>"}

	codes = []int{503, 429, 200}
	if err := sendWithRetry(msg); err != nil {
		t.Fatalf("временный сбой: %v", err)
	}
	if len(keys) != 3 || keys[0] == "" || keys[0] != keys[1] || keys[1] != keys[2] {
		t.Fatalf("Idempotency-Key: %q", keys)
	}
	if auth != "Bearer re_test" {
		t.Fatalf("Authorization = %q", auth)
	}
	to, _ := got["to"].([]any)
	if got["from"] != `"Helper's Day" <no-reply@helperday.app>` || got["reply_to"] != "support@helperday.app" ||
		got["subject"] != "Тема" || got["text"] != "текст" || got["html"] != "<p>текст</p>" || len(to) != 1 || to[0] != "anna@example.com" {
		t.Fatalf("тело запроса: %v", got)
	}

	first := keys[0]
	for _, code := range []int{401, 403, 422} {
		codes, keys = []int{code}, nil
		err := sendWithRetry(msg)
		if err == nil || len(keys) != 1 || SMTPCode(err) != code {
			t.Fatalf("%d: попыток %d (ждали 1), err %v", code, len(keys), err)
		}
		if keys[0] == first {
			t.Fatal("у другого письма должен быть свой Idempotency-Key")
		}
	}

	codes, keys = []int{500}, nil
	if err := sendWithRetry(msg); err == nil || len(keys) != 3 {
		t.Fatalf("сервис лежит: попыток %d (ждали 3)", len(keys))
	}
}
