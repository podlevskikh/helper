package analytics

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/posthog/posthog-go"
)

// PostHog Cloud EU (Франкфурт), только с сервера через posthog-go (план, §2): ни SDK на устройстве, ни записей
// сессий, ни адресов страниц, ни IP (GeoIP выключен; страну берём из часового пояса дома).
const posthogDefaultHost = "https://eu.i.posthog.com"

type posthogSink struct {
	client posthog.Client
	// Удаление человека — через закрытый API проекта (личный ключ). Нет ключа — только в журнал: удалить вручную.
	apiHost, personalKey, projectID string
	http                            *http.Client
}

func posthogFromEnv() Sink {
	key := strings.TrimSpace(os.Getenv("POSTHOG_API_KEY"))
	if key == "" {
		return nil
	}
	host := strings.TrimRight(strings.TrimSpace(os.Getenv("POSTHOG_HOST")), "/")
	if host == "" {
		host = posthogDefaultHost
	}
	noGeo := true
	client, err := posthog.NewWithConfig(key, posthog.Config{
		Endpoint:        host,
		DisableGeoIP:    &noGeo,
		Interval:        10 * time.Second,
		BatchSize:       100,
		ShutdownTimeout: 8 * time.Second,
	})
	if err != nil {
		log.Printf("analytics: PostHog не включён: %v", err)
		return nil
	}
	log.Printf("analytics: PostHog включён (%s)", host)
	return &posthogSink{
		client:      client,
		apiHost:     strings.Replace(host, ".i.posthog.com", ".posthog.com", 1),
		personalKey: strings.TrimSpace(os.Getenv("POSTHOG_PERSONAL_API_KEY")),
		projectID:   strings.TrimSpace(os.Getenv("POSTHOG_PROJECT_ID")),
		http:        &http.Client{Timeout: 10 * time.Second},
	}
}

// posthogProps — поля события + общие + псевдонимы дома и роли. Без человека — событие без профиля.
func posthogProps(e Event) posthog.Properties {
	p := posthog.NewProperties()
	for k, v := range e.Props {
		p.Set(k, v)
	}
	for k, v := range e.Common.Props() {
		p.Set(k, v)
	}
	if e.HomeID != 0 {
		p.Set("home_id", HomeKey(e.HomeID))
	}
	if e.Role != "" {
		p.Set("role", e.Role)
	}
	if e.UserID == 0 {
		p.Set("$process_person_profile", false)
	}
	return p
}

func posthogDistinct(e Event) string {
	if e.UserID != 0 {
		return DistinctID(e.UserID)
	}
	if e.HomeID != 0 {
		return HomeKey(e.HomeID) // ночная сводка дома
	}
	return "anonymous"
}

func (s *posthogSink) Send(e Event) {
	ts := e.Time
	if ts.IsZero() {
		ts = time.Now()
	}
	// Очередь клиента не блокирует: переполнена — событие теряется (метрика не важнее запроса).
	if err := s.client.Enqueue(posthog.Capture{DistinctId: posthogDistinct(e), Event: e.Name, Timestamp: ts, Properties: posthogProps(e)}); err != nil {
		log.Printf("analytics: PostHog %s: %v", e.Name, err)
	}
}

// SetOnce — $set_once у человека (первое касание рекламы). Своих аккаунтов здесь нет: метку пишут только новым.
func (s *posthogSink) SetOnce(userID uint, props map[string]any) {
	p := posthog.NewProperties()
	for k, v := range props {
		if v != "" {
			p.Set(k, v)
		}
	}
	if err := s.client.Enqueue(posthog.Capture{DistinctId: DistinctID(userID), Event: "$set", Properties: posthog.NewProperties().Set("$set_once", p)}); err != nil {
		log.Printf("analytics: PostHog $set: %v", err)
	}
}

// Forget — удалить человека и его события (удаление аккаунта, план §6). Проверить адрес API перед включением.
func (s *posthogSink) Forget(userID uint) {
	id := DistinctID(userID)
	if s.personalKey == "" || s.projectID == "" {
		log.Printf("analytics: PostHog: аккаунт удалён, удалите человека %s вручную (нет POSTHOG_PERSONAL_API_KEY)", id)
		return
	}
	go func() {
		body, _ := json.Marshal(map[string]any{"distinct_ids": []string{id}, "delete_events": true})
		req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("%s/api/projects/%s/persons/bulk_delete/", s.apiHost, s.projectID), bytes.NewReader(body))
		if err != nil {
			return
		}
		req.Header.Set("Authorization", "Bearer "+s.personalKey)
		req.Header.Set("Content-Type", "application/json")
		res, err := s.http.Do(req)
		if err != nil {
			log.Printf("analytics: PostHog: удалить %s не вышло: %v", id, err)
			return
		}
		_ = res.Body.Close()
		if res.StatusCode >= 300 {
			log.Printf("analytics: PostHog: удалить %s не вышло: %d", id, res.StatusCode)
		}
	}()
}

func (s *posthogSink) Close(ctx context.Context) error {
	return s.client.CloseWithContext(ctx)
}
