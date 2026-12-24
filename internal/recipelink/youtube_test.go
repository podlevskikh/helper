package recipelink

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// «Под видео рецепта нет» — только когда описание прочитали; YouTube не ответил — просим снимок другими словами.
func TestReadVideo(t *testing.T) {
	long := strings.Repeat("Мука 200 г. ", 20)
	status, body := 200, ""
	old := youtubeClient.Transport
	youtubeClient.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		if status == 0 {
			return nil, errors.New("нет сети")
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	t.Cleanup(func() { youtubeClient.Transport = old })
	// Короткая ссылка чужого сайта ведёт на ролик: страницу YouTube не открываем, описание берём через API.
	opened := 0
	swapTransport(t, roundTrip(func(r *http.Request) (*http.Response, error) {
		if opened++; opened > 1 {
			return nil, errors.New("открыли " + r.URL.Host)
		}
		return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://youtu.be/dQw4w9WgXcQ"}}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	}))
	for _, c := range []struct {
		link, key    string
		status       int
		body, reason string
	}{
		{"https://youtu.be/dQw4w9WgXcQ", "k", 200, `{"items":[{"snippet":{"title":"Блины","description":"` + long + `"}}]}`, ""},
		{"https://short.example/x", "k", 200, `{"items":[{"snippet":{"title":"Блины","description":"` + long + `"}}]}`, ""},
		{"https://youtu.be/dQw4w9WgXcQ", "k", 200, `{"items":[{"snippet":{"title":"Блины","description":"Подпишись"}}]}`, "video"},
		{"https://youtu.be/dQw4w9WgXcQ", "k", 200, `{"items":[]}`, "video"},
		{"https://youtu.be/dQw4w9WgXcQ", "k", 403, `{}`, "site"},
		{"https://youtu.be/dQw4w9WgXcQ", "k", 0, ``, "site"},
		{"https://youtu.be/dQw4w9WgXcQ", "", 200, ``, "site"},
	} {
		status, body, opened = c.status, c.body, 0
		u, _ := parseURL(c.link)
		q := question{}
		p := q.read(context.Background(), Config{YouTubeKey: c.key}, u, nil)
		reason := ""
		if p != nil {
			reason = p.Reason
		}
		if reason != c.reason || (reason == "") != strings.Contains(q.Text, "Мука") {
			t.Errorf("%s, %d: %q, нужно %q; текст %q", c.link, c.status, reason, c.reason, q.Text)
		}
	}
}
