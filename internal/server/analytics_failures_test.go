package server

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"

	"podlevskikh/awesomeProject/internal/analytics"
	"podlevskikh/awesomeProject/internal/handlers"
	"podlevskikh/awesomeProject/internal/mail"
	"podlevskikh/awesomeProject/internal/middleware"
)

// ANL-33: «не получилось» из приложения — действие и вид сбоя только из списка, код — короткий ключ;
// «Запас» и «Есть дома» — в сводке usage_summary.
func TestAnalyticsActionFailed(t *testing.T) {
	e := newEnv(t, 1000)
	sink := withSink(t)
	o := e.owner("anl-fail")
	app := map[string]string{"X-App-Platform": "ios"}
	e.expect("события", e.do(req{method: "POST", path: "/events", token: o.Token, org: o.Org, headers: app, body: map[string]any{"events": []map[string]any{
		{"name": "action_failed", "action": "plan_swap", "status": "5xx"},
		{"name": "action_failed", "action": "plan_approve", "status": "409", "code": "version_conflict"},
		{"name": "action_failed", "action": "Заменить блюдо", "status": "teapot", "code": "Рецепт 1154 не найден"},
		{"name": "usage_summary", "days": 1, "stock_opened": 2, "pantry_opened": 1},
	}}}), 204)
	is := func(action string) func(analytics.Event) bool {
		return func(ev analytics.Event) bool { return ev.UserID == o.UserID && ev.Props["action"] == action }
	}
	if ev, ok := sink.find("action_failed", is("plan_swap")); !ok || ev.Props["status"] != "5xx" || ev.HomeID != o.Org || ev.Role != "owner" {
		t.Errorf("plan_swap: %+v", ev)
	}
	if ev, _ := sink.find("action_failed", is("plan_approve")); ev.Props["status"] != "409" || ev.Props["code"] != "version_conflict" {
		t.Errorf("plan_approve: %v", ev.Props)
	}
	// Не из списка — поле выброшено; текст и номера не уходят.
	if ev, ok := sink.find("action_failed", func(ev analytics.Event) bool { return ev.UserID == o.UserID && ev.Props["action"] == nil }); !ok ||
		ev.Props["status"] != nil || ev.Props["code"] != nil {
		t.Errorf("не из списка: %+v", ev.Props)
	}
	if ev, _ := sink.find("usage_summary", byUser(o.UserID)); ev.Props["stock_opened"] != 2 || ev.Props["pantry_opened"] != 1 {
		t.Errorf("usage_summary: %v", ev.Props)
	}
}

// ANL-34: 5xx на маршруте человека → request_failed (маршрут без номеров, код); не больше 10 одинаковых в день;
// 4xx и маршруты не человека — нет.
func TestAnalyticsRequestFailed(t *testing.T) {
	e := newEnv(t, 1000)
	sink := withSink(t)
	o := e.owner("anl-5xx")
	r := gin.New()
	r.Use(gin.Recovery(), handlers.ServerFailures(e.db))
	who := func(c *gin.Context) { c.Set(middleware.ContextKeyUserID, o.UserID) }
	r.POST("/admin/api/week-plans/:id/edit", who, func(c *gin.Context) { c.Status(http.StatusInternalServerError) })
	r.POST("/admin/api/week-plans/:id/approve", who, func(c *gin.Context) { c.Status(http.StatusConflict) })
	r.POST("/admin/api/stock/:id/close", who, func(*gin.Context) { panic("nil") })
	r.GET("/landing/:x", who, func(c *gin.Context) { c.Status(http.StatusInternalServerError) })
	hit := func(method, path string) {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("X-Org-Id", strconv.FormatUint(uint64(o.Org), 10))
		r.ServeHTTP(httptest.NewRecorder(), req)
	}
	for range 13 {
		hit("POST", "/admin/api/week-plans/7/edit")
	}
	hit("POST", "/admin/api/week-plans/7/approve")
	hit("GET", "/landing/x")
	hit("POST", "/admin/api/stock/3/close")
	if ev, ok := sink.find("request_failed", func(ev analytics.Event) bool { return ev.Props["route"] == "post_stock_close" }); !ok || ev.Props["status"] != "500" {
		t.Errorf("паника обработчика: %+v", ev)
	}
	edit := func(ev analytics.Event) bool {
		return ev.UserID == o.UserID && ev.Props["route"] == "post_week_plans_edit"
	}
	if n := sink.count("request_failed", edit); n != 10 {
		t.Errorf("request_failed: %d раз, ждали 10", n)
	}
	if ev, _ := sink.find("request_failed", edit); ev.Props["status"] != "500" || ev.HomeID != o.Org {
		t.Errorf("request_failed: %+v", ev)
	}
	if n := sink.count("request_failed", byUser(o.UserID)); n != 11 {
		t.Errorf("4xx и чужие маршруты тоже записаны: %d", n)
	}
}

// ANL-34: отказ при открытии кода QR — qr_login_failed (stage, reason без приставки qr_).
func TestAnalyticsQRFailed(t *testing.T) {
	e := newQREnv(t)
	sink := withSink(t)
	a := e.owner("anl-qr")
	e.code("чужой код", e.app(a, "scan", "nonsense"), 404, "qr_invalid")
	if ev, ok := sink.find("qr_login_failed", byUser(a.UserID)); !ok || ev.Props["stage"] != "scan" || ev.Props["reason"] != "invalid" {
		t.Errorf("qr_login_failed: %+v", ev)
	}
	q := e.create()
	e.code("подтвердить без scan", e.app(a, "approve", q.Code), 404, "qr_invalid")
	if ev, _ := sink.find("qr_login_failed", byUser(a.UserID)); ev.Props["stage"] != "approve" {
		t.Errorf("qr_login_failed approve: %+v", ev)
	}
}

// ANL-34: «Сообщить о проблеме» — problem_reported с видом письма, без текста; письмо не ушло — события нет.
func TestAnalyticsProblemReported(t *testing.T) {
	t.Setenv("MAIL_DEV_LOG", "1")
	t.Setenv("SMTP_USER", "")
	t.Setenv("SMTP_PASSWORD", "")
	mail.TestHook = func(mail.Message) {}
	t.Cleanup(func() { mail.TestHook = nil })
	e := newEnv(t, 1000)
	sink := withSink(t)
	o := e.owner("anl-report")
	e.expect("письмо", e.do(req{method: "POST", path: "/me/feedback", token: o.Token, body: map[string]any{"text": "Не сохраняется замена"}}), 204)
	ev, ok := sink.find("problem_reported", byUser(o.UserID))
	if !ok || ev.Props["kind"] != "problem" || len(ev.Props) != 1 {
		t.Errorf("problem_reported: %+v", ev)
	}
	var n int64
	if err := e.db.Raw("SELECT count(*) FROM analytics_failures_weekly()").Scan(&n).Error; err != nil {
		t.Errorf("analytics_failures_weekly: %v", err)
	}
}
