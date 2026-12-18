package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// Готовки и запас «еды без лишнего» через ИИ-приложение: всё, что человек делает кнопками приложения, есть
// инструментом (кейсы PL-B99..B106 в qa-batches.md).

type mcpCooks struct {
	*twice
	tok, all, shop string // «Кухня»; все права; только покупки
}

func newMCPCooks(t *testing.T, tag string) *mcpCooks {
	t.Setenv("MCP_RIGHTS", allRights)
	s := &mcpCooks{twice: newTwice(t, tag)}
	_, s.tok, _ = s.consent(s.o, s.o.Org, "", []string{"kitchen"})
	_, s.all, _ = s.consentVia(chatgptRedirect, s.o, s.o.Org, "", []string{"kitchen", "tasks", "shopping", "team"})
	_, s.shop, _ = s.consentVia(grokRedirect, s.o, s.o.Org, "", []string{"shopping"})
	return s
}

func (s *mcpCooks) ok(tok, name string, args map[string]any) map[string]any {
	s.t.Helper()
	m, c := s.toolJSON(tok, name, args)
	if c != "" {
		txt, _ := s.tool(tok, name, args)
		s.t.Fatalf("%s %v: %s %s", name, args, c, txt)
	}
	return m
}

func (s *mcpCooks) fail(tok, want, name string, args map[string]any) {
	s.t.Helper()
	if m, c := s.toolJSON(tok, name, args); c != want {
		s.t.Fatalf("%s %v: %q %v, ждали %s", name, args, c, m, want)
	}
}

// dayCook — готовка еды task в get_day (nil — нет).
func (s *mcpCooks) dayCook(date string, task uint) map[string]any {
	s.t.Helper()
	for _, x := range objs(s.ok(s.all, "get_day", map[string]any{"date": date})["tasks"]) {
		if x["id"] == float64(task) {
			if l := objs(x["cooks"]); len(l) > 0 {
				return l[0]
			}
		}
	}
	return nil
}

// version — версия еды из get_menu.
func (s *mcpCooks) version(task uint) string {
	s.t.Helper()
	for _, m := range objs(s.ok(s.tok, "get_menu", map[string]any{"from": s.date(0), "days": 7})["meals"]) {
		if m["task_id"] == float64(task) {
			return m["version"].(string)
		}
	}
	s.t.Fatalf("нет еды %d в get_menu", task)
	return ""
}

// PL-B99..B101: «Не сделано», «Снять отметку», выбор и плашка «уже куплены» — инструментом update_cook.
func TestMCPCookNotDone(t *testing.T) {
	s := newMCPCooks(t, "mcpnotdone")
	soup := s.keeps(s.recipe("Суп", "Сливки — 200 мл\nТыква — 500 г"), 3, 3, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	main := models.DishType{OrganizationID: s.o.Org, Name: "Основное"}
	s.db.Create(&main)
	s.db.Model(&models.Recipe{}).Where("id IN ?", []uint{soup, chicken}).Update("dish_type_id", main.ID)
	mon := s.meal(0, "Ужин", soup, 2)
	wed := s.meal(2, "Обед", chicken, 2)
	thu := s.meal(3, "Обед", chicken, 2)
	s.setParts(mon.ID, soup, wed.ID, thu.ID)
	cook := s.cookOfTask(mon.ID, soup)
	args := func(action string, kv ...any) map[string]any {
		m := map[string]any{"cook_id": cook, "action": action}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	}
	have := s.toolNames(s.tok)
	for _, n := range []string{"get_cook_yield", "update_cook", "get_prep", "update_prep", "get_stock_item_meals"} {
		if !have[n] {
			t.Errorf("с «Кухней» нет %s", n)
		}
	}
	s.fail(s.tok, "prep_link_off", "update_cook", args("not_done"))
	s.prepLink()

	// PL-B99: права — «Покупки» инструмент не видят; чужой дом — not_found.
	s.fail(s.shop, "no_access", "update_cook", args("not_done"))
	o2 := s.owner("mcpnotdone-other")
	_, tok2, _ := s.consent(o2, o2.Org, "", []string{"kitchen"})
	s.fail(tok2, "not_found", "update_cook", args("not_done"))

	// Роль ниже права: менеджер дал «Кухню», потом стал помощником (нет manage_schedule) — подключение
	// больше не действует (у помощника «Кухни» не бывает: право требует manage_schedule).
	_, mtok, _ := s.consent(s.m, s.m.Org, "", []string{"kitchen"})
	s.db.Model(&models.Membership{}).Where("organization_id = ? AND user_id = ?", s.o.Org, s.m.UserID).Update("role", "helper")
	if _, c := s.toolJSON(mtok, "update_cook", args("not_done")); c != "HTTP 401" { // подключение больше не действует
		t.Errorf("помощник через ИИ-приложение: %q", c)
	}

	// PL-B100: отметили — ждут обед ср и чт; в get_day not_done; сняли — снова; повтор — not_marked.
	r := s.ok(s.tok, "update_cook", args("not_done"))
	if len(objs(r["meals"])) != 2 || r["redo"].(map[string]any)["task_id"] != float64(wed.ID) {
		t.Fatalf("не сделано: %v", r)
	}
	if c := s.dayCook(s.date(0), mon.ID); c == nil || c["not_done"] != true || c["cook_id"] != float64(cook) {
		t.Errorf("get_day: %v", c)
	}
	s.ok(s.tok, "update_cook", args("undo_not_done"))
	if c := s.dayCook(s.date(0), mon.ID); c == nil || c["not_done"] != nil {
		t.Errorf("сняли: %v", c)
	}
	s.fail(s.tok, "not_marked", "update_cook", args("undo_not_done"))
	s.fail(s.tok, "bad_input", "update_cook", args("not_done_choice", "choice", "maybe"))
	s.fail(s.tok, "bad_input", "update_cook", args("cook"))

	// PL-B101: сливки и тыкву купили; «Подобрать другое» — плашка ready_bought в get_stock; «Сварить в ср».
	s.collect(s.o, 5)
	s.buy("Сливки")
	s.buy("Тыква")
	s.ok(s.tok, "update_cook", args("not_done"))
	r = s.ok(s.tok, "update_cook", args("not_done_choice", "choice", "other"))
	if b, _ := r["bought"].(map[string]any); b == nil || fmt.Sprint(b["products"]) != "[Сливки Тыква]" {
		t.Fatalf("другое: %v", r)
	}
	found := false
	for _, n := range objs(s.ok(s.tok, "get_stock", nil)["notes"]) {
		found = found || n["code"] == "ready_bought" && n["cook_id"] == float64(cook)
	}
	if !found {
		t.Errorf("плашки нет в get_stock")
	}
	s.ok(s.tok, "update_cook", args("not_done_choice", "choice", "redo", "task_id", thu.ID))
	s.wantDishes("чт — суп", thu.ID, "Суп")
	s.wantDishes("ср — курица", wed.ID, "Курица")
}

// PL-B102, B103: «Сколько вышло?», «Вышло N», «Вернуть», «Осталось N» — get_cook_yield и update_cook.
func TestMCPCookYield(t *testing.T) {
	s := newMCPCooks(t, "mcpyield")
	pilaf := s.keeps(s.recipe("Плов", "Рис — 100 г"), 3, 3, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	mon := s.mealAt(0, "Обед", "08:00", pilaf, 2)
	fri := s.meal(4, "Обед", chicken, 2)
	s.setParts(mon.ID, pilaf, fri.ID)
	s.prepLink()
	cook := s.cookOfTask(mon.ID, pilaf)

	y := s.ok(s.tok, "get_cook_yield", map[string]any{"cook_id": cook})
	if y["planned"] != 4.0 || y["cook_id"] != float64(cook) {
		t.Fatalf("шторка: %v", y)
	}
	s.fail(s.tok, "bad_input", "update_cook", map[string]any{"cook_id": cook, "action": "yield"})
	s.fail(s.tok, "bad_input", "update_cook", map[string]any{"cook_id": cook, "action": "yield", "servings": 0.3})
	s.fail(s.shop, "no_access", "get_cook_yield", map[string]any{"cook_id": cook})

	// PL-B102: вышло 3 — меньше, можно «Вернуть»; вернули — ответа нет, второй раз — undo_unsafe.
	r := s.ok(s.tok, "update_cook", map[string]any{"cook_id": cook, "action": "yield", "servings": 3, "fix_recipe": false})
	if r["yield"] != 3.0 {
		t.Fatalf("вышло 3: %v", r)
	}
	if c := s.dayCook(s.date(0), mon.ID); c == nil || c["can_undo"] != true || c["yield"] != 3.0 {
		t.Errorf("get_day после ответа: %v", c)
	}
	s.ok(s.tok, "update_cook", map[string]any{"cook_id": cook, "action": "undo_yield"})
	if c := s.dayCook(s.date(0), mon.ID); c == nil || c["yield"] != nil {
		t.Errorf("после «Вернуть»: %v", c)
	}
	s.fail(s.tok, "undo_unsafe", "update_cook", map[string]any{"cook_id": cook, "action": "undo_yield"})

	// PL-B103: «Осталось 1».
	if r := s.ok(s.tok, "update_cook", map[string]any{"cook_id": cook, "action": "left", "servings": 1}); r["left"] == nil {
		t.Errorf("осталось: %v", r)
	}
}

// PL-B104: запас — «Добавить готовую еду» сразу в еду, «В какие еды», тип блюда потом, «Вернуть» выброшенное.
func TestMCPStockLink(t *testing.T) {
	s := newMCPCooks(t, "mcpstocklink")
	chicken := s.recipe("Курица", "Курица — 150 г")
	main := models.DishType{OrganizationID: s.o.Org, Name: "Основное"}
	s.db.Create(&main)
	s.db.Model(&models.Recipe{}).Where("id = ?", chicken).Update("dish_type_id", main.ID)
	wed := s.meal(2, "Обед", chicken, 2)
	s.prepLink()

	// Сразу в еду: вместо курицы в ср.
	p := s.ok(s.tok, "add_to_stock", map[string]any{"label": "Голубцы", "servings": 2, "place": "fridge", "dish_type_id": main.ID,
		"best_before": s.date(3), "task_id": wed.ID, "version": s.version(wed.ID), "replace_recipe_id": chicken})
	if p["eat_task_id"] != float64(wed.ID) {
		t.Fatalf("в еду: %v", p)
	}
	s.fail(s.tok, "stale", "add_to_stock", map[string]any{"label": "Пельмени", "servings": 1, "place": "fridge", "task_id": wed.ID})

	// Без типа — needs_type; set_type — тип и место.
	q := s.ok(s.tok, "add_to_stock", map[string]any{"label": "Лазанья", "servings": 2, "place": "freezer"})
	if q["needs_type"] != true {
		t.Fatalf("без типа: %v", q)
	}
	if r := s.ok(s.tok, "update_stock_item", map[string]any{"id": q["id"], "action": "set_type", "dish_type_id": main.ID, "meal_role": "whole"}); r["dish_type_id"] != float64(main.ID) {
		t.Errorf("тип: %v", r)
	}
	s.fail(s.tok, "bad_meal_role", "update_stock_item", map[string]any{"id": q["id"], "action": "set_type", "meal_role": "side"})
	if m := s.ok(s.tok, "get_stock_item_meals", map[string]any{"id": q["id"]}); m["meals"] == nil {
		t.Errorf("в какие еды: %v", m)
	}
	s.fail(s.shop, "no_access", "get_stock_item_meals", map[string]any{"id": q["id"]})

	// «Выбросить» и «Вернуть».
	first := s.ok(s.tok, "update_stock_item", map[string]any{"id": q["id"], "action": "discarded"})
	s.ok(s.tok, "update_stock_item", map[string]any{"id": q["id"], "action": "discarded", "confirm_token": first["confirm_token"]})
	if r := s.ok(s.tok, "update_stock_item", map[string]any{"id": q["id"], "action": "reopen"}); r["state"] != "in_stock" {
		t.Errorf("вернуть: %v", r)
	}
	s.fail(s.tok, "not_discarded", "update_stock_item", map[string]any{"id": q["id"], "action": "reopen"})
}

// PL-B105, B106: разовая готовка впрок — завести, состав (get_prep, update_prep), отметка, правка и удаление.
func TestMCPPrepSession(t *testing.T) {
	s := newMCPCooks(t, "mcpprep")
	stew := s.keeps(s.recipe("Рагу", "Овощи — 200 г"), 3, 3, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	wed := s.meal(2, "Обед", chicken, 2)
	s.prepLink()

	c := s.ok(s.all, "create_tasks", map[string]any{"request_id": "prep-1", "tasks": []map[string]any{
		{"date": s.date(1), "type": "prep", "time": "10:00", "duration_min": 90}}})
	made := objs(c["tasks"])
	if len(made) != 1 || made[0]["task"].(map[string]any)["kind"] != "one_off" {
		t.Fatalf("разовая готовка впрок: %v", c)
	}
	s.fail(s.all, "bad_title", "create_tasks", map[string]any{"request_id": "custom-1", "tasks": []map[string]any{{"date": s.date(1)}}})
	task := uint(made[0]["task"].(map[string]any)["id"].(float64))

	// Состав: варианты еды для рагу, добавить на обед ср и 1 заготовку по 2 порции.
	g := s.ok(s.tok, "get_prep", map[string]any{"task_id": task, "recipe_id": stew})
	if len(objs(g["meals"])) == 0 {
		t.Fatalf("варианты еды: %v", g)
	}
	s.ok(s.tok, "update_prep", map[string]any{"action": "add_cook", "task_id": task, "recipe_id": stew, "eat_task_ids": []uint{wed.ID},
		"packs": 1, "pack_servings": 2})
	cooks := objs(s.ok(s.tok, "get_prep", map[string]any{"task_id": task})["cooks"])
	if len(cooks) != 1 {
		t.Fatalf("готовки: %v", cooks)
	}
	cook := cooks[0]["id"]
	s.wantDishes("ср — рагу", wed.ID, "Рагу")
	s.fail(s.shop, "no_access", "update_prep", map[string]any{"action": "remove_cook", "cook_id": cook})
	s.fail(s.tok, "bad_input", "update_prep", map[string]any{"action": "add_cook", "task_id": task})

	// cook_id в get_day (prep.cooks) — для update_cook.
	for _, x := range objs(s.ok(s.all, "get_day", map[string]any{"date": s.date(1)})["tasks"]) {
		if x["id"] == float64(task) {
			pc := objs(x["prep"].(map[string]any)["cooks"])
			if len(pc) != 1 || pc[0]["cook_id"] != cook {
				t.Errorf("get_day prep.cooks: %v", pc)
			}
		}
	}

	// Убрать готовку — в ср снова курица; правка времени и удаление разовой.
	s.ok(s.tok, "update_prep", map[string]any{"action": "remove_cook", "cook_id": cook})
	s.wantDishes("ср — курица", wed.ID, "Курица")
	day := s.ok(s.all, "get_day", map[string]any{"date": s.date(1)})
	var ver any
	for _, x := range objs(day["tasks"]) {
		if x["id"] == float64(task) {
			ver = x["version"]
		}
	}
	r := s.ok(s.all, "update_task", map[string]any{"id": task, "version": ver, "time": "11:00"})
	if r["time"] != "11:00" {
		t.Errorf("время: %v", r)
	}
	if r := s.ok(s.all, "delete_task", map[string]any{"id": task, "version": r["version"]}); r["deleted"] == nil {
		t.Errorf("удалить: %v", r)
	}
	s.fail(s.tok, "not_found", "get_prep", map[string]any{"task_id": task})
}

// PL-B106: отметка готовки впрок (done / undo_done) — готовка дня заготовки «Ритма дома».
func TestMCPPrepDone(t *testing.T) {
	s := newMCPCooks(t, "mcpprepdone")
	stew := s.keeps(s.recipe("Рагу", "Овощи — 200 г"), 3, 3, true)
	s.prepLink()
	c := s.ok(s.all, "create_tasks", map[string]any{"request_id": "prep-2", "tasks": []map[string]any{
		{"date": s.date(0), "type": "prep", "duration_min": 60}}})
	task := uint(objs(c["tasks"])[0]["task"].(map[string]any)["id"].(float64))
	s.ok(s.tok, "update_prep", map[string]any{"action": "add_cook", "task_id": task, "recipe_id": stew, "packs": 2, "pack_servings": 2})
	cook := objs(s.ok(s.tok, "get_prep", map[string]any{"task_id": task})["cooks"])[0]["id"]
	if r := s.ok(s.tok, "update_prep", map[string]any{"action": "done", "cook_id": cook}); r["state"] != "cooked" {
		t.Fatalf("приготовили: %v", r)
	}
	if r := s.ok(s.tok, "update_prep", map[string]any{"action": "undo_done", "cook_id": cook}); r["state"] != "planned" {
		t.Errorf("сняли отметку: %v", r)
	}
	if r := s.ok(s.tok, "update_prep", map[string]any{"action": "done", "cook_id": cook, "servings": 3}); r["state"] != "partial" {
		t.Errorf("вышло меньше: %v", r)
	}
}
