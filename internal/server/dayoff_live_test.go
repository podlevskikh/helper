package server

import (
	"fmt"
	"testing"
)

// LIVE-16 (сценарий А) и LIVE-17 (сценарий Б): выходной отменили и вернули — кто какие задачи дня видит.
// Разовые задачи: помощнице, «любому», себе. Регулярные: помощницы (в выходной — у того, кто поставил) и своя.

func (e *env) override(o acct, uid uint, kind, date string) int {
	w := e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/members/%d/day-overrides", o.Org, uid), token: o.Token, org: o.Org,
		body: map[string]any{"kind": kind, "start_date": date}})
	e.expect(kind, w, 201)
	return int(e.json(w)["id"].(float64))
}

func (e *env) dropOverride(o acct, uid uint, id int) {
	e.expect("снять", e.do(req{method: "DELETE", path: fmt.Sprintf("/orgs/%d/members/%d/day-overrides/%d", o.Org, uid, id), token: o.Token, org: o.Org}), 200)
}

func (e *env) customTask(o acct, date, title string, to uint) {
	body := map[string]any{"date": date, "title": title}
	if to != 0 {
		body["assigned_to_user_id"] = to
	}
	e.expect("задача "+title, e.do(req{method: "POST", path: "/admin/api/custom-tasks", token: o.Token, org: o.Org, body: body}), 201)
}

type dayView struct {
	t     *testing.T
	e     *env
	hm    rtHome
	date  string
	label string
}

// helper — какие из задач видит помощница; owner — на ком задача в ответе нанимателю.
func (v dayView) check(label string, helper map[string]bool, owner map[string]uint) {
	v.t.Helper()
	hs, os := v.e.dayTasks(v.hm.h, v.date), v.e.dayTasks(v.hm.o, v.date)
	for title, want := range helper {
		if got := findTask(hs, title) != nil; got != want {
			v.t.Errorf("%s: помощница видит «%s» = %v, ждали %v", label, title, got, want)
		}
	}
	for title, want := range owner {
		n := 0
		for _, x := range os {
			if x["title"] == title {
				n++
			}
		}
		if n != 1 {
			v.t.Errorf("%s: у ведущей дом «%s» — %d шт., ждали одну", label, title, n)
			continue
		}
		got := findTask(os, title)["assigned_to_user_id"]
		if (want == 0 && got != nil) || (want != 0 && got != float64(want)) {
			v.t.Errorf("%s: «%s» на %v, ждали %d", label, title, got, want)
		}
	}
}

func dayOffSetup(t *testing.T, tag string) (*env, rtHome, dayView) {
	e := newEnv(t, 1000)
	hm := rtSetup(e, tag)
	withNow(t, "2026-11-29T18:00:00Z") // воскресенье, выходной
	const day = "2026-11-29"
	all := []int{1, 2, 3, 4, 5, 6, 7}
	for title, to := range map[string]uint{"Цветы": hm.h.UserID, "Мусор": hm.o.UserID} {
		e.routine(hm.o, map[string]any{"kind": "other", "title": title, "repeat_kind": "weekdays", "weekdays": all,
			"time_mode": "any", "assigned_to_user_id": to})
	}
	e.customTask(hm.o, day, "Шторы", hm.h.UserID)
	e.customTask(hm.o, day, "Почта", 0)
	e.customTask(hm.o, day, "Счета", hm.o.UserID)
	return e, hm, dayView{t: t, e: e, hm: hm, date: day}
}

func TestDayOffCancelled(t *testing.T) {
	e, hm, v := dayOffSetup(t, "offlive")
	h, o := hm.h.UserID, hm.o.UserID
	off := func(label string) {
		v.check(label, map[string]bool{"Шторы": true, "Почта": false, "Счета": false, "Цветы": false, "Мусор": false},
			map[string]uint{"Шторы": h, "Почта": 0, "Счета": o, "Цветы": o, "Мусор": o})
	}
	work := func(label string) {
		v.check(label, map[string]bool{"Шторы": true, "Почта": true, "Счета": false, "Цветы": true, "Мусор": false},
			map[string]uint{"Шторы": h, "Почта": 0, "Счета": o, "Цветы": h, "Мусор": o})
	}
	off("выходной")
	id := e.override(hm.o, h, "work", v.date)
	work("работает")
	e.dropOverride(hm.o, h, id)
	off("снова выходной")
}

func TestWorkdayMadeOff(t *testing.T) {
	e, hm, v := dayOffSetup(t, "offrev")
	v.date = "2026-11-30" // понедельник, рабочий
	h, o := hm.h.UserID, hm.o.UserID
	e.customTask(hm.o, v.date, "Шторы", h)
	e.customTask(hm.o, v.date, "Почта", 0)
	work := func(label string) {
		v.check(label, map[string]bool{"Шторы": true, "Почта": true, "Цветы": true, "Мусор": false},
			map[string]uint{"Шторы": h, "Почта": 0, "Цветы": h, "Мусор": o})
	}
	work("рабочий")
	id := e.override(hm.o, h, "day_off", v.date)
	// Разовая, поставленная до отгула, — у того, кто поставил (решение владелицы 01.12.2026).
	v.check("отгул", map[string]bool{"Шторы": false, "Почта": false, "Цветы": false},
		map[string]uint{"Шторы": o, "Почта": 0, "Цветы": o, "Мусор": o})
	e.dropOverride(hm.o, h, id)
	work("отгул сняли")
}

// Решения на день отдыха («не делать», «передать», «перенести») действуют, пока помощница отдыхает:
// вышла на работу — её регулярная задача снова у неё, одна.
func TestDayOffDecisionsVoidWhenWorking(t *testing.T) {
	for _, c := range []struct {
		action string
		user   bool
	}{{"skip", false}, {"user", true}, {"move", false}, {"me", false}} {
		t.Run(c.action, func(t *testing.T) {
			e := newEnv(t, 1000)
			hm := rtSetup(e, "dec"+c.action)
			withNow(t, "2026-11-29T06:00:00Z")
			// Вторая помощница в воскресенье работает — ей можно передать.
			e.expect("без выходных", e.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d/members/%d/schedule-settings", hm.o.Org, hm.h2.UserID),
				token: hm.o.Token, org: hm.o.Org, body: map[string]any{"days_off": []int{}}}), 200)
			id := e.routine(hm.o, map[string]any{"kind": "other", "title": "Цветы", "repeat_kind": "weekdays",
				"weekdays": []int{7}, "time_mode": "any", "assigned_to_user_id": hm.h.UserID})
			body := map[string]any{"date": "2026-11-29", "action": c.action}
			if c.user {
				body["user_id"] = hm.h2.UserID
			}
			w := e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/routines/%.0f/day-decision", id), token: hm.o.Token, org: hm.o.Org, body: body})
			e.expect("решение", w, 200)
			target, _ := e.json(w)["target_date"].(string)
			if c.action == "move" && findTask(e.dayTasks(hm.h, target[:10]), "Цветы") == nil {
				t.Fatalf("перенос: на %s задачи нет", target)
			}
			e.override(hm.o, hm.h.UserID, "work", "2026-11-29")
			dayView{t: t, e: e, hm: hm, date: "2026-11-29"}.check(c.action+" → работает",
				map[string]bool{"Цветы": true}, map[string]uint{"Цветы": hm.h.UserID})
			if c.action == "move" && findTask(e.dayTasks(hm.h, target[:10]), "Цветы") != nil {
				t.Errorf("перенесённая копия осталась на %s", target)
			}
		})
	}
}
