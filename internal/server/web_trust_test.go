package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// PUB-18: страницы с адреса Railway — на www.helperday.app; API, /healthz, /version и программы — как были.
func TestCanonicalHost(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(canonicalHost())
	ok := func(c *gin.Context) { c.String(200, "ok") }
	r.GET("/*path", ok)
	r.POST("/*path", ok)

	const html = "text/html,application/xhtml+xml,*/*;q=0.8"
	cases := []struct {
		name, method, host, path, accept, auth, fwd string
		code                                        int
		loc                                         string
	}{
		{"страница входа", "GET", "helper-production-12b0.up.railway.app", "/app/login?x=1", html, "", "", 301, "https://www.helperday.app/app/login?x=1"},
		{"главная, HEAD", "HEAD", "helper-production-12b0.up.railway.app:443", "/", html, "", "", 301, "https://www.helperday.app/"},
		{"API с токеном", "GET", "helper-production-12b0.up.railway.app", "/admin/api/tasks", html, "Bearer x", "", 200, ""},
		{"API без html", "GET", "helper-production-12b0.up.railway.app", "/auth/providers", "application/json", "", "", 200, ""},
		{"POST", "POST", "helper-production-12b0.up.railway.app", "/auth/login", html, "", "", 200, ""},
		{"healthz", "GET", "helper-production-12b0.up.railway.app", "/healthz", html, "", "", 200, ""},
		{"version", "GET", "helper-production-12b0.up.railway.app", "/version", html, "", "", 200, ""},
		{"наш адрес", "GET", "www.helperday.app", "/app/login", html, "", "", 200, ""},
		{"localhost", "GET", "localhost:8080", "/app/login", html, "", "", 200, ""},
		{"прокси подменил Host", "GET", "helper-production-12b0.up.railway.app", "/app/login", html, "", "www.helperday.app", 200, ""},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Host = tc.host
		req.Header.Set("Accept", tc.accept)
		if tc.auth != "" {
			req.Header.Set("Authorization", tc.auth)
		}
		if tc.fwd != "" {
			req.Header.Set("X-Forwarded-Host", tc.fwd)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tc.code || w.Header().Get("Location") != tc.loc {
			t.Errorf("%s: %d %q, ждали %d %q", tc.name, w.Code, w.Header().Get("Location"), tc.code, tc.loc)
		}
	}
}

// PUB-19: /.well-known/change-password ведёт на «Забыли пароль?».
func TestChangePasswordWellKnown(t *testing.T) {
	t.Chdir("../..")
	r := NewRouter(Deps{})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/.well-known/change-password", nil))
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/app/forgot-password" {
		t.Errorf("%d %q", w.Code, w.Header().Get("Location"))
	}
}

// MCP-51: /mcp из браузера — страница с инструкцией; программы получают прежний ответ MCP-сервера.
func TestMCPBrowserPage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mcp := func(c *gin.Context) { c.String(http.StatusUnauthorized, "unauthorized") }
	for _, tc := range []struct {
		name         string
		hasPage      bool
		accept, auth string
		code         int
		loc          string
	}{
		{"браузер", true, "text/html,*/*", "", 302, "/app/mcp"},
		{"страницы нет в сборке", false, "text/html,*/*", "", 401, ""},
		{"клиент MCP, поток", true, "text/event-stream", "", 401, ""},
		{"клиент MCP, json", true, "application/json, text/event-stream", "", 401, ""},
		{"с токеном", true, "text/html", "Bearer x", 401, ""},
	} {
		r := gin.New()
		r.GET("/mcp", mcpPage(tc.hasPage, mcp))
		req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
		req.Header.Set("Accept", tc.accept)
		if tc.auth != "" {
			req.Header.Set("Authorization", tc.auth)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tc.code || w.Header().Get("Location") != tc.loc {
			t.Errorf("%s: %d %q", tc.name, w.Code, w.Header().Get("Location"))
		}
	}
}
