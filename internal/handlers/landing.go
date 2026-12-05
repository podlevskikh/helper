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

// Главная страница сайта (лендинг) — статические файлы из landing/: английская версия на /, остальные языки
// на /<язык>/ (landing/<язык>, без своего маршрута — landingPage), картинки на /site/*. Страницы собирает
// scripts/landing/build.py из одного шаблона, тексты по docs/brand/voice.md фронта.
//
// Язык на / (siteHome): явный выбор (?lang= или запомненный в куке site_lang) → язык браузера (Accept-Language)
// → английский. Адрес с языком (/es/) открывается как есть и запоминается: так выбор в переключателе сильнее
// автоопределения. Поисковики приходят без Accept-Language и кук и получают английскую страницу (hreflang x-default).

// siteLangs — языки сайта в порядке LOCALES фронта (src/i18n/locales.ts); у каждого, кроме en, есть landing/<язык>/.
var siteLangs = []string{"en", "es", "ar", "id", "ru", "fil", "uk", "ne", "si", "el"}

const siteLangCookie = "site_lang"

func isSiteLang(l string) bool {
	for _, s := range siteLangs {
		if s == l {
			return true
		}
	}
	return false
}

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
	router.GET("/", siteHome(root))
	router.HEAD("/", siteHome(root))
	// До 12.2026 английская жила на /en/, а / была русской: старые ссылки — навсегда на английскую /
	// (с ?lang=en, иначе / открыла бы язык браузера), метки рекламы сохраняем.
	toRoot := func(c *gin.Context) {
		q := "lang=en"
		if rest := withoutLang(c.Request.URL.RawQuery); rest != "" {
			q += "&" + rest
		}
		c.Redirect(http.StatusMovedPermanently, (&url.URL{Path: "/", RawQuery: q}).String())
	}
	for _, p := range []string{"/en", "/en/"} {
		router.GET(p, toRoot)
		router.HEAD(p, toRoot)
	}

	// yandex_….html — подтверждение прав в Яндекс Вебмастере (DNS-запись не подходит: www — CNAME). Не удалять.
	// llms.txt — справка о приложении и гайдах для ИИ-ассистентов (собирает scripts/landing/guides.py).
	for _, f := range []string{"robots.txt", "sitemap.xml", "llms.txt", "yandex_845a191336ad7b04.html"} {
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
	// Анкета: короткий адрес с листа и QR ведёт на язык человека (handlers/tool.go).
	if isRegularFile(filepath.Join(root, "tool", "index.html")) {
		for _, p := range []string{"/tool", "/tool/"} {
			router.GET(p, toolHome(root))
			router.HEAD(p, toolHome(root))
		}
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
			if l := strings.Trim(clean, "/"); isSiteLang(l) {
				rememberSiteLang(c, l) // открыли страницу на языке — это выбор, / дальше ведёт сюда же
			}
			if body, err := os.ReadFile(file); err == nil {
				if lang, page, ok := landingPageKind(clean); ok {
					countLandingView(c, lang, page)
				}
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

// siteHome — главная: английская страница или переадресация на язык человека (см. начало файла). Метки в адресе
// (utm_*) сохраняются. Переадресация только с / на /<язык>/, а страницы с языком не переадресуют никуда — цикла нет.
func siteHome(root string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-cache")
		c.Header("Vary", "Accept-Language, Cookie")
		lang := ""
		if q := strings.ToLower(c.Query("lang")); isSiteLang(q) {
			lang = q
			rememberSiteLang(c, q)
		} else if v, err := c.Cookie(siteLangCookie); err == nil && isSiteLang(v) {
			lang = v
		} else {
			for _, l := range legalLangs(c.GetHeader("Accept-Language")) {
				if isSiteLang(l) {
					lang = l
					break
				}
			}
		}
		if lang != "" && lang != "en" && isRegularFile(filepath.Join(root, lang, "index.html")) {
			c.Redirect(http.StatusFound, (&url.URL{Path: "/" + lang + "/", RawQuery: withoutLang(c.Request.URL.RawQuery)}).String())
			return
		}
		countLandingView(c, "en", "home")
		c.File(filepath.Join(root, "index.html"))
	}
}

// landingPageKind — что за страница сайта для подсчёта заходов: главная на языке или гайд. ok=false — не считаем.
func landingPageKind(clean string) (lang, page string, ok bool) {
	parts := strings.Split(strings.Trim(clean, "/"), "/")
	lang = "en"
	if isSiteLang(parts[0]) {
		lang, parts = parts[0], parts[1:]
	}
	switch {
	case len(parts) == 0:
		return lang, "home", true
	case parts[0] == "guides":
		return lang, "guide", true
	case parts[0] == "tool":
		return lang, "tool", true
	}
	return "", "", false
}

// rememberSiteLang — выбранный язык сайта на год: настройка, не слежка (без неё / вернул бы на язык браузера).
func rememberSiteLang(c *gin.Context, lang string) {
	if v, err := c.Cookie(siteLangCookie); err == nil && v == lang {
		return
	}
	secure := c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https"
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(siteLangCookie, lang, 365*24*3600, "/", "", secure, true)
}

// withoutLang — строка запроса без lang=, остальное (метки рекламы) в прежнем порядке.
func withoutLang(raw string) string {
	var keep []string
	for _, p := range strings.Split(raw, "&") {
		if p != "" && p != "lang" && !strings.HasPrefix(p, "lang=") {
			keep = append(keep, p)
		}
	}
	return strings.Join(keep, "&")
}
