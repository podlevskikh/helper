package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// LINK-01: файл универсальных ссылок — только с верным Team ID; в нём экраны из писем и приглашений и вход по QR, без лишних.
func TestAppleAppSiteAssociation(t *testing.T) {
	t.Chdir("../..")
	r := NewRouter(Deps{})
	get := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/.well-known/apple-app-site-association", nil))
		return w
	}
	for _, bad := range []string{"short", "abcde12345", "ABCDE12345X"} {
		t.Setenv("APPLE_TEAM_ID", bad)
		if w := get(); w.Code != http.StatusNotFound {
			t.Errorf("%q: %d, ждали 404", bad, w.Code)
		}
	}
	t.Setenv("APPLE_TEAM_ID", "")
	if w := get(); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"HWS3L964NU.app.helperday"`) {
		t.Errorf("по умолчанию: %d %s", w.Code, w.Body.String())
	}
	t.Setenv("APPLE_TEAM_ID", "ABCDE12345")
	w := get()
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("%d %s", w.Code, w.Header().Get("Content-Type"))
	}
	var f struct {
		Applinks struct {
			Details []struct {
				AppIDs     []string            `json:"appIDs"`
				Components []map[string]string `json:"components"`
			} `json:"details"`
		} `json:"applinks"`
		Webcredentials struct {
			Apps []string `json:"apps"`
		} `json:"webcredentials"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &f); err != nil || len(f.Applinks.Details) != 1 {
		t.Fatalf("%v %s", err, w.Body.String())
	}
	d := f.Applinks.Details[0]
	if d.AppIDs[0] != "ABCDE12345.app.helperday" || f.Webcredentials.Apps[0] != d.AppIDs[0] {
		t.Errorf("appID: %v %v", d.AppIDs, f.Webcredentials.Apps)
	}
	var paths []string
	for _, c := range d.Components {
		paths = append(paths, c["/"])
	}
	want := "/app/reset-password /app/confirm-email /app/cancel-email /app/revert-email /app/invite /app/qr"
	if got := strings.Join(paths, " "); got != want {
		t.Errorf("пути: %s", got)
	}
}
