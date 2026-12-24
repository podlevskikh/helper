package handlers

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// PUB-09: файлы сборки с хешем в имени кешируются навсегда, HTML и файлы без хеша — перепроверяются.
func TestWebAppCacheControl(t *testing.T) {
	const imm, fresh = "public, max-age=31536000, immutable", "no-cache"
	root := "/srv/webapp"
	for path, want := range map[string]string{
		"/srv/webapp/_expo/static/js/web/entry-a65dfbaff5d4dcf10a3c0b7af0c245c0.js":                                                      imm,
		"/srv/webapp/assets/assets/images/mascot-house.f72a3ca201e0df9fb63990ba44295c80.png":                                             imm,
		"/srv/webapp/assets/___node_modules/@expo-google-fonts/nunito/400Regular/Nunito_400Regular.f04f0e9ff969fd52a75deade3a9761cd.ttf": imm,
		"/srv/webapp/fonts/nunito-400regular.d254cccf4c09a5d13e57.woff2":                                                                 imm,
		"/srv/webapp/assets/images/logo.png":                                                                                             fresh,
		"/srv/webapp/fonts/readme.txt":                                                                                                   fresh,
		"/srv/webapp/index.html":                                                                                                         fresh,
		"/srv/webapp/sw.js":                                                                                                              fresh,
		"/srv/webapp/manifest.webmanifest":                                                                                               fresh,
		"/srv/webapp/icons/icon-192.png":                                                                                                 fresh,
		"/srv/webapp/favicon.ico":                                                                                                        fresh,
		"/srv/webapp/site-icon.png":                                                                                                      fresh,
	} {
		if got := webAppCacheControl(root, path); got != want {
			t.Errorf("%s: %q, ждали %q", path, got, want)
		}
	}
}

// PWA-01: манифест и service worker — с верным типом (в образе нет системной таблицы типов, а nosniff строгий)
// и без долгого кэша.
func TestWebAppManifest(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{"index.html": "<html>", "manifest.webmanifest": `{"name":"x"}`, "sw.js": "self"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	RegisterWebApp(r, dir)
	for path, ctype := range map[string]string{"/app/manifest.webmanifest": "application/manifest+json", "/app/sw.js": "text/javascript"} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), ctype) || w.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("%s: %d %v", path, w.Code, w.Header())
		}
	}
}

// PWA-08: скрипт со сжатой копией уходит в br тем, кто умеет; остальным и без копии — обычный файл.
func TestWebAppBrotli(t *testing.T) {
	dir := t.TempDir()
	js := filepath.Join(dir, "_expo")
	if err := os.MkdirAll(js, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"index.html": "<html>", "_expo/a.js": "plain", "_expo/a.js.br": "small", "_expo/b.js": "plain"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	RegisterWebApp(r, dir)
	for _, tc := range []struct{ path, accept, body, enc string }{
		{"/app/_expo/a.js", "gzip, deflate, br", "small", "br"},
		{"/app/_expo/a.js", "gzip", "plain", ""},
		{"/app/_expo/a.js", "gzip, br;q=0", "plain", ""},
		{"/app/_expo/b.js", "br", "plain", ""},
	} {
		req := httptest.NewRequest("GET", tc.path, nil)
		req.Header.Set("Accept-Encoding", tc.accept)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		h := w.Header()
		if w.Code != 200 || w.Body.String() != tc.body || h.Get("Content-Encoding") != tc.enc ||
			!strings.HasPrefix(h.Get("Content-Type"), "text/javascript") || !strings.Contains(h.Get("Cache-Control"), "immutable") {
			t.Errorf("%s (%s): %d %q %v", tc.path, tc.accept, w.Code, w.Body.String(), h)
		}
	}
}
