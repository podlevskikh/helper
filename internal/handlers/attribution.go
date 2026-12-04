package handlers

import (
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
)

// Метки рекламы (utm_*): откуда человек пришёл. Политика, «Сайт и реклама»: метку можно хранить с аккаунтом,
// пока он есть; в ней нет личных данных, Meta её от нас не получает. Ни cookie, ни хранения на устройстве:
// лендинг переносит метку в ссылку на /app, приложение держит её в памяти и присылает сразу после входа.

// attributionWindow — до какого возраста аккаунта метка считается первым касанием:
// вход по рекламе в старый аккаунт ничего не меняет.
const attributionWindow = 24 * time.Hour

const utmMaxLen = 64

var utmUnsafe = regexp.MustCompile(`[^a-z0-9_.\-]+`)

// cleanUTM — значение метки строчными, только [a-z0-9_.-] (остальное — «_»), до 64 символов. Пусто — метки нет.
func cleanUTM(v string) string {
	v = utmUnsafe.ReplaceAllString(strings.ToLower(strings.TrimSpace(v)), "_")
	v = strings.Trim(v, "_")
	if len(v) > utmMaxLen {
		v = v[:utmMaxLen]
	}
	return v
}

type attributionRequest struct {
	Source   string `json:"utm_source"`
	Medium   string `json:"utm_medium"`
	Campaign string `json:"utm_campaign"`
	Content  string `json:"utm_content"`
}

// PostAttribution — POST /auth/attribution {utm_source, utm_medium, utm_campaign, utm_content} (вошедший).
// Пишет метку в аккаунт, только если аккаунту меньше суток и метки ещё нет; без utm_source — ничего.
// Всегда 204: по ответу не узнать, записалось ли.
func PostAttribution(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4<<10)
		var req attributionRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body (up to 4 KB)", "code": "invalid_body"})
			return
		}
		source := cleanUTM(req.Source)
		if source == "" {
			c.Status(http.StatusNoContent)
			return
		}
		userID, _ := c.Get(middleware.ContextKeyUserID)
		// Условный UPDATE: повтор и гонка двух запросов не перепишут первую метку.
		db.Model(&models.User{}).
			Where("id = ? AND first_touch_source = '' AND created_at > ?", userID, time.Now().Add(-attributionWindow)).
			Updates(map[string]any{
				"first_touch_source":   source,
				"first_touch_medium":   cleanUTM(req.Medium),
				"first_touch_campaign": cleanUTM(req.Campaign),
				"first_touch_content":  cleanUTM(req.Content),
			})
		c.Status(http.StatusNoContent)
	}
}

// Заходы на лендинг: событие landing_viewed в app_events (без человека, время — до дня), только для людей:
// роботы и превью ссылок (в том числе facebookexternalhit — Meta проверяет каждое объявление) не считаются.
// Запись — в фоне, не больше landingViewsPerDay в сутки на процесс: поток запросов не завалит базу.

var botUA = regexp.MustCompile(`(?i)bot|crawl|spider|slurp|preview|facebookexternalhit|facebookcatalog|meta-externalagent|` +
	`python|curl|wget|go-http|okhttp|headless|lighthouse|pingdom|uptime|monitor|scan`)

const landingViewsPerDay = 5000

var landingViews struct {
	sync.Mutex
	day   string
	count int
}

// landingViewAllowed — ещё не исчерпан дневной лимит записей.
func landingViewAllowed(now time.Time) bool {
	landingViews.Lock()
	defer landingViews.Unlock()
	if d := now.UTC().Format("2006-01-02"); d != landingViews.day {
		landingViews.day, landingViews.count = d, 0
	}
	if landingViews.count >= landingViewsPerDay {
		return false
	}
	landingViews.count++
	return true
}

// landingViewProps — поля события по запросу; ok=false — не считаем (робот, HEAD, не страница).
func landingViewProps(c *gin.Context, lang, page string) (map[string]any, bool) {
	if c.Request.Method != http.MethodGet || !strings.Contains(c.GetHeader("Accept"), "text/html") {
		return nil, false
	}
	ua := c.GetHeader("User-Agent")
	if ua == "" || botUA.MatchString(ua) {
		return nil, false
	}
	props := map[string]any{"page": page, "lang": lang}
	for _, k := range []string{"source", "medium", "campaign", "content"} {
		if v := cleanUTM(c.Query("utm_" + k)); v != "" {
			props[k] = v
		}
	}
	return props, true
}

// LandingViewRecorder — запись заходов; nil — не считаем (тесты без базы).
var LandingViewRecorder *gorm.DB

func countLandingView(c *gin.Context, lang, page string) {
	db := LandingViewRecorder
	if db == nil {
		return
	}
	props, ok := landingViewProps(c, lang, page)
	if !ok || !landingViewAllowed(time.Now()) {
		return
	}
	go recordEvent(db, "landing_viewed", props, "web")
}
