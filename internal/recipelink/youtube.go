package recipelink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var (
	videoIDRe     = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	youtubeURL    = "https://www.googleapis.com/youtube/v3/videos" // в тестах подменяется
	errVideo      = errors.New("youtube api")
	youtubeClient = &http.Client{Timeout: 8 * time.Second}
)

func isYouTube(u *url.URL) bool { return hostIs(u, "youtube.com", "youtu.be", "youtube-nocookie.com") }

// videoID — номер ролика из ссылки: watch?v=, youtu.be/…, /shorts/…, /embed/…, /live/…
func videoID(u *url.URL) string {
	id := u.Query().Get("v")
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	switch {
	case hostIs(u, "youtu.be"):
		id = parts[0]
	case len(parts) >= 2 && (parts[0] == "shorts" || parts[0] == "embed" || parts[0] == "live"):
		id = parts[1]
	}
	if !videoIDRe.MatchString(id) {
		return ""
	}
	return id
}

// videoText — название и описание ролика через официальный API; "" — ролика нет или под ним почти пусто.
// Ошибка — YouTube не ответил (сбой, ключ, квота): есть ли под роликом рецепт, мы не знаем.
func videoText(ctx context.Context, key, id string) (string, error) {
	q := url.Values{"part": {"snippet"}, "id": {id}, "fields": {"items(snippet(title,description))"}}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, youtubeURL+"?"+q.Encode(), nil)
	if err != nil {
		return "", errVideo
	}
	r.Header.Set("X-Goog-Api-Key", key) // не в адресе: адрес попадает в тексты ошибок
	res, err := youtubeClient.Do(r)
	if err != nil {
		return "", errVideo // сам err не отдаём: в нём адрес
	}
	defer res.Body.Close()
	var out struct {
		Items []struct {
			Snippet struct{ Title, Description string }
		}
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out) != nil {
		return "", fmt.Errorf("%w: status %d", errVideo, res.StatusCode)
	}
	if len(out.Items) == 0 {
		return "", nil
	}
	s := out.Items[0].Snippet
	if len([]rune(squeeze(s.Description))) < 80 {
		return "", nil
	}
	return cut(squeeze(s.Title+"\n"+s.Description), maxText), nil
}
