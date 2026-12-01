package handlers

import (
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/gin-gonic/gin"
)

// Главная страница сайта (лендинг) — статические файлы из landing/: английская версия на /,
// русская на /ru/ (landing/ru, без своего маршрута — landingPage), картинки на /site/*. Исходник — макет на холсте Claude Design,
// тексты по docs/brand/voice.md фронта.

// RegisterLanding подключает лендинг из dir. Если папки нет — ничего не делает и возвращает false.
func RegisterLanding(router *gin.Engine, dir string) bool {
	root, err := filepath.Abs(dir)
	if err != nil || !isRegularFile(filepath.Join(root, "index.html")) {
		return false
	}
	page := func(file string) gin.HandlerFunc {
		return func(c *gin.Context) {
			c.Header("Cache-Control", "no-cache")
			c.File(filepath.Join(root, file))
		}
	}
	router.GET("/", page("index.html"))
	router.HEAD("/", page("index.html"))
	// До 12.2026 английская жила на /en/, а / была русской: старые ссылки — навсегда на /, метки рекламы сохраняем.
	toRoot := func(c *gin.Context) {
		c.Redirect(http.StatusMovedPermanently, (&url.URL{Path: "/", RawQuery: c.Request.URL.RawQuery}).String())
	}
	for _, p := range []string{"/en", "/en/"} {
		router.GET(p, toRoot)
		router.HEAD(p, toRoot)
	}

	for _, f := range []string{"robots.txt", "sitemap.xml"} {
		router.GET("/"+f, page(f))
		router.HEAD("/"+f, page(f))
	}
	// Иконка сайта по старому адресу браузеров и поисковиков — та же, что у страниц сайта.
	router.GET("/favicon.ico", func(c *gin.Context) {
		c.Redirect(http.StatusMovedPermanently, WebAppPrefix+"/site-icon.png?v=2")
	})

	assets := filepath.Join(root, "site")
	serveAsset := func(c *gin.Context) {
		p := filepath.Join(assets, filepath.Clean("/"+c.Param("path"))) // ../ не выходит за папку
		if !isRegularFile(p) {
			c.Status(http.StatusNotFound)
			return
		}
		if hashedAsset.MatchString(p) {
			c.Header("Cache-Control", "public, max-age=31536000, immutable") // шрифты: новый файл = новое имя
		} else {
			c.Header("Cache-Control", "public, max-age=86400")
		}
		c.File(p)
	}
	router.GET("/site/*path", serveAsset)
	router.HEAD("/site/*path", serveAsset)
	router.NoRoute(landingPage(root))
	return true
}

// landingPage: адрес без своего маршрута — страница сайта landing/<адрес>/index.html (новую достаточно положить
// в папку и добавить в sitemap.xml; без слэша — 301 на адрес со слэшем). Нет такой — 404: браузеру понятной
// страницей, остальным (приложение, API) — как раньше, текстом.
func landingPage(root string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
			return // стандартный 404 gin
		}
		clean := path.Clean("/" + c.Request.URL.Path) // ../ не выходит за папку
		if file := filepath.Join(root, filepath.FromSlash(clean), "index.html"); clean != "/" && isRegularFile(file) {
			if c.Request.URL.Path != clean+"/" {
				c.Redirect(http.StatusMovedPermanently, (&url.URL{Path: clean + "/"}).EscapedPath())
				return
			}
			c.Header("Cache-Control", "no-cache")
			if body, err := os.ReadFile(file); err == nil {
				c.Data(http.StatusOK, "text/html; charset=utf-8", body)
				return
			}
		}
		if !strings.Contains(c.GetHeader("Accept"), "text/html") {
			return
		}
		if body, err := os.ReadFile(filepath.Join(root, "404.html")); err == nil {
			c.Header("Cache-Control", "no-cache")
			c.Header("X-Robots-Tag", "noindex")
			c.Data(http.StatusNotFound, "text/html; charset=utf-8", body)
		}
	}
}
