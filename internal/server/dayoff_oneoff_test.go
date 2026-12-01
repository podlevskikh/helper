package server

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/database"
	"podlevskikh/awesomeProject/internal/handlers"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
	"podlevskikh/awesomeProject/internal/routines"
)

// RT-50…RT-55, SEC-50: разовая задача отдыхающего помощника — на том, кто её поставил.

const oneDay = "2026-12-01" // вторник, рабочий; «сейчас» — утро этого дня

func oneSetup(t *testing.T, tag string) (*env, rtHome) {
	e := newEnv(t, 1000)
	hm := rtSetup(e, tag)
	withNow(t, oneDay+"T06:00:00Z")
	return e, hm
}

func (e *env) oneOff(a acct, date, title string, to uint) float64 {
	body := map[string]any{"date": date, "title": title, "time": "15:00", "description": "Павел", "priority": "high"}
	if to != 0 {
		body["assigned_to_user_id"] = to
	}
	w := e.do(req{method: "POST", path: "/admin/api/custom-tasks", token: a.Token, org: a.Org, body: body})
	e.expect("задача "+title, w, 201)
	return e.json(w)["id"].(float64)
}

func (e *env) oneDecide(a acct, id float64, date, action string, user uint, want int) map[string]any {
	e.t.Helper()
	body := map[string]any{"date": date, "action": action}
	if user != 0 {
		body["user_id"] = user
	}
	w := e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/tasks/%.0f/day-decision", id), token: a.Token, org: a.Org, body: body})
	e.expect(action, w, want)
	return e.json(w)
}

func planTask(plan map[string]any, title string) map[string]any {
	list, _ := plan["tasks"].([]any)
	for _, x := range list {
		if m := x.(map[string]any); m["title"] == title {
			return m
		}
	}
	return nil
}

// on — задача в дне date: на ком (0 — в дне её нет), с прежним id.
func (e *env) on(label string, a acct, date, title string, id float64, who uint) {
	e.t.Helper()
	x := findTask(e.dayTasks(a, date), title)
	if who == 0 {
		if x != nil {
			e.t.Errorf("%s: «%s» осталась в дне %s: %v", label, title, date, x["assigned_to_user_id"])
		}
		return
	}
	if x == nil || x["id"] != id || x["assigned_to_user_id"] != float64(who) {
		e.t.Errorf("%s: «%s» %s: %v, ждали id %.0f на %d", label, title, date, x, id, who)
	}
}

func (e *env) override_(a acct, uid uint, body map[string]any) map[string]any {
	e.t.Helper()
	w := e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/members/%d/day-overrides", a.Org, uid), token: a.Token, org: a.Org, body: body})
	e.expect("особый день", w, 201)
	return e.json(w)
}

func (e *env) dayOff(a acct, uid uint, date string) map[string]any {
	return e.override_(a, uid, map[string]any{"kind": "day_off", "start_date": date})
}

// Переход, план, подпись; отменили — вернулась.
func TestOneOffGoesToAuthor(t *testing.T) {
	e, hm := oneSetup(t, "one")
	h := hm.h.UserID
	id := e.oneOff(hm.o, oneDay, "Мастер", h)
	e.oneOff(hm.o, oneDay, "Любому", 0)
	e.routine(hm.o, map[string]any{"kind": "other", "title": "Цветы", "repeat_kind": "weekdays", "weekdays": []int{2}, "time_mode": "any", "assigned_to_user_id": h})
	e.on("сначала", hm.o, oneDay, "Мастер", id, h)
	off := e.dayOff(hm.o, h, oneDay)
	if off["tasks_to_you"] != float64(1) || off["kind"] != "day_off" || off["id"] == nil {
		t.Errorf("ответ выходного: %v", off)
	}
	e.on("отгул", hm.o, oneDay, "Мастер", id, hm.o.UserID)
	if x := findTask(e.dayTasks(hm.o, oneDay), "Мастер"); x["usual_user_id"] != float64(h) || x["usual_name"] == "" || x["time"] != "15:00" || x["description"] != "Павел" {
		t.Errorf("перешедшая: %v", x)
	}
	if x := findTask(e.dayTasks(hm.h, oneDay), "Мастер"); x != nil {
		t.Errorf("отдыхающая видит перешедшую: %v", x)
	}
	if w := e.do(req{method: "GET", path: fmt.Sprintf("/admin/api/tasks/%.0f", id), token: hm.h.Token, org: hm.h.Org}); w.Code != 404 {
		t.Errorf("отдыхающая открывает перешедшую по ссылке: %d", w.Code)
	}
	plan := e.dayPlan(hm.o, oneDay)
	x := planTask(plan, "Мастер")
	if x == nil || x["task_id"] != id || x["action"] != "me" || x["assignee_id"] != float64(h) || x["owner_id"] != float64(hm.o.UserID) ||
		x["can_move"] != true || x["move_date"] != "2026-12-02" || x["kept"] != nil {
		t.Errorf("план: %v", x)
	}
	// Сборки 3–5: в items — только регулярные, у каждой routine_id.
	items, _ := plan["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["routine_id"] == nil || items[0].(map[string]any)["title"] != "Цветы" {
		t.Errorf("items для старых сборок: %v", items)
	}
	if planTask(plan, "Любому") != nil {
		t.Errorf("задача «любому» попала в план")
	}
	e.dropOverride(hm.o, h, int(off["id"].(float64)))
	e.on("отменили", hm.o, oneDay, "Мастер", id, h)
}

// Все ответы и возврат из каждого; задача та же (id, время, комментарий).
func TestOneOffDecisions(t *testing.T) {
	for _, c := range []string{"me", "user", "move", "skip"} {
		t.Run(c, func(t *testing.T) {
			e, hm := oneSetup(t, "dec"+c)
			h, o := hm.h.UserID, hm.o.UserID
			id := e.oneOff(hm.o, oneDay, "Мастер", h)
			off := e.dayOff(hm.o, h, oneDay)
			const next = "2026-12-02"
			apply := func() {
				t.Helper()
				user := uint(0)
				if c == "user" {
					user = hm.h2.UserID
				}
				e.oneDecide(hm.o, id, oneDay, c, user, 200)
				switch c {
				case "me":
					e.on(c, hm.o, oneDay, "Мастер", id, o)
				case "user":
					e.on(c, hm.o, oneDay, "Мастер", id, hm.h2.UserID)
					if findTask(e.dayTasks(hm.h2, oneDay), "Мастер") == nil {
						t.Error("кому отдали — не видит")
					}
				case "move":
					e.on(c, hm.o, oneDay, "Мастер", id, 0)
					e.on(c, hm.o, next, "Мастер", id, h)
					if findTask(e.dayTasks(hm.h, next), "Мастер") == nil {
						t.Error("в рабочий день помощница не видит перенесённую")
					}
				case "skip":
					e.on(c, hm.o, oneDay, "Мастер", id, 0)
				}
				if x := planTask(e.dayPlan(hm.o, oneDay), "Мастер"); x == nil || x["action"] != c || x["task_id"] != id {
					t.Errorf("план после %s: %v", c, x)
				}
			}
			apply()
			apply()                                                       // ещё раз то же — ничего не ломает
			for _, then := range []string{"skip", "move", "user", "me"} { // передумали
				user := uint(0)
				if then == "user" {
					user = hm.h2.UserID
				}
				e.oneDecide(hm.o, id, oneDay, then, user, 200)
				apply()
			}
			e.dropOverride(hm.o, h, int(off["id"].(float64)))
			e.on("отменили выходной", hm.o, oneDay, "Мастер", id, h)
			e.on("отменили выходной", hm.o, next, "Мастер", id, 0)
			x := findTask(e.dayTasks(hm.h, oneDay), "Мастер")
			if x == nil || x["time"] != "15:00" || x["description"] != "Павел" || x["priority"] != "high" {
				t.Errorf("вернулась не та: %v", x)
			}
			var n int64
			e.db.Model(&models.TaskDayDecision{}).Where("organization_id = ?", hm.o.Org).Count(&n)
			if n != 0 {
				t.Errorf("решений осталось %d", n)
			}
			// Снова выходной — снова у автора.
			e.dayOff(hm.o, h, oneDay)
			e.on("снова", hm.o, oneDay, "Мастер", id, o)
		})
	}
}

// Границы решений: сделанная, перенесли и сделали, не тот день, прошедший, отдыхающему, чужому.
func TestOneOffDecisionLimits(t *testing.T) {
	e, hm := oneSetup(t, "lim")
	h := hm.h.UserID
	id, work := e.oneOff(hm.o, oneDay, "Мастер", h), e.oneOff(hm.o, oneDay, "Рабочая", hm.h2.UserID)
	done := e.oneOff(hm.o, oneDay, "Сделана", h)
	e.expect("сделано", e.do(req{method: "POST", path: fmt.Sprintf("/helper/api/tasks/%.0f/complete", done), token: hm.h.Token, org: hm.h.Org}), 200)
	e.dayOff(hm.o, h, oneDay)
	e.on("сделанная — за ней", hm.o, oneDay, "Сделана", done, h)
	if planTask(e.dayPlan(hm.o, oneDay), "Сделана") != nil {
		t.Error("сделанная в плане")
	}
	e.oneDecide(hm.o, done, oneDay, "me", 0, 400)
	e.oneDecide(hm.o, work, oneDay, "skip", 0, 400)
	e.oneDecide(hm.o, id, "2026-12-02", "skip", 0, 400)
	e.oneDecide(hm.o, id, "2026-11-30", "skip", 0, 400)
	e.oneDecide(hm.o, id, oneDay, "user", 0, 400)
	e.oneDecide(hm.o, id, oneDay, "user", h, 400) // отдыхает, поставили не намеренно
	e.oneDecide(hm.o, id, oneDay, "чушь", 0, 400)
	b := e.owner("limB")
	e.oneDecide(hm.o, id, oneDay, "user", b.UserID, 400)
	e.oneDecide(hm.o, 999999, oneDay, "me", 0, 404)
	e.on("после отказов", hm.o, oneDay, "Мастер", id, hm.o.UserID)
	r := e.routine(hm.o, map[string]any{"kind": "other", "title": "Цветы", "repeat_kind": "weekdays", "weekdays": []int{2}, "time_mode": "any", "assigned_to_user_id": h})
	_ = r
	rt := findTask(e.dayTasks(hm.o, oneDay), "Цветы")["id"].(float64)
	e.oneDecide(hm.o, rt, oneDay, "skip", 0, 400) // регулярная — своим адресом
	// Перенесли и сделали: уже ничего не меняется, отмена выходного не возвращает.
	e.oneDecide(hm.o, id, oneDay, "move", 0, 200)
	withNow(t, "2026-12-02T06:00:00Z")
	e.expect("сделано", e.do(req{method: "POST", path: fmt.Sprintf("/helper/api/tasks/%.0f/complete", id), token: hm.h.Token, org: hm.h.Org}), 200)
	withNow(t, oneDay+"T06:00:00Z")
	e.oneDecide(hm.o, id, oneDay, "me", 0, 400)
	e.override(hm.o, h, "work", oneDay)
	e.on("сделана в среду", hm.o, "2026-12-02", "Мастер", id, h)
}

// SEC-50: права и чужой дом — в том числе для задачи, которой нет в расписании («не делаем»).
func TestOneOffAccess(t *testing.T) {
	e, hm := oneSetup(t, "acc")
	h := hm.h.UserID
	admin, mod := e.member(hm.o, "admin", "acc"), e.member(hm.o, "manager", "acc")
	b := e.owner("accB")
	id := e.oneOff(hm.o, oneDay, "Мастер", h)
	e.dayOff(hm.o, h, oneDay)
	for _, a := range []acct{hm.h, hm.h2} {
		e.oneDecide(a, id, oneDay, "me", 0, 403)
		e.expect("план", e.do(req{method: "GET", path: "/admin/api/routines/day-off?date=" + oneDay, token: a.Token, org: a.Org}), 403)
	}
	e.oneDecide(b, id, oneDay, "skip", 0, 404)
	e.oneDecide(hm.o, id, oneDay, "skip", 0, 200)
	e.oneDecide(b, id, oneDay, "me", 0, 404)
	for _, a := range []acct{hm.h, hm.h2} {
		e.oneDecide(a, id, oneDay, "me", 0, 403)
	}
	if planTask(e.dayPlan(b, oneDay), "Мастер") != nil {
		t.Error("чужой дом видит задачу в плане")
	}
	e.on("чужой дом ничего не изменил", hm.o, oneDay, "Мастер", id, 0)
	// Модератор и второй админ решают и берут себе.
	e.oneDecide(mod, id, oneDay, "user", mod.UserID, 200)
	e.on("модератор", hm.o, oneDay, "Мастер", id, mod.UserID)
	e.oneDecide(admin, id, oneDay, "user", admin.UserID, 200)
	e.on("второй админ", hm.o, oneDay, "Мастер", id, admin.UserID)
	e.oneDecide(mod, id, oneDay, "user", hm.o.UserID, 200)
	if x := planTask(e.dayPlan(hm.o, oneDay), "Мастер"); x["action"] != "me" {
		t.Errorf("тому, кто поставил, — это «мне»: %v", x)
	}
	// Слепок подменили (чужой дом, чужой день) — не разворачиваем.
	e.oneDecide(hm.o, id, oneDay, "skip", 0, 200)
	var dec models.TaskDayDecision
	e.db.Where("task_id = ?", uint(id)).First(&dec)
	for _, bad := range []string{
		strings.Replace(dec.Kept, fmt.Sprintf(`"organization_id":%d`, hm.o.Org), fmt.Sprintf(`"organization_id":%d`, b.Org), 1),
		strings.Replace(dec.Kept, fmt.Sprintf(`"id":%.0f`, id), `"id":999999`, 1), "{}", "мусор",
	} {
		e.db.Model(&dec).Update("kept", bad)
		w := e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/tasks/%.0f/day-decision", id), token: hm.o.Token, org: hm.o.Org,
			body: map[string]any{"date": oneDay, "action": "me"}})
		if w.Code < 400 {
			t.Errorf("испорченный слепок развернули: %d", w.Code)
		}
	}
	var n int64
	e.db.Model(&models.ScheduleTask{}).Where("organization_id = ? AND title = ?", b.Org, "Мастер").Count(&n)
	if n != 0 {
		t.Error("задача попала в чужой дом")
	}
}

// Поставили прямо на выходной — намеренно: остаётся, в плане с пометкой; можно забрать и вернуть.
func TestOneOffDeliberate(t *testing.T) {
	e, hm := oneSetup(t, "kept")
	h, o := hm.h.UserID, hm.o.UserID
	const sun = "2026-12-06" // выходной по графику
	id := e.oneOff(hm.o, sun, "Курьер", h)
	e.on("намеренно", hm.o, sun, "Курьер", id, h)
	if findTask(e.dayTasks(hm.h, sun), "Курьер") == nil {
		t.Error("помощница не видит поставленную на её выходной")
	}
	x := planTask(e.dayPlan(hm.o, sun), "Курьер")
	if x == nil || x["kept"] != true || x["user_id"] != float64(h) {
		t.Errorf("план: %v", x)
	}
	e.oneDecide(hm.o, id, sun, "me", 0, 200)
	e.on("забрали", hm.o, sun, "Курьер", id, o)
	e.oneDecide(hm.o, id, sun, "user", h, 200) // вернули ей же
	e.on("вернули", hm.o, sun, "Курьер", id, h)
	e.oneDecide(hm.o, id, sun, "skip", 0, 200)
	e.oneDecide(hm.o, id, sun, "user", h, 200)
	e.on("«не делаем» → ей же", hm.o, sun, "Курьер", id, h)
	// Перенесли в форме с рабочего дня на выходной — тоже намеренно; сменили человека на отдыхающего — тоже.
	id2 := e.oneOff(hm.o, oneDay, "Почта", h)
	put := func(body map[string]any) {
		t.Helper()
		body["title"] = "Почта"
		e.expect("правка", e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/tasks/%.0f", id2), token: hm.o.Token, org: hm.o.Org, body: body}), 200)
	}
	put(map[string]any{"date": sun, "assigned_to_user_id": h, "assignee_set": true})
	e.on("перенесли на выходной", hm.o, sun, "Почта", id2, h)
	put(map[string]any{"date": oneDay, "assigned_to_user_id": h, "assignee_set": true})
	e.dayOff(hm.o, h, oneDay)
	e.on("а теперь отгул", hm.o, oneDay, "Почта", id2, o)
	put(map[string]any{"assigned_to_user_id": h, "assignee_set": true})
	e.on("выбрали её явно", hm.o, oneDay, "Почта", id2, h)
}

// Сборки 3–5 у перешедшей задачи присылают пустого исполнителя — «любому» она не становится.
func TestOneOffOldClientEdit(t *testing.T) {
	e, hm := oneSetup(t, "old")
	id := e.oneOff(hm.o, oneDay, "Мастер", hm.h.UserID)
	e.dayOff(hm.o, hm.h.UserID, oneDay)
	put := func(body map[string]any) {
		t.Helper()
		e.expect("правка", e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/tasks/%.0f", id), token: hm.o.Token, org: hm.o.Org, body: body}), 200)
	}
	put(map[string]any{"title": "Мастер", "time": "16:00"})
	e.on("старая сборка", hm.o, oneDay, "Мастер", id, hm.o.UserID)
	if x := findTask(e.dayTasks(hm.o, oneDay), "Мастер"); x["time"] != "16:00" || x["usual_user_id"] != float64(hm.h.UserID) {
		t.Errorf("правка старой сборки: %v", x)
	}
	// Старая сборка переносит её на рабочий день помощницы — задача снова у неё.
	put(map[string]any{"title": "Мастер", "time": "16:00", "date": "2026-12-03"})
	e.on("на рабочий день", hm.o, "2026-12-03", "Мастер", id, hm.h.UserID)
	// Новая форма: «любой помощник» — выбор человека.
	put(map[string]any{"title": "Мастер", "assignee_set": true})
	if x := findTask(e.dayTasks(hm.o, "2026-12-03"), "Мастер"); x["assigned_to_user_id"] != nil {
		t.Errorf("любому: %v", x)
	}
	// Удалили перенесённую — решение ушло вместе с ней.
	id = e.oneOff(hm.o, oneDay, "Другая", hm.h2.UserID)
	e.dayOff(hm.o, hm.h2.UserID, oneDay)
	e.oneDecide(hm.o, id, oneDay, "move", 0, 200)
	e.expect("удалить", e.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/custom-tasks/%.0f", id), token: hm.o.Token, org: hm.o.Org}), 200)
	e.oneDecide(hm.o, id, oneDay, "me", 0, 404)
	if planTask(e.dayPlan(hm.o, oneDay), "Другая") != nil {
		t.Error("удалённая в плане")
	}
}

// Автор: второй админ; ушёл; стал помощником; неизвестен. Тот, кому отдали, ушёл или сам отдыхает.
func TestOneOffAuthor(t *testing.T) {
	e, hm := oneSetup(t, "auth")
	h, o := hm.h.UserID, hm.o.UserID
	admin, mod, gone := e.member(hm.o, "admin", "authA"), e.member(hm.o, "manager", "authM"), e.member(hm.o, "admin", "authG")
	ids := map[string]float64{}
	for title, a := range map[string]acct{"Админ": admin, "Модератор": mod, "Ушёл": gone, "Помощник": gone, "Неизвестен": hm.o} {
		ids[title] = e.oneOff(a, oneDay, title, h)
	}
	e.db.Model(&models.ScheduleTask{}).Where("id = ?", uint(ids["Неизвестен"])).Update("created_by", nil)
	demoted := e.member(hm.o, "admin", "authD")
	ids["Помощник"] = e.oneOff(demoted, oneDay, "Помощник2", h)
	e.expect("разжаловали", e.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d/members/%d", hm.o.Org, demoted.UserID), token: hm.o.Token, org: hm.o.Org,
		body: map[string]any{"role": "helper"}}), 200)
	e.dayOff(hm.o, h, oneDay)
	e.on("второй админ", hm.o, oneDay, "Админ", ids["Админ"], admin.UserID)
	e.on("модератор", hm.o, oneDay, "Модератор", ids["Модератор"], mod.UserID)
	e.on("неизвестен — основному", hm.o, oneDay, "Неизвестен", ids["Неизвестен"], o)
	e.on("стал помощником — основному", hm.o, oneDay, "Помощник2", ids["Помощник"], o)
	e.on("пока в доме", hm.o, oneDay, "Ушёл", ids["Ушёл"], gone.UserID)
	e.expect("убрали", e.do(req{method: "DELETE", path: fmt.Sprintf("/orgs/%d/members/%d", hm.o.Org, gone.UserID), token: hm.o.Token, org: hm.o.Org}), 204)
	e.on("автор ушёл — основному", hm.o, oneDay, "Ушёл", ids["Ушёл"], o)
	// Отдали второй помощнице, а у неё тоже выходной — снова у автора.
	e.oneDecide(hm.o, ids["Админ"], oneDay, "user", hm.h2.UserID, 200)
	e.dayOff(hm.o, hm.h2.UserID, oneDay)
	e.on("той, кому отдали, дали отгул", hm.o, oneDay, "Админ", ids["Админ"], admin.UserID)
	// Отдыхающая ушла из команды — задачи остаются у нового исполнителя.
	e.expect("убрали помощницу", e.do(req{method: "DELETE", path: fmt.Sprintf("/orgs/%d/members/%d", hm.o.Org, h), token: hm.o.Token, org: hm.o.Org}), 204)
	e.on("помощница ушла", hm.o, oneDay, "Модератор", ids["Модератор"], mod.UserID)
}

// Отпуск на много дней, смена графика, праздник позже, прошедший день.
func TestOneOffRanges(t *testing.T) {
	e, hm := oneSetup(t, "rng")
	h, o := hm.h.UserID, hm.o.UserID
	far := e.oneOff(hm.o, "2026-12-21", "Далеко", h)
	past := e.oneOff(hm.o, "2026-11-30", "Вчера", h)
	near := e.oneOff(hm.o, oneDay, "Сегодня", h)
	v := e.override_(hm.o, h, map[string]any{"kind": "vacation", "start_date": "2026-11-30", "end_date": "2026-12-25"})
	if v["tasks_to_you"] != float64(2) {
		t.Errorf("отпуск: перешло %v, ждали 2", v["tasks_to_you"])
	}
	e.on("далеко в отпуске", hm.o, "2026-12-21", "Далеко", far, o)
	e.on("вчера не трогаем", hm.o, "2026-11-30", "Вчера", past, h)
	e.dropOverride(hm.o, h, int(v["id"].(float64)))
	e.on("отпуск отменили", hm.o, "2026-12-21", "Далеко", far, h)
	e.on("отпуск отменили", hm.o, oneDay, "Сегодня", near, h)
	// График: вторник стал выходным.
	e.expect("график", e.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d/members/%d/schedule-settings", hm.o.Org, h), token: hm.o.Token, org: hm.o.Org,
		body: map[string]any{"days_off": []int{2}}}), 200)
	e.on("вторник — выходной", hm.o, oneDay, "Сегодня", near, o)
	e.expect("график", e.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d/members/%d/schedule-settings", hm.o.Org, h), token: hm.o.Token, org: hm.o.Org,
		body: map[string]any{"days_off": []int{7}}}), 200)
	e.on("вторник — рабочий", hm.o, oneDay, "Сегодня", near, h)
	// Праздник узнали позже: переходит при чтении дня.
	hol := models.PublicHoliday{CountryCode: "XX", Date: time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC), Name: "Праздник"}
	e.db.Where(hol).FirstOrCreate(&hol)
	e.db.Model(&models.Membership{}).Where("organization_id = ? AND user_id = ?", hm.o.Org, h).Update("holiday_country", "XX")
	e.on("праздник", hm.o, "2026-12-21", "Далеко", far, o)
}

// Пуш: автору — сразу, если выходной поставил другой; себе и отдыхающей — нет; вечерний счёт — с разовыми.
func TestOneOffPush(t *testing.T) {
	e, hm := oneSetup(t, "push")
	was := notify.Now
	notify.Now = func() time.Time { n, _ := time.Parse(time.RFC3339, oneDay+"T06:00:00Z"); return n }
	t.Cleanup(func() { notify.Now = was })
	h := hm.h.UserID
	admin := e.member(hm.o, "admin", "push")
	today, later := e.oneOff(hm.o, oneDay, "Мастер", h), e.oneOff(hm.o, "2026-12-10", "Потом", h)
	_, _ = today, later
	e.oneOff(admin, oneDay, "Своя", h)
	e.db.Where("organization_id = ?", hm.o.Org).Delete(&models.Notification{})
	e.dayOff(admin, h, oneDay)
	e.dayOff(admin, h, "2026-12-10")
	got := func() map[string]int {
		var ns []models.Notification
		e.db.Where("organization_id = ?", hm.o.Org).Find(&ns)
		m := map[string]int{}
		for _, n := range ns {
			m[fmt.Sprintf("%s:%d", n.Kind, n.UserID)]++
		}
		return m
	}
	if g := got(); len(g) != 1 || g[fmt.Sprintf("%s:%d", notify.KindRestTask, hm.o.UserID)] != 1 {
		t.Errorf("пуши после чужого выходного: %v", g)
	}
	e.db.Where("organization_id = ?", hm.o.Org).Delete(&models.Notification{})
	e.oneDecide(hm.o, today, oneDay, "user", hm.h2.UserID, 200)
	if g := got(); len(g) != 1 || g[fmt.Sprintf("%s:%d", notify.KindTaskNew, hm.h2.UserID)] != 1 {
		t.Errorf("отдали: %v", g)
	}
	e.db.Where("organization_id = ?", hm.o.Org).Delete(&models.Notification{})
	e.oneDecide(hm.o, today, oneDay, "me", 0, 200)
	if g := got(); len(g) != 1 || g[fmt.Sprintf("%s:%d", notify.KindTaskCancelled, hm.h2.UserID)] != 1 {
		t.Errorf("забрали: %v", g)
	}
}

// Старая повторяющаяся: в выходной не пропадает, а у основного админа; «не делаем» второй раз не ставится.
func TestOneOffRecurring(t *testing.T) {
	e, hm := oneSetup(t, "rec")
	h := hm.h.UserID
	e.dayOff(hm.o, h, oneDay)
	e.expect("повторяющаяся", e.do(req{method: "POST", path: "/admin/api/recurring-tasks", token: hm.o.Token, org: hm.o.Org,
		body: map[string]any{"title": "Лампочки", "weekdays": []int{2}, "assigned_to_user_id": h}}), 201)
	x := findTask(e.dayTasks(hm.o, oneDay), "Лампочки")
	if x == nil || x["assigned_to_user_id"] != float64(hm.o.UserID) {
		t.Fatalf("в выходной: %v", x)
	}
	id := x["id"].(float64)
	e.oneDecide(hm.o, id, oneDay, "skip", 0, 200)
	e.on("не делаем", hm.o, oneDay, "Лампочки", id, 0)
	e.on("второй раз не ставится", hm.o, oneDay, "Лампочки", id, 0)
	e.oneDecide(hm.o, id, oneDay, "move", 0, 200)
	e.on("перенесли", hm.o, "2026-12-02", "Лампочки", id, h)
	e.on("перенесли", hm.o, oneDay, "Лампочки", id, 0)
	e.override(hm.o, h, "work", oneDay)
	e.on("вышла на работу", hm.o, oneDay, "Лампочки", id, h)
}

// Одновременные сверки и решения: задача одна, никуда не теряется.
func TestOneOffConcurrent(t *testing.T) {
	e, hm := oneSetup(t, "conc")
	h := hm.h.UserID
	id := e.oneOff(hm.o, oneDay, "Мастер", h)
	d, _ := time.Parse("2006-01-02", oneDay)
	e.db.Create(&models.StaffDayOverride{OrganizationID: hm.o.Org, UserID: h, Kind: models.DayOverrideDayOff, StartDate: d, EndDate: d})
	var wg sync.WaitGroup
	var mu sync.Mutex
	moved := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n := len(routines.SyncTasks(e.db, hm.o.Org, d, d))
			mu.Lock()
			moved += n
			mu.Unlock()
		}()
	}
	wg.Wait()
	if moved != 1 {
		t.Errorf("перешла %d раз", moved)
	}
	e.on("сверки", hm.o, oneDay, "Мастер", id, hm.o.UserID)
	for i, a := range []string{"skip", "me", "move", "user", "skip", "me"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			u := hm.h2.UserID
			_, _ = routines.DecideTask(e.db, hm.o.Org, uint(id), d, a, &u, hm.o.UserID)
			_ = i
		}()
	}
	wg.Wait()
	e.oneDecide(hm.o, id, oneDay, "me", 0, 200)
	e.on("после гонки", hm.o, oneDay, "Мастер", id, hm.o.UserID)
	var n int64
	e.db.Model(&models.ScheduleTask{}).Where("organization_id = ? AND title = ?", hm.o.Org, "Мастер").Count(&n)
	if n != 1 {
		t.Errorf("задач %d", n)
	}
}

// Категорию удалили, пока «не делаем»; аккаунт автора удалён — его номера не остаётся и в слепке.
func TestOneOffStashSurvives(t *testing.T) {
	e, hm := oneSetup(t, "stash")
	h := hm.h.UserID
	admin := e.member(hm.o, "admin", "stash")
	w := e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/task-categories", hm.o.Org), token: hm.o.Token, org: hm.o.Org, body: map[string]any{"name": "Машина"}})
	e.expect("категория", w, 201)
	cat := e.json(w)["id"].(float64)
	id := e.oneOff(admin, oneDay, "Мастер", h)
	e.db.Model(&models.ScheduleTask{}).Where("id = ?", uint(id)).Update("task_category_id", uint(cat))
	e.dayOff(hm.o, h, oneDay)
	e.oneDecide(hm.o, id, oneDay, "skip", 0, 200)
	e.db.Delete(&models.TaskCategory{}, uint(cat))
	var dec models.TaskDayDecision
	e.db.Where("task_id = ?", uint(id)).First(&dec)
	if !strings.Contains(dec.Kept, fmt.Sprintf(`"created_by":%d`, admin.UserID)) {
		t.Fatalf("в слепке нет автора: %s", dec.Kept)
	}
	if err := e.db.Transaction(func(tx *gorm.DB) error { return handlers.DeleteAccount(tx, admin.UserID) }); err != nil {
		t.Fatal(err)
	}
	e.db.First(&dec, dec.ID)
	if strings.Contains(dec.Kept, fmt.Sprintf(`"created_by":%d`, admin.UserID)) || dec.Kept == "" {
		t.Errorf("номер удалённого в слепке: %s", dec.Kept)
	}
	e.oneDecide(hm.o, id, oneDay, "me", 0, 200)
	e.on("вернули без категории", hm.o, oneDay, "Мастер", id, hm.o.UserID)
}

// Разметка при обновлении: график и праздник — намеренно; отгул после задачи — переходит, до задачи — нет.
func TestOneOffMigration(t *testing.T) {
	e, hm := oneSetup(t, "mig")
	h := hm.h.UserID
	weekly, after, before, normal := e.oneOff(hm.o, "2026-12-06", "График", h), e.oneOff(hm.o, "2026-12-03", "Отгул после", h), e.oneOff(hm.o, "2026-12-04", "Отгул до", h), e.oneOff(hm.o, "2026-12-02", "Рабочий", h)
	e.db.Exec("UPDATE schedule_tasks SET rest_kept = false, created_by = NULL WHERE organization_id = ?", hm.o.Org)
	at := func(id float64) time.Time {
		var x models.ScheduleTask
		e.db.First(&x, uint(id))
		return x.CreatedAt
	}
	for date, c := range map[string]time.Time{"2026-12-03": at(after).Add(time.Hour), "2026-12-04": at(before).Add(-time.Hour)} {
		d, _ := time.Parse("2006-01-02", date)
		e.db.Create(&models.StaffDayOverride{OrganizationID: hm.o.Org, UserID: h, Kind: models.DayOverrideDayOff, StartDate: d, EndDate: d, CreatedAt: c})
	}
	k0, p0, err := database.CountOneOffs(e.db, false)
	k1, p1, err1 := database.CountOneOffs(e.db, true)
	if err != nil || err1 != nil || k0 != k1 || p0 != p1 || k0 < 2 || p0 < 1 {
		t.Errorf("подсчёт: %d/%d, с пометкой %d/%d, %v %v", k0, p0, k1, p1, err, err1)
	}
	e.on("по графику — остаётся", hm.o, "2026-12-06", "График", weekly, h)
	e.on("отгул после задачи — основному", hm.o, "2026-12-03", "Отгул после", after, hm.o.UserID)
	e.on("отгул до задачи — остаётся", hm.o, "2026-12-04", "Отгул до", before, h)
	e.on("рабочий", hm.o, "2026-12-02", "Рабочий", normal, h)
}

// Находки проверки безопасности 01.12.2026 — регрессии.

// SEC-51: слепок, который нельзя развернуть как есть (дня нет, рецепт удалён, строка уже в расписании, испорчен),
// не теряет задачу и не останавливает сверку дня для остальных.
func TestOneOffStashDoesNotBlockDay(t *testing.T) {
	e, hm := oneSetup(t, "block")
	h, o := hm.h.UserID, hm.o.UserID
	soup := e.dishType(hm.o, "Суп")
	rec := e.recipe(hm.o, "Борщ", soup)
	ids := map[string]float64{}
	for _, x := range []string{"Рецепт", "Занята", "Испорчен", "Здоровая"} {
		ids[x] = e.oneOff(hm.o, oneDay, x, h)
	}
	e.expect("рецепт у разовой", e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/tasks/%.0f", ids["Рецепт"]), token: hm.o.Token, org: hm.o.Org,
		body: map[string]any{"title": "Рецепт", "assigned_to_user_id": h, "recipe_ids": []uint{uint(rec)}}}), 200)
	off := e.dayOff(hm.o, h, oneDay)
	for _, x := range []string{"Рецепт", "Занята", "Испорчен"} {
		e.oneDecide(hm.o, ids[x], oneDay, "skip", 0, 200)
	}
	e.expect("рецепт удалён", e.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/recipes/%.0f", rec), token: hm.o.Token, org: hm.o.Org}), 200)
	var s models.DailySchedule
	d, _ := time.Parse("2006-01-02", oneDay)
	e.db.Where("organization_id = ? AND date = ?", hm.o.Org, d).First(&s)
	e.db.Exec("INSERT INTO schedule_tasks (id, organization_id, schedule_id, task_type, title, assigned_to_user_id, completed) VALUES (?, ?, ?, 'custom', 'Занята', ?, false)",
		uint(ids["Занята"]), hm.o.Org, s.ID, o)
	e.db.Model(&models.TaskDayDecision{}).Where("task_id = ?", uint(ids["Испорчен"])).Update("kept", "мусор")
	e.dropOverride(hm.o, h, int(off["id"].(float64)))
	e.on("рецепта нет", hm.o, oneDay, "Рецепт", ids["Рецепт"], h)
	e.on("строка уже есть", hm.o, oneDay, "Занята", ids["Занята"], h)
	e.on("остальные не стоят", hm.o, oneDay, "Здоровая", ids["Здоровая"], h)
	// День удалён целиком (единственная задача дня — «не делаем»).
	const far = "2026-12-03"
	id := e.oneOff(hm.o, far, "Одна", h)
	off = e.dayOff(hm.o, h, far)
	e.oneDecide(hm.o, id, far, "skip", 0, 200)
	fd, _ := time.Parse("2006-01-02", far)
	e.db.Exec("DELETE FROM daily_schedules WHERE organization_id = ? AND date = ? AND NOT EXISTS (SELECT 1 FROM schedule_tasks t WHERE t.schedule_id = daily_schedules.id)", hm.o.Org, fd)
	e.oneDecide(hm.o, id, far, "me", 0, 200)
	e.on("день собран заново", hm.o, far, "Одна", id, o)
}

// SEC-52: отметка, правка и удаление не возвращают убранную из дня задачу и не затирают чужое решение.
func TestOneOffWritesKeepDecision(t *testing.T) {
	e, hm := oneSetup(t, "race")
	h := hm.h.UserID
	id := e.oneOff(hm.o, oneDay, "Мастер", h)
	e.dayOff(hm.o, h, oneDay)
	d, _ := time.Parse("2006-01-02", oneDay)
	// Решение вклинивается между чтением задачи обработчиком и записью.
	between := func(action string, do func() int) int {
		t.Helper()
		const name = "test:between"
		fired := false
		e.db.Callback().Query().After("gorm:query").Register(name, func(tx *gorm.DB) {
			if fired || tx.Statement.Table != "schedule_tasks" || !strings.Contains(tx.Statement.SQL.String(), "organization_id") {
				return
			}
			fired = true
			u := hm.h2.UserID
			if _, err := routines.DecideTask(e.db.Session(&gorm.Session{NewDB: true}), hm.o.Org, uint(id), d, action, &u, hm.o.UserID); err != nil {
				t.Errorf("%s: %v", action, err)
			}
		})
		defer func() { _ = e.db.Callback().Query().Remove(name) }()
		code := do()
		if !fired {
			t.Fatal("решение не вклинилось")
		}
		return code
	}
	put := func() int {
		return e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/tasks/%.0f", id), token: hm.o.Token, org: hm.o.Org,
			body: map[string]any{"title": "Мастер", "time": "15:00", "assigned_to_user_id": hm.o.UserID, "assignee_set": true}}).Code
	}
	done := func() int {
		return e.do(req{method: "POST", path: fmt.Sprintf("/helper/api/tasks/%.0f/complete", id), token: hm.o.Token, org: hm.o.Org}).Code
	}
	del := func() int {
		return e.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/custom-tasks/%.0f", id), token: hm.o.Token, org: hm.o.Org}).Code
	}
	for name, do := range map[string]func() int{"правка": put, "отметка": done} {
		if code := between("skip", do); code != 404 {
			t.Errorf("%s во время «не делаем»: %d, ждали 404", name, code)
		}
		e.on(name+": убранная не вернулась", hm.o, oneDay, "Мастер", id, 0)
		e.oneDecide(hm.o, id, oneDay, "me", 0, 200)
	}
	between("user", put)
	e.on("правка во время «отдать»", hm.o, oneDay, "Мастер", id, hm.h2.UserID)
	e.oneDecide(hm.o, id, oneDay, "me", 0, 200)
	between("move", put)
	e.on("правка во время «перенести»", hm.o, oneDay, "Мастер", id, 0)
	e.on("правка во время «перенести»", hm.o, "2026-12-02", "Мастер", id, h)
	e.oneDecide(hm.o, id, oneDay, "me", 0, 200)
	between("skip", del)
	var n int64
	e.db.Model(&models.TaskDayDecision{}).Where("organization_id = ?", hm.o.Org).Count(&n)
	e.override(hm.o, h, "work", oneDay)
	if x := findTask(e.dayTasks(hm.o, oneDay), "Мастер"); x != nil && n == 0 {
		t.Errorf("удалённая воскресла: %v", x)
	}
}

// RT-54: второй переход и возврат — тоже с пушем; посторонним и в будущее не пишем.
func TestOneOffPushChanges(t *testing.T) {
	e, hm := oneSetup(t, "push2")
	was := notify.Now
	notify.Now = func() time.Time { n, _ := time.Parse(time.RFC3339, oneDay+"T06:00:00Z"); return n }
	t.Cleanup(func() { notify.Now = was })
	h, h2, o := hm.h.UserID, hm.h2.UserID, hm.o.UserID
	admin := e.member(hm.o, "admin", "push2")
	id := e.oneOff(hm.o, oneDay, "Мастер", h)
	off := e.dayOff(hm.o, h, oneDay)
	clear := func() { e.db.Where("organization_id = ?", hm.o.Org).Delete(&models.Notification{}) }
	want := func(label string, keys ...string) {
		t.Helper()
		var ns []models.Notification
		e.db.Where("organization_id = ?", hm.o.Org).Find(&ns)
		got := map[string]bool{}
		for _, n := range ns {
			got[fmt.Sprintf("%s:%d", n.Kind, n.UserID)] = true
		}
		if len(got) != len(keys) {
			t.Errorf("%s: %v, ждали %v", label, got, keys)
		}
		for _, k := range keys {
			if !got[k] {
				t.Errorf("%s: нет %s в %v", label, k, got)
			}
		}
	}
	e.oneDecide(hm.o, id, oneDay, "user", h2, 200)
	clear()
	e.dayOff(admin, h2, oneDay)
	want("той, кому отдали, дали отгул", fmt.Sprintf("%s:%d", notify.KindRestTask, o))
	e.override(hm.o, h2, "work", oneDay)
	e.oneDecide(hm.o, id, oneDay, "user", h2, 200)
	clear()
	e.dropOverride(hm.o, h, int(off["id"].(float64)))
	want("выходной отменили", fmt.Sprintf("%s:%d", notify.KindTaskNew, h), fmt.Sprintf("%s:%d", notify.KindTaskCancelled, h2))
}

// Старые повторяющиеся: перенесённая не занимает место своей; удалённая перенесённая и остановленное правило не возвращаются.
func TestOneOffRecurringEdges(t *testing.T) {
	e, hm := oneSetup(t, "rec2")
	h := hm.h.UserID
	mk := func(title string) float64 {
		w := e.do(req{method: "POST", path: "/admin/api/recurring-tasks", token: hm.o.Token, org: hm.o.Org,
			body: map[string]any{"title": title, "weekdays": []int{2, 3}, "assigned_to_user_id": h}})
		e.expect("повторяющаяся", w, 201)
		return e.json(w)["id"].(float64)
	}
	mk("Лампочки")
	rule := mk("Мусор")
	e.dayOff(hm.o, h, oneDay)
	id := findTask(e.dayTasks(hm.o, oneDay), "Лампочки")["id"].(float64)
	e.db.Exec("DELETE FROM schedule_tasks WHERE organization_id = ? AND title = 'Лампочки' AND id <> ?", hm.o.Org, uint(id)) // среда ещё не собрана
	e.oneDecide(hm.o, id, oneDay, "move", 0, 200)
	n := 0
	for _, x := range e.dayTasks(hm.o, "2026-12-02") {
		if x["title"] == "Лампочки" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("в среду своя и перенесённая: %d", n)
	}
	e.expect("удалить перенесённую", e.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/custom-tasks/%.0f", id), token: hm.o.Token, org: hm.o.Org}), 200)
	e.on("во вторник не появилась", hm.o, oneDay, "Лампочки", id, 0)
	// Перенесли и на новом дне отдали другому: решение снято, но в выходной второй не появилась и обратно не вернулась.
	mk("Цветы")
	f := findTask(e.dayTasks(hm.o, oneDay), "Цветы")["id"].(float64)
	e.oneDecide(hm.o, f, oneDay, "move", 0, 200)
	e.expect("отдали другому", e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/tasks/%.0f", f), token: hm.o.Token, org: hm.o.Org,
		body: map[string]any{"title": "Цветы", "time": "", "description": "", "assigned_to_user_id": hm.o.UserID, "assignee_set": true}}), 200)
	for _, x := range e.dayTasks(hm.o, oneDay) {
		if x["title"] == "Цветы" {
			t.Errorf("во вторник вторая: %v", x)
		}
	}
	m := findTask(e.dayTasks(hm.o, oneDay), "Мусор")["id"].(float64)
	e.oneDecide(hm.o, m, oneDay, "skip", 0, 200)
	e.expect("остановили", e.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/recurring-tasks/%.0f", rule), token: hm.o.Token, org: hm.o.Org}), 200)
	e.override(hm.o, h, "work", oneDay)
	e.on("остановленная не вернулась", hm.o, oneDay, "Мусор", m, 0)
}

// Откат: прежний сервер получает задачи назад; исчезнувшая категория не роняет скрипт; прошедшее не трогаем.
func TestOneOffRollbackScript(t *testing.T) {
	e, hm := oneSetup(t, "roll")
	raw, err := os.ReadFile("scripts/oneoff-rollback.sql")
	if err != nil {
		t.Fatal(err)
	}
	h := hm.h.UserID
	at := time.Now().UTC().AddDate(0, 0, 3)
	for at.Weekday() == time.Sunday {
		at = at.AddDate(0, 0, 1)
	}
	future := at.Format("2006-01-02")
	withNow(t, time.Now().UTC().Format(time.RFC3339))
	a, b := e.oneOff(hm.o, future, "Перешла", h), e.oneOff(hm.o, future, "Не делаем", h)
	w := e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/task-categories", hm.o.Org), token: hm.o.Token, org: hm.o.Org, body: map[string]any{"name": "Машина"}})
	cat := uint(e.json(w)["id"].(float64))
	e.db.Model(&models.ScheduleTask{}).Where("id = ?", uint(b)).Update("task_category_id", cat)
	e.dayOff(hm.o, h, future)
	e.oneDecide(hm.o, b, future, "skip", 0, 200)
	e.db.Delete(&models.TaskCategory{}, cat)
	tx := e.db.Begin()
	defer tx.Rollback() // скрипт трогает все дома базы — ничего не сохраняем
	if err := tx.Exec(string(raw)).Error; err != nil {
		t.Fatal(err)
	}
	for title, id := range map[string]float64{"Перешла": a, "Не делаем": b} {
		var x models.ScheduleTask
		if err := tx.First(&x, uint(id)).Error; err != nil || x.AssignedToUserID == nil || *x.AssignedToUserID != h || x.RestFromUserID != nil || x.TaskCategoryID != nil {
			t.Errorf("%s после отката: %+v %v", title, x, err)
		}
	}
}
