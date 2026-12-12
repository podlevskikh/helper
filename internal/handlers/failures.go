package handlers

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/mcpserver"
)

// Вызовы инструментов MCP (mcpserver/usage.go) пишут события от имени человека в доме: client = mcp,
// отказ от статистики и «свой аккаунт» — по человеку, как у остальных событий.
func init() {
	mcpserver.TrackEvent = func(db *gorm.DB, user, org uint, name string, props map[string]any) {
		com := eventCommon(nil, db, user)
		com.Client = "mcp"
		trackEvent(db, eventWho{user: user, home: org, common: &com}, name, props)
	}
}

// Сбои сервера в аналитике (решение владелицы 12.12.2026, ANL-34). 5xx уже идут в журнал и Sentry, но там не видно,
// у какого дома и на каком действии: request_failed пишет их в app_events рядом с остальными событиями человека.
// Без текста ошибки, тела и номеров из адреса: только маршрут (метод и путь-шаблон) и код ответа. Запросы MCP
// идут через те же маршруты (mcpserver.call) — у них client = mcp.

// failurePrefixes — запросы приложения, сайта и MCP от имени человека. Вход, лендинг, /events — нет.
var failurePrefixes = []string{"/admin/api/", "/helper/api/", "/orgs/", "/me/", "/notify/", "/auth/qr/"}

// maxFailuresPerDay — не больше стольких одинаковых (человек, маршрут, код) за день: лежит база — не пишем
// по событию на каждый запрос.
const maxFailuresPerDay = 10

var routeKeyClean = regexp.MustCompile(`[^a-z0-9]+`)

// failureRoute — ключ маршрута: post /admin/api/week-plans/:id/edit → post_week_plans_edit (до 24 символов).
func failureRoute(method, path string) string {
	for _, p := range failurePrefixes {
		if strings.HasPrefix(path, p) {
			path = strings.TrimPrefix(path, p)
			break
		}
	}
	parts := []string{strings.ToLower(method)}
	for _, seg := range strings.Split(path, "/") {
		if seg == "" || strings.HasPrefix(seg, ":") || strings.HasPrefix(seg, "*") {
			continue
		}
		parts = append(parts, strings.Trim(routeKeyClean.ReplaceAllString(strings.ToLower(seg), "_"), "_"))
	}
	key := strings.Join(parts, "_")
	if len(key) > 24 {
		key = strings.TrimRight(key[:24], "_")
	}
	return key
}

type failureCounter struct {
	mu  sync.Mutex
	day string
	n   map[string]int
}

// take — можно ли записать ещё одно такое событие сегодня.
func (f *failureCounter) take(key string, now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d := now.UTC().Format("2006-01-02"); d != f.day || f.n == nil {
		f.day, f.n = d, map[string]int{}
	}
	if f.n[key] >= maxFailuresPerDay {
		return false
	}
	f.n[key]++
	return true
}

var serverFailures failureCounter

// ServerFailures — после ответа: 5xx на маршрутах человека → request_failed. Ставить после observability.
// Паника обработчика проходит мимо c.Next() (500 пишет gin.Recovery снаружи): ловим её, пишем 500 и бросаем дальше.
func ServerFailures(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if r := recover(); r != nil {
				func() { // сбой самой метрики не должен подменить исходную панику
					defer func() { _ = recover() }()
					recordFailure(db, c, http.StatusInternalServerError)
				}()
				panic(r)
			}
		}()
		c.Next()
		recordFailure(db, c, c.Writer.Status())
	}
}

// recordFailure — request_failed, если ответ 5xx и маршрут человека; не больше maxFailuresPerDay одинаковых в день.
func recordFailure(db *gorm.DB, c *gin.Context, status int) {
	if status < 500 || status > 599 {
		return
	}
	path := c.FullPath()
	tracked := false
	for _, p := range failurePrefixes {
		if strings.HasPrefix(path, p) {
			tracked = true
			break
		}
	}
	if !tracked {
		return
	}
	route := failureRoute(c.Request.Method, path)
	user := currentUserID(c)
	if !serverFailures.take(strconv.FormatUint(uint64(user), 10)+"|"+route+"|"+strconv.Itoa(status), clock.Now()) {
		return
	}
	trackEvent(db, eventWho{c: c}, "request_failed", map[string]any{"route": route, "status": strconv.Itoa(status)})
}
