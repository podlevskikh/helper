package analytics

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// Meta Conversions API (план, §5 и §7, этап 4): только событие CompleteRegistration, только для тех, кто согласился
// на рекламные cookie на сайте (баннер согласия), и только с сервера. Без META_PIXEL_ID и META_CAPI_TOKEN — ничего.
// Пока политика пишет «Meta метку от нас не получает», переменные не задаём (вопрос юристу, TODO п. 19).

// MetaGraph — адрес Graph API (тесты подменяют).
var MetaGraph = "https://graph.facebook.com/v21.0"

var metaWG sync.WaitGroup

// MetaRegistration — что отдаём Meta о регистрации: хэш почты (SHA-256, как требует Meta), метка клика fbc
// (из fbclid), адрес страницы без параметров. Ни имени, ни дома, ни IP.
type MetaRegistration struct {
	Email     string
	FBC       string // fb.1.<время>.<fbclid>; пусто — нет
	SourceURL string // https://www.helperday.app/app/ — без строки запроса (там бывают токены)
	UserAgent string
	EventID   string // для склейки с пикселем на сайте; пусто — без склейки
	Time      time.Time
}

// MetaEnabled — заданы ли переменные Conversions API.
func MetaEnabled() bool {
	return strings.TrimSpace(os.Getenv("META_PIXEL_ID")) != "" && strings.TrimSpace(os.Getenv("META_CAPI_TOKEN")) != ""
}

func sha(v string) string {
	h := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(v))))
	return hex.EncodeToString(h[:])
}

// metaPayload — тело запроса Conversions API (для тестов отдельно от отправки).
func metaPayload(r MetaRegistration) map[string]any {
	user := map[string]any{"em": []string{sha(r.Email)}}
	if r.FBC != "" {
		user["fbc"] = r.FBC
	}
	if r.UserAgent != "" {
		user["client_user_agent"] = r.UserAgent
	}
	ev := map[string]any{
		"event_name":       "CompleteRegistration",
		"event_time":       r.Time.Unix(),
		"action_source":    "website",
		"event_source_url": r.SourceURL,
		"user_data":        user,
	}
	if r.EventID != "" {
		ev["event_id"] = r.EventID
	}
	body := map[string]any{"data": []any{ev}}
	if code := strings.TrimSpace(os.Getenv("META_TEST_EVENT_CODE")); code != "" {
		body["test_event_code"] = code // проверка в Events Manager → Test events
	}
	return body
}

// SendMetaRegistration — отправить в фоне; вызывать после коммита и только с согласием человека.
func SendMetaRegistration(r MetaRegistration) {
	if !MetaEnabled() {
		return
	}
	if r.Time.IsZero() {
		r.Time = time.Now()
	}
	raw, _ := json.Marshal(metaPayload(r))
	url := fmt.Sprintf("%s/%s/events?access_token=%s", MetaGraph, strings.TrimSpace(os.Getenv("META_PIXEL_ID")), strings.TrimSpace(os.Getenv("META_CAPI_TOKEN")))
	metaWG.Add(1)
	go func() {
		defer metaWG.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			log.Printf("analytics: Meta CAPI: %v", strings.ReplaceAll(err.Error(), os.Getenv("META_CAPI_TOKEN"), "***"))
			return
		}
		_ = res.Body.Close()
		if res.StatusCode >= 300 {
			log.Printf("analytics: Meta CAPI: ответ %d", res.StatusCode)
		}
	}()
}

// WaitMeta — дождаться отправок при остановке сервера.
func WaitMeta(ctx context.Context) {
	done := make(chan struct{})
	go func() { metaWG.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}
