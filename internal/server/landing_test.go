package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// PUB-02: главная — лендинг (RU на /, EN на /en/), картинки на /site/; старые /admin2/ и /helper2/ ведут в приложение.
func TestLandingPages(t *testing.T) {
	t.Chdir("../..")
	r := NewRouter(Deps{})
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}

	for _, c := range []struct{ path, lang, hash string }{{"/", `lang="ru"`, "?lang=ru"}, {"/en/", `lang="en"`, "?lang=en"}} {
		w := get(c.path)
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
			t.Fatalf("%s: %d %s", c.path, w.Code, w.Header().Get("Content-Type"))
		}
		if !strings.Contains(body, c.lang) || !strings.Contains(body, `href="/app/?lang=`) || !strings.Contains(body, "/app/site-icon.png?v=2") {
			t.Errorf("%s: нет языка, ссылки на приложение или иконки сайта", c.path)
		}
		for _, link := range []string{"/app/privacy", "/app/terms", "/app/support"} {
			if !strings.Contains(body, `href="`+link+c.hash+`"`) { // язык страницы сохраняется
				t.Errorf("%s: нет ссылки %s", c.path, link)
			}
		}
	}

	// PUB-11: шрифты со своего сервера — адреса посетителей не уходят в Google.
	for _, path := range []string{"/", "/en/"} {
		body := get(path).Body.String()
		if strings.Contains(body, "fonts.googleapis") || strings.Contains(body, "fonts.gstatic") {
			t.Errorf("%s: шрифт грузится с серверов Google", path)
		}
		fonts := regexp.MustCompile(`/site/fonts/[^)]+`).FindAllString(body, -1)
		if len(fonts) != 5 {
			t.Errorf("%s: шрифтов %d, ждали 5", path, len(fonts))
		}
		for _, f := range fonts {
			if w := get(f); w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "font/") {
				t.Errorf("%s: %d %s", f, w.Code, w.Header().Get("Content-Type"))
			}
		}
	}

	if w := get("/en"); w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "/en/" {
		t.Errorf("/en: %d %s", w.Code, w.Header().Get("Location"))
	}
	for _, p := range []string{"/site/mascot.png", "/site/illustration.jpg", "/site/og.jpg", "/site/og-en.jpg"} {
		if w := get(p); w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "image/") {
			t.Errorf("%s: %d %s", p, w.Code, w.Header().Get("Content-Type"))
		}
	}
	if w := get("/site/../index.html"); w.Code == http.StatusOK && strings.Contains(w.Body.String(), "<html") {
		t.Errorf("/site/ отдаёт файлы вне папки картинок")
	}
	for _, p := range []string{"/robots.txt", "/sitemap.xml"} {
		if w := get(p); w.Code != http.StatusOK {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	if w := get("/favicon.ico"); w.Code != http.StatusMovedPermanently || !strings.Contains(w.Header().Get("Location"), "site-icon.png") {
		t.Errorf("/favicon.ico: %d %s", w.Code, w.Header().Get("Location"))
	}
	if w := get("/site/nope.png"); w.Code != http.StatusNotFound {
		t.Errorf("/site/nope.png: %d", w.Code)
	}
	for _, p := range []string{"/admin2/", "/helper2/"} {
		if w := get(p); w.Code != http.StatusFound || !strings.HasSuffix(w.Header().Get("Location"), "/app/") {
			t.Errorf("%s: %d %s", p, w.Code, w.Header().Get("Location"))
		}
	}
}

// PUB-12: поиск — у лендинга канонический адрес, языки, описание и разметка schema.org;
// экраны приложения закрыты от индексации, документы, иконки и сам лендинг — нет.
func TestSEO(t *testing.T) {
	t.Chdir("../..")
	r := NewRouter(Deps{})
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}

	const site = "https://www.helperday.app"
	ld := regexp.MustCompile(`(?s)<script type="application/ld\+json">(.*?)</script>`)
	for path, word := range map[string]string{"/": "няни", "/en/": "nanny"} {
		body := get(path).Body.String()
		for _, want := range []string{
			`<link rel="canonical" href="` + site + path + `">`,
			`hreflang="ru" href="` + site + `/"`,
			`hreflang="en" href="` + site + `/en/"`,
			`hreflang="x-default" href="` + site + `/en/"`,
			`<meta name="description" content="`,
		} {
			if strings.Count(body, want) != 1 {
				t.Errorf("%s: ждали один раз %s", path, want)
			}
		}
		title := regexp.MustCompile(`<title>(.*?)</title>`).FindStringSubmatch(body)
		if title == nil || !strings.Contains(title[1], word) || len([]rune(title[1])) > 60 {
			t.Errorf("%s: заголовок %q", path, title)
		}
		m := ld.FindStringSubmatch(body)
		if m == nil || !json.Valid([]byte(m[1])) {
			t.Errorf("%s: нет разметки schema.org или это не JSON", path)
		}
	}

	for path, noindex := range map[string]bool{
		"/": false, "/en/": false, "/app/privacy": false, "/app/terms": false, "/app/support": false,
		"/app/site-icon.png": false, "/app/manifest.webmanifest": false,
		"/app/": true, "/app/login": true, "/app/recipes": true, "/app/task/1": true, "/app/no-such-page": true,
	} {
		if got := get(path).Header().Get("X-Robots-Tag") == "noindex"; got != noindex {
			t.Errorf("%s: noindex %v, ждали %v", path, got, noindex)
		}
	}
}
