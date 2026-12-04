package handlers

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// LEGAL-03: адрес документа без языка ведёт на язык приложения (?lang=), выбранный на сайте (кука site_lang),
// браузера, иначе на английский;
// сборка без страниц по языкам открывается по-старому.
func TestLegalLanguage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	write := func(name string) {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("<html>"+name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"index.html", "+not-found.html", "privacy.html", "terms.html", "privacy/en.html", "privacy/es.html", "privacy/fil.html", "privacy/id.html", "privacy/ru.html", "privacy/ar.html"} {
		write(f)
	}
	r := gin.New()
	if !RegisterWebApp(r, dir) {
		t.Fatal("сборка не подключена")
	}
	get := func(path, accept string) (int, string, string) {
		req := httptest.NewRequest("GET", path, nil)
		if accept != "" {
			req.Header.Set("Accept-Language", accept)
		}
		if lang, ok := strings.CutPrefix(path, "cookie:"); ok { // "cookie:<язык>:<адрес>"
			lang, p, _ := strings.Cut(lang, ":")
			req = httptest.NewRequest("GET", p, nil)
			req.Header.Set("Accept-Language", accept)
			req.Header.Set("Cookie", "site_lang="+lang)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code, w.Header().Get("Location"), w.Body.String()
	}
	for _, c := range []struct{ path, accept, want string }{
		{"/app/privacy", "", "/app/privacy/en"},
		{"/app/privacy/", "es-MX,es;q=0.9", "/app/privacy/es"},
		{"/app/privacy", "en;q=0.1, ar-AE;q=0.9, es;q=0.5", "/app/privacy/ar"},
		{"/app/privacy", "de-DE, fr", "/app/privacy/en"},
		{"/app/privacy", "es;q=0, ru", "/app/privacy/ru"},
		{"/app/privacy", "tl-PH", "/app/privacy/fil"},
		{"/app/privacy", "in", "/app/privacy/id"},
		{"/app/privacy", "be-BY", "/app/privacy/ru"},
		{"/app/privacy?lang=es", "ru", "/app/privacy/es"},      // язык приложения важнее языка телефона
		{"/app/privacy?lang=zz", "ru", "/app/privacy/ru"},      // незнакомый — как без него
		{"/app/privacy?lang=../../x", "ru", "/app/privacy/ru"}, // не путь
		{"/app/privacy?lang=%2e%2e", "", "/app/privacy/en"},
		{"cookie:es:/app/privacy", "ru", "/app/privacy/es"},         // выбор на сайте важнее языка браузера
		{"cookie:en:/app/privacy", "ru", "/app/privacy/en"},         // в том числе английский
		{"cookie:es:/app/privacy?lang=ar", "ru", "/app/privacy/ar"}, // язык приложения важнее всего
		{"cookie:../x:/app/privacy", "ru", "/app/privacy/ru"},       // кука не наша — как без неё
		{"cookie:uk:/app/privacy", "ru", "/app/privacy/ru"},         // выбран язык, а страницы на нём нет
	} {
		code, loc, _ := get(c.path, c.accept)
		if code != 302 || loc != c.want {
			t.Errorf("%s [%s]: %d %q, ждали %q", c.path, c.accept, code, loc, c.want)
		}
	}
	for path, want := range map[string]string{"/app/privacy/es": "<html>privacy/es.html", "/app/terms": "<html>terms.html"} {
		if code, _, body := get(path, "ru"); code != 200 || body != want {
			t.Errorf("%s: %d %q", path, code, body)
		}
	}
	if code, _, _ := get("/app/privacy/zz", "ru"); code != 404 {
		t.Errorf("незнакомый язык в адресе: %d", code)
	}
	if w := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("HEAD", "/app/privacy", nil))
		return w
	}(); w.Code != 302 || w.Header().Get("Vary") != "Accept-Language, Cookie" || w.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("HEAD: %d %v", w.Code, w.Header())
	}
}
