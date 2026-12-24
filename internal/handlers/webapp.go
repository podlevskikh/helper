package handlers

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"
)

// Веб-версия приложения (Expo, `npx expo export -p web` с baseUrl /app) раздаётся самим бэкендом:
// один деплой — и API, и интерфейс. Сборку кладёт в webapp/ скрипт фронта scripts/build-for-backend.sh.

// WebAppPrefix — адрес, по которому открывается веб-версия.
const WebAppPrefix = "/app"

// Динамические маршруты Expo Router: /task/123 → task/[id].html.
var webAppDynamic = []struct {
	re   *regexp.Regexp
	file string
}{
	{regexp.MustCompile(`^/task/[^/]+/?$`), "task/[id].html"},
	{regexp.MustCompile(`^/recipe/[^/]+/?$`), "recipe/[id].html"},
	{regexp.MustCompile(`^/shopping/[^/]+/?$`), "shopping/[id].html"},
}

func isRegularFile(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

// resolveWebAppFile: файл как есть → .html («чистые» адреса) → index.html папки → динамический маршрут.
func resolveWebAppFile(root, urlPath string) string {
	clean := filepath.Clean("/" + urlPath) // убирает ../ — выйти за root нельзя
	direct := filepath.Join(root, clean)
	for _, p := range []string{direct, direct + ".html", filepath.Join(direct, "index.html")} {
		if isRegularFile(p) {
			return p
		}
	}
	for _, d := range webAppDynamic {
		if d.re.MatchString(clean) {
			return filepath.Join(root, d.file)
		}
	}
	return ""
}

// Картинки и шрифты сборки: имя с хешем содержимого (mascot-house.f72a3ca2….png) — новый файл = новое имя.
var hashedAsset = regexp.MustCompile(`\.[0-9a-f]{20,}\.[A-Za-z0-9]+$`)

// webAppCacheControl: файлы с хешем (_expo/static, assets/ и fonts/ с хешем в имени) — надолго, остальное
// (HTML, иконки без хеша) — всегда перепроверять.
func webAppCacheControl(root, target string) string {
	sep := string(filepath.Separator)
	if strings.HasPrefix(target, filepath.Join(root, "_expo")+sep) ||
		((strings.HasPrefix(target, filepath.Join(root, "assets")+sep) || strings.HasPrefix(target, filepath.Join(root, "fonts")+sep)) &&
			hashedAsset.MatchString(filepath.Base(target))) {
		return "public, max-age=31536000, immutable"
	}
	return "no-cache"
}

// Документы, которые нужны в поиске: privacy.html и языковые версии privacy/ru.html. Остальные страницы
// веб-версии — экраны приложения: без входа они пустые.
var webAppIndexed = regexp.MustCompile(`^(privacy|terms|support)(/[^/]+)?\.html$`)

// webAppNoIndex: закрыть ли файл от поиска (X-Robots-Tag). Только HTML — иконки и скрипты поиску нужны.
// Не через robots.txt: закрытую там страницу робот не откроет и запрета на показ не увидит.
func webAppNoIndex(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	return filepath.Ext(target) == ".html" && (err != nil || !webAppIndexed.MatchString(filepath.ToSlash(rel)))
}

// Сжатые заранее скрипты и стили: рядом с файлом лежит <файл>.br (кладёт Dockerfile) — на пятую часть меньше gzip,
// которым сжимает прокси. Нет .br (локальный запуск) или браузер не умеет — обычный файл.
func webAppBrotli(c *gin.Context, target string) bool {
	ctype := map[string]string{".js": "text/javascript; charset=utf-8", ".css": "text/css; charset=utf-8"}[filepath.Ext(target)]
	if ctype == "" || !isRegularFile(target+".br") {
		return false
	}
	c.Header("Vary", "Accept-Encoding")
	if !acceptsBrotli(c.GetHeader("Accept-Encoding")) {
		return false
	}
	c.Header("Content-Type", ctype)
	c.Header("Content-Encoding", "br")
	c.File(target + ".br")
	return true
}

// acceptsBrotli: br назван и не запрещён («br;q=0»).
func acceptsBrotli(header string) bool {
	for _, part := range strings.Split(header, ",") {
		name, q, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.EqualFold(strings.TrimSpace(name), "br") {
			q = strings.ReplaceAll(strings.ToLower(q), " ", "")
			return q != "q=0" && q != "q=0.0" && q != "q=0.00" && q != "q=0.000"
		}
	}
	return false
}

// RegisterWebApp подключает раздачу веб-версии из dir по адресу /app. Если сборки нет — ничего не делает.
func RegisterWebApp(router *gin.Engine, dir string) bool {
	root, err := filepath.Abs(dir)
	if err != nil || !isRegularFile(filepath.Join(root, "index.html")) {
		return false
	}
	serve := func(c *gin.Context) {
		if url := legalRedirect(root, c); url != "" {
			sendToLanguage(c, url)
			return
		}
		target := resolveWebAppFile(root, c.Param("path"))
		if target == "" {
			c.Header("Cache-Control", "no-cache")
			c.Header("X-Robots-Tag", "noindex")
			page, err := os.ReadFile(filepath.Join(root, "+not-found.html"))
			if err != nil {
				c.Status(http.StatusNotFound)
				return
			}
			c.Data(http.StatusNotFound, "text/html; charset=utf-8", page)
			return
		}
		c.Header("Cache-Control", webAppCacheControl(root, target))
		if webAppNoIndex(root, target) {
			c.Header("X-Robots-Tag", "noindex")
		}
		// В образе (alpine) этого типа нет в системе: без заголовка браузер получил бы text/plain вместе с nosniff.
		if filepath.Ext(target) == ".webmanifest" {
			c.Header("Content-Type", "application/manifest+json")
		}
		if webAppBrotli(c, target) {
			return
		}
		c.File(target)
	}
	router.GET(WebAppPrefix, func(c *gin.Context) { c.Redirect(http.StatusFound, WebAppPrefix+"/") })
	router.GET(WebAppPrefix+"/*path", serve)
	router.HEAD(WebAppPrefix+"/*path", serve)
	return true
}
