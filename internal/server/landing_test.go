package server

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// PUB-02: главная — лендинг (EN на /, RU на /ru/), картинки на /site/; старые /admin2/ и /helper2/ ведут в приложение.
func TestLandingPages(t *testing.T) {
	t.Chdir("../..")
	r := NewRouter(Deps{})
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}

	for _, c := range []struct{ path, lang, hash string }{{"/", `lang="en"`, "?lang=en"}, {"/ru/", `lang="ru"`, "?lang=ru"}} {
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
	for _, path := range []string{"/", "/ru/"} {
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

	// Прежний адрес английской страницы — навсегда на главную, метки рекламы не теряются.
	for from, to := range map[string]string{"/en": "/", "/en/": "/", "/en/?utm_source=x&y=1": "/?utm_source=x&y=1", "/ru": "/ru/"} {
		if w := get(from); w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != to {
			t.Errorf("%s: %d %s, ждали 301 на %s", from, w.Code, w.Header().Get("Location"), to)
		}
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
	for path, word := range map[string]string{"/": "nanny", "/ru/": "няни"} {
		body := get(path).Body.String()
		for _, want := range []string{
			`<link rel="canonical" href="` + site + path + `">`,
			`hreflang="ru" href="` + site + `/ru/"`,
			`hreflang="en" href="` + site + `/"`,
			`hreflang="x-default" href="` + site + `/"`,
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
		"/": false, "/ru/": false, "/app/privacy": false, "/app/terms": false, "/app/support": false,
		"/app/site-icon.png": false, "/app/manifest.webmanifest": false,
		"/app/": true, "/app/login": true, "/app/recipes": true, "/app/task/1": true, "/app/no-such-page": true,
	} {
		if got := get(path).Header().Get("X-Robots-Tag") == "noindex"; got != noindex {
			t.Errorf("%s: noindex %v, ждали %v", path, got, noindex)
		}
	}
}

// PUB-13: HEAD у страниц и файлов для поиска, шрифты с хешем кешируются навсегда, каждая страница лендинга — в sitemap.
func TestLandingDelivery(t *testing.T) {
	t.Chdir("../..")
	r := NewRouter(Deps{})
	do := func(method, path, accept string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	for _, p := range []string{"/", "/ru/", "/robots.txt", "/sitemap.xml"} {
		if w := do(http.MethodHead, p, ""); w.Code != http.StatusOK {
			t.Errorf("HEAD %s: %d", p, w.Code)
		}
	}
	font := regexp.MustCompile(`/site/fonts/[^)]+`).FindString(do(http.MethodGet, "/", "").Body.String())
	if got := do(http.MethodGet, font, "").Header().Get("Cache-Control"); !strings.Contains(got, "immutable") {
		t.Errorf("%s: %q", font, got)
	}
	if got := do(http.MethodGet, "/site/mascot.png", "").Header().Get("Cache-Control"); strings.Contains(got, "immutable") {
		t.Errorf("картинка без хеша кешируется навсегда: %q", got)
	}

	// 404: браузеру — страница со ссылкой на главную, приложению и API — текст; чужие методы не трогаем.
	w := do(http.MethodGet, "/no-such-page", "text/html,*/*")
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), `href="/ru/"`) || w.Header().Get("X-Robots-Tag") != "noindex" {
		t.Errorf("404 браузеру: %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodGet, "/no-such-page", "application/json"); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "<html") {
		t.Errorf("404 API: %d %s", w.Code, w.Body.String())
	}
	if w := do(http.MethodPost, "/no-such-page", "text/html"); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "<html") {
		t.Errorf("POST 404: %d", w.Code)
	}
	// 404.html и другие файлы папки как страницы не отдаются, из папки не выйти.
	for _, p := range []string{"/404.html", "/ru/index.html", "/../secrets.sealed.json", "/%2e%2e/secrets.sealed.json", "/site"} {
		if w := do(http.MethodGet, p, "application/json"); w.Code == http.StatusOK {
			t.Errorf("%s: отдан файл", p)
		}
	}

	// Каждая страница лендинга — в sitemap.
	sitemap := do(http.MethodGet, "/sitemap.xml", "").Body.String()
	err := filepath.WalkDir("landing", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Name() != "index.html" {
			return err
		}
		loc := strings.TrimSuffix(strings.TrimPrefix(filepath.ToSlash(p), "landing"), "index.html")
		if !strings.Contains(sitemap, "<loc>https://www.helperday.app"+loc+"</loc>") {
			t.Errorf("%s нет в sitemap.xml", loc)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// LANG-22: на сайте английский первый, остальные языки в порядке LOCALES фронта: переключатель, hreflang, карта сайта, 404.
func TestSiteLanguageOrder(t *testing.T) {
	t.Chdir("../..")
	r := NewRouter(Deps{})
	get := func(path, accept string) string {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept", accept)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Body.String()
	}
	hreflang := regexp.MustCompile(`hreflang="([a-z-]+)"`)
	langs := func(s string) string {
		out := []string{}
		for _, m := range hreflang.FindAllStringSubmatch(s, -1) {
			out = append(out, m[1])
		}
		return strings.Join(out, " ")
	}
	for _, p := range []string{"/", "/ru/"} {
		body := get(p, "text/html")
		if got := langs(body); got != "en ru x-default" {
			t.Errorf("%s: hreflang %q", p, got)
		}
		en, ru := strings.Index(body, ">EN</"), strings.Index(body, ">RU</")
		if en < 0 || ru < en || !strings.Contains(body, `"inLanguage": ["en", "ru"]`) {
			t.Errorf("%s: английский не первый (EN %d, RU %d)", p, en, ru)
		}
	}

	const all = "en es ar id ru fil uk ne si el"
	locs := []string{}
	for _, u := range strings.Split(get("/sitemap.xml", "*/*"), "<url>")[1:] {
		loc := strings.TrimPrefix(regexp.MustCompile(`<loc>(.*?)</loc>`).FindStringSubmatch(u)[1], "https://www.helperday.app")
		locs = append(locs, loc)
		want := all + " x-default"
		if !strings.HasPrefix(loc, "/app/") {
			want = "en ru x-default"
		}
		if got := langs(u); got != want {
			t.Errorf("sitemap %s: языки %q", loc, got)
		}
	}
	want := []string{"/", "/ru/"}
	for _, doc := range []string{"privacy", "terms", "support"} {
		for _, l := range strings.Fields(all) {
			want = append(want, "/app/"+doc+"/"+l)
		}
	}
	if strings.Join(locs, " ") != strings.Join(want, " ") {
		t.Errorf("sitemap: порядок страниц %v", locs)
	}

	body := get("/no-such-page", "text/html")
	if en, ru := strings.Index(body, "This page"), strings.Index(body, "Такой страницы нет</"); en < 0 || ru < en || !strings.Contains(body, `<html lang="en">`) {
		t.Errorf("404: английский не первый")
	}
}
