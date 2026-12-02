package server

import (
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"
)

// CanonicalHost — единственный адрес сайта и веб-версии для людей.
const CanonicalHost = "www.helperday.app"

// canonicalHost переадресует страницы со служебного адреса Railway (*.up.railway.app) на www.helperday.app.
//
// Зачем (02.12.2026): Chrome предупредил владелицу «обманный сайт» при вводе пароля. Один и тот же вход жил на двух
// адресах, пароль сохранялся под Railway и вводился на helperday.app; общие адреса up.railway.app часто занимают
// фишинговые сайты. Теперь человек видит только helperday.app.
//
// Переадресуем только то, что открывает человек в браузере: GET/HEAD, ждёт HTML, без токена. API, /healthz,
// /version, /mcp и OAuth для программ не трогаем: приложение и смоук по-прежнему ходят на адрес Railway.
func canonicalHost() gin.HandlerFunc {
	return func(c *gin.Context) {
		r := c.Request
		host := strings.ToLower(r.Host)
		if i := strings.LastIndexByte(host, ':'); i >= 0 && !strings.Contains(host[i:], "]") {
			host = host[:i]
		}
		// Защита от петли: если прокси подменил Host, а исходный адрес уже наш — не переадресуем.
		fwd := strings.ToLower(strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0]))
		if !strings.HasSuffix(host, ".up.railway.app") || fwd == CanonicalHost || !wantsPage(r) {
			c.Next()
			return
		}
		switch r.URL.Path {
		case "/healthz", "/version":
			c.Next()
			return
		}
		target := "https://" + CanonicalHost + r.URL.EscapedPath()
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		c.Redirect(http.StatusMovedPermanently, target)
		c.Abort()
	}
}

// wantsPage — запрос браузера на страницу: GET/HEAD, Accept с text/html, без Authorization.
func wantsPage(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if r.Header.Get("Authorization") != "" {
		return false
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html")
}

// changePassword — /.well-known/change-password (W3C): менеджеры паролей и Chrome ведут сюда кнопку «Сменить пароль».
// Сменить пароль без входа можно только через «Забыли пароль?».
func changePassword(c *gin.Context) {
	c.Redirect(http.StatusFound, "/app/forgot-password")
}

// mcpPage — адрес /mcp открыли в браузере: вместо голого 401 ведём на страницу с инструкцией (/app/mcp/<язык>).
// MCP-клиенты шлют Accept: application/json или text/event-stream и получают прежний 401 с WWW-Authenticate.
func mcpPage(hasPage bool, mcp gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if hasPage && wantsPage(c.Request) {
			c.Header("Cache-Control", "no-cache")
			c.Header("Vary", "Accept, Authorization")
			c.Redirect(http.StatusFound, "/app/mcp")
			return
		}
		mcp(c)
	}
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}
