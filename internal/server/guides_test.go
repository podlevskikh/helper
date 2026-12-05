package server

import (
	"encoding/json"
	"html"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// SITE-GUIDES: гайды на /guides/ и /<язык>/guides/ всех языков сайта (scripts/landing/guides.py) — каждая страница открывается, у неё
// canonical, взаимные hreflang (как в sitemap), разметка Article/BreadcrumbList/FAQPage совпадает с видимым текстом,
// а с главной EN и RU есть ссылка на гайды.
func TestGuides(t *testing.T) {
	t.Chdir("../..")
	r := NewRouter(Deps{})
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Accept", "text/html")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	const site = "https://www.helperday.app"

	var pages []string
	dirs, _ := filepath.Glob("landing/*/guides/index.html") // landing/site/guides — картинки, не язык
	for i, d := range dirs {
		dirs[i] = filepath.Dir(d)
	}
	for _, dir := range append([]string{"landing/guides"}, dirs...) {
		err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.Name() == "index.html" {
				pages = append(pages, strings.TrimSuffix(strings.TrimPrefix(filepath.ToSlash(p), "landing"), "index.html"))
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(pages) < 4 {
		t.Fatalf("гайдов %d: %v", len(pages), pages)
	}

	alt := regexp.MustCompile(`<link rel="alternate" hreflang="([a-z-]+)" href="([^"]+)">`)
	ld := regexp.MustCompile(`(?s)<script type="application/ld\+json">(.*?)</script>`)
	tags := regexp.MustCompile(`(?s)<script.*?</script>|<style.*?</style>|<[^>]+>`)
	sitemap := get("/sitemap.xml").Body.String()
	hreflangs := map[string]map[string]string{} // страница → язык → адрес

	for _, p := range pages {
		w := get(p)
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
			t.Errorf("%s: %d %s", p, w.Code, w.Header().Get("Content-Type"))
			continue
		}
		lang := "en"
		if parts := strings.SplitN(strings.TrimPrefix(p, "/"), "/", 2); parts[0] != "guides" {
			lang = parts[0]
		}
		for _, want := range []string{`<html lang="` + lang + `"`, `<link rel="canonical" href="` + site + p + `">`,
			`href="/app/?lang=` + lang + `"`, `class="crumbs"`, `<meta property="og:image" content="` + site + `/site/`} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: нет %s", p, want)
			}
		}
		if title := regexp.MustCompile(`<title>(.*?)</title>`).FindStringSubmatch(body); title == nil || len([]rune(html.UnescapeString(title[1]))) > 60 {
			t.Errorf("%s: заголовок %q", p, title)
		}
		if strings.Contains(body, "{{") || !strings.Contains(body, "<h1 ") {
			t.Errorf("%s: в шаблоне осталось {{…}} или нет заголовка", p)
		}
		if strings.Contains(body, "—") {
			t.Errorf("%s: длинное тире", p)
		}

		m := map[string]string{}
		for _, a := range alt.FindAllStringSubmatch(body, -1) {
			m[a[1]] = a[2]
		}
		hreflangs[p] = m
		if m[lang] != site+p || m["x-default"] == "" {
			t.Errorf("%s: hreflang на себя или x-default: %v", p, m)
		}
		// в sitemap — та же страница с теми же языками
		u := regexp.MustCompile(`<url><loc>` + regexp.QuoteMeta(site+p) + `</loc>.*?</url>`).FindString(sitemap)
		if u == "" {
			t.Errorf("%s нет в sitemap.xml", p)
		}
		for l, href := range m {
			if !strings.Contains(u, `hreflang="`+l+`" href="`+href+`"`) {
				t.Errorf("%s: в sitemap нет hreflang %s %s", p, l, href)
			}
		}

		var data struct {
			Graph []struct {
				Type       string `json:"@type"`
				Headline   string `json:"headline"`
				InLanguage string `json:"inLanguage"`
				Items      []struct {
					Item string `json:"item"`
				} `json:"itemListElement"`
				MainEntity []struct {
					Name   string `json:"name"`
					Answer struct {
						Text string `json:"text"`
					} `json:"acceptedAnswer"`
				} `json:"mainEntity"`
			} `json:"@graph"`
		}
		js := ld.FindStringSubmatch(body)
		if js == nil || json.Unmarshal([]byte(js[1]), &data) != nil {
			t.Errorf("%s: разметка schema.org не читается", p)
			continue
		}
		// строчные теги (название в <bdi>, жирный, ссылки) убираем без пробела, остальные — через пробел
		inlineTags := regexp.MustCompile(`</?(bdi|strong|em|a)\b[^>]*>`)
		visible := strings.Join(strings.Fields(html.UnescapeString(tags.ReplaceAllString(inlineTags.ReplaceAllString(body, ""), " "))), " ")
		types := map[string]int{}
		for _, g := range data.Graph {
			types[g.Type]++
			switch g.Type {
			case "BreadcrumbList":
				if n := len(g.Items); n == 0 || g.Items[n-1].Item != site+p {
					t.Errorf("%s: хлебные крошки ведут не сюда: %+v", p, g.Items)
				}
			case "Article":
				if g.InLanguage != lang || !strings.Contains(visible, g.Headline) {
					t.Errorf("%s: Article %q на %s", p, g.Headline, g.InLanguage)
				}
			case "FAQPage":
				if len(g.MainEntity) < 3 || len(g.MainEntity) > 8 {
					t.Errorf("%s: вопросов %d", p, len(g.MainEntity))
				}
				for _, q := range g.MainEntity {
					for _, s := range []string{q.Name, q.Answer.Text} {
						if s == "" || !strings.Contains(visible, s) {
							t.Errorf("%s: в FAQPage текст, которого нет на странице: %q", p, s)
						}
					}
				}
			}
		}
		article := !strings.HasSuffix(p, "/guides/")
		if types["BreadcrumbList"] != 1 || article && (types["Article"] != 1 || types["FAQPage"] != 1) {
			t.Errorf("%s: разметка %v", p, types)
		}
	}

	// hreflang взаимные: если A ссылается на B, то и B на A.
	for p, m := range hreflangs {
		for l, href := range m {
			back := hreflangs[strings.TrimPrefix(href, site)]
			if l != "x-default" && back == nil {
				t.Errorf("%s: hreflang %s ведёт на %s, такой страницы нет", p, l, href)
				continue
			}
			for l2, h2 := range m {
				if l2 != "x-default" && back != nil && back[l2] != h2 {
					t.Errorf("%s ↔ %s: hreflang %s не взаимный", p, href, l2)
				}
			}
		}
	}

	langLinks := map[string]string{"/?lang=en": "/guides/"}
	for _, d := range dirs {
		code := strings.Split(filepath.ToSlash(d), "/")[1]
		langLinks["/"+code+"/"] = "/" + code + "/guides/"
	}
	for path, guides := range langLinks {
		if body := get(path).Body.String(); strings.Count(body, `href="`+guides+`"`) < 2 {
			t.Errorf("%s: нет ссылки на гайды в шапке и подвале", path)
		}
	}
}
