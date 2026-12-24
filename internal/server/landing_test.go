package server

import (
	"encoding/json"
	"html"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// siteLangs — языки сайта в порядке LOCALES фронта; английская на /, остальные на /<язык>/.
var siteLangs = strings.Fields("en es ar id ru fil uk ne si el")

func sitePath(l string) string {
	if l == "en" {
		return "/"
	}
	return "/" + l + "/"
}

// PUB-02: главная — лендинг (EN на /, остальные языки на /<язык>/), картинки на /site/; старые /admin2/ и /helper2/ ведут в приложение.
func TestLandingPages(t *testing.T) {
	t.Chdir("../..")
	r := NewRouter(Deps{})
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}

	for _, l := range siteLangs {
		path := sitePath(l)
		w := get(path)
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
			t.Fatalf("%s: %d %s", path, w.Code, w.Header().Get("Content-Type"))
		}
		if !strings.Contains(body, `<html lang="`+l+`"`) || !strings.Contains(body, `href="/app/?lang=`+l+`"`) || !strings.Contains(body, "/app/site-icon.png?v=2") {
			t.Errorf("%s: нет языка, ссылки на приложение или иконки сайта", path)
		}
		for _, doc := range []string{"privacy", "terms", "support"} {
			link := "/app/" + doc + "/" + l
			if !strings.Contains(body, `href="`+link+`"`) { // документ на языке страницы
				t.Errorf("%s: нет ссылки %s", path, link)
			} else if w := get(link); w.Code != http.StatusOK {
				t.Errorf("%s: %s отвечает %d", path, link, w.Code)
			} else if home := map[bool]string{true: "/?lang=en", false: path}[l == "en"]; !strings.Contains(w.Body.String(), `<a class="home" href="`+home+`">`) {
				t.Errorf("%s: «Helper's Day» в документе ведёт не на %s", link, home) // LEGAL-03: туда и обратно — один язык
			}
		}
		// Иллюстрация в первом экране описана на языке страницы; маскот и повтор ниже — украшение, alt пустой.
		alts := regexp.MustCompile(`<img src="/site/illustration\.jpg" alt="([^"]*)"`).FindAllStringSubmatch(body, -1)
		if len(alts) != 2 || len([]rune(alts[0][1])) < 20 || alts[1][1] != "" || !strings.Contains(body, `<img src="/site/mascot.png" alt=""`) {
			t.Errorf("%s: описания картинок %v", path, alts)
		}
		if rtl := strings.Contains(body, ` dir="rtl"`); rtl != (l == "ar") {
			t.Errorf("%s: справа налево %v", path, rtl)
		}
	}

	// PUB-11: шрифты со своего сервера — адреса посетителей не уходят в Google.
	for _, l := range siteLangs {
		path := sitePath(l)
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

	// Прежний адрес английской страницы — навсегда на английскую главную (явный выбор), метки рекламы не теряются.
	for from, to := range map[string]string{"/en": "/?lang=en", "/en/": "/?lang=en", "/en/?utm_source=x&y=1": "/?lang=en&utm_source=x&y=1", "/ru": "/ru/", "/es": "/es/"} {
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
	for _, p := range []string{"/robots.txt", "/sitemap.xml", "/llms.txt", "/yandex_845a191336ad7b04.html"} {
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
	for path, word := range map[string]string{"/": "nanny", "/ru/": "няни", "/es/": "niñera", "/uk/": "няні"} {
		body := get(path).Body.String()
		wants := []string{
			`<link rel="canonical" href="` + site + path + `">`,
			`hreflang="x-default" href="` + site + `/"`,
			`<meta name="description" content="`,
		}
		for _, l := range siteLangs {
			wants = append(wants, `hreflang="`+l+`" href="`+site+sitePath(l)+`"`)
		}
		for _, want := range wants {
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

	// FAQPage на каждом языке: те же 4 вопроса и ответа, что видны на странице (поиск сверяет разметку с текстом).
	tags := regexp.MustCompile(`(?s)<script.*?</script>|<style.*?</style>|<[^>]+>`)
	for _, l := range siteLangs {
		path := sitePath(l)
		body := get(path).Body.String()
		var data struct {
			Graph []struct {
				Type       string `json:"@type"`
				InLanguage any    `json:"inLanguage"`
				MainEntity []struct {
					Type   string `json:"@type"`
					Name   string `json:"name"`
					Answer struct {
						Text string `json:"text"`
					} `json:"acceptedAnswer"`
				} `json:"mainEntity"`
			} `json:"@graph"`
		}
		m := ld.FindStringSubmatch(body)
		if m == nil || json.Unmarshal([]byte(m[1]), &data) != nil {
			t.Fatalf("%s: разметка schema.org не читается", path)
		}
		visible := html.UnescapeString(tags.ReplaceAllString(body, " "))
		faqs := 0
		for _, g := range data.Graph {
			if g.Type != "FAQPage" {
				continue
			}
			faqs++
			if g.InLanguage != l || len(g.MainEntity) != 4 {
				t.Errorf("%s: FAQPage на %v, вопросов %d", path, g.InLanguage, len(g.MainEntity))
			}
			for _, q := range g.MainEntity {
				if q.Type != "Question" || q.Name == "" || q.Answer.Text == "" {
					t.Errorf("%s: пустой вопрос в FAQPage %+v", path, q)
				}
				for _, s := range []string{q.Name, q.Answer.Text} {
					if !strings.Contains(visible, s) {
						t.Errorf("%s: в FAQPage текст, которого нет на странице: %q", path, s)
					}
				}
			}
		}
		if faqs != 1 {
			t.Errorf("%s: FAQPage %d раз", path, faqs)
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
	const all = "en es ar id ru fil uk ne si el"
	switcher := regexp.MustCompile(`(?s)<details class="langs">.*?</details>`)
	for _, l := range siteLangs {
		p := sitePath(l)
		body := get(p, "text/html")
		head := body[:strings.Index(body, "<body>")]
		if got := langs(head); got != all+" x-default" {
			t.Errorf("%s: hreflang %q", p, got)
		}
		// переключатель: все языки по порядку, английский — явным выбором (иначе / вернула бы на язык браузера)
		menu := switcher.FindString(body)
		if got := langs(menu); got != all {
			t.Errorf("%s: переключатель %q", p, got)
		}
		if !strings.Contains(menu, `href="/?lang=en"`) || strings.Count(menu, `aria-current="page"`) != 1 ||
			!strings.Contains(menu, `href="`+map[bool]string{true: "/?lang=en", false: p}[l == "en"]+`" hreflang="`+l+`" lang="`+l+`" aria-current="page"`) {
			t.Errorf("%s: в переключателе не отмечен текущий язык или нет английского", p)
		}
		if !strings.Contains(body, `"inLanguage": ["en", "es", "ar", "id", "ru", "fil", "uk", "ne", "si", "el"]`) {
			t.Errorf("%s: языки сайта в schema.org", p)
		}
	}

	locs := []string{}
	for _, u := range strings.Split(get("/sitemap.xml", "*/*"), "<url>")[1:] {
		loc := strings.TrimPrefix(regexp.MustCompile(`<loc>(.*?)</loc>`).FindStringSubmatch(u)[1], "https://www.helperday.app")
		if strings.Contains(loc, "/guides/") {
			continue // гайды только на английском и русском — TestGuides
		}
		locs = append(locs, loc)
		want := all + " x-default"
		if got := langs(u); got != want {
			t.Errorf("sitemap %s: языки %q", loc, got)
		}
	}
	want := []string{}
	for _, l := range siteLangs {
		want = append(want, sitePath(l))
	}
	for _, doc := range []string{"privacy", "terms", "support"} {
		for _, l := range strings.Fields(all) {
			want = append(want, "/app/"+doc+"/"+l)
		}
	}
	for _, l := range siteLangs { // анкета /tool — TestToolPages
		want = append(want, toolPath(l))
	}
	if strings.Join(locs, " ") != strings.Join(want, " ") {
		t.Errorf("sitemap: порядок страниц %v", locs)
	}

	body := get("/no-such-page", "text/html")
	if en, ru := strings.Index(body, "This page"), strings.Index(body, "Такой страницы нет</"); en < 0 || ru < en || !strings.Contains(body, `<html lang="en">`) {
		t.Errorf("404: английский не первый")
	}
}

// LANG-23: на / язык выбирается сам — ?lang=, потом запомненный выбор (кука site_lang), потом язык браузера,
// иначе английский. Страницы с языком не переадресуют никуда (цикла нет) и запоминают выбор; поисковик без
// Accept-Language получает английскую.
func TestSiteLanguageChoice(t *testing.T) {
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
	for _, c := range []struct{ path, acceptLang, cookie, want string }{
		{"/", "", "", ""}, // поисковик
		{"/", "en-US,en;q=0.9,ru;q=0.8", "", ""},
		{"/", "ru-RU,ru;q=0.9,en;q=0.8", "", "/ru/"},
		{"/", "es-MX", "", "/es/"},
		{"/", "de-DE,de;q=0.9,uk;q=0.5", "", "/uk/"}, // первый наш язык из списка браузера
		{"/", "de-DE,fr;q=0.9", "", ""},              // наших нет — английская
		{"/", "tl-PH", "", "/fil/"},                  // как в приложении: tl = филиппинский
		{"/", "ar;q=0, el", "", "/el/"},
		{"/", "ru", "en", ""},         // выбрали английский — язык браузера не важен
		{"/", "en", "si", "/si/"},     // выбрали сингальский
		{"/", "ru", "xx", "/ru/"},     // кука не наша — как без неё
		{"/?lang=en", "ru", "ru", ""}, // ?lang сильнее всего
		{"/?lang=ne", "", "", "/ne/"},
		{"/?utm_source=x&lang=id&y=1", "", "", "/id/?utm_source=x&y=1"}, // метки рекламы не теряются
		{"/?utm_source=x", "ru", "", "/ru/?utm_source=x"},
		{"/?lang=zz", "es", "", "/es/"},
	} {
		w := do(c.path, c.acceptLang, c.cookie)
		name := c.path + " [" + c.acceptLang + "] cookie=" + c.cookie
		if c.want == "" {
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `<html lang="en">`) {
				t.Errorf("%s: %d %s, ждали английскую страницу", name, w.Code, w.Header().Get("Location"))
			}
		} else if w.Code != http.StatusFound || w.Header().Get("Location") != c.want {
			t.Errorf("%s: %d %s, ждали 302 на %s", name, w.Code, w.Header().Get("Location"), c.want)
		}
		if !strings.Contains(w.Header().Get("Vary"), "Accept-Language") || !strings.Contains(w.Header().Get("Vary"), "Cookie") {
			t.Errorf("%s: Vary %q — кеш отдал бы чужой язык", name, w.Header().Get("Vary"))
		}
	}

	// Выбор запоминается: ?lang= и страница с языком ставят куку, / без выбора — нет.
	cookieOf := func(w *httptest.ResponseRecorder) string {
		for _, ck := range w.Result().Cookies() {
			if ck.Name == "site_lang" {
				if !ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode || ck.MaxAge < 300*24*3600 {
					t.Errorf("кука site_lang: %+v", ck)
				}
				return ck.Value
			}
		}
		return ""
	}
	for path, want := range map[string]string{"/?lang=en": "en", "/?lang=ar": "ar", "/es/": "es", "/": "", "/ru/": "ru"} {
		if got := cookieOf(do(path, "ru", "")); got != want {
			t.Errorf("%s: кука %q, ждали %q", path, got, want)
		}
	}
	if got := cookieOf(do("/ru/", "", "ru")); got != "" {
		t.Errorf("кука переставляется, хотя язык тот же: %q", got)
	}

	// Цикла нет: страница с языком отвечает 200 при любом языке браузера и любой куке.
	for _, l := range siteLangs[1:] {
		for _, al := range []string{"en", "ru", "es"} {
			if w := do("/"+l+"/", al, "en"); w.Code != http.StatusOK {
				t.Errorf("/%s/ [%s]: %d %s", l, al, w.Code, w.Header().Get("Location"))
			}
		}
	}
}

// PUB-20: метки рекламы (utm_*) не теряются на первом клике — на каждой странице сайта скрипт дописывает их
// к ссылкам в приложение. Ссылки в приложение — только вида /app/?lang=…, иначе дописанное через & сломается.
func TestLandingKeepsUTM(t *testing.T) {
	t.Chdir("../..")
	app := regexp.MustCompile(`href="(/app/\?[^"]*)"`)
	err := filepath.WalkDir("landing", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Name() != "index.html" {
			return err
		}
		if filepath.Base(filepath.Dir(p)) == "tool" {
			return nil // анкета несёт метки в приложение сама (tool.js) — TestToolPages
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		body := string(b)
		if !strings.Contains(body, `['utm_source','utm_medium','utm_campaign','utm_content','utm_term']`) ||
			!strings.Contains(body, `p.push('c='+c)`) || !strings.Contains(body, `a[href^="/app/?"]`) {
			t.Errorf("%s: нет скрипта, который переносит utm_* в ссылки на приложение", p)
		}
		links := app.FindAllStringSubmatch(body, -1)
		if len(links) == 0 {
			t.Errorf("%s: нет ссылки в приложение", p)
		}
		for _, l := range links {
			if !regexp.MustCompile(`^/app/\?lang=[a-z]+$`).MatchString(l[1]) {
				t.Errorf("%s: ссылка в приложение %q", p, l[1])
			}
		}
		if strings.Contains(body, "document.cookie") {
			t.Errorf("%s: cookie на странице сайта", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
