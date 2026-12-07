package server

import (
	"fmt"
	"podlevskikh/awesomeProject/internal/clock"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// decide — решение на день отдыха; статус ответа want.
func (e *env) decide(a acct, id float64, date, action string, user uint, want int) {
	e.t.Helper()
	body := map[string]any{"date": date, "action": action}
	if user != 0 {
		body["user_id"] = user
	}
	e.expect(action, e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/routines/%.0f/day-decision", id), token: a.Token, org: a.Org, body: body}), want)
}

func (e *env) dayPlan(a acct, date string) map[string]any {
	return e.json(e.do(req{method: "GET", path: "/admin/api/routines/day-off?date=" + date, token: a.Token, org: a.Org}))
}

func planItem(plan map[string]any, title string) map[string]any {
	items, _ := plan["items"].([]any)
	for _, x := range items {
		if m := x.(map[string]any); m["title"] == title {
			return m
		}
	}
	return nil
}

func dishesOf(task map[string]any) []string {
	out := []string{}
	rs, _ := task["recipes"].([]any)
	for _, r := range rs {
		out = append(out, r.(map[string]any)["name"].(string))
	}
	sort.Strings(out)
	return out
}

// RT-36: передали, отменили, передумали «не делать» — та же задача: блюда, порции, замена, отметки «Что входит».
func TestDayOffDecisionKeepsTask(t *testing.T) {
	const date = "2026-11-29" // воскресенье, выходной
	e := newEnv(t, 1000)
	hm := rtSetup(e, "keep")
	withNow(t, "2026-11-29T06:00:00Z")
	e.expect("вторая работает", e.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d/members/%d/schedule-settings", hm.o.Org, hm.h2.UserID),
		token: hm.o.Token, org: hm.o.Org, body: map[string]any{"days_off": []int{}}}), 200)
	soup := e.dishType(hm.o, "Суп")
	for i := 0; i < 12; i++ {
		e.recipe(hm.o, fmt.Sprintf("Суп %d", i), soup)
	}
	lunch := e.routine(hm.o, map[string]any{"kind": "food", "title": "Обед", "repeat_kind": "weekdays", "weekdays": []int{7},
		"time_mode": "exact", "times": []string{"13:00"}, "assigned_to_user_id": hm.h.UserID,
		"dishes": []map[string]any{{"dish_type_id": soup, "servings": 2}}})
	walk := e.routine(hm.o, map[string]any{"kind": "kid", "title": "Прогулка", "repeat_kind": "weekdays", "weekdays": []int{7},
		"time_mode": "any", "assigned_to_user_id": hm.h.UserID, "checklist": []string{"Вода", "Панамка"}})

	lt := findTask(e.dayTasks(hm.o, date), "Обед")
	lid := lt["id"].(float64)
	e.expect("порции", e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/tasks/%.0f/servings", lid), token: hm.o.Token, org: hm.o.Org,
		body: map[string]any{"servings": 5}}), 200)
	from := lt["recipes"].([]any)[0].(map[string]any)["id"].(float64)
	to := e.recipe(hm.o, "Замена", soup)
	e.expect("замена", e.do(req{method: "POST", path: fmt.Sprintf("/admin/api/tasks/%.0f/swap", lid), token: hm.o.Token, org: hm.o.Org,
		body: map[string]any{"from_recipe_id": from, "to_recipe_id": to}}), 200)
	wid := findTask(e.dayTasks(hm.o, date), "Прогулка")["id"].(float64)
	e.expect("отметка", e.do(req{method: "POST", path: fmt.Sprintf("/helper/api/tasks/%.0f/checklist/0", wid), token: hm.o.Token, org: hm.o.Org,
		body: map[string]any{"done": true}}), 200)
	want := findTask(e.dayTasks(hm.o, date), "Обед")
	wantWalk := findTask(e.dayTasks(hm.o, date), "Прогулка")["checklist"]

	same := func(label string, who uint) {
		t.Helper()
		ts := e.dayTasks(hm.o, date)
		got, gw := findTask(ts, "Обед"), findTask(ts, "Прогулка")
		if got == nil || gw == nil {
			t.Fatalf("%s: задачи пропали: %v", label, ts)
		}
		if got["id"] != want["id"] || got["servings"] != want["servings"] || !reflect.DeepEqual(dishesOf(got), dishesOf(want)) ||
			!reflect.DeepEqual(got["swaps"], want["swaps"]) {
			t.Errorf("%s: обед изменился:\n%v\nбыло\n%v", label, got, want)
		}
		if gw["checklist"] != wantWalk || gw["id"] != wid {
			t.Errorf("%s: прогулка изменилась: %v", label, gw)
		}
		for _, x := range []map[string]any{got, gw} {
			if x["assigned_to_user_id"] != float64(who) {
				t.Errorf("%s: «%v» на %v, ждали %d", label, x["title"], x["assigned_to_user_id"], who)
			}
		}
	}
	both := func(action string, user uint) {
		e.decide(hm.o, lunch, date, action, user, 200)
		e.decide(hm.o, walk, date, action, user, 200)
	}
	gone := func(label string) {
		t.Helper()
		ts := e.dayTasks(hm.o, date)
		if findTask(ts, "Обед") != nil || findTask(ts, "Прогулка") != nil {
			t.Errorf("%s: задачи остались в дне", label)
		}
	}
	same("сначала", hm.o.UserID)
	both("user", hm.h2.UserID)
	same("передали", hm.h2.UserID)
	ht := findTask(e.dayTasks(hm.h2, date), "Обед")
	if ht == nil || ht["usual_user_id"] != float64(hm.h.UserID) || ht["usual_name"] == "" {
		t.Errorf("у второй не видно, чья задача обычно: %v", ht)
	}
	both("me", 0)
	same("вернули", hm.o.UserID)
	both("skip", 0)
	gone("не делать")
	both("user", hm.h2.UserID)
	same("не делать → передали", hm.h2.UserID)
	both("skip", 0)
	gone("передали → не делать")
	both("me", 0)
	same("не делать → вернули", hm.o.UserID)
	// Регулярную изменили, пока «не делаем»: возвращается уже новая.
	e.decide(hm.o, walk, date, "skip", 0, 200)
	e.expect("правка", e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/routines/%.0f", walk), token: hm.o.Token, org: hm.o.Org,
		body: map[string]any{"kind": "kid", "title": "Площадка", "repeat_kind": "weekdays", "weekdays": []int{7}, "time_mode": "any",
			"assigned_to_user_id": hm.h.UserID}}), 200)
	e.decide(hm.o, walk, date, "me", 0, 200)
	if ts := e.dayTasks(hm.o, date); findTask(ts, "Прогулка") != nil || findTask(ts, "Площадка") == nil {
		t.Errorf("после правки вернулась прежняя задача: %v", ts)
	}
	// Помощница вышла на работу: «не делать» снято, обед — тот же и у неё.
	e.decide(hm.o, lunch, date, "skip", 0, 200)
	e.override(hm.o, hm.h.UserID, "work", date)
	if got := findTask(e.dayTasks(hm.h, date), "Обед"); got == nil || got["id"] != want["id"] || !reflect.DeepEqual(dishesOf(got), dishesOf(want)) {
		t.Errorf("вышла на работу: обед не тот: %v", got)
	}
}

// RT-37: перенос «каждые N дней» можно отменить; на день, где задача и так стоит, не переносим.
func TestDayOffMoveUndo(t *testing.T) {
	e := newEnv(t, 1000)
	hm := rtSetup(e, "undo")
	withNow(t, "2026-11-16T06:00:00Z") // понедельник
	e.override(hm.o, hm.h.UserID, "day_off", "2026-11-18")
	cat := e.routine(hm.o, map[string]any{"kind": "pet", "title": "Лоток", "repeat_kind": "every_n", "every_n": 2,
		"start_date": "2026-11-16", "time_mode": "any", "assigned_to_user_id": hm.h.UserID})
	daily := e.routine(hm.o, map[string]any{"kind": "other", "title": "Цветы", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6},
		"time_mode": "any", "assigned_to_user_id": hm.h.UserID})
	days := func(label string, want map[string]bool) {
		t.Helper()
		for d, w := range want {
			if got := findTask(e.dayTasks(hm.o, d), "Лоток") != nil; got != w {
				t.Errorf("%s: лоток %s: есть=%v, ждали %v", label, d, got, w)
			}
		}
	}
	plan := e.dayPlan(hm.o, "2026-11-18")
	if it := planItem(plan, "Цветы"); it == nil || it["can_move"] != false {
		t.Errorf("ежедневную переносить некуда: %v", it)
	}
	e.decide(hm.o, daily, "2026-11-18", "move", 0, 400)
	base := map[string]bool{"2026-11-16": true, "2026-11-18": true, "2026-11-19": false, "2026-11-20": true, "2026-11-21": false}
	days("сначала", base)
	e.decide(hm.o, cat, "2026-11-18", "move", 0, 200)
	days("перенесли", map[string]bool{"2026-11-16": true, "2026-11-18": false, "2026-11-19": true, "2026-11-20": false, "2026-11-21": true})
	if it := planItem(e.dayPlan(hm.o, "2026-11-18"), "Лоток"); it == nil || it["action"] != "move" || it["target_date"] != "2026-11-19" {
		t.Errorf("перенесённой нет в плане дня: %v", it)
	}
	e.decide(hm.o, cat, "2026-11-18", "move", 0, 200) // ещё раз — то же самое
	e.decide(hm.o, cat, "2026-11-18", "me", 0, 200)
	days("передумали", base)
	// Перенесли и сделали — решение уже не меняется.
	e.decide(hm.o, cat, "2026-11-18", "move", 0, 200)
	id := findTask(e.dayTasks(hm.o, "2026-11-19"), "Лоток")["id"].(float64)
	// Отмечают в сам день (будущее не отметить — task_in_future), решение меняют раньше.
	monday := clock.Now
	withNow(t, "2026-11-19T06:00:00Z")
	e.expect("сделано", e.do(req{method: "POST", path: fmt.Sprintf("/helper/api/tasks/%.0f/complete", id), token: hm.o.Token, org: hm.o.Org}), 200)
	clock.Now = monday
	e.decide(hm.o, cat, "2026-11-18", "me", 0, 400)
}

// RT-38: передать можно админам и модераторам — и в их «выходной»; второй админ и модератор берут себе.
// «Убрать на этот день» в плане — «не делаем», выбор возвращает задачу.
func TestDayOffPeople(t *testing.T) {
	const date = "2026-11-29"
	e := newEnv(t, 1000)
	hm := rtSetup(e, "people")
	withNow(t, "2026-11-29T06:00:00Z")
	admin, mod := e.member(hm.o, "admin", "people"), e.member(hm.o, "manager", "people")
	id := e.routine(hm.o, map[string]any{"kind": "other", "title": "Цветы", "repeat_kind": "weekdays", "weekdays": []int{7},
		"time_mode": "any", "assigned_to_user_id": hm.h.UserID})
	plan := e.dayPlan(hm.o, date)
	ids := map[float64]bool{}
	for _, x := range plan["people"].([]any) {
		ids[x.(map[string]any)["id"].(float64)] = true
	}
	for uid, want := range map[uint]bool{hm.o.UserID: true, admin.UserID: true, mod.UserID: true, hm.h.UserID: false, hm.h2.UserID: false} {
		if ids[float64(uid)] != want {
			t.Errorf("кому можно передать %d: %v, ждали %v", uid, ids[float64(uid)], want)
		}
	}
	on := func(label string, who uint) {
		t.Helper()
		x := findTask(e.dayTasks(hm.o, date), "Цветы")
		if x == nil || x["assigned_to_user_id"] != float64(who) {
			t.Errorf("%s: %v, ждали %d", label, x, who)
		}
	}
	e.decide(hm.o, id, date, "user", admin.UserID, 200)
	on("второму админу", admin.UserID)
	e.decide(mod, id, date, "user", mod.UserID, 200)
	on("модератор взял себе", mod.UserID)
	e.decide(hm.o, id, date, "user", hm.h2.UserID, 400)
	on("отдыхающей помощнице нельзя", mod.UserID)
	e.decide(admin, id, date, "user", hm.o.UserID, 200)
	on("тому, кто поставил", hm.o.UserID)
	if it := planItem(e.dayPlan(hm.o, date), "Цветы"); it["action"] != "me" {
		t.Errorf("передали тому, кто поставил, — это «мне»: %v", it)
	}
	tid := findTask(e.dayTasks(hm.o, date), "Цветы")["id"].(float64)
	e.expect("убрать", e.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/custom-tasks/%.0f", tid), token: hm.o.Token, org: hm.o.Org}), 200)
	if it := planItem(e.dayPlan(hm.o, date), "Цветы"); it == nil || it["action"] != "skip" {
		t.Errorf("убранная — «не делаем»: %v", it)
	}
	e.decide(hm.o, id, date, "me", 0, 200)
	on("вернули убранную", hm.o.UserID)
}

// RT-73: решение на день — одна транзакция. Упал последний шаг (кому задача) — не сохранилось ничего:
// прежнее «не делаем» на месте, задачи в дне нет; ответ 500 без текста ошибки базы.
func TestDayOffDecisionAtomic(t *testing.T) {
	const date = "2026-11-29" // воскресенье, выходной
	e := newEnv(t, 1000)
	hm := rtSetup(e, "atomic")
	withNow(t, "2026-11-29T06:00:00Z")
	e.expect("вторая работает", e.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d/members/%d/schedule-settings", hm.o.Org, hm.h2.UserID),
		token: hm.o.Token, org: hm.o.Org, body: map[string]any{"days_off": []int{}}}), 200)
	walk := e.routine(hm.o, map[string]any{"kind": "kid", "title": "Прогулка", "repeat_kind": "weekdays", "weekdays": []int{7},
		"time_mode": "any", "assigned_to_user_id": hm.h.UserID})
	e.decide(hm.o, walk, date, "skip", 0, 200)

	// Сбой в AssignDay: смена исполнителя задач этого дома падает.
	fn := "fail_assign_" + uniq()
	if err := e.db.Exec(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'injected failure in %s'; END $$`, fn, fn)).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.db.Exec(fmt.Sprintf(`CREATE TRIGGER %s BEFORE UPDATE OF assigned_to_user_id ON schedule_tasks
		FOR EACH ROW WHEN (NEW.organization_id = %d) EXECUTE FUNCTION %s()`, fn, hm.o.Org, fn)).Error; err != nil {
		t.Fatal(err)
	}
	drop := func() {
		e.db.Exec(fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON schedule_tasks", fn))
		e.db.Exec(fmt.Sprintf("DROP FUNCTION IF EXISTS %s()", fn))
	}
	t.Cleanup(drop)

	w := e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/routines/%.0f/day-decision", walk), token: hm.o.Token, org: hm.o.Org,
		body: map[string]any{"date": date, "action": "user", "user_id": hm.h2.UserID}})
	e.expect("сбой", w, 500)
	if strings.Contains(w.Body.String(), "injected") {
		t.Errorf("в ответе текст ошибки базы: %s", w.Body.String())
	}
	if it := planItem(e.dayPlan(hm.o, date), "Прогулка"); it == nil || it["action"] != "skip" {
		t.Errorf("после сбоя решение не прежнее: %v", it)
	}
	if findTask(e.dayTasks(hm.o, date), "Прогулка") != nil {
		t.Errorf("после сбоя задача вернулась в день")
	}

	drop()
	e.decide(hm.o, walk, date, "user", hm.h2.UserID, 200)
	if x := findTask(e.dayTasks(hm.o, date), "Прогулка"); x == nil || x["assigned_to_user_id"] != float64(hm.h2.UserID) {
		t.Errorf("после сбоя решение не прошло: %v", x)
	}
}
