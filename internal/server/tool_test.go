package server

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/handlers"
	"podlevskikh/awesomeProject/internal/mail"
	"podlevskikh/awesomeProject/internal/models"
)

// Анкета helperday.app/tool (PRD — docs/work/rules-tool/PRD.md фронта, кейсы TOOL-* в docs/qa/test-cases.md фронта).

func toolPath(l string) string {
	if l == "en" {
		return "/tool/"
	}
	return "/" + l + "/tool/"
}

// TOOL-01: страница на всех языках сайта; переключатель ведёт на анкету, английская — явным выбором;
// ответы не уходят на сервер (нет cookie и форм), скрипт анкеты и тексты листа подключены.
func TestToolPages(t *testing.T) {
	t.Chdir("../..")
	r := NewRouter(Deps{})
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept", "text/html")
		r.ServeHTTP(w, req)
		return w
	}
	hreflang := regexp.MustCompile(`hreflang="([a-z-]+)"`)
	for _, l := range siteLangs {
		p := toolPath(l)
		w := get(p)
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.Contains(body, `<html lang="`+l+`"`) {
			t.Fatalf("%s: %d", p, w.Code)
		}
		head := body[:strings.Index(body, "<body>")]
		got := []string{}
		for _, m := range hreflang.FindAllStringSubmatch(head, -1) {
			got = append(got, m[1])
		}
		if strings.Join(got, " ") != "en es ar id ru fil uk ne si el x-default" {
			t.Errorf("%s: hreflang %v", p, got)
		}
		if !strings.Contains(body, `<link rel="canonical" href="https://www.helperday.app`+p+`">`) {
			t.Errorf("%s: canonical", p)
		}
		self := map[bool]string{true: "/tool/?lang=en", false: p}[l == "en"]
		if !strings.Contains(body, `href="`+self+`" hreflang="`+l+`" lang="`+l+`" aria-current="page"`) || !strings.Contains(body, `href="/tool/?lang=en"`) {
			t.Errorf("%s: переключатель языков", p)
		}
		for _, s := range []string{"/site/tool/tool.js?v=", "/site/tool/tool-sheet.js?v=", "/site/tool/tool.css?v=", "window.TOOL_UI="} {
			if !strings.Contains(body, s) {
				t.Errorf("%s: нет %s", p, s)
			}
		}
		if strings.Contains(body, "document.cookie") || strings.Contains(body, "<form") || strings.Contains(body, "—") {
			t.Errorf("%s: cookie, форма или длинное тире на странице", p)
		}
		if l == "ar" && !strings.Contains(body, `<html lang="ar" dir="rtl">`) {
			t.Errorf("%s: не справа налево", p)
		}
	}
	for _, f := range []string{"/site/tool/tool.js", "/site/tool/tool-sheet.js", "/site/tool/tool.css", "/site/tool/qr-sheet.svg"} {
		if w := get(f); w.Code != http.StatusOK {
			t.Errorf("%s: %d", f, w.Code)
		}
	}
	// QR на листе печатает короткий адрес с меткой — он должен вести на анкету.
	if w := get("/site/tool/qr-sheet.svg"); !strings.Contains(w.Body.String(), "<svg") {
		t.Errorf("QR листа не svg")
	}
}

// TOOL-02: /tool (адрес с листа и листовки) — анкета на языке человека, как главная; метки не теряются.
func TestToolLanguage(t *testing.T) {
	t.Chdir("../..")
	r := NewRouter(Deps{})
	do := func(path, acceptLang, cookie string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if acceptLang != "" {
			req.Header.Set("Accept-Language", acceptLang)
		}
		if cookie != "" {
			req.Header.Set("Cookie", "site_lang="+cookie)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	for _, c := range []struct {
		path, acceptLang, cookie string
		code                     int
		want                     string
	}{
		{"/tool/", "", "", 200, ""},
		{"/tool/", "en-US", "", 200, ""},
		{"/tool", "", "", 301, "/tool/"},
		{"/tool?utm_source=sheet&utm_medium=qr", "", "", 301, "/tool/?utm_source=sheet&utm_medium=qr"},
		{"/tool?utm_source=sheet&utm_medium=qr", "ru-RU,ru", "", 302, "/ru/tool/?utm_source=sheet&utm_medium=qr"},
		{"/tool/", "tl-PH", "", 302, "/fil/tool/"},
		{"/tool/", "ru", "ne", 302, "/ne/tool/"},
		{"/tool/?lang=en", "ru", "ru", 200, ""},
		{"/tool/?lang=si&utm_source=leaflet", "", "", 302, "/si/tool/?utm_source=leaflet"},
		{"/ru/tool/", "en", "en", 200, ""}, // страница с языком никуда не ведёт — цикла нет
	} {
		w := do(c.path, c.acceptLang, c.cookie)
		if w.Code != c.code || w.Header().Get("Location") != c.want {
			t.Errorf("%s [%s] cookie=%s: %d %q, ждали %d %q", c.path, c.acceptLang, c.cookie, w.Code, w.Header().Get("Location"), c.code, c.want)
		}
	}
}

// TOOL-03: счётчик нажатий принимает только свои события и всегда отвечает 204, без людей в событии.
func TestToolEvent(t *testing.T) {
	e := newEnv(t, 1000)
	ua := map[string]string{"User-Agent": "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X)"}
	var before uint // время события — до дня, поэтому новые ищем по id
	e.db.Model(&models.AppEvent{}).Select("COALESCE(MAX(id), 0)").Scan(&before)
	for _, body := range []any{
		map[string]any{"event": "pdf", "lang": "ru"},
		map[string]any{"event": "hack", "lang": "ru"},
		map[string]any{"event": "start", "lang": "zz"},
		"нет json",
	} {
		if w := e.do(req{method: "POST", path: "/tool/event", body: body, headers: ua}); w.Code != http.StatusNoContent {
			t.Errorf("%v: %d", body, w.Code)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	var evs []models.AppEvent
	for time.Now().Before(deadline) {
		e.db.Where("name = ? AND id > ?", "tool_clicked", before).Order("id").Find(&evs)
		if len(evs) >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	props := []string{}
	for _, ev := range evs {
		props = append(props, ev.Props)
	}
	all := strings.Join(props, " ")
	if !strings.Contains(all, `"event":"pdf"`) || !strings.Contains(all, `"lang":"en"`) || strings.Contains(all, "hack") {
		t.Errorf("события: %v", props)
	}
}

// TOOL-30…34: подписка только с галочкой согласия, двойное согласие, письмо через неделю один раз,
// неподтверждённые удаляются через 7 дней, отписка удаляет почту совсем.
func TestToolSubscribe(t *testing.T) {
	e := newEnv(t, 1000)
	var mails []mail.Message
	mail.TestHook = func(m mail.Message) { mails = append(mails, m) }
	t.Cleanup(func() { mail.TestHook = nil })
	email := "tool-" + uniq() + "@example.com"
	sub := func(body map[string]any) int {
		return e.do(req{method: "POST", path: "/tool/subscribe", body: body}).Code
	}

	if c := sub(map[string]any{"email": email, "lang": "ru"}); c != 400 {
		t.Errorf("без согласия: %d", c)
	}
	if c := sub(map[string]any{"email": "не почта", "lang": "ru", "consent": true}); c != 400 {
		t.Errorf("неверный адрес: %d", c)
	}
	if len(mails) != 0 {
		t.Fatalf("письмо без согласия: %v", mails)
	}
	if c := sub(map[string]any{"email": " " + strings.ToUpper(email) + " ", "lang": "ru", "consent": true}); c != 202 {
		t.Fatalf("подписка: %d", c)
	}
	if c := sub(map[string]any{"email": email, "lang": "ru", "consent": true}); c != 202 || len(mails) != 1 {
		t.Errorf("повтор сразу: %d, писем %d — второе письмо не шлём", c, len(mails))
	}
	var s models.ToolSubscriber
	if err := e.db.Where("email = ?", email).First(&s).Error; err != nil || s.ConfirmedAt != nil || s.Lang != "ru" {
		t.Fatalf("запись: %+v %v", s, err)
	}
	m := mails[0]
	if m.To != email || !strings.Contains(m.Text, "/tool/confirm?t="+s.Token) || !strings.Contains(m.Subject, "Подтвердите") {
		t.Errorf("письмо подтверждения: %+v", m)
	}

	// Без подтверждения письма через неделю нет.
	e.db.Model(&s).Update("created_at", time.Now().AddDate(0, 0, -3))
	handlers.RunToolMail(e.db)
	if len(mails) != 1 {
		t.Errorf("письмо без подтверждения")
	}

	if w := e.do(req{method: "GET", path: "/tool/confirm?t=" + strings.Repeat("0", 48)}); w.Code != 404 {
		t.Errorf("чужая ссылка: %d", w.Code)
	}
	w := e.do(req{method: "GET", path: "/tool/confirm?t=" + s.Token})
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Подписка подтверждена") || !strings.Contains(w.Body.String(), `href="/ru/tool/"`) {
		t.Errorf("подтверждение: %d %s", w.Code, w.Body.String())
	}
	e.db.First(&s, s.ID)
	if s.ConfirmedAt == nil {
		t.Fatal("не подтверждена")
	}
	// Уже подтверждённая: повторная подписка не шлёт писем и не говорит, что почта у нас есть.
	if c := sub(map[string]any{"email": email, "lang": "en", "consent": true}); c != 202 || len(mails) != 1 {
		t.Errorf("повтор после подтверждения: %d, писем %d", c, len(mails))
	}

	// Через неделю — одно письмо, со ссылкой на анкету и отпиской.
	handlers.RunToolMail(e.db)
	if len(mails) != 1 {
		t.Errorf("письмо раньше недели")
	}
	e.db.Model(&s).Update("confirmed_at", time.Now().AddDate(0, 0, -8))
	handlers.RunToolMail(e.db)
	handlers.RunToolMail(e.db)
	if len(mails) != 2 {
		t.Fatalf("писем через неделю %d, ждали одно", len(mails)-1)
	}
	week := mails[1]
	if !strings.Contains(week.Text, "/ru/tool/?utm_source=email&utm_medium=week") || !strings.Contains(week.Text, "/tool/unsubscribe?t="+s.Token) {
		t.Errorf("письмо через неделю: %s", week.Text)
	}

	// Отписка: GET только спрашивает (почтовые программы открывают ссылки сами), POST удаляет.
	if w := e.do(req{method: "GET", path: "/tool/unsubscribe?t=" + s.Token}); w.Code != 200 || !strings.Contains(w.Body.String(), `<form method="post"`) {
		t.Errorf("отписка GET: %d", w.Code)
	}
	if e.db.Where("id = ?", s.ID).First(&models.ToolSubscriber{}).Error != nil {
		t.Fatal("GET удалил почту")
	}
	form := httptest.NewRequest(http.MethodPost, "/tool/unsubscribe", strings.NewReader(url.Values{"t": {s.Token}}.Encode()))
	form.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	e.r.ServeHTTP(rec, form)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Вы отписались") {
		t.Errorf("отписка POST: %d %s", rec.Code, rec.Body.String())
	}
	var n int64
	e.db.Model(&models.ToolSubscriber{}).Where("email = ?", email).Count(&n)
	if n != 0 {
		t.Errorf("почта осталась после отписки")
	}

	// Неподтверждённая старше 7 дней удаляется сама.
	old := "tool-old-" + uniq() + "@example.com"
	if c := sub(map[string]any{"email": old, "lang": "en", "consent": true}); c != 202 {
		t.Fatalf("подписка: %d", c)
	}
	e.db.Model(&models.ToolSubscriber{}).Where("email = ?", old).Update("created_at", time.Now().AddDate(0, 0, -8))
	handlers.RunToolMail(e.db)
	e.db.Model(&models.ToolSubscriber{}).Where("email = ?", old).Count(&n)
	if n != 0 {
		t.Errorf("неподтверждённая почта не удалена через 7 дней")
	}
}
