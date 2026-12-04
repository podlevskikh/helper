package handlers

import (
	"encoding/json"
	"log"
	"net/http"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
)

// События онбординга для метрик (PRD §9 фронта): «дом ожил» = first_done не позже 48 часов после сохранения дня.
// Без личных данных: ни аккаунта, ни дома, ни свободного текста — только имя из списка, числа и короткие ключи.

const maxEventsPerRequest = 20

// eventFields — какие поля у какого события: n — целое 0..1000, k — значение из списка eventValues (или null),
// ks — до 10 таких значений. Поле без списка — короткий ключ [a-z0-9_]{1,24} (место предложения в приложении).
var eventFields = map[string]map[string]string{
	"onboarding_started": {},
	"people_answered":    {"count": "n", "roles": "ks"},
	"worries_answered":   {"main": "k", "count": "n"},
	"day_saved":          {"tasks": "n", "method": "k"},
	"invite_sent":        {"role": "k"},
	"push_offer":         {"place": "k", "answer": "k"},
	"heard_from":         {"answer": "k"},
	"week7":              {"answer": "k"},
}

func set(v ...string) map[string]bool {
	m := map[string]bool{}
	for _, x := range v {
		m[x] = true
	}
	return m
}

// eventValues — что может стоять в поле (ключ «событие.поле»): свободный текст сюда не попадёт.
var eventValues = map[string]map[string]bool{
	"people_answered.roles": set("husband", "wife", "kids", "grandparent", "nanny", "housekeeper", "cook", "driver", "other"),
	"worries_answered.main": set("cook", "explain", "buy", "who", "done"),
	"day_saved.method":      set("apple", "google", "email", "code", "password", "retry"),
	"invite_sent.role":      set("admin", "manager", "helper"),
	"push_offer.answer":     set("yes", "no", "never"),
	"heard_from.answer":     set("friends", "instagram_facebook", "app_store", "web", "ai", "other", "skipped"), // skipped — закрыли крестиком (до 04.12.2026 это было other)
	"week7.answer":          set("much", "little", "not_yet"),
}

// invite_joined и first_done пишет сам сервер: в списке выше их нет, клиент их не пришлёт.

var eventKeyRe = regexp.MustCompile(`^[a-z0-9_]{1,24}$`)

// cleanEvent — поля события из белого списка; остальное и неверное выброшено. ok=false — такого события нет.
func cleanEvent(raw map[string]json.RawMessage) (string, map[string]any, bool) {
	var name string
	if json.Unmarshal(raw["name"], &name) != nil {
		return "", nil, false
	}
	fields, ok := eventFields[name]
	if !ok {
		return "", nil, false
	}
	props := map[string]any{}
	for f, kind := range fields {
		allowed := eventValues[name+"."+f]
		fits := func(s string) bool { return allowed[s] || allowed == nil && eventKeyRe.MatchString(s) }
		v, ok := raw[f]
		if !ok {
			continue
		}
		switch kind {
		case "n":
			var n float64
			if json.Unmarshal(v, &n) == nil && n >= 0 && n <= 1000 && n == float64(int(n)) {
				props[f] = int(n)
			}
		case "k":
			var s *string
			if json.Unmarshal(v, &s) == nil {
				if s == nil {
					props[f] = nil
				} else if fits(*s) {
					props[f] = *s
				}
			}
		case "ks":
			var list []string
			if json.Unmarshal(v, &list) == nil && len(list) <= 10 {
				keep := []string{}
				for _, s := range list {
					if fits(s) {
						keep = append(keep, s)
					}
				}
				props[f] = keep
			}
		}
	}
	return name, props, true
}

func eventPlatform(p string) string {
	switch p {
	case "ios", "android", "web":
		return p
	}
	return "other"
}

// eventTime — время события с точностью до часа: по секундам событие можно было бы сопоставить с записью дома.
func eventTime() time.Time { return time.Now().UTC().Truncate(time.Hour) }

// recordEvent — записать событие; ошибка метрики не мешает делу (только в журнал). Время — до дня.
func recordEvent(db *gorm.DB, name string, props map[string]any, platform string) {
	raw, _ := json.Marshal(props)
	if err := db.Create(&models.AppEvent{Name: name, Props: string(raw), Platform: platform, CreatedAt: eventTime().Truncate(24 * time.Hour)}).Error; err != nil {
		log.Printf("events: %s: %v", name, err)
	}
}

// PostEvents — POST /events {events: [{name, ...}], platform} (вошедший). 204 — разобрали: неизвестные события
// и поля молча отброшены; 400 — не JSON или больше 16 КБ.
func PostEvents(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
		var req struct {
			Events   []map[string]json.RawMessage `json:"events"`
			Platform string                       `json:"platform"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body (up to 16 KB)", "code": "invalid_body"})
			return
		}
		platform := eventPlatform(req.Platform)
		rows := []models.AppEvent{}
		for i, e := range req.Events {
			if i == maxEventsPerRequest {
				break
			}
			name, props, ok := cleanEvent(e)
			if !ok {
				continue
			}
			raw, _ := json.Marshal(props)
			rows = append(rows, models.AppEvent{Name: name, Props: string(raw), Platform: platform, CreatedAt: eventTime()})
		}
		if len(rows) > 0 {
			if err := db.Create(&rows).Error; err != nil {
				log.Printf("events: %v", err)
			}
		}
		c.Status(http.StatusNoContent)
	}
}

// firstDone — первая отметка задачи в доме после сохранения дня из онбординга: событие first_done, один раз на дом.
func firstDone(db *gorm.DB, orgID uint) {
	now := time.Now()
	var saved []time.Time
	// Условный UPDATE: две отметки подряд не дадут двух событий.
	res := db.Raw(`UPDATE onboarding_plans SET first_done_at = ? WHERE id = (
			SELECT id FROM onboarding_plans WHERE organization_id = ? ORDER BY id LIMIT 1) AND first_done_at IS NULL
		RETURNING created_at`, now, orgID).Scan(&saved)
	if res.Error != nil || len(saved) == 0 {
		return
	}
	recordEvent(db, "first_done", map[string]any{"hours_from_save": int(now.Sub(saved[0]).Hours())}, "")
}
