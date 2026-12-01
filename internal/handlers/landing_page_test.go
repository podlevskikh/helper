package handlers

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
)

// PUB-13: новая страница лендинга открывается без своего маршрута.
func TestLandingNewPage(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{"index.html": "home", "en/guides/plan/index.html": "plan"} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	RegisterLanding(r, dir)
	for _, c := range []struct {
		method, path, location string
		code                   int
	}{
		{"GET", "/en/guides/plan/", "", 200}, {"HEAD", "/en/guides/plan/", "", 200},
		{"GET", "/en/guides/plan", "/en/guides/plan/", 301}, {"GET", "//en//guides/plan/", "/en/guides/plan/", 301},
		{"GET", "/en/guides/", "", 404}, {"POST", "/en/guides/plan/", "", 404},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(c.method, "http://x"+c.path, nil))
		if w.Code != c.code || w.Header().Get("Location") != c.location {
			t.Errorf("%s %s: %d %q", c.method, c.path, w.Code, w.Header().Get("Location"))
		}
	}
}

// PUB-12: документы и их языковые версии открыты поиску, экраны — нет.
func TestWebAppNoIndex(t *testing.T) {
	for file, want := range map[string]bool{
		"privacy.html": false, "privacy/ru.html": false, "terms/uk.html": false, "support/ar.html": false,
		"index.html": true, "login.html": true, "task/[id].html": true, "(admin)/privacy.html": true, "site-icon.png": false,
	} {
		if got := webAppNoIndex("/srv/webapp", filepath.Join("/srv/webapp", file)); got != want {
			t.Errorf("%s: %v, ждали %v", file, got, want)
		}
	}
}
