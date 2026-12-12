package notify

import (
	"strings"
	"testing"
)

// QRL-07: пуш «Новый вход на сайте» — на всех языках, не выключается, браузер и система как есть.
func TestQRLoginTexts(t *testing.T) {
	cases := []struct {
		p           Params
		title, body string
	}{
		{Params{Browser: "Chrome", OS: "macOS"}, "Новый вход на сайте", "Chrome на macOS"},
		{Params{Browser: "Safari"}, "Новый вход на сайте", "Safari"},
		{Params{OS: "Windows"}, "Новый вход на сайте", "Windows"},
		{Params{}, "Новый вход на сайте", "Через QR-код"},
	}
	for _, c := range cases {
		if title, body := Render(KindQRLogin, "ru", c.p); title != c.title || body != c.body {
			t.Errorf("%+v: %q %q", c.p, title, body)
		}
	}
	if title, body := Render(KindQRLogin, "en", Params{Browser: "Chrome", OS: "macOS"}); title != "New sign-in on the website" || body != "Chrome on macOS" {
		t.Errorf("en: %q %q", title, body)
	}
	for l := range catalogs {
		for _, p := range []Params{{Browser: "Edge", OS: "Windows"}, {}} {
			title, body := Render(KindQRLogin, l, p)
			if title == "" || body == "" || strings.ContainsAny(title+body, "{}—") {
				t.Errorf("%s: %q %q", l, title, body)
			}
			if p.Browser != "" && (!strings.Contains(body, "Edge") || !strings.Contains(body, "Windows")) {
				t.Errorf("%s: нет браузера или системы: %q", l, body)
			}
		}
	}
	if prefKey(KindQRLogin) != "" || channel(KindQRLogin) != "team" || invalidate(KindQRLogin) != nil {
		t.Error("вход по QR: не выключается, канал «Команда», перечитывать нечего")
	}
}
