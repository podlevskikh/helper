package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/analytics"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/handlers"
	"podlevskikh/awesomeProject/internal/models"

	"gorm.io/gorm"
)

// Витрина для тестов: что ушло бы в PostHog.
type sinkRec struct {
	mu     sync.Mutex
	events []analytics.Event
	forgot []uint
}

func (s *sinkRec) Send(e analytics.Event)       { s.mu.Lock(); s.events = append(s.events, e); s.mu.Unlock() }
func (s *sinkRec) SetOnce(uint, map[string]any) {}
func (s *sinkRec) Forget(id uint)               { s.mu.Lock(); s.forgot = append(s.forgot, id); s.mu.Unlock() }
func (s *sinkRec) Close(context.Context) error  { return nil }

// find — последнее событие name, подходящее под ok.
func (s *sinkRec) find(name string, ok func(analytics.Event) bool) (analytics.Event, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.events) - 1; i >= 0; i-- {
		if e := s.events[i]; e.Name == name && (ok == nil || ok(e)) {
			return e, true
		}
	}
	return analytics.Event{}, false
}

func (s *sinkRec) count(name string, ok func(analytics.Event) bool) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, e := range s.events {
		if e.Name == name && (ok == nil || ok(e)) {
			n++
		}
	}
	return n
}

func withSink(t *testing.T) *sinkRec {
	s := &sinkRec{}
	analytics.SetSinks(s)
	t.Cleanup(func() { analytics.SetSinks() })
	return s
}

func byUser(id uint) func(analytics.Event) bool {
	return func(e analytics.Event) bool { return e.UserID == id }
}
func byHome(id uint) func(analytics.Event) bool {
	return func(e analytics.Event) bool { return e.HomeID == id }
}

// ANL-01, ANL-02: общие свойства из запроса; новые события клиента — только из белого списка.
func TestAnalyticsClientEvents(t *testing.T) {
	e := newEnv(t, 1000)
	sink := withSink(t)
	o := e.owner("anl-client")
	app := map[string]string{"X-App-Platform": "ios", "X-App-Version": "1.4.0"}
	e.expect("события", e.do(req{method: "POST", path: "/events", token: o.Token, org: o.Org, headers: app, body: map[string]any{"platform": "ios", "events": []map[string]any{
		{"name": "push_permission_result", "answer": "granted", "offer_source": "evening"},
		{"name": "push_opened", "type": "task_done"},
		{"name": "translate_used", "place": "recipe", "method": "google", "result": "ok"},
		{"name": "translate_used", "place": "Мой рецепт", "method": "deepl", "result": "fail"},
	}}}), 204)
	ev, ok := sink.find("push_permission_result", byUser(o.UserID))
	if !ok || ev.Common.Client != "app" || ev.Common.OS != "ios" || ev.Common.AppVersion != "1.4.0" || ev.Common.Lang != "ru" ||
		ev.Props["answer"] != "granted" || ev.HomeID != o.Org || ev.Role != "owner" {
		t.Errorf("push_permission_result: %+v", ev)
	}
	if ev, _ := sink.find("translate_used", byUser(o.UserID)); ev.Props["place"] != nil || ev.Props["method"] != nil || ev.Props["result"] != "fail" {
		t.Errorf("translate_used не из списка: %v", ev.Props)
	}
	if ev, _ := sink.find("push_opened", byUser(o.UserID)); ev.Props["type"] != "task_done" {
		t.Errorf("push_opened: %v", ev.Props)
	}
	var row models.AppEvent
	e.db.Where("name = 'translate_used' AND props::jsonb ->> 'place' = 'recipe'").Order("id DESC").First(&row)
	var p map[string]any
	_ = json.Unmarshal([]byte(row.Props), &p)
	if p["client"] != "app" || p["os"] != "ios" || p["app_version"] != "1.4.0" || p["v"] != float64(analytics.SchemaVersion) || p["user_id"] != nil || row.Platform != "ios" {
		t.Errorf("app_events: %s %s", row.Props, row.Platform)
	}

	web := map[string]string{"X-App-Platform": "web", "X-App-PWA": "1", "User-Agent": "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X)"}
	e.expect("сайт", e.do(req{method: "POST", path: "/events", token: o.Token, headers: web, body: map[string]any{"events": []map[string]any{{"name": "push_opened", "type": "web"}}}}), 204)
	if ev, _ := sink.find("push_opened", byUser(o.UserID)); ev.Common.Client != "web" || ev.Common.OS != "ios" || !ev.Common.PWA {
		t.Errorf("сайт на iPhone: %+v", ev.Common)
	}

	// Свой аккаунт: в app_events с пометкой, наружу — ничего.
	in := e.owner("anl-internal")
	e.db.Model(&models.User{}).Where("id = ?", in.UserID).Update("is_internal", true)
	e.expect("свой", e.do(req{method: "POST", path: "/events", token: in.Token, body: map[string]any{"events": []map[string]any{{"name": "heard_from", "answer": "web"}}}}), 204)
	if _, ok := sink.find("heard_from", byUser(in.UserID)); ok {
		t.Error("свой аккаунт ушёл наружу")
	}
	var mine models.AppEvent
	e.db.Where("name = 'heard_from'").Order("id DESC").First(&mine)
	var mp map[string]any
	if _ = json.Unmarshal([]byte(mine.Props), &mp); mp["internal"] != true {
		t.Errorf("свой аккаунт без пометки: %s", mine.Props)
	}
}

// ANL-03, ANL-04, ANL-06: регистрация, второй дом, приглашение (открыли → вступили), уход помощника, удаление аккаунта.
func TestAnalyticsServerEvents(t *testing.T) {
	e := newEnv(t, 1000)
	sink := withSink(t)
	o := e.owner("anl-server")
	if ev, ok := sink.find("signup_completed", byUser(o.UserID)); !ok || ev.Props["path"] != "owner" || ev.Props["method"] != "password" || ev.HomeID != o.Org {
		t.Errorf("signup_completed: %+v", ev)
	}

	w := e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/invites", o.Org), token: o.Token, org: o.Org, body: map[string]string{"role": "helper", "name": "Мария"}})
	tok, _ := e.json(w)["token"].(string)
	e.expect("открыли", e.do(req{method: "GET", path: "/invites/" + tok + "?via=paste"}), 200)
	e.expect("ещё раз", e.do(req{method: "GET", path: "/invites/" + tok + "?via=paste"}), 200)
	if n := sink.count("invite_opened", byHome(o.Org)); n != 1 {
		t.Errorf("invite_opened: %d раз", n)
	}
	if ev, _ := sink.find("invite_opened", byHome(o.Org)); ev.Props["via"] != "paste" || ev.Props["role"] != "helper" {
		t.Errorf("invite_opened: %v", ev.Props)
	}
	email := "anl-helper-" + uniq() + "@test.local"
	w = e.do(req{method: "POST", path: "/invites/" + tok + "/accept", body: map[string]string{"name": "Мария", "password": "helper-pass-" + uniq(), "email": email}})
	e.expect("вступила", w, 200)
	h := authAcct(e, e.json(w), email, "")
	if ev, ok := sink.find("invite_joined", byUser(h.UserID)); !ok || ev.Props["join_method"] != "paste" || ev.Props["role"] != "helper" {
		t.Errorf("invite_joined: %+v", ev)
	}
	if ev, ok := sink.find("signup_completed", byUser(h.UserID)); !ok || ev.Props["path"] != "invite" {
		t.Errorf("signup_completed по приглашению: %+v", ev)
	}

	e.expect("второй дом", e.createHome(o, "Дача "+uniq()), 201)
	if ev, ok := sink.find("extra_home_created", byUser(o.UserID)); !ok || ev.Props["homes"] != 2 {
		t.Errorf("extra_home_created: %+v", ev)
	}

	e.expect("убрать помощницу", e.do(req{method: "DELETE", path: fmt.Sprintf("/orgs/%d/members/%d", o.Org, h.UserID), token: o.Token, org: o.Org}), 204)
	if ev, ok := sink.find("helper_removed", byHome(o.Org)); !ok || ev.Props["reason"] != "disabled" {
		t.Errorf("helper_removed: %+v", ev)
	}
	h2 := e.member(o, "helper", "anl2")
	e.expect("ушла сама", e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/leave", o.Org), token: h2.Token, org: o.Org}), 204)
	if ev, ok := sink.find("helper_removed", byUser(h2.UserID)); !ok || ev.Props["reason"] != "left" {
		t.Errorf("helper_removed left: %+v", ev)
	}

	gone := e.owner("anl-gone")
	e.expect("удалить аккаунт", e.deleteMe(gone, gone.Org, map[string]any{"password": gone.Password, "delete_home": true}), 204)
	sink.mu.Lock()
	forgot := fmt.Sprint(sink.forgot)
	sink.mu.Unlock()
	if forgot != fmt.Sprint([]uint{gone.UserID}) {
		t.Errorf("удаление в PostHog: %s", forgot)
	}
}

// ANL-05: отметки — в task_marks (источник, роль, снятие); ночью — одна сводка дома за вчера.
func TestAnalyticsTaskMarks(t *testing.T) {
	e := newEnv(t, 1000)
	sink := withSink(t)
	o := e.owner("anl-marks")
	// Пояс, где уже 3 часа ночи или позже: сводка за вчера готова.
	tz := "UTC"
	for _, z := range []string{"UTC", "Asia/Tokyo", "America/New_York", "Asia/Dubai", "Pacific/Auckland"} {
		if time.Now().In(clock.LoadLocationOr(z)).Hour() >= 3 {
			tz = z
			break
		}
	}
	e.db.Model(&models.Organization{}).Where("id = ?", o.Org).Update("timezone", tz)
	today := clock.OrgToday(e.db, o.Org).Format("2006-01-02")
	id := e.oneOff(o, today, "Полить цветы", 0)
	app := map[string]string{"X-App-Platform": "android"}
	e.expect("отметка", e.do(req{method: "POST", path: fmt.Sprintf("/helper/api/tasks/%.0f/complete", id), token: o.Token, org: o.Org, headers: app}), 200)
	e.expect("снятие", e.do(req{method: "POST", path: fmt.Sprintf("/helper/api/tasks/%.0f/uncomplete", id), token: o.Token, org: o.Org}), 200)
	var marks []models.TaskMark
	e.db.Where("task_id = ?", uint(id)).Order("id").Find(&marks)
	if len(marks) != 2 || !marks[0].Done || marks[0].Source != "app" || marks[0].Role != "owner" || marks[0].UserID != o.UserID || marks[0].Backdated ||
		marks[1].Done || marks[1].Source != "web" {
		t.Fatalf("task_marks: %+v", marks)
	}

	loc := clock.LoadLocationOr(tz)
	now := time.Now().In(loc)
	yesterday := time.Date(now.Year(), now.Month(), now.Day()-1, 12, 0, 0, 0, loc)
	for i, m := range []models.TaskMark{
		{Role: "helper", Source: "app", Done: true},
		{Role: "helper", Source: "mcp", Done: true},
		{Role: "owner", Source: "web", Done: false},
	} {
		m.OrganizationID, m.TaskID, m.CreatedAt = o.Org, uint(id), yesterday.Add(time.Duration(i)*time.Minute)
		e.db.Create(&m)
	}
	handlers.RunHomeDaySummaries(e.db)
	handlers.RunHomeDaySummaries(e.db)
	if n := sink.count("home_day_summary", byHome(o.Org)); n != 1 {
		t.Fatalf("home_day_summary: %d раз", n)
	}
	ev, _ := sink.find("home_day_summary", byHome(o.Org))
	if ev.Props["marks"] != 2 || ev.Props["unmarks"] != 1 || ev.Props["by_helper"] != 2 || ev.Props["app"] != 1 || ev.Props["mcp"] != 1 || ev.UserID != 0 {
		t.Errorf("home_day_summary: %+v", ev)
	}
}

// ANL-09: Conversions API — только с переменными и согласием; почта уходит хэшем, внутренние — никогда.
func TestAnalyticsMetaConsent(t *testing.T) {
	e := newEnv(t, 1000)
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(b))
		mu.Unlock()
	}))
	defer srv.Close()
	old := analytics.MetaGraph
	analytics.MetaGraph = srv.URL
	t.Cleanup(func() { analytics.MetaGraph = old })
	sent := func() int { analytics.WaitMeta(context.Background()); mu.Lock(); defer mu.Unlock(); return len(bodies) }

	a := e.owner("meta-off")
	e.do(req{method: "POST", path: "/auth/attribution", token: a.Token, body: map[string]any{"utm_source": "meta", "ads_consent": true}})
	if sent() != 0 {
		t.Fatal("без переменных ушло в Meta")
	}
	t.Setenv("META_PIXEL_ID", "123")
	t.Setenv("META_CAPI_TOKEN", "tok")
	b := e.owner("meta-noconsent")
	e.do(req{method: "POST", path: "/auth/attribution", token: b.Token, body: map[string]any{"utm_source": "meta"}})
	if sent() != 0 {
		t.Fatal("без согласия ушло в Meta")
	}
	c := e.owner("meta-yes")
	e.do(req{method: "POST", path: "/auth/attribution", token: c.Token, body: map[string]any{"utm_source": "meta", "ads_consent": true, "fbclid": "IwAR0abcdefghijk"}})
	e.do(req{method: "POST", path: "/auth/attribution", token: c.Token, body: map[string]any{"utm_source": "meta", "ads_consent": true}}) // повтор — метка уже есть
	if sent() != 1 {
		t.Fatalf("CompleteRegistration: %d раз", len(bodies))
	}
	mu.Lock()
	body := bodies[0]
	mu.Unlock()
	var got struct {
		Data []struct {
			EventName string `json:"event_name"`
			UserData  struct {
				Em  []string `json:"em"`
				Fbc string   `json:"fbc"`
			} `json:"user_data"`
		} `json:"data"`
	}
	_ = json.Unmarshal([]byte(body), &got)
	if len(got.Data) != 1 || got.Data[0].EventName != "CompleteRegistration" || len(got.Data[0].UserData.Em) != 1 ||
		len(got.Data[0].UserData.Em[0]) != 64 || got.Data[0].UserData.Fbc == "" {
		t.Errorf("Meta: %s", body)
	}
	if strings.Contains(strings.ToLower(body), strings.ToLower(c.Email)) || strings.Contains(body, "Дом") {
		t.Errorf("в Meta ушли почта или дом: %s", body)
	}
}

// ANL-10: функции метрик созданы при старте и считают: соло-дом с отметками в трёх днях первой недели — активирован.
func TestAnalyticsFunctions(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("anl-sql")
	var created time.Time
	e.db.Model(&models.Organization{}).Select("created_at").Where("id = ?", o.Org).Scan(&created)
	for d := 0; d < 3; d++ {
		e.db.Create(&models.TaskMark{OrganizationID: o.Org, TaskID: 1, UserID: o.UserID, Role: "owner", Source: "app", Done: true,
			CreatedAt: created.Add(time.Duration(d)*24*time.Hour + time.Hour)})
	}
	var act bool
	if err := e.db.Raw("SELECT activated FROM analytics_homes() WHERE home_id = ?", o.Org).Scan(&act).Error; err != nil || !act {
		t.Errorf("analytics_homes: activated=%v err=%v", act, err)
	}
	for _, q := range []string{"analytics_cohorts()", "analytics_alive_weeks()", "analytics_ads_weekly()", "analytics_heard_from()",
		"analytics_invites_weekly()", "analytics_features_weekly()", "analytics_actions_weekly()", "analytics_marks()"} {
		var n int64
		if err := e.db.Raw("SELECT count(*) FROM " + q).Scan(&n).Error; err != nil {
			t.Errorf("%s: %v", q, err)
		}
	}
}

// ANL-13, ANL-14, ANL-15: в app_events — номер человека, дома, роль и устройство; новые события; «Помогать улучшать
// приложение» выключено — событий человека нет ни у нас, ни снаружи.
func TestAnalyticsIDsDeviceOptOut(t *testing.T) {
	e := newEnv(t, 1000)
	sink := withSink(t)
	o := e.owner("anl-ids")
	dev := map[string]string{"X-App-Platform": "ios", "X-App-Version": "1.5.0",
		"X-App-Device": "build=42&osv=18.2&model=iPhone15%2C2&tz=Europe%2FMoscow&screen=393x852&dlang=ru-RU&evil=1.2.3.4"}
	e.expect("события", e.do(req{method: "POST", path: "/events", token: o.Token, org: o.Org, headers: dev, body: map[string]any{"events": []map[string]any{
		{"name": "usage_summary", "days": 1, "recipe_opened": 3, "recipe_from_task": 2, "items_added": 5, "menu_opened": 4000,
			"rated_in_day": 2, "rated_on_card": 1, "early_check_tapped": 2, "items_from_recipe": 3, "recipe_photo_viewed": 4, "dept_changed": 2, "shopping_by_dept": 1,
			"parts_same_day": 2, "parts_kid": 1, "week_opened": 3, "kid_refused": 1, // ANL-18, ANL-19, ANL-20, ANL-21, ANL-23, ANL-25, ANL-29
			"rated_in_evening": 3, "recipe_removed": 1, "recipe_restored": 1, "recipe_auto_removed": 2, "fix_opened": 2, "fix_saved": 1, // recipe-cleanup
			"past_kept": 2, "past_cleared": 1, // SHOP-60
			// ANL-41
			"meal_opened_one": 1, "meal_opened_many": 2, "recipe_steps_seen": 3, "recipe_note_opened": 4, "meal_replace": 5, "more_opened": 6, "more_edit_day": 7, "more_remove_day": 8, "more_edit_routine": 9, "more_edit_recipe": 10, "more_remove_recipe": 11, "rated_day_bottom": 12, "rated_yesterday": 13, "rated_past_day": 14, "rating_undone": 15},
		{"name": "week_plan_action", "action": "replace"}, // ANL-29
		{"name": "evening_card_later", "extra": 1},        // recipe-cleanup: без полей
		{"name": "support_opened", "place": "settings"},
		{"name": "pick_explainer_opened", "from": "kitchen"}, // ANL-36
	}}}), 204)
	var row models.AppEvent
	e.db.Where("name = 'usage_summary' AND user_id = ?", o.UserID).Order("id DESC").First(&row)
	var p map[string]any
	_ = json.Unmarshal([]byte(row.Props), &p)
	if row.OrganizationID == nil || *row.OrganizationID != o.Org || row.Role != "owner" {
		t.Errorf("без дома или роли: %+v", row)
	}
	if p["build"] != "42" || p["os_version"] != "18.2" || p["device_model"] != "iPhone15,2" || p["tz"] != "Europe/Moscow" ||
		p["screen"] != "393x852" || p["device_lang"] != "ru-RU" || p["evil"] != nil || p["recipe_opened"] != 3.0 || p["menu_opened"] != nil ||
		p["rated_in_day"] != 2.0 || p["rated_on_card"] != 1.0 || p["early_check_tapped"] != 2.0 ||
		p["items_from_recipe"] != 3.0 || p["recipe_photo_viewed"] != 4.0 || p["dept_changed"] != 2.0 || p["shopping_by_dept"] != 1.0 ||
		p["parts_same_day"] != 2.0 || p["parts_kid"] != 1.0 || p["week_opened"] != 3.0 || p["kid_refused"] != 1.0 ||
		p["rated_in_evening"] != 3.0 || p["recipe_removed"] != 1.0 || p["recipe_restored"] != 1.0 || p["recipe_auto_removed"] != 2.0 ||
		p["fix_opened"] != 2.0 || p["fix_saved"] != 1.0 || p["past_kept"] != 2.0 || p["past_cleared"] != 1.0 {
		t.Errorf("usage_summary: %s", row.Props)
	}
	for i, k := range []string{"meal_opened_one", "meal_opened_many", "recipe_steps_seen", "recipe_note_opened", "meal_replace", "more_opened", "more_edit_day", "more_remove_day", "more_edit_routine", "more_edit_recipe", "more_remove_recipe", "rated_day_bottom", "rated_yesterday", "rated_past_day", "rating_undone"} { // ANL-41
		if p[k] != float64(i+1) {
			t.Errorf("usage_summary.%s = %v, ждали %d", k, p[k], i+1)
		}
	}
	for _, name := range []string{"support_opened", "week_plan_action", "evening_card_later", "pick_explainer_opened"} {
		if count(e.db, &models.AppEvent{}, "name = ? AND user_id = ?", name, o.UserID) != 1 {
			t.Errorf("%s не записано", name)
		}
	}

	// Сайт: браузер и версия ОС — из User-Agent.
	web := map[string]string{"X-App-Platform": "web", "User-Agent": "Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 Instagram 312.0.0.33.111"}
	e.expect("сайт", e.do(req{method: "POST", path: "/events", token: o.Token, headers: web, body: map[string]any{"events": []map[string]any{{"name": "support_opened", "place": "auth"}}}}), 204)
	var webRow models.AppEvent
	e.db.Where("name = 'support_opened' AND user_id = ?", o.UserID).Order("id DESC").First(&webRow)
	wp := map[string]any{}
	_ = json.Unmarshal([]byte(webRow.Props), &wp)
	if wp["browser"] != "instagram" || wp["browser_version"] != "312.0" || wp["os_version"] != "17.5" || wp["build"] != nil {
		t.Errorf("браузер: %s", webRow.Props)
	}

	// Смена языка и выходной — события сервера с человеком и домом.
	e.expect("язык", e.do(req{method: "PATCH", path: "/auth/me", token: o.Token, body: map[string]any{"locale": "es"}}), 200)
	if ev, ok := sink.find("language_changed", byUser(o.UserID)); !ok || ev.Props["from"] != "ru" || ev.Props["to"] != "es" {
		t.Errorf("language_changed: %+v", ev)
	}
	day := time.Now().AddDate(0, 0, 2).Format("2006-01-02")
	e.expect("выходной", e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/members/%d/day-overrides", o.Org, o.UserID), token: o.Token, org: o.Org,
		body: map[string]any{"kind": "day_off", "start_date": day}}), 201)
	if ev, ok := sink.find("time_off_set", byUser(o.UserID)); !ok || ev.Props["kind"] != "day_off" || ev.Props["days"] != 1 || ev.Props["self"] != true || ev.HomeID != o.Org {
		t.Errorf("time_off_set: %+v", ev)
	}

	// Выключил: ни клиентских, ни серверных событий; из витрины — стёрт.
	e.expect("выключить", e.do(req{method: "PATCH", path: "/auth/me", token: o.Token, body: map[string]any{"analytics_off": true}}), 200)
	var u models.User
	e.db.First(&u, o.UserID)
	if !u.AnalyticsOff {
		t.Fatal("analytics_off не сохранилось")
	}
	before := count(e.db, &models.AppEvent{}, "user_id = ?", o.UserID)
	e.expect("после", e.do(req{method: "POST", path: "/events", token: o.Token, org: o.Org, body: map[string]any{"events": []map[string]any{{"name": "support_opened", "place": "settings"}}}}), 204)
	e.expect("язык после", e.do(req{method: "PATCH", path: "/auth/me", token: o.Token, body: map[string]any{"locale": "ru"}}), 200)
	if after := count(e.db, &models.AppEvent{}, "user_id = ?", o.UserID); after != before {
		t.Errorf("выключено, а событий стало %d (было %d)", after, before)
	}
	sink.mu.Lock()
	forgot := len(sink.forgot) > 0 && sink.forgot[len(sink.forgot)-1] == o.UserID
	sink.mu.Unlock()
	if !forgot {
		t.Error("выключил — а из витрины не стёрт")
	}
}

func count(db *gorm.DB, m any, where string, args ...any) int64 {
	var n int64
	db.Model(m).Where(where, args...).Count(&n)
	return n
}
