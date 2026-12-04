package handlers

import (
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

// Политика, условия и поддержка — отдельная страница на каждый язык: /app/privacy/es (webapp/privacy/es.html).
// Адрес без языка (/app/privacy) стоит в App Store, Google и старых сборках: он ведёт на язык из ?lang=
// (его передаёт приложение — язык приложения), иначе на язык, выбранный на сайте (кука site_lang, как у главной),
// иначе на язык браузера, иначе на английский.

var legalDocs = map[string]bool{"privacy": true, "terms": true, "support": true, "mcp": true}

// legalAliases — коды языка браузера, которые означают наш язык (как ALIASES в src/i18n фронта).
var legalAliases = map[string]string{"tl": "fil", "in": "id", "be": "ru"}

// legalRedirect — адрес страницы на языке человека; "" — это не документ без языка или страниц по языкам в сборке нет.
func legalRedirect(root string, c *gin.Context) string {
	doc := strings.Trim(c.Param("path"), "/")
	if !legalDocs[doc] {
		return ""
	}
	langs := legalLangs(c.Query("lang"))
	if v, err := c.Cookie(siteLangCookie); err == nil && isSiteLang(v) {
		langs = append(langs, v)
	}
	for _, l := range append(langs, legalLangs(c.GetHeader("Accept-Language"))...) {
		if isRegularFile(filepath.Join(root, doc, l+".html")) {
			return WebAppPrefix + "/" + doc + "/" + l
		}
	}
	if isRegularFile(filepath.Join(root, doc, "en.html")) {
		return WebAppPrefix + "/" + doc + "/en"
	}
	return ""
}

// legalLangs разбирает «es-MX,es;q=0.9,en;q=0.5» в коды языков по убыванию веса; q=0 — не подходит.
// Буквы проверяем: из кода собирается имя файла.
func legalLangs(header string) []string {
	type item struct {
		code string
		q    float64
	}
	var items []item
	for _, part := range strings.SplitN(header, ",", 21) {
		tag, params, _ := strings.Cut(part, ";")
		code, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(strings.ReplaceAll(tag, "_", "-"))), "-")
		if len(code) < 2 || len(code) > 3 || strings.Trim(code, "abcdefghijklmnopqrstuvwxyz") != "" {
			continue
		}
		if a, ok := legalAliases[code]; ok {
			code = a
		}
		q := 1.0
		if v, ok := strings.CutPrefix(strings.TrimSpace(params), "q="); ok {
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				q = f
			}
		}
		if q > 0 {
			items = append(items, item{code, q})
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].q > items[j].q })
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.code
	}
	return out
}

func sendToLanguage(c *gin.Context, url string) {
	c.Header("Cache-Control", "no-cache")
	c.Header("Vary", "Accept-Language, Cookie")
	c.Redirect(http.StatusFound, url)
}
