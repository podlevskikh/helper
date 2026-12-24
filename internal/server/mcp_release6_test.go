package server

import (
	"fmt"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/models"
)

// MCP-45: разовая через ИИ на выходной — намеренная, автор — человек подключения; дали выходной — переходит, решение по ней через ИИ.
func TestMCPOneOffDayOff(t *testing.T) {
	x := newMCPHome(t, "mcpOneOff", "tasks")
	task := func(title string) (m models.ScheduleTask) {
		x.db.Where("organization_id = ? AND title = ?", x.o.Org, title).First(&m)
		return m
	}
	x.dayOff(x.h, 2)
	x.confirm("create_tasks", map[string]any{"request_id": "a", "tasks": []map[string]any{{"title": "Намеренно", "date": x.day(2), "person_id": x.h.UserID}}})
	x.ok("create_tasks", map[string]any{"request_id": "b", "tasks": []map[string]any{{"title": "Обычная", "date": x.day(3), "person_id": x.h.UserID}}})
	if m := task("Намеренно"); !m.RestKept || m.CreatedBy == nil || *m.CreatedBy != x.o.UserID || *m.AssignedToUserID != x.h.UserID {
		t.Fatalf("на выходной: %+v", m)
	}
	if m := task("Обычная"); m.RestKept || m.CreatedBy == nil || *m.CreatedBy != x.o.UserID {
		t.Fatalf("обычная: %+v", m)
	}
	// Выходной дали позже: задача — у поставившего; ИИ видит её в плане и решает; «передать» и «не делать» и обратно.
	x.dayOff(x.h, 3)
	if m := task("Обычная"); *m.AssignedToUserID != x.o.UserID || m.RestFromUserID == nil || *m.RestFromUserID != x.h.UserID {
		t.Fatalf("перешла: %+v", m)
	}
	if u := x.find(x.day(3), "Обычная")["usually"].(map[string]any); u["id"] != float64(x.h.UserID) {
		t.Fatalf("чья обычно: %v", u)
	}
	off := str(x.ok("get_day_off", map[string]any{"date": x.day(3)}))
	if !strings.Contains(off, "Обычная") || strings.Contains(off, "@") {
		t.Fatalf("план выходного: %s", off)
	}
	id := task("Обычная").ID
	x.ok("decide_day_off", map[string]any{"task_id": id, "date": x.day(3), "action": "user", "person_id": x.h2.UserID})
	if m := task("Обычная"); *m.AssignedToUserID != x.h2.UserID {
		t.Fatalf("передать: %+v", m)
	}
	x.ok("decide_day_off", map[string]any{"task_id": id, "date": x.day(3), "action": "skip"})
	if x.find(x.day(3), "Обычная") != nil {
		t.Fatal("не делать: осталась")
	}
	x.ok("decide_day_off", map[string]any{"task_id": id, "date": x.day(3), "action": "me"})
	if m := task("Обычная"); m.ID != id || *m.AssignedToUserID != x.o.UserID {
		t.Fatalf("передумали: %+v", m)
	}
	// Явно назначили отдыхающего через ИИ — намеренно, назад не уходит.
	m := x.find(x.day(3), "Обычная")
	x.confirm("update_task", map[string]any{"id": m["id"], "version": m["version"], "person_id": x.h.UserID})
	x.find(x.day(3), "Обычная")
	if m := task("Обычная"); !m.RestKept || *m.AssignedToUserID != x.h.UserID || m.RestFromUserID != nil {
		t.Fatalf("назначили на выходной: %+v", m)
	}
	// Правка не исполнителя его не меняет.
	m = x.find(x.day(3), "Обычная")
	x.ok("update_task", map[string]any{"id": m["id"], "version": m["version"], "comment": "тихо"})
	if m := task("Обычная"); !m.RestKept || *m.AssignedToUserID != x.h.UserID {
		t.Fatalf("правка слов: %+v", m)
	}
}

// MCP-46: «на два раза» через ИИ: блюдо партии не меняется и не удаляется молча; партия и «Достать» отменяются вместе.
func TestMCPTwice(t *testing.T) {
	s := newTwice(t, "mcpTwice")
	t.Setenv("MCP_RIGHTS", allRights)
	_, tok, _ := s.consent(s.o, s.o.Org, "", []string{"kitchen", "tasks"})
	x := &mcpHome{env: s.env, o: s.o, h: s.h, tok: tok}
	beef, soup, fish := s.recipe("Говядина", "Говядина — 200 г"), s.recipe("Суп", "Овощи — 50 г"), s.recipe("Рыба", "Рыба — 100 г")
	mon, fri := s.meal(0, "Ужин", beef, 2), s.meal(4, "Ужин", soup, 2)
	s.set(mon.ID, beef, fri.ID)
	menu := func() map[uint]map[string]any {
		out := map[uint]map[string]any{}
		for _, r := range x.ok("get_menu", map[string]any{"from": "2026-11-16", "days": 7})["meals"].([]any) {
			m := r.(map[string]any)
			out[uint(m["task_id"].(float64))] = m
		}
		return out
	}
	ms := menu()
	if a, b := str(ms[mon.ID]["dishes"]), str(ms[fri.ID]["dishes"]); !strings.Contains(a, `"role":"cook"`) || !strings.Contains(b, `"role":"ready"`) ||
		!strings.Contains(b, `"cook_on":"2026-11-16"`) || !strings.Contains(a, `"place":"freezer"`) || strings.Contains(a, "more_parts") {
		t.Fatalf("партия в меню: %s / %s", a, b)
	}
	// Задача 04: вторая часть той же готовки — во вторник; в меню понедельника обе.
	tue := s.meal(1, "Ужин", fish, 2)
	s.setParts(mon.ID, beef, tue.ID, fri.ID)
	if a := str(menu()[mon.ID]["dishes"]); !strings.Contains(a, `"more_parts"`) || !strings.Contains(a, `"place":"fridge"`) || !strings.Contains(a, `"place":"freezer"`) {
		t.Fatalf("две части в меню: %s", a)
	}
	s.setParts(mon.ID, beef, fri.ID)
	ms = menu()
	// Порции второй еды — партия пересчиталась.
	ms = menu()
	x.ok("set_servings", map[string]any{"task_id": fri.ID, "version": ms[fri.ID]["version"], "servings": 5})
	if b := s.batch(mon.ID); b["total"] != 7.0 {
		t.Fatalf("порции партии: %v", b)
	}
	// Заменить первое: сначала предупреждение, ничего не изменилось; по коду — партия отменена, второй день вернул прежнее.
	ms = menu()
	first, _ := x.confirm("swap_dish", map[string]any{"task_id": mon.ID, "version": ms[mon.ID]["version"], "from_recipe_id": beef, "to_recipe_id": fish})
	if !strings.Contains(str(first["warnings"]), "cooked_for_two_times") {
		t.Fatalf("предупреждение: %v", first)
	}
	if s.batch(mon.ID) != nil || s.dishes(fri.ID) != "Суп" {
		t.Fatalf("партия после замены: %v, %s", s.batch(mon.ID), s.dishes(fri.ID))
	}

	// Меню руками в готовом месте: предупреждение; по коду — ровно то, что просили, без вернувшегося прежнего.
	s.set(mon.ID, fish, fri.ID)
	ms = menu()
	args := map[string]any{"meals": []any{map[string]any{"task_id": fri.ID, "version": ms[fri.ID]["version"], "recipe_ids": []uint{beef}}}}
	if f := x.ok("set_menu", args); f["status"] != "needs_confirmation" || s.batch(fri.ID) == nil {
		t.Fatalf("меню в готовом месте: %v", f)
	}
	_, res := x.confirm("set_menu", args)
	if strings.Contains(str(res), "failed") || s.dishes(fri.ID) != "Говядина" || s.batch(mon.ID) != nil {
		t.Fatalf("меню по коду: %v, %s, %v", res, s.dishes(fri.ID), s.batch(mon.ID))
	}
	// Добавить блюдо рядом с готовым — без предупреждения, партия цела.
	s.set(mon.ID, fish, fri.ID)
	ms = menu()
	eat := []uint{}
	for _, d := range ms[mon.ID]["dishes"].([]any) {
		eat = append(eat, uint(d.(map[string]any)["recipe_id"].(float64)))
	}
	res = x.ok("set_menu", map[string]any{"meals": []any{map[string]any{"task_id": mon.ID, "version": ms[mon.ID]["version"], "recipe_ids": append(eat, soup)}}})
	if strings.Contains(str(res), "failed") || s.batch(mon.ID) == nil {
		t.Fatalf("добавили рядом: %v, %v", res, s.batch(mon.ID))
	}
	// Удалить рецепт: первый шаг называет готовку на два раза; по коду партия ушла.
	rec := x.ok("get_recipe", map[string]any{"id": fish})
	f, _ := x.confirm("delete_recipe", map[string]any{"id": fish, "version": rec["version"]})
	if len(f["cooked_for_two_times"].([]any)) != 1 || s.batch(mon.ID) != nil || s.batch(fri.ID) != nil {
		t.Fatalf("удаление рецепта: %v, %v", f, s.batch(mon.ID))
	}
}

// SEC-53: находки независимой проверки подключения к версии 6 (01.12.2026).
func TestMCPRelease6Review(t *testing.T) {
	s := newTwice(t, "mcpR6")
	t.Setenv("MCP_RIGHTS", allRights)
	_, tok, _ := s.consent(s.o, s.o.Org, "", []string{"kitchen", "tasks"})
	x := &mcpHome{env: s.env, o: s.o, h: s.h, tok: tok}
	beef, soup, fish, pie := s.recipe("Говядина", "Говядина — 200 г"), s.recipe("Суп", "Овощи — 50 г"), s.recipe("Рыба", "Рыба — 100 г"), s.recipe("Пирог", "Мука — 100 г")
	mon, wed, fri := s.meal(0, "Ужин", fish, 2), s.meal(2, "Ужин", soup, 2), s.meal(4, "Ужин", soup, 2)
	s.db.Model(&models.ScheduleTask{}).Where("id IN ?", []uint{mon.ID, fri.ID}).Update("assigned_to_user_id", s.h.UserID)
	meal := func(id uint) map[string]any {
		for _, r := range x.ok("get_menu", map[string]any{"from": "2026-11-16", "days": 7})["meals"].([]any) {
			if m := r.(map[string]any); m["task_id"] == float64(id) {
				return m
			}
		}
		return nil
	}
	plan := func(id uint, r ...uint) map[string]any {
		return map[string]any{"task_id": id, "version": meal(id)["version"], "recipe_ids": r}
	}
	// С2: «Вернуть» заменённое блюдо партии — с предупреждением.
	s.swap(mon.ID, fish, beef)
	s.set(mon.ID, beef, fri.ID)
	first := x.ok("undo_swap", map[string]any{"task_id": mon.ID, "version": meal(mon.ID)["version"], "recipe_id": beef})
	if first["status"] != "needs_confirmation" || s.batch(mon.ID) == nil {
		t.Fatalf("undo_swap: %v", first)
	}

	// С4: пока меняли меню с партией, на другой день поставили другое — не затираем.
	args := map[string]any{"meals": []any{plan(mon.ID, soup), plan(wed.ID, fish)}}
	first = x.ok("set_menu", args)
	s.swap(wed.ID, soup, pie)
	args["confirm_token"] = first["confirm_token"]
	x.fail("stale", "set_menu", args)
	if s.dishes(wed.ID) != "Пирог" || s.batch(mon.ID) == nil {
		t.Fatalf("затёрто: %s, партия %v", s.dishes(wed.ID), s.batch(mon.ID))
	}
	// Готовка и готовое в одном запросе — ровно то, что просили.
	_, res := x.confirm("set_menu", map[string]any{"meals": []any{plan(fri.ID, pie), plan(mon.ID, soup, fish), plan(wed.ID, beef)}})
	if strings.Contains(str(res), "failed") || res["second_parts_cancelled"] != 1.0 || s.dishes(fri.ID) != "Пирог" || s.dishes(wed.ID) != "Говядина" || len(strings.Split(s.dishes(mon.ID), ",")) != 2 {
		t.Fatalf("меню: %v, %s, %s, %s", res, s.dishes(fri.ID), s.dishes(wed.ID), s.dishes(mon.ID))
	}

	// Н4: между шагами рецепт сделали «на два раза» — код удаления уже не годится.
	rec := x.ok("get_recipe", map[string]any{"id": beef})
	first = x.ok("delete_recipe", map[string]any{"id": beef, "version": rec["version"]})
	s.set(wed.ID, beef, fri.ID)
	x.fail("confirmation_expired", "delete_recipe", map[string]any{"id": beef, "version": rec["version"], "confirm_token": first["confirm_token"]})

	// С3: «не делать» еду «Распорядка» в выходной — с предупреждением, как и «убрать на день».
	dt := s.dishType(s.o, "Обед R6")
	s.db.Model(&models.Recipe{}).Where("id = ?", fish).Update("dish_type_id", dt)
	food := x.ok("create_routine", map[string]any{"request_id": "f", "kind": "food", "title": "Обед", "weekdays": []int{1, 2, 3, 4, 5, 6}, "person_id": s.h.UserID, "time_mode": "exact", "times": []string{"12:00"},
		"dishes": []map[string]any{{"dish_type_id": dt, "servings": 2}}})
	rid := uint(food["id"].(float64))
	var lunch, later models.ScheduleTask
	find := func(date string, m *models.ScheduleTask) {
		s.dayTasks(s.o, date)
		s.db.Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").Where("schedule_tasks.routine_id = ? AND ds.date = ?", rid, mustDay(date)).First(m)
	}
	find("2026-11-17", &lunch)
	find("2026-11-20", &later)
	s.db.Model(&models.MealSwap{}).Where("task_id = ?", later.ID).Delete(&models.MealSwap{})
	s.swap(later.ID, fish, soup)
	s.set(lunch.ID, fish, later.ID)
	s.expect("отгул", s.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/members/%d/day-overrides", s.o.Org, s.h.UserID), token: s.o.Token, org: s.o.Org, body: map[string]any{"kind": "day_off", "start_date": "2026-11-17"}}), 201)
	for _, c := range []struct {
		name string
		args map[string]any
	}{{"decide_day_off", map[string]any{"routine_id": rid, "date": "2026-11-17", "action": "skip"}}, {"skip_routine_day", map[string]any{"routine_id": rid, "date": "2026-11-17"}}} {
		if f := x.ok(c.name, c.args); f["status"] != "needs_confirmation" || s.batch(lunch.ID) == nil {
			t.Fatalf("%s: %v", c.name, f)
		}
	}
	x.confirm("decide_day_off", map[string]any{"routine_id": rid, "date": "2026-11-17", "action": "skip"})
	if s.batch(later.ID) != nil {
		t.Fatalf("партия после «не делать»: %v", s.batch(later.ID))
	}

	// Н5: первое уже приготовлено — его можно менять без предупреждения, вторая часть остаётся.
	s.set(wed.ID, beef, fri.ID)
	s.complete(wed.ID, true)
	var b models.Batch
	s.db.Where("organization_id = ? AND cook_task_id = ? AND state = ?", s.o.Org, wed.ID, models.BatchCooked).First(&b)
	if b.ID == 0 {
		t.Fatal("партия не приготовлена")
	}
	s.db.Model(&models.Batch{}).Where("id = ?", b.ID).Update("answered", true)
	s.complete(wed.ID, false)
	if res := x.ok("set_menu", map[string]any{"meals": []any{plan(wed.ID, pie)}}); strings.Contains(str(res), "failed") || res["status"] != nil {
		t.Fatalf("приготовленное: %v", res)
	}
	if s.batch(fri.ID) == nil {
		t.Fatal("готовая вторая часть пропала")
	}

	// Вторую еду отметили раньше: партия съедена, менять первую можно без вопросов.
	s.meal(5, "Обед", soup, 2)
	m5, m6 := s.meal(3, "Обед", pie, 2), s.meal(6, "Обед", soup, 2)
	s.set(m5.ID, pie, m6.ID)
	s.complete(m6.ID, true)
	if res := x.ok("set_menu", map[string]any{"meals": []any{plan(m5.ID, soup)}}); strings.Contains(str(res), "failed") || res["status"] != nil {
		t.Fatalf("съеденная партия: %v", res)
	}
	// «Достать из морозилки» больше нет: прежние несделанные сверка убирает, сделанные остаются.
	deadCook := models.Cook{OrganizationID: s.o.Org, RecipeID: pie, TaskID: m5.ID, Date: mustDay("2026-11-19"), State: models.CookCancelled}
	s.db.Create(&deadCook)
	dead := models.Batch{OrganizationID: s.o.Org, CookID: deadCook.ID, RecipeID: pie, EatTaskID: m6.ID, EatDate: mustDay("2026-11-22"), Place: models.PlaceFreezer, State: models.BatchCancelled}
	s.db.Create(&dead)
	for _, done := range []bool{false, true} {
		s.db.Create(&models.ScheduleTask{OrganizationID: s.o.Org, ScheduleID: m5.ScheduleID, TaskType: "custom", Title: "Достать", Completed: done, ThawBatchID: &dead.ID})
	}
	batches.SyncNow(s.db, s.o.Org)
	var left []models.ScheduleTask
	s.db.Where("thaw_batch_id = ?", dead.ID).Find(&left)
	if len(left) != 1 || !left[0].Completed {
		t.Fatalf("прежние «Достать»: %+v", left)
	}
}
