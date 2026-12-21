package server

import (
	"fmt"
	"strings"
	"testing"
)

// MCP-66: add_menu_to_shopping ничего не добавляет без «да» человека — сначала needs_confirmation с тем, что
// добавится (решение владелицы 21.12.2026). Нечего добавить — без вопроса.
func TestMCPMenuToShoppingConfirm(t *testing.T) {
	s := newShop(t, "mcpconf")
	t.Setenv("MCP_RIGHTS", allRights)
	e := s.env
	_, tok, _ := e.consent(s.o, s.o.Org, "", []string{"shopping"})
	soup := s.recipe("Soup", "Carrot — 100 г\nLeek — 1 шт")
	s.meal(1, "Обед", soup, 2)
	s.add(s.o, "Carrot", "500 г")

	args := map[string]any{"days": 2, "request_id": "conf"}
	first, c := e.toolJSON(tok, "add_menu_to_shopping", args)
	if c != "" || first["status"] != "needs_confirmation" || first["confirm_token"] == nil {
		t.Fatalf("первый вызов: %s %v", c, first)
	}
	if fmt.Sprint(first["add"]) != "[map[item:Leek quantity:2 шт]]" || len(first["covered"].([]any)) != 1 ||
		fmt.Sprint(first["new_days"]) != fmt.Sprintf("[%s]", s.date(1)) {
		t.Errorf("что добавится: %v", first)
	}
	s.want("первый вызов ничего не добавил", "Carrot 500 г")
	bad := map[string]any{"days": 3, "request_id": "conf", "confirm_token": first["confirm_token"]}
	if _, c := e.toolJSON(tok, "add_menu_to_shopping", bad); c != "confirmation_expired" {
		t.Errorf("токен на другие дни: %s", c)
	}
	m := e.addMenu(tok, args)
	if fmt.Sprint(m["added_days"]) != fmt.Sprintf("[%s]", s.date(1)) {
		t.Errorf("добавили: %v", m)
	}
	s.want("после «да»: ручное покрыло меню", "Leek 2 шт; Carrot 500 г")
	if again, _ := e.toolJSON(tok, "add_menu_to_shopping", args); fmt.Sprint(again["added_days"]) != fmt.Sprint(m["added_days"]) || again["status"] != nil {
		t.Errorf("повтор того же запроса: %v", again)
	}
	none, _ := e.toolJSON(tok, "add_menu_to_shopping", map[string]any{"days": 2, "request_id": "conf2"})
	if none["status"] != nil || fmt.Sprint(none["added_days"]) != "[]" || !strings.Contains(fmt.Sprint(none["message"]), "Nothing to add") {
		t.Errorf("нечего добавить: %v", none)
	}
	// Описания: что добирается и что без «да» нельзя.
	txt, _ := e.mcpTools(tok)
	if !strings.Contains(txt, "never add") && !strings.Contains(txt, "Never on your own") {
		t.Errorf("описание add_menu_to_shopping: %s", txt)
	}
	if strings.Contains(txt, "Days that were already added are skipped") {
		t.Error("старое описание: «уже добавленные дни пропускаются»")
	}
}

// MCP-69: подтверждение привязано к тому, что увидел человек. Меню поменялось, пока код живой, —
// вызов с кодом ничего не добавляет и показывает новый список с новым кодом; старый код больше не годится.
func TestMCPMenuToShoppingConfirmStale(t *testing.T) {
	s := newShop(t, "mcpstale")
	t.Setenv("MCP_RIGHTS", allRights)
	e := s.env
	_, tok, _ := e.consent(s.o, s.o.Org, "", []string{"shopping"})
	soup := s.recipe("Soup", "Carrot — 100 г")
	tea := s.recipe("Tea", "Lemon — 1 шт")
	s.meal(1, "Обед", soup, 2)

	args := map[string]any{"days": 2, "request_id": "stale"}
	first, c := e.toolJSON(tok, "add_menu_to_shopping", args)
	if c != "" || first["status"] != "needs_confirmation" || fmt.Sprint(first["add"]) != "[map[item:Carrot quantity:200 г]]" {
		t.Fatalf("первый вызов: %s %v", c, first)
	}
	s.meal(1, "Ужин", tea, 2) // меню поменялось, пока человек думал
	yes := map[string]any{"days": 2, "request_id": "stale", "confirm_token": first["confirm_token"]}
	again, c := e.toolJSON(tok, "add_menu_to_shopping", yes)
	if c != "" || again["status"] != "needs_confirmation" || !strings.Contains(fmt.Sprint(again["message"]), "menu changed since the preview") {
		t.Fatalf("меню поменялось: %s %v", c, again)
	}
	if fmt.Sprint(again["add"]) != "[map[item:Carrot quantity:200 г] map[item:Lemon quantity:2 шт]]" || again["confirm_token"] == first["confirm_token"] {
		t.Errorf("новый список и новый код: %v", again)
	}
	s.want("ничего не добавили", "")
	if _, c := e.toolJSON(tok, "add_menu_to_shopping", yes); c != "confirmation_expired" {
		t.Errorf("старый код второй раз: %s", c)
	}
	yes["confirm_token"] = again["confirm_token"]
	m, c := e.toolJSON(tok, "add_menu_to_shopping", yes)
	if c != "" || m["status"] != nil || fmt.Sprint(m["added_days"]) != fmt.Sprintf("[%s]", s.date(1)) {
		t.Fatalf("«да» на новый список: %s %v", c, m)
	}
	s.want("добавили то, что показали", "Carrot 200 г; Lemon 2 шт")
}

// MCP-67: swap_dish, set_servings, set_menu, undo_swap говорят, чего не хватает в списке для изменённых блюд
// (shopping), но сами ничего не добавляют; без права на покупки — молчат. get_menu_products — changed_days.
func TestMCPMenuShoppingHint(t *testing.T) {
	s := newShop(t, "mcphint")
	t.Setenv("MCP_RIGHTS", allRights)
	e := s.env
	_, both, _ := e.consent(s.o, s.o.Org, "", []string{"kitchen", "shopping"})
	_, kitchen, _ := e.consentVia(grokRedirect, s.o, s.o.Org, "", []string{"kitchen"})
	soup := s.recipe("Soup", "Carrot — 100 г")
	toast := s.recipe("Guacamole toast", "Avocado — 1 шт\nGreen onion — 10 г\nMustard — 5 г")
	lunch := s.meal(1, "Обед", soup, 2)
	s.collect(s.o, 2)
	meal := func() map[string]any {
		for _, m := range objs(e.mustTool(both, "get_menu", map[string]any{"from": s.date(1), "days": 1})["meals"]) {
			if uint(m["task_id"].(float64)) == lunch.ID {
				return m
			}
		}
		t.Fatal("нет обеда")
		return nil
	}
	m := meal()
	r := e.mustTool(both, "swap_dish", map[string]any{"task_id": m["task_id"], "version": m["version"], "from_recipe_id": soup, "to_recipe_id": toast})
	if !strings.Contains(fmt.Sprint(r["shopping"]), "3 products") || !strings.Contains(fmt.Sprint(r["shopping"]), "add_menu_to_shopping") {
		t.Errorf("подсказка после замены: %v", r["shopping"])
	}
	s.want("замена сама не добавила", "")
	p := e.mustTool(both, "get_menu_products", map[string]any{"days": 2})
	if fmt.Sprint(p["changed_days"]) != fmt.Sprintf("[%s]", s.date(1)) {
		t.Errorf("changed_days: %v", p["changed_days"])
	}
	m = meal()
	r = e.mustTool(kitchen, "set_servings", map[string]any{"task_id": m["task_id"], "version": m["version"], "servings": 3})
	if r["shopping"] != nil {
		t.Errorf("без права на покупки: %v", r["shopping"])
	}
	m = meal()
	r = e.mustTool(both, "undo_swap", map[string]any{"task_id": m["task_id"], "version": m["version"], "recipe_id": toast})
	if !strings.Contains(fmt.Sprint(r["shopping"]), "1 products") {
		t.Errorf("подсказка после «Вернуть»: %v", r["shopping"])
	}
	e.addMenu(both, map[string]any{"days": 2, "request_id": "hint"})
	m = meal()
	r = e.mustTool(both, "set_menu", map[string]any{"meals": []any{map[string]any{"task_id": m["task_id"], "version": m["version"], "recipe_ids": []uint{soup}}}})
	if r["shopping"] != nil {
		t.Errorf("добирать нечего — подсказки нет: %v", r["shopping"])
	}
}

// MCP-68: get_shopping_list отдаёт пункты прошедших дней отдельно (dishes_passed, leaves_at); убрать их можно
// remove_shopping_items.
func TestMCPShoppingPast(t *testing.T) {
	s := newShop(t, "mcppast")
	t.Setenv("MCP_RIGHTS", allRights)
	e := s.env
	_, tok, _ := e.consent(s.o, s.o.Org, "", []string{"shopping"})
	salad := s.recipe("Salad", "Feta — 100 г\nCucumber — 1 шт")
	s.meal(1, "Обед", salad, 1)
	s.meal(2, "Обед", salad, 1)
	s.collect(s.o, 3)
	s.add(s.o, "Bread", "")
	daysLater(t, 3)
	l := e.mustTool(tok, "get_shopping_list", nil)
	passed := objs(l["dishes_passed"])
	if len(objs(l["items"])) != 1 || len(passed) != 2 || passed[0]["leaves_at"] == nil {
		t.Fatalf("dishes_passed: %v", l)
	}
	refs := []map[string]any{}
	for _, x := range passed {
		refs = append(refs, map[string]any{"id": x["id"], "version": x["version"]})
	}
	if r := e.mustTool(tok, "remove_shopping_items", map[string]any{"items": refs}); len(r["removed"].([]any)) != 2 {
		t.Errorf("убрали: %v", r)
	}
	if l = e.mustTool(tok, "get_shopping_list", nil); len(objs(l["dishes_passed"])) != 0 {
		t.Errorf("после remove: %v", l)
	}
}

// mustTool — инструмент, который должен получиться.
func (e *env) mustTool(token, name string, args map[string]any) map[string]any {
	e.t.Helper()
	m, c := e.toolJSON(token, name, args)
	if c != "" {
		e.t.Fatalf("%s %v: %s", name, args, c)
	}
	return m
}

// mcpTools — описания инструментов одной строкой.
func (e *env) mcpTools(token string) (string, int) {
	e.t.Helper()
	_, m, _ := e.mcpCall(token, "tools/list", map[string]any{})
	res, _ := m["result"].(map[string]any)
	list, _ := res["tools"].([]any)
	return fmt.Sprint(list), len(list)
}
