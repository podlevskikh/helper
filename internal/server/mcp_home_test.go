package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

type mcpHome struct {
	*env
	o, h, h2 acct
	tok      string
	today    time.Time
}

func newMCPHome(t *testing.T, tag string, rights ...string) *mcpHome {
	e := newEnv(t, 1400)
	t.Setenv("MCP_RIGHTS", allRights)
	o := e.owner(tag)
	x := &mcpHome{env: e, o: o, h: e.member(o, "helper", tag), h2: e.member(o, "helper", tag+"2")}
	_, x.tok, _ = e.consent(o, o.Org, "", rights)
	x.today = clock.OrgToday(e.db, o.Org)
	// Чтобы выходные не зависели от дня запуска: постоянных выходных и праздников у помощников нет.
	e.db.Model(&models.Membership{}).Where("organization_id = ?", o.Org).Updates(map[string]any{"days_off": "", "holiday_country": "-"})
	return x
}

func (x *mcpHome) day(n int) string { return x.today.AddDate(0, 0, n).Format("2006-01-02") }

func (x *mcpHome) ok(name string, args map[string]any) map[string]any {
	x.t.Helper()
	m, c := x.toolJSON(x.tok, name, args)
	if c != "" {
		txt, _ := x.tool(x.tok, name, args)
		x.t.Fatalf("%s %v: %s %s", name, args, c, txt)
	}
	return m
}

func (x *mcpHome) fail(want, name string, args map[string]any) {
	x.t.Helper()
	m, c := x.toolJSON(x.tok, name, args)
	if c != want {
		x.t.Fatalf("%s %v: %q %v, ждали %s", name, args, c, m, want)
	}
}

// confirm — первый шаг просит подтверждение, второй делает; возвращает ответы обоих.
func (x *mcpHome) confirm(name string, args map[string]any) (first, second map[string]any) {
	x.t.Helper()
	first = x.ok(name, args)
	if first["status"] != "needs_confirmation" {
		x.t.Fatalf("%s: ждали подтверждения: %v", name, first)
	}
	b := map[string]any{}
	for k, v := range args {
		b[k] = v
	}
	b["confirm_token"] = first["confirm_token"]
	return first, x.ok(name, b)
}

func (x *mcpHome) dayOff(a acct, n int) {
	x.t.Helper()
	x.expect("отгул", x.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/members/%d/day-overrides", x.o.Org, a.UserID), token: x.o.Token, org: x.o.Org,
		body: map[string]any{"kind": "day_off", "start_date": x.day(n)}}), 201)
}

func (x *mcpHome) find(date, title string) map[string]any {
	x.t.Helper()
	for _, r := range x.ok("get_day", map[string]any{"date": date})["tasks"].([]any) {
		if m := r.(map[string]any); m["title"] == title {
			return m
		}
	}
	return nil
}

func str(v any) string { b, _ := json.Marshal(v); return string(b) }

// MCP-25…29: задачи через ИИ-приложение.
func TestMCPTasks(t *testing.T) {
	x := newMCPHome(t, "mcpTasks", "tasks")
	d1, d2 := x.day(1), x.day(2)

	// Люди: имена есть, почты нет.
	people := x.ok("list_people", map[string]any{})
	if s := str(people); !strings.Contains(s, "helper mcpTasks") || strings.Contains(s, "@") {
		t.Fatalf("люди: %s", s)
	}

	// Поставить; повтор того же запроса — та же задача; пуш помощнику один.
	args := map[string]any{"request_id": "a", "tasks": []map[string]any{{"title": "Погладить шторы", "date": d1, "time": "10:00", "person_id": x.h.UserID, "comment": "аккуратно"}}}
	m := x.ok("create_tasks", args)
	again := x.ok("create_tasks", args)
	var n int64
	x.db.Model(&models.ScheduleTask{}).Where("organization_id = ? AND title = ?", x.o.Org, "Погладить шторы").Count(&n)
	if n != 1 || again["repeated"] != true || str(m["tasks"]) != str(again["tasks"]) {
		t.Fatalf("повтор: задач %d, %v", n, again)
	}
	x.db.Model(&models.Notification{}).Where("user_id = ? AND kind = 'task_new'", x.h.UserID).Count(&n)
	if n != 1 {
		t.Fatalf("пуш о новой задаче: %d", n)
	}
	// Отказы: прошедший день, далеко, время, пустое имя, не в доме, чужой человек. Ничего не поставлено.
	foreign := x.owner("mcpTasksOther")
	for want, task := range map[string]map[string]any{
		"past_date": {"title": "x", "date": x.day(-1)}, "too_far": {"title": "x", "date": x.day(90)}, "bad_time": {"title": "x", "date": d1, "time": "25:00"},
		"bad_title": {"title": " ", "date": d1}, "not_in_home": {"title": "x", "date": d1, "person_id": foreign.UserID}, "bad_input": {"title": "x", "date": "завтра"}} {
		x.fail(want, "create_tasks", map[string]any{"request_id": "bad" + want, "tasks": []map[string]any{{"title": "Первая", "date": d1}, task}})
	}
	if x.find(d1, "Первая") != nil {
		t.Fatal("всё или ничего: первая задача поставлена")
	}
	// Выходной: сначала предупреждение с вариантами, по коду — поставлена.
	x.dayOff(x.h, 2)
	first, second := x.confirm("create_tasks", map[string]any{"request_id": "off", "tasks": []map[string]any{{"title": "В выходной", "date": d2, "person_id": x.h.UserID}}})
	if s := str(first["warnings"]); !strings.Contains(s, "day_off_day_off") || !strings.Contains(s, "helper mcpTasks2") || !strings.Contains(s, `"next_workday":"`+x.day(3)) {
		t.Fatalf("предупреждение: %s", s)
	}
	if x.find(d2, "В выходной") == nil || second["tasks"] == nil {
		t.Fatalf("по коду не поставлена: %v", second)
	}
	// Админу можно всегда; «любому», когда никто не работает, — предупреждение; дубль — предупреждение; больше трёх — тоже.
	x.ok("create_tasks", map[string]any{"request_id": "adm", "tasks": []map[string]any{{"title": "Мне", "date": d2, "person_id": x.o.UserID}}})
	x.dayOff(x.h2, 2)
	first, _ = x.confirm("create_tasks", map[string]any{"request_id": "any", "tasks": []map[string]any{{"title": "Любому", "date": d2}}})
	if !strings.Contains(str(first["warnings"]), "nobody_works") {
		t.Fatalf("никто не работает: %v", first)
	}
	first = x.ok("create_tasks", map[string]any{"request_id": "dup", "tasks": []map[string]any{{"title": "погладить ШТОРЫ", "date": d1, "person_id": x.h.UserID}}})
	if !strings.Contains(str(first["warnings"]), "possible_duplicate") {
		t.Fatalf("дубль: %v", first)
	}
	four := []map[string]any{}
	for i := 0; i < 4; i++ {
		four = append(four, map[string]any{"title": fmt.Sprint("Дело ", i), "date": d1})
	}
	x.confirm("create_tasks", map[string]any{"request_id": "four", "tasks": four})
	// Лимит важных: три в доме.
	for i := 0; i < 3; i++ {
		x.ok("create_tasks", map[string]any{"request_id": fmt.Sprint("imp", i), "tasks": []map[string]any{{"title": fmt.Sprint("Важная ", i), "date": d1, "person_id": x.h.UserID, "important": true}}})
	}
	x.fail("important_limit", "create_tasks", map[string]any{"request_id": "imp4", "tasks": []map[string]any{{"title": "Важная 4", "date": d1, "person_id": x.h.UserID, "important": true}}})

	// Правка: только названное; переназначить; на отдыхающего — предупреждение; устаревшая — отказ; перенести.
	task := x.find(d1, "Погладить шторы")
	id, ver := task["id"], task["version"]
	m = x.ok("update_task", map[string]any{"id": id, "version": ver, "person_id": x.h2.UserID})
	if m["comment"] != "аккуратно" || m["time"] != "10:00" || m["person"].(map[string]any)["id"] != float64(x.h2.UserID) {
		t.Fatalf("переназначить: %v", m)
	}
	x.fail("stale", "update_task", map[string]any{"id": id, "version": ver, "title": "x"})
	ver = m["version"]
	first, m = x.confirm("update_task", map[string]any{"id": id, "version": ver, "date": d2})
	if !strings.Contains(str(first["warnings"]), "day_off_day_off") || m["date"] != d2 || m["title"] != "Погладить шторы" {
		t.Fatalf("перенести на выходной: %v → %v", first, m)
	}
	// Название у задачи, которая уже стоит на выходном, меняется сразу.
	m = x.ok("update_task", map[string]any{"id": id, "version": m["version"], "title": "Шторы"})
	x.fail("past_date", "update_task", map[string]any{"id": id, "version": m["version"], "date": x.day(-1)})
	x.fail("bad_time", "update_task", map[string]any{"id": id, "version": m["version"], "time": "10:00", "end_time": "09:00"})
	imp := x.find(d1, "Дело 1")
	x.fail("important_limit", "update_task", map[string]any{"id": imp["id"], "version": imp["version"], "important": true})

	// Чужой дом, сделанная, прошедшая, из «Распорядка», уход за ребёнком.
	_, otherTok, _ := x.consent(foreign, foreign.Org, "", []string{"tasks"})
	for _, name := range []string{"update_task", "delete_task"} {
		if _, c := x.toolJSON(otherTok, name, map[string]any{"id": id, "version": m["version"]}); c != "not_found" {
			t.Fatalf("чужой дом, %s: %s", name, c)
		}
	}
	if s := str(first); strings.Contains(s, foreign.Email) {
		t.Fatal("чужое в ответе")
	}
	x.db.Model(&models.ScheduleTask{}).Where("id = ?", id).Update("completed", true)
	doneTask := x.find(d2, "Шторы")
	x.fail("already_done", "update_task", map[string]any{"id": id, "version": doneTask["version"], "title": "x"})
	x.fail("already_done", "delete_task", map[string]any{"id": id, "version": doneTask["version"]})
	past, _ := models.EnsureDailySchedule(x.db, x.o.Org, x.today.AddDate(0, 0, -1), false)
	old := models.ScheduleTask{OrganizationID: x.o.Org, ScheduleID: past.ID, TaskType: "custom", Title: "Вчера"}
	x.db.Create(&old)
	kid := models.ScheduleTask{OrganizationID: x.o.Org, ScheduleID: past.ID, TaskType: "childcare", Title: "Секрет про ребёнка"}
	x.db.Create(&kid)
	yesterday := x.find(x.day(-1), "Вчера")
	x.fail("past_date", "delete_task", map[string]any{"id": old.ID, "version": yesterday["version"]})
	x.fail("not_found", "delete_task", map[string]any{"id": kid.ID, "version": "x"})
	found := x.ok("find_tasks", map[string]any{"from": x.day(-1), "to": x.day(3)})
	if s := str(found); strings.Contains(s, "Секрет") || !strings.Contains(s, "Вчера") {
		t.Fatalf("поиск: %s", s)
	}
	if s := str(x.ok("find_tasks", map[string]any{"from": d1, "to": d1, "query": "дело", "person_id": 0})); strings.Count(s, `"id"`) < 4 {
		t.Fatalf("поиск по словам: %s", s)
	}
	x.fail("bad_input", "find_tasks", map[string]any{"from": x.day(0), "to": x.day(40)})

	// Убрать.
	del := x.find(d1, "Дело 0")
	x.ok("delete_task", map[string]any{"id": del["id"], "version": del["version"]})
	if x.find(d1, "Дело 0") != nil {
		t.Fatal("не убралась")
	}
	// Без права — ни одного действия; только «Команда» видит людей, но не задачи.
	_, team, _ := x.consent(x.o, x.o.Org, "", []string{"team"})
	for _, name := range []string{"get_day", "find_tasks", "create_tasks", "update_task", "delete_task", "decide_day_off", "get_day_off", "list_routines", "create_routine", "update_routine", "delete_routine", "skip_routine_day"} {
		if _, c := x.toolJSON(team, name, map[string]any{}); c != "no_access" {
			t.Fatalf("%s без права: %s", name, c)
		}
	}
}

// MCP-40: «Распорядок» через ИИ-приложение.
func TestMCPRoutines(t *testing.T) {
	x := newMCPHome(t, "mcpRoutines", "tasks")
	all := []int{1, 2, 3, 4, 5, 6, 7}
	create := map[string]any{"request_id": "r", "kind": "clean", "title": "Уборка кухни", "weekdays": all, "person_id": x.h.UserID, "time_mode": "exact", "times": []string{"11:00"},
		"comment": "мягкой тряпкой", "includes": []string{"Плита", "Стол"}}
	m := x.ok("create_routine", create)
	if again := x.ok("create_routine", create); again["id"] != m["id"] || again["repeated"] != true {
		t.Fatalf("повтор: %v", again)
	}
	create["request_id"] = "r2"
	if first := x.ok("create_routine", create); first["status"] != "needs_confirmation" {
		t.Fatalf("такая уже есть: %v", first)
	}
	x.fail("not_in_home", "create_routine", map[string]any{"request_id": "r3", "kind": "clean", "title": "x", "weekdays": all, "person_id": 999999})
	x.fail("bad_repeat", "create_routine", map[string]any{"request_id": "r4", "kind": "clean", "title": "x", "weekdays": all, "every_n_days": 2, "person_id": x.h.UserID})
	x.fail("past_date", "create_routine", map[string]any{"request_id": "r5", "kind": "clean", "title": "x", "weekdays": all, "person_id": x.h.UserID, "start_date": x.day(-3)})
	x.fail("bad_kind", "create_routine", map[string]any{"request_id": "r6", "kind": "party", "title": "x", "weekdays": all, "person_id": x.h.UserID})
	x.fail("bad_dishes", "create_routine", map[string]any{"request_id": "r7", "kind": "food", "title": "Обед", "weekdays": all, "person_id": x.h.UserID})
	if x.find(x.day(1), "Уборка кухни") == nil {
		t.Fatal("день не собран")
	}
	list := x.ok("list_routines", nil)["routines"].([]any)
	if len(list) != 1 {
		t.Fatalf("список: %v", list)
	}
	r := list[0].(map[string]any)

	// Задача «Распорядка» через update_task и delete_task — отказ с подсказкой.
	task := x.find(x.day(1), "Уборка кухни")
	x.fail("is_routine", "update_task", map[string]any{"id": task["id"], "version": task["version"], "title": "x"})
	x.fail("is_routine", "delete_task", map[string]any{"id": task["id"], "version": task["version"]})

	// Правка: два шага, остальное не стирается; устаревшая версия; пауза.
	x.fail("stale", "update_routine", map[string]any{"id": r["id"], "version": "старая", "title": "x"})
	x.fail("bad_input", "update_routine", map[string]any{"id": r["id"], "version": r["version"]})
	first, upd := x.confirm("update_routine", map[string]any{"id": r["id"], "version": r["version"], "person_id": x.h2.UserID})
	if first["days_to_rebuild"].(float64) < 1 || upd["comment"] != "мягкой тряпкой" || str(upd["includes"]) != `["Плита","Стол"]` || str(upd["times"]) != `["11:00"]` ||
		upd["person"].(map[string]any)["id"] != float64(x.h2.UserID) {
		t.Fatalf("правка: %v → %v", first, upd)
	}
	if p := x.find(x.day(2), "Уборка кухни")["person"].(map[string]any); p["id"] != float64(x.h2.UserID) {
		t.Fatalf("дни не пересобраны: %v", p)
	}
	_, upd = x.confirm("update_routine", map[string]any{"id": r["id"], "version": upd["version"], "active": false})
	if upd["active"] != false || x.find(x.day(2), "Уборка кухни") != nil {
		t.Fatalf("пауза: %v", upd)
	}
	_, upd = x.confirm("update_routine", map[string]any{"id": r["id"], "version": upd["version"], "active": true})

	// Убрать на день; прошедший день; чужая.
	x.ok("skip_routine_day", map[string]any{"routine_id": r["id"], "date": x.day(3)})
	if x.find(x.day(3), "Уборка кухни") != nil || x.find(x.day(4), "Уборка кухни") == nil {
		t.Fatal("убрать на день")
	}
	x.fail("not_due", "skip_routine_day", map[string]any{"routine_id": r["id"], "date": x.day(3)})
	x.fail("past_date", "skip_routine_day", map[string]any{"routine_id": r["id"], "date": x.day(-1)})

	// Выходной: передать другому, прошедший день, работает.
	x.dayOff(x.h2, 5)
	off := x.ok("get_day_off", map[string]any{"date": x.day(5)})
	if !strings.Contains(str(off), "Уборка кухни") {
		t.Fatalf("кто отдыхает: %v", off)
	}
	x.ok("decide_day_off", map[string]any{"routine_id": r["id"], "date": x.day(5), "action": "user", "person_id": x.h.UserID})
	if p := x.find(x.day(5), "Уборка кухни")["person"].(map[string]any); p["id"] != float64(x.h.UserID) {
		t.Fatalf("передать: %v", p)
	}
	x.fail("assignee_works", "decide_day_off", map[string]any{"routine_id": r["id"], "date": x.day(4), "action": "skip"})
	x.fail("past_date", "decide_day_off", map[string]any{"routine_id": r["id"], "date": x.day(-1), "action": "skip"})
	x.fail("bad_user", "decide_day_off", map[string]any{"routine_id": r["id"], "date": x.day(5), "action": "user", "person_id": x.h2.UserID})

	foreign := x.owner("mcpRoutinesOther")
	_, otherTok, _ := x.consent(foreign, foreign.Org, "", []string{"tasks"})
	for name, a := range map[string]map[string]any{"update_routine": {"id": r["id"], "version": upd["version"], "title": "x"}, "delete_routine": {"id": r["id"], "version": upd["version"]},
		"skip_routine_day": {"routine_id": r["id"], "date": x.day(1)}, "decide_day_off": {"routine_id": r["id"], "date": x.day(5), "action": "skip"}} {
		if _, c := x.toolJSON(otherTok, name, a); c != "not_found" {
			t.Fatalf("чужой дом, %s: %s", name, c)
		}
	}
	// Удалить: два шага; код на другую версию не годится.
	first = x.ok("delete_routine", map[string]any{"id": r["id"], "version": upd["version"]})
	x.ok("list_routines", nil)
	if first["status"] != "needs_confirmation" || x.find(x.day(1), "Уборка кухни") == nil {
		t.Fatalf("первый шаг: %v", first)
	}
	x.ok("delete_routine", map[string]any{"id": r["id"], "version": upd["version"], "confirm_token": first["confirm_token"]})
	if x.find(x.day(1), "Уборка кухни") != nil {
		t.Fatal("не удалилась")
	}
	x.fail("not_found", "delete_routine", map[string]any{"id": r["id"], "version": upd["version"], "confirm_token": first["confirm_token"]})
}

// MCP-37, MCP-41: меню руками, порции, замена, удаление рецепта.
func TestMCPMenu(t *testing.T) {
	x := newMCPHome(t, "mcpMenu", "kitchen")
	dt := x.dishType(x.o, "Обед")
	var ids []uint
	for _, n := range []string{"Борщ", "Плов", "Рыба", "Суп", "Котлеты", "Каша"} {
		w := x.do(req{method: "POST", path: "/admin/api/recipes", token: x.o.Token, org: x.o.Org, body: map[string]any{"name": n,
			"ingredients": n + "-продукт — 80 г", "servings": 1, "dish_type_id": dt}})
		x.expect("рецепт", w, 201)
		ids = append(ids, uint(x.json(w)["id"].(float64)))
	}
	w := x.do(req{method: "POST", path: "/admin/api/routines", token: x.o.Token, org: x.o.Org, body: map[string]any{"kind": "food", "title": "Обед",
		"repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7}, "time_mode": "exact", "times": []string{"23:30"},
		"assigned_to_user_id": x.h.UserID, "dishes": []map[string]any{{"dish_type_id": dt, "servings": 2}}}})
	x.expect("обед", w, 201)
	routine := uint(x.json(w)["id"].(float64))
	meals := func() []map[string]any {
		var out []map[string]any
		for _, r := range x.ok("get_menu", map[string]any{"from": x.day(0), "days": 7})["meals"].([]any) {
			out = append(out, r.(map[string]any))
		}
		return out
	}
	dishes := func(m map[string]any) string {
		var out []string
		for _, d := range m["dishes"].([]any) {
			out = append(out, d.(map[string]any)["name"].(string))
		}
		return strings.Join(out, ",")
	}
	ms := meals()
	if len(ms) != 7 || len(ms[1]["dishes"].([]any)) != 1 || strings.Contains(str(ms), "helper") {
		t.Fatalf("меню: %v", ms)
	}
	x.fail("too_far", "get_menu", map[string]any{"from": x.day(3), "days": 7})

	// Порции.
	m := x.ok("set_servings", map[string]any{"task_id": ms[1]["task_id"], "version": ms[1]["version"], "servings": 5})
	if m["servings"] != 5.0 {
		t.Fatalf("порции: %v", m)
	}
	x.fail("stale", "set_servings", map[string]any{"task_id": ms[1]["task_id"], "version": ms[1]["version"], "servings": 3})
	x.fail("bad_servings", "set_servings", map[string]any{"task_id": m["task_id"], "version": m["version"], "servings": 50})
	// WP-01: MCP принимает ½; 3 при 2½ — правка, а не «округлённое старое приложение».
	m = x.ok("set_servings", map[string]any{"task_id": m["task_id"], "version": m["version"], "servings": 2.5})
	if m["servings"] != 2.5 || m["dishes"].([]any)[0].(map[string]any)["servings"] != 2.5 {
		t.Fatalf("2½ порции: %v", m)
	}
	m = x.ok("set_servings", map[string]any{"task_id": m["task_id"], "version": m["version"], "servings": 3})
	if m["servings"] != 3.0 {
		t.Fatalf("3 после 2½: %v", m)
	}
	m = x.ok("set_servings", map[string]any{"task_id": m["task_id"], "version": m["version"], "servings": 5}) // как было — ниже проверяется, что держится

	// Замена и возврат — как в приложении.
	cur := uint(m["dishes"].([]any)[0].(map[string]any)["recipe_id"].(float64))
	var other uint
	for _, id := range ids {
		if id != cur {
			other = id
			break
		}
	}
	m = x.ok("swap_dish", map[string]any{"task_id": m["task_id"], "version": m["version"], "from_recipe_id": cur, "to_recipe_id": other})
	if m["dishes"].([]any)[0].(map[string]any)["instead_of"] == nil {
		t.Fatalf("замена: %v", m)
	}
	// RT-69: в журнале рецептов замена — от ИИ-приложения от имени человека.
	var rc models.RecipeChange
	if x.env.db.Where("task_id = ? AND reason = 'swap'", uint(m["task_id"].(float64))).Last(&rc).Error != nil ||
		rc.ActorKind != "mcp" || rc.ActorUserID == nil || *rc.ActorUserID != x.o.UserID || rc.Action != "replaced" {
		t.Fatalf("замена ИИ-приложением в журнале: %+v", rc)
	}
	m = x.ok("undo_swap", map[string]any{"task_id": m["task_id"], "version": m["version"], "recipe_id": other})
	if uint(m["dishes"].([]any)[0].(map[string]any)["recipe_id"].(float64)) != cur {
		t.Fatalf("вернуть: %v", m)
	}
	x.fail("not_in_meal", "swap_dish", map[string]any{"task_id": m["task_id"], "version": m["version"], "from_recipe_id": 999999, "to_recipe_id": other})

	// Меню руками: заменить, добавить, убрать всё; больше пяти блюд; чужой рецепт; дубль.
	ms = meals()
	plan := func(i int, r ...uint) map[string]any {
		if r == nil {
			r = []uint{}
		}
		return map[string]any{"task_id": ms[i]["task_id"], "version": ms[i]["version"], "recipe_ids": r}
	}
	x.fail("too_many_dishes", "set_menu", map[string]any{"meals": []any{plan(2, ids...)}})
	x.fail("already_in_meal", "set_menu", map[string]any{"meals": []any{plan(2, ids[0], ids[0])}})
	foreign := x.owner("mcpMenuOther")
	fr := uint(x.recipe(foreign, "Чужой", x.dishType(foreign, "Обед")))
	x.fail("not_found", "set_menu", map[string]any{"meals": []any{plan(2, fr)}})
	res := x.ok("set_menu", map[string]any{"meals": []any{plan(2, ids[0], ids[1]), plan(3), plan(4, ids[2])}})
	if strings.Contains(str(res), "failed") {
		t.Fatalf("меню руками: %v", res)
	}
	ms = meals()
	check := func(when string) {
		t.Helper()
		ms = meals()
		a := strings.Split(dishes(ms[2]), ",")
		if len(a) != 2 || !strings.Contains(dishes(ms[2]), "Борщ") || !strings.Contains(dishes(ms[2]), "Плов") || dishes(ms[3]) != "" || dishes(ms[4]) != "Рыба" {
			t.Fatalf("%s: %q %q %q", when, dishes(ms[2]), dishes(ms[3]), dishes(ms[4]))
		}
	}
	check("поставили")
	// Правка «Распорядка» пересобирает дни, но не поставленное руками.
	w = x.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/routines/%d", routine), token: x.o.Token, org: x.o.Org, body: map[string]any{"kind": "food", "title": "Обед",
		"repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7}, "time_mode": "exact", "times": []string{"23:40"},
		"assigned_to_user_id": x.h.UserID, "dishes": []map[string]any{{"dish_type_id": dt, "servings": 2}}}})
	x.expect("правка обеда", w, 200)
	check("после правки «Распорядка»")
	if ms[1]["servings"] != 5.0 {
		t.Fatalf("порции на день не удержались: %v", ms[1])
	}
	// Снова поставить в пустое место и убрать одно из двух.
	x.ok("set_menu", map[string]any{"meals": []any{plan(3, ids[3]), plan(2, ids[1])}})
	ms = meals()
	if dishes(ms[3]) != "Суп" || dishes(ms[2]) != "Плов" {
		t.Fatalf("вторая правка: %q %q", dishes(ms[3]), dishes(ms[2]))
	}
	// Больше пяти приёмов пищи — два шага.
	var six []any
	for i := 1; i < 7; i++ {
		six = append(six, plan(i, ids[4]))
	}
	first, _ := x.confirm("set_menu", map[string]any{"meals": six})
	if len(first["will_change"].([]any)) != 6 {
		t.Fatalf("что изменится: %v", first)
	}
	ms = meals()
	for i := 1; i < 7; i++ {
		if dishes(ms[i]) != "Котлеты" {
			t.Fatalf("день %d: %s", i, dishes(ms[i]))
		}
	}
	// Покупки подстроились: собрали меню, заменили блюдо — продукт сменился.
	_, shop, _ := x.consentVia(chatgptRedirect, x.o, x.o.Org, "", []string{"shopping"})
	x.toolJSON(shop, "add_menu_to_shopping", map[string]any{"days": 3, "request_id": "m"})
	if _, ok := x.shopRows(shop)["Котлеты-продукт"]; !ok {
		t.Fatalf("покупки: %v", x.shopRows(shop))
	}
	// Сама подстройка не добавляет (SHOP-48). Обед сегодня распорядок подбирает сам — там может стоять и каша.
	kasha := func() string { return fmt.Sprint(x.shopRows(shop)["Каша-продукт"].raw["quantity"]) }
	before := kasha()
	x.ok("set_menu", map[string]any{"meals": []any{plan(1, ids[5]), plan(2, ids[5])}})
	if got := kasha(); got != before {
		t.Fatalf("покупки добавились сами: %s → %s", before, got)
	}
	x.toolJSON(shop, "add_menu_to_shopping", map[string]any{"days": 3, "request_id": "m2"})
	if got := kasha(); got == before || got == "<nil>" {
		t.Fatalf("новое блюдо не взялось из меню: %s → %s", before, got)
	}
	// Чужой дом, сделанный приём пищи, не еда.
	_, otherTok, _ := x.consent(foreign, foreign.Org, "", []string{"kitchen"})
	ms = meals()
	for name, a := range map[string]map[string]any{"set_servings": {"task_id": ms[1]["task_id"], "version": ms[1]["version"], "servings": 3},
		"swap_dish": {"task_id": ms[1]["task_id"], "version": ms[1]["version"], "from_recipe_id": ids[5], "to_recipe_id": ids[1]},
		"set_menu":  {"meals": []any{plan(1, fr)}}, "delete_recipe": {"id": ids[0], "version": "x"}} {
		if _, c := x.toolJSON(otherTok, name, a); c != "not_found" {
			t.Fatalf("чужой дом, %s: %s", name, c)
		}
	}
	x.db.Model(&models.ScheduleTask{}).Where("id = ?", ms[6]["task_id"]).Update("completed", true)
	x.fail("already_done", "set_servings", map[string]any{"task_id": ms[6]["task_id"], "version": meals()[6]["version"], "servings": 3})

	// Удалить рецепт: два шага с местами в меню; правка между шагами гасит код; прежнему праву recipes нельзя.
	rec := x.ok("get_recipe", map[string]any{"id": ids[4]})
	first = x.ok("delete_recipe", map[string]any{"id": ids[4], "version": rec["version"]})
	if first["status"] != "needs_confirmation" || len(first["in_menu"].([]any)) == 0 {
		t.Fatalf("первый шаг: %v", first)
	}
	x.ok("update_recipe", map[string]any{"id": ids[4], "description": "новое"})
	x.fail("stale", "delete_recipe", map[string]any{"id": ids[4], "version": rec["version"], "confirm_token": first["confirm_token"]})
	rec = x.ok("get_recipe", map[string]any{"id": ids[4]})
	x.fail("confirmation_expired", "delete_recipe", map[string]any{"id": ids[4], "version": rec["version"], "confirm_token": first["confirm_token"]})
	x.confirm("delete_recipe", map[string]any{"id": ids[4], "version": rec["version"]})
	x.fail("not_found", "get_recipe", map[string]any{"id": ids[4]})
	_, legacy, _ := x.consent(x.o, x.o.Org, "", nil)
	if _, c := x.toolJSON(legacy, "delete_recipe", map[string]any{"id": ids[0], "version": "x"}); c != "no_access" {
		t.Fatalf("прежнее право удаляет: %s", c)
	}
}

// MCP-42: команда и выходные.
func TestMCPTeam(t *testing.T) {
	x := newMCPHome(t, "mcpTeam", "team")
	foreign := x.owner("mcpTeamOther")
	fh := x.member(foreign, "helper", "mcpTeamOther")

	// Отгул: сразу; вторая отметка на тот же день — с подтверждением; заметки и оплаты в ответах нет.
	x.expect("отгул с заметкой", x.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/members/%d/day-overrides", x.o.Org, x.h.UserID), token: x.o.Token, org: x.o.Org,
		body: map[string]any{"kind": "day_off", "start_date": x.day(4), "note": "к врачу", "paid": true}}), 201)
	x.ok("set_day_off", map[string]any{"person_id": x.h.UserID, "date": x.day(2)})
	first, _ := x.confirm("set_day_off", map[string]any{"person_id": x.h.UserID, "date": x.day(2), "works": true})
	days := x.ok("get_workdays", map[string]any{"person_id": x.h.UserID, "from": x.day(0), "to": x.day(10)})
	if s := str(days) + str(first); strings.Contains(s, "врачу") || strings.Contains(s, "paid") || !strings.Contains(s, "day_off") {
		t.Fatalf("дни: %s", s)
	}
	// Отпуск и снятие — в два шага.
	_, vac := x.confirm("set_vacation", map[string]any{"person_id": x.h.UserID, "from": x.day(6), "to": x.day(9)})
	mark := vac["mark"].(map[string]any)["mark_id"]
	if list := x.ok("get_workdays", map[string]any{"person_id": x.h.UserID, "from": x.day(7), "to": x.day(7)}); !strings.Contains(str(list), "vacation") {
		t.Fatalf("отпуск: %v", list)
	}
	x.confirm("remove_day_mark", map[string]any{"person_id": x.h.UserID, "mark_id": mark})
	x.fail("not_found", "remove_day_mark", map[string]any{"person_id": x.h.UserID, "mark_id": mark})
	// Постоянные выходные.
	x.confirm("set_weekly_days_off", map[string]any{"person_id": x.h.UserID, "days_off": []int{7}})
	first = x.ok("set_weekly_days_off", map[string]any{"person_id": x.h.UserID, "days_off": []int{1, 2, 3, 4, 5, 6, 7}})
	x.fail("bad_input", "set_weekly_days_off", map[string]any{"person_id": x.h.UserID, "days_off": []int{1, 2, 3, 4, 5, 6, 7}, "confirm_token": first["confirm_token"]})
	// Отказы: прошедший день, админ, чужой дом, начавшееся.
	x.fail("past_date", "set_day_off", map[string]any{"person_id": x.h.UserID, "date": x.day(-1)})
	x.fail("past_date", "set_vacation", map[string]any{"person_id": x.h.UserID, "from": x.day(-1), "to": x.day(2)})
	x.fail("not_helper", "set_day_off", map[string]any{"person_id": x.o.UserID, "date": x.day(1)})
	for name, a := range map[string]map[string]any{"set_day_off": {"person_id": fh.UserID, "date": x.day(1)}, "set_vacation": {"person_id": fh.UserID, "from": x.day(1), "to": x.day(2)},
		"get_workdays": {"person_id": fh.UserID, "from": x.day(0), "to": x.day(1)}, "set_weekly_days_off": {"person_id": fh.UserID, "days_off": []int{1}},
		"remove_day_mark": {"person_id": fh.UserID, "mark_id": 1}} {
		x.fail("not_in_home", name, a)
	}
	started := models.StaffDayOverride{OrganizationID: x.o.Org, UserID: x.h.UserID, Kind: models.DayOverrideVacation, StartDate: x.today.AddDate(0, 0, -2), EndDate: x.today.AddDate(0, 0, 1), CreatedBy: x.o.UserID}
	x.db.Create(&started)
	x.fail("past_date", "remove_day_mark", map[string]any{"person_id": x.h.UserID, "mark_id": started.ID})
	// В журнале дней — человек подключения.
	var ev models.StaffDayEvent
	if x.db.Where("organization_id = ? AND user_id = ?", x.o.Org, x.h.UserID).Order("id DESC").First(&ev).Error != nil {
		t.Fatal("в журнале дней пусто")
	}
	// Ролей, приглашений и удаления людей нет ни в одном наборе.
	_, every, _ := x.consent(x.o, x.o.Org, "", []string{"tasks", "kitchen", "shopping", "team"})
	for n := range x.toolNames(every) {
		for _, bad := range []string{"role", "invite", "member", "password", "email", "account", "home_", "complete", "bought"} {
			if strings.Contains(n, bad) {
				t.Fatalf("лишнее действие: %s", n)
			}
		}
	}
	// MCP-30: в ответах на чтение нет почты.
	for _, name := range []string{"get_home", "list_people", "list_routines", "get_shopping_list"} {
		if txt, isErr := x.tool(every, name, map[string]any{}); isErr || strings.Contains(txt, "@test.local") {
			t.Fatalf("%s: %s", name, txt)
		}
	}
}

// SEC-44: внутренний вызов нельзя подделать снаружи, а роль проверяется и внутри.
func TestMCPInternalCall(t *testing.T) {
	x := newMCPHome(t, "mcpInternal", "tasks")
	for _, h := range []string{"X-Internal-Actor", "X-User-Id", "Internal-Actor"} {
		w := x.do(req{method: "GET", path: "/admin/api/routines", org: x.o.Org, headers: map[string]string{h: fmt.Sprint(x.o.UserID)}})
		x.expect("подделка "+h, w, 401)
	}
}

// SEC-44: находки независимой проверки 01.12.2026.
func TestMCPHomeReview(t *testing.T) {
	x := newMCPHome(t, "mcpReview", "tasks", "kitchen", "team")
	all := []int{1, 2, 3, 4, 5, 6, 7}
	// Регулярная задача «ребёнок» видна и убирается на день.
	kid := x.ok("create_routine", map[string]any{"request_id": "k", "kind": "kid", "title": "Купание", "weekdays": all, "person_id": x.h.UserID, "time_mode": "any"})
	if x.find(x.day(1), "Купание") == nil {
		t.Fatal("регулярной «ребёнок» нет в дне")
	}
	x.ok("skip_routine_day", map[string]any{"routine_id": kid["id"], "date": x.day(1)})

	// Поставленное руками: другой человек, пауза и удаление регулярной задачи его не оставляют.
	dt := x.dishType(x.o, "Обед")
	var ids []uint
	for _, n := range []string{"А", "Б", "В"} {
		w := x.do(req{method: "POST", path: "/admin/api/recipes", token: x.o.Token, org: x.o.Org, body: map[string]any{"name": n, "ingredients": "Соль", "servings": 1, "dish_type_id": dt}})
		x.expect("рецепт", w, 201)
		ids = append(ids, uint(x.json(w)["id"].(float64)))
	}
	// Подбор случайный: пока готовим только «А», чтобы исходное блюдо дня было известно.
	x.db.Model(&models.Recipe{}).Where("id IN ?", ids[1:]).Update("is_active", false)
	food := x.ok("create_routine", map[string]any{"request_id": "f", "kind": "food", "title": "Обед", "weekdays": all, "person_id": x.h.UserID, "time_mode": "exact", "times": []string{"23:30"},
		"dishes": []map[string]any{{"dish_type_id": dt, "servings": 2}}})
	meal := func(n int) map[string]any {
		for _, r := range x.ok("get_menu", map[string]any{"from": x.day(n), "days": 1})["meals"].([]any) {
			return r.(map[string]any)
		}
		return nil
	}
	set := func(n int, r ...uint) {
		t.Helper()
		m := meal(n)
		if res := x.ok("set_menu", map[string]any{"meals": []any{map[string]any{"task_id": m["task_id"], "version": m["version"], "recipe_ids": r}}}); strings.Contains(str(res), "failed") {
			t.Fatalf("меню: %v", res)
		}
	}
	set(1, ids[0], ids[1])
	m := meal(2)
	x.ok("set_servings", map[string]any{"task_id": m["task_id"], "version": m["version"], "servings": 7})
	routine := func() map[string]any {
		for _, r := range x.ok("list_routines", nil)["routines"].([]any) {
			if v := r.(map[string]any); v["id"] == food["id"] {
				return v
			}
		}
		return nil
	}
	x.confirm("update_routine", map[string]any{"id": food["id"], "version": routine()["version"], "person_id": x.h2.UserID})
	for n := 1; n < 4; n++ {
		if p := x.find(x.day(n), "Обед")["person"].(map[string]any); p["id"] != float64(x.h2.UserID) {
			t.Fatalf("день %d остался на прежнем человеке: %v", n, p)
		}
	}
	// «Как обычно» отпускает день.
	var pins int64
	m = meal(2)
	x.ok("set_servings", map[string]any{"task_id": m["task_id"], "version": m["version"], "servings": 0})
	if x.db.Model(&models.MealPin{}).Where("task_id = ?", m["task_id"]).Count(&pins); pins != 0 {
		t.Fatal("«как обычно» день не отпустило")
	}
	// Туда и обратно: «Вернуть» предлагать нечего, блюдо на месте.
	set(1, ids[2], ids[1])
	set(1, ids[0], ids[1])
	m = meal(1)
	if s := str(m["dishes"]); strings.Contains(s, "instead_of") || !strings.Contains(s, `"А"`) || !strings.Contains(s, `"Б"`) {
		t.Fatalf("туда и обратно: %s", s)
	}
	x.fail("no_swap", "undo_swap", map[string]any{"task_id": m["task_id"], "version": m["version"], "recipe_id": ids[0]})
	// «Не делать» и передумали: меню руками вернулось вместе с пометкой.
	x.dayOff(x.h2, 1)
	x.ok("decide_day_off", map[string]any{"routine_id": food["id"], "date": x.day(1), "action": "skip"})
	x.ok("decide_day_off", map[string]any{"routine_id": food["id"], "date": x.day(1), "action": "me"})
	if x.db.Model(&models.MealPin{}).Where("task_id = ? AND dishes", m["task_id"]).Count(&pins); pins != 1 {
		t.Fatal("пометка «руками» не вернулась")
	}
	x.confirm("update_routine", map[string]any{"id": food["id"], "version": routine()["version"], "active": false})
	for n := 1; n < 4; n++ {
		if x.find(x.day(n), "Обед") != nil {
			t.Fatalf("пауза: обед дня %d остался", n)
		}
	}
	x.confirm("update_routine", map[string]any{"id": food["id"], "version": routine()["version"], "active": true})
	set(2, ids[2], ids[1])
	x.confirm("delete_routine", map[string]any{"id": food["id"], "version": routine()["version"]})
	for n := 0; n < 7; n++ {
		if x.find(x.day(n), "Обед") != nil {
			t.Fatalf("удалили: обед дня %d остался", n)
		}
	}

	// Обстоятельства сменились между шагами — предупреждаем заново.
	four := []map[string]any{}
	for i := 0; i < 4; i++ {
		four = append(four, map[string]any{"title": fmt.Sprint("Дело ", i), "date": x.day(3), "person_id": x.h.UserID})
	}
	a := map[string]any{"request_id": "four", "tasks": four}
	first := x.ok("create_tasks", a)
	x.dayOff(x.h, 3)
	a["confirm_token"] = first["confirm_token"]
	x.fail("confirmation_expired", "create_tasks", a)

	// Отгул с оплатой и заметкой ИИ не трогает; повтор — «уже есть»; второй такой же отпуск — тоже.
	x.expect("отгул с заметкой", x.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/members/%d/day-overrides", x.o.Org, x.h.UserID), token: x.o.Token, org: x.o.Org,
		body: map[string]any{"kind": "day_off", "start_date": x.day(5), "note": "к врачу", "paid": true}}), 201)
	x.fail("only_in_app", "set_day_off", map[string]any{"person_id": x.h.UserID, "date": x.day(5), "works": true})
	x.fail("already_there", "set_day_off", map[string]any{"person_id": x.h.UserID, "date": x.day(5)})
	var o models.StaffDayOverride
	x.db.Where("user_id = ? AND start_date = ?", x.h.UserID, x.day(5)).First(&o)
	if o.Note != "к врачу" || o.Paid == nil || !*o.Paid {
		t.Fatalf("оплата и заметка: %+v", o)
	}
	x.confirm("set_vacation", map[string]any{"person_id": x.h.UserID, "from": x.day(20), "to": x.day(25)})
	x.fail("already_there", "set_vacation", map[string]any{"person_id": x.h.UserID, "from": x.day(21), "to": x.day(23)})

	// Имени нет — не показываем начало почты.
	x.db.Model(&models.User{}).Where("id = ?", x.h.UserID).Update("name", "")
	x.db.Model(&models.Membership{}).Where("user_id = ?", x.h.UserID).Update("display_name", "")
	local := strings.Split(x.h.Email, "@")[0]
	for _, c := range []struct {
		name string
		args map[string]any
	}{{"list_people", nil}, {"list_routines", nil}, {"get_day", map[string]any{"date": x.day(3)}}, {"get_day_off", map[string]any{"date": x.day(3)}}} {
		if s := str(x.ok(c.name, c.args)); strings.Contains(s, local) {
			t.Fatalf("%s: начало почты вместо имени: %s", c.name, s)
		}
	}
	var mk models.StaffDayOverride
	x.db.Where("user_id = ? AND start_date = ?", x.h.UserID, x.day(5)).First(&mk)
	x.fail("only_in_app", "remove_day_mark", map[string]any{"person_id": x.h.UserID, "mark_id": mk.ID})

	// Правка одной регулярной задачи не трогает передачи других (обычное приложение, без ИИ).
	a1 := x.ok("create_routine", map[string]any{"request_id": "ra", "kind": "clean", "title": "Окна", "weekdays": all, "person_id": x.h.UserID, "time_mode": "any"})
	b1 := x.ok("create_routine", map[string]any{"request_id": "rb", "kind": "clean", "title": "Полы", "weekdays": all, "person_id": x.h.UserID, "time_mode": "any"})
	win := x.find(x.day(6), "Окна")
	x.expect("передать на день", x.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/tasks/%v", win["id"]), token: x.o.Token, org: x.o.Org,
		body: map[string]any{"title": "Окна", "assigned_to_user_id": x.h2.UserID, "assignee_set": true}}), 200)
	x.confirm("update_routine", map[string]any{"id": b1["id"], "version": b1["version"], "comment": "мягко"})
	if p := x.find(x.day(6), "Окна")["person"].(map[string]any); p["id"] != float64(x.h2.UserID) {
		t.Fatalf("правка «Полов» вернула «Окна»: %v", p)
	}
	// Отказ паузы с неверным полем ничего не стирает; далёкий день: что будет по правилам и убрать на день.
	first = x.ok("update_routine", map[string]any{"id": a1["id"], "version": a1["version"], "active": false, "title": ""})
	x.fail("bad_title", "update_routine", map[string]any{"id": a1["id"], "version": a1["version"], "active": false, "title": "", "confirm_token": first["confirm_token"]})
	if x.find(x.day(6), "Окна") == nil {
		t.Fatal("отказ стёр дни")
	}
	if s := str(x.ok("get_day", map[string]any{"date": x.day(20)})); !strings.Contains(s, "expected_routines") || !strings.Contains(s, "Окна") {
		t.Fatalf("далёкий день: %s", s)
	}
	x.ok("skip_routine_day", map[string]any{"routine_id": a1["id"], "date": x.day(20)})

	// Читая, ИИ не собирает прошедшие и далёкие дни.
	var before, after int64
	x.db.Model(&models.ScheduleTask{}).Where("organization_id = ?", x.o.Org).Count(&before)
	for _, n := range []int{-1, -5, 21, 40} {
		x.ok("get_day", map[string]any{"date": x.day(n)})
	}
	if x.db.Model(&models.ScheduleTask{}).Where("organization_id = ?", x.o.Org).Count(&after); after != before {
		t.Fatalf("чтение создало задачи: %d → %d", before, after)
	}
	x.fail("bad_input", "create_tasks", map[string]any{"request_id": "nul", "tasks": []map[string]any{{"title": "Первая"}, {"title": "a\x00b"}}})
	x.fail("bad_input", "create_tasks", map[string]any{"request_id": "nul", "tasks": []map[string]any{{"title": "a\x00b", "date": x.day(2)}}})
}
