package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/models"
)

// Задача 12 автоплана, WP-31: план недели, «Кухня» и запас через ИИ-приложение (PRD 9). Права: «Кухня» (kitchen) —
// план, правила, запас; без неё инструментов не видно и вызов — no_access. Утверждение — два шага и в список покупок
// не пишет; причины — коды, без имён людей; номера людей — только с правом, которое людей показывает.

type mcpWP struct {
	*wp
	tok  string // «Кухня»
	all  string // все права
	shop string // только покупки
}

var planTools = []string{"get_week_plan", "build_week_plan", "edit_week_plan", "approve_week_plan", "get_kitchen_rules",
	"set_kitchen_rules", "get_stock", "add_to_stock", "update_stock_item"}

func newMCPWP(t *testing.T, tag string) *mcpWP {
	t.Setenv("MCP_RIGHTS", allRights)
	s := &mcpWP{wp: newWP(t, tag, true)}
	_, s.tok, _ = s.consent(s.o, s.o.Org, "", []string{"kitchen"})
	_, s.all, _ = s.consentVia(chatgptRedirect, s.o, s.o.Org, "", []string{"kitchen", "tasks", "shopping", "team"})
	_, s.shop, _ = s.consentVia(grokRedirect, s.o, s.o.Org, "", []string{"shopping"})
	// Имена, которых в ответах о плане быть не должно.
	s.db.Model(&models.Membership{}).Where("organization_id = ? AND user_id = ?", s.o.Org, s.h.UserID).Update("display_name", "Лусия Помощница")
	s.db.Model(&models.User{}).Where("id = ?", s.o.UserID).Update("name", "Таня Владелица")
	return s
}

func (s *mcpWP) call(tok, name string, args map[string]any) map[string]any {
	s.t.Helper()
	m := s.named(tok, name, args)
	s.noNames(name, m)
	return m
}

// named — вызов инструмента, где имена людей уместны (задачи дня с правом «Задачи»).
func (s *mcpWP) named(tok, name string, args map[string]any) map[string]any {
	s.t.Helper()
	m, c := s.toolJSON(tok, name, args)
	if c != "" {
		s.t.Fatalf("%s %v: %s", name, args, c)
	}
	return m
}

func (s *mcpWP) fails(tok, want, name string, args map[string]any) map[string]any {
	s.t.Helper()
	txt, isErr := s.tool(tok, name, args)
	if !isErr || code(txt) != want {
		s.t.Fatalf("%s %v: %s, ждали %s", name, args, txt, want)
	}
	m := map[string]any{}
	_ = json.Unmarshal([]byte(txt), &m)
	return m
}

// noNames — WP-31: в ответе нет имён людей.
func (s *mcpWP) noNames(name string, m map[string]any) {
	s.t.Helper()
	if b := str(m); strings.Contains(b, "Лусия") || strings.Contains(b, "Таня") || strings.Contains(b, "@test.local") {
		s.t.Fatalf("%s: имя человека в ответе: %s", name, b)
	}
}

// confirmWith — первый шаг просит подтверждение, второй с кодом делает.
func (s *mcpWP) confirmWith(tok, name string, args map[string]any) (first, second map[string]any) {
	s.t.Helper()
	first = s.call(tok, name, args)
	if first["status"] != "needs_confirmation" || first["confirm_token"] == nil {
		s.t.Fatalf("%s: ждали needs_confirmation: %v", name, first)
	}
	b := map[string]any{"confirm_token": first["confirm_token"]}
	for k, v := range args {
		b[k] = v
	}
	return first, s.call(tok, name, b)
}

func (s *mcpWP) shoppingRows() int64 {
	var n, d int64
	s.db.Model(&models.ShoppingListItem{}).Where("organization_id = ?", s.o.Org).Count(&n)
	s.db.Model(&models.ShoppingMenuDish{}).Where("organization_id = ?", s.o.Org).Count(&d)
	return n + d
}

// WP-31: права, сборка, правка, утверждение в два шага без записи в покупки, причины без имён.
func TestMCPWeekPlan(t *testing.T) {
	s := newMCPWP(t, "mcp-wp")

	// Права: «Кухня» видит инструменты плана, «Покупки» — нет и получает понятный отказ.
	have, shop := s.toolNames(s.tok), s.toolNames(s.shop)
	for _, n := range planTools {
		if !have[n] {
			t.Errorf("с «Кухней» нет %s", n)
		}
		if shop[n] {
			t.Errorf("с «Покупками» виден %s", n)
		}
	}
	s.fails(s.shop, "no_access", "get_week_plan", map[string]any{"week": "2026-11-16"})
	s.fails(s.shop, "no_access", "approve_week_plan", map[string]any{"plan_id": 1, "version": 1})

	if r := s.call(s.tok, "get_kitchen_rules", nil); r["autoplan"] != true || r["budget_min"] == nil {
		t.Fatalf("правила: %v", r)
	}
	if r := s.call(s.tok, "get_week_plan", map[string]any{"week": "2026-11-16"}); r["draft"] != nil || r["approved"] != nil || r["week"] != "2026-11-16" {
		t.Fatalf("плана ещё нет: %v", r)
	}
	// Дни дальше 48 часов ждут план: в меню — waiting_plan у еды без блюд (сейчас пн 07:00, 18-е ближе 48 часов).
	waiting := []string{}
	for _, m := range objs(s.call(s.tok, "get_menu", map[string]any{"from": "2026-11-16", "days": 7})["meals"]) {
		if m["waiting_plan"] == true {
			waiting = append(waiting, fmt.Sprint(m["date"]))
		}
	}
	if len(waiting) == 0 || waiting[0] != "2026-11-19" {
		t.Errorf("ждут план в меню: %v", waiting)
	}

	// MCP-04: со всеми правами — 60 инструментов (+5 готовок и запаса «еды без лишнего», +3 — посуда и get_guide).
	if n := s.toolNames(s.all); len(n) != 60 {
		t.Errorf("MCP-04: инструментов %d: %v", len(n), n)
	}
	// «Взять из меню»: дни, которые ждут план, названы.
	mp := s.call(s.all, "get_menu_products", map[string]any{"days": 7})
	wp := []string{}
	for _, d := range objs(mp["days"]) {
		if d["waiting_plan"] == true {
			wp = append(wp, fmt.Sprint(d["date"]))
		}
	}
	if len(wp) == 0 || wp[0] != "2026-11-19" {
		t.Errorf("get_menu_products: ждут план %v", wp)
	}
	if r := s.addMenu(s.all, map[string]any{"days": 7, "request_id": "wp31-menu"}); fmt.Sprint(r["waiting_plan"]) != "[2026-11-19 2026-11-20 2026-11-21 2026-11-22]" {
		t.Errorf("add_menu_to_shopping: %v", r)
	}

	// Сборка: черновик; номеров и имён людей нет (право «Кухня» людей не показывает).
	before := s.shoppingRows()
	d := s.call(s.tok, "build_week_plan", map[string]any{"week": "2026-11-16", "version": 0})
	p, _ := d["plan"].(map[string]any)
	if p == nil || p["state"] != "draft" || len(objs(p["slots"])) == 0 {
		t.Fatalf("черновик: %v", d)
	}
	if strings.Contains(str(d), "person_id") {
		t.Errorf("номер человека без права «Задачи»: %s", str(d))
	}
	// Все права: номер человека есть (как в list_people), имени нет.
	if r := s.call(s.all, "get_week_plan", map[string]any{"week": "2026-11-16"}); !strings.Contains(str(r), "person_id") {
		t.Errorf("со всеми правами нет person_id: %s", str(r))
	}
	// Старая версия — понятный отказ с текущей.
	if r := s.fails(s.tok, "version_conflict", "build_week_plan", map[string]any{"week": "2026-11-16", "version": 9}); str(r["details"]) == "null" {
		t.Errorf("409 без версии: %v", r)
	}
	s.fails(s.tok, "bad_week", "get_week_plan", map[string]any{"week": "2027-05-03"})
	s.fails(s.tok, "bad_input", "get_week_plan", map[string]any{"week": "16.11.2026"})

	// Правка: слот в заведённом дне — блюдо дня меняется сразу, слот закреплён (WP-63).
	sl18 := slotOf(p, "2026-11-18")
	var other18 uint
	var otherName string
	s.db.Model(&models.Recipe{}).Where("organization_id = ? AND name <> ?", s.o.Org, sl18["recipe_name"]).Order("id").Limit(1).Pluck("id", &other18)
	s.db.Model(&models.Recipe{}).Where("id = ?", other18).Pluck("name", &otherName)
	e0 := s.call(s.tok, "edit_week_plan", map[string]any{"plan_id": p["id"], "version": p["version"], "action": "replace",
		"slot": sl18["key"], "recipe_id": other18})
	ep0, _ := e0["plan"].(map[string]any)
	if ep0 == nil || slotOf(ep0, "2026-11-18")["recipe_name"] != otherName || slotOf(ep0, "2026-11-18")["pinned"] != true {
		t.Fatalf("замена в заведённом дне: %v", e0)
	}
	p = ep0
	sl := slotOf(p, "2026-11-19")
	var other uint
	s.db.Model(&models.Recipe{}).Where("organization_id = ? AND name <> ?", s.o.Org, sl["recipe_name"]).Order("id").Limit(1).Pluck("id", &other)
	s.fails(s.tok, "bad_input", "edit_week_plan", map[string]any{"plan_id": p["id"], "version": p["version"], "action": "burn", "slot": sl["key"]})

	// Утверждение: сначала подтверждение (что будет, что покупки не тронуты), потом — утверждён, список не изменился.
	first, second := s.confirmWith(s.tok, "approve_week_plan", map[string]any{"plan_id": p["id"], "version": p["version"]})
	if first["shopping_list"] == nil || first["will_approve"] == nil {
		t.Errorf("подтверждение утверждения: %v", first)
	}
	if a, _ := second["plan"].(map[string]any); a["state"] != "approved" || second["shopping_list"] == nil {
		t.Fatalf("утверждён: %v", second)
	}
	// MCP-66: после утверждения — предложить, но не добавлять без «да» (решение владелицы 21.12.2026).
	if !strings.Contains(fmt.Sprint(second["shopping_list"]), "never add them without the user's yes") {
		t.Errorf("подсказка про покупки: %v", second["shopping_list"])
	}
	if after := s.shoppingRows(); after != before {
		t.Errorf("WP-31: утверждение написало в покупки: %d → %d", before, after)
	}
	// Утверждённый второй раз не утверждают, и код второй раз не годится.
	s.fails(s.tok, "bad_state", "approve_week_plan", map[string]any{"plan_id": p["id"], "version": p["version"],
		"confirm_token": first["confirm_token"]})

	// Меню после утверждения: блюдо с источником; замена в дне закрепляет слот и ответ называет это.
	var dinner map[string]any
	for _, m := range objs(s.call(s.tok, "get_menu", map[string]any{"from": "2026-11-19", "days": 1})["meals"]) {
		if m["meal"] == "Ужин" {
			dinner = m
		}
	}
	dish := objs(dinner["dishes"])
	if len(dish) != 1 || dish[0]["source"] != "cook" {
		t.Fatalf("блюдо из плана: %v", dinner)
	}
	sw := s.call(s.tok, "swap_dish", map[string]any{"task_id": dinner["task_id"], "version": dinner["version"],
		"from_recipe_id": dish[0]["recipe_id"], "to_recipe_id": other})
	if wp, _ := sw["week_plan"].(map[string]any); wp == nil || wp["pinned"] != true {
		t.Errorf("замена не назвала закрепление в плане: %v", sw)
	}
	ap := s.call(s.tok, "get_week_plan", map[string]any{"week": "2026-11-16"})["approved"].(map[string]any)
	if got := slotOf(ap, "2026-11-19"); got["pinned"] != true || got["recipe_id"] != float64(other) {
		t.Errorf("слот после замены в дне: %v", got)
	}

	// get_day со всеми правами: у ужина блюда с источником, минуты готовки по плану.
	day := s.named(s.all, "get_day", map[string]any{"date": "2026-11-19"})
	for _, x := range objs(day["tasks"]) {
		if x["title"] == "Ужин" && (len(objs(x["dishes"])) != 1 || objs(x["dishes"])[0]["source"] != "cook") {
			t.Errorf("get_day: ужин %v", x)
		}
	}
	if _, ok := day["cooking_minutes"]; !ok {
		t.Errorf("get_day без минут готовки: %v", day)
	}
	// 6.6: убрать ужин на день в неделе утверждённого плана — предупреждение плана; после слот уходит из плана сам.
	first, _ = s.confirmWith(s.all, "skip_routine_day", map[string]any{"routine_id": s.routine, "date": "2026-11-20"})
	if !strings.Contains(str(first["warnings"]), "week_plan_slot") {
		t.Errorf("skip_routine_day без предупреждения плана: %v", first)
	}
	ap = s.call(s.tok, "get_week_plan", map[string]any{"week": "2026-11-16"})["approved"].(map[string]any)
	if ap["needs_rebuild"] != false || slotOf(ap, "2026-11-20") != nil {
		t.Errorf("после «убрать»: %v, слот %v", ap["rebuild"], slotOf(ap, "2026-11-20"))
	}

	// Пересборка утверждённой недели — сначала подтверждение.
	s.confirmWith(s.tok, "build_week_plan", map[string]any{"week": "2026-11-16", "version": ap["version"]})

	// Следующая неделя: дней нет — правка в плане; утверждённый план правят только с подтверждением.
	n := s.call(s.tok, "build_week_plan", map[string]any{"week": "2026-11-23", "version": 0})["plan"].(map[string]any)
	nsl := slotOf(n, "2026-11-25")
	to := other
	if nsl["recipe_id"] == float64(other) {
		s.db.Model(&models.Recipe{}).Where("organization_id = ? AND id <> ?", s.o.Org, other).Order("id").Limit(1).Pluck("id", &to)
	}
	e := s.call(s.tok, "edit_week_plan", map[string]any{"plan_id": n["id"], "version": n["version"], "action": "replace", "slot": nsl["key"], "recipe_id": to})
	ep := e["plan"].(map[string]any)
	if got := slotOf(ep, "2026-11-25"); got["recipe_id"] != float64(to) || got["pinned"] != true {
		t.Errorf("замена в черновике: %v", got)
	}
	_, na := s.confirmWith(s.tok, "approve_week_plan", map[string]any{"plan_id": ep["id"], "version": ep["version"]})
	nap := na["plan"].(map[string]any)
	s.confirmWith(s.tok, "edit_week_plan", map[string]any{"plan_id": nap["id"], "version": nap["version"], "action": "unpin", "slot": nsl["key"]})
	if after := s.shoppingRows(); after != before {
		t.Errorf("WP-31: план написал в покупки: %d → %d", before, after)
	}
	// Удаление рецепта из плана: подтверждение называет дни плана и пакеты, которые останутся.
	s.call(s.tok, "add_to_stock", map[string]any{"recipe_id": to, "servings": 1, "place": "fridge"})
	rec := s.call(s.tok, "get_recipe", map[string]any{"id": to})
	del := s.call(s.tok, "delete_recipe", map[string]any{"id": to, "version": rec["version"]})
	if del["status"] != "needs_confirmation" || len(anys(del["in_week_plans"])) == 0 || del["packs_kept"] != 1.0 {
		t.Errorf("delete_recipe: %v", del)
	}
}

// 6.6, С5 через ИИ: день заготовки не убирают skip_routine_day; «Не делать» в неделе плана готовки не отменяет —
// предупреждение и вопрос владелице; ответ prep_move — через edit_week_plan с подтверждением.
func TestMCPWeekPlanPrep(t *testing.T) {
	t.Setenv("MCP_RIGHTS", allRights)
	s := &wp{twice: newTwice(t, "mcp-wp-prep")}
	withNow(t, "2026-11-19T07:00:00Z") // четверг
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true})
	stew := s.recipe("Рагу", "Говядина — 200 г")
	chicken := s.recipe("Курица", "Курица — 150 г")
	rid := s.prepRoutine(7) // воскресенье — выходной помощницы
	sun := s.prepID("2026-11-22")
	tue := s.mealAt(5, "Ужин вт", "18:30", chicken, 2)
	if r := s.addCook(s.o, sun, map[string]any{"recipe_id": stew, "packs": 2, "pack_servings": 0.5, "eat_task_ids": []uint{tue.ID}}); r["_code"] != 200 {
		t.Fatalf("рагу: %v", r)
	}
	plan := s.approve(s.build("2026-11-16", 0))
	x := &mcpWP{wp: s}
	_, x.all, _ = s.consent(s.o, s.o.Org, "", []string{"kitchen", "tasks"})
	live := func() (n int64) {
		s.db.Model(&models.Cook{}).Where("organization_id = ? AND prep AND state = ?", s.o.Org, models.CookPlanned).Count(&n)
		return n
	}

	// get_day: день заготовки с готовками.
	for _, tk := range objs(x.named(x.all, "get_day", map[string]any{"date": "2026-11-22"})["tasks"]) {
		if tk["kind"] == "prep" || tk["prep"] != nil {
			pv := tk["prep"].(map[string]any)
			if pv["cookings"] != 1.0 || objs(pv["cooks"])[0]["recipe"] != "Рагу" || objs(pv["cooks"])[0]["packs_to_stock"] != 2.0 {
				t.Errorf("день заготовки в get_day: %v", tk)
			}
		}
	}
	x.fails(x.all, "is_prep_day", "skip_routine_day", map[string]any{"routine_id": rid, "date": "2026-11-22"})
	first, _ := x.confirmWith(x.all, "decide_day_off", map[string]any{"routine_id": rid, "date": "2026-11-22", "action": "skip"})
	if w := str(first["warnings"]); !strings.Contains(w, "week_plan_prep_missed") || strings.Contains(w, "cooked_for_two_times") {
		t.Errorf("«Не делать» дню заготовки: %v", first)
	}
	if live() != 1 {
		t.Fatal("«Не делать» через ИИ отменило готовку")
	}
	ap := x.call(x.all, "get_week_plan", map[string]any{"week": "2026-11-16"})["approved"].(map[string]any)
	if len(objs(ap["pending"])) != 1 {
		t.Fatalf("вопрос владелице: %v", ap["pending"])
	}
	// Ответ на вопрос через id черновика той же недели — всё равно правка утверждённого: с подтверждением.
	_, draft := x.confirmWith(x.all, "build_week_plan", map[string]any{"week": "2026-11-16", "version": ap["version"]})
	dp := draft["plan"].(map[string]any)
	if r := x.call(x.all, "edit_week_plan", map[string]any{"plan_id": dp["id"], "version": dp["version"], "action": "prep_rebuild",
		"routine_id": rid, "date": "2026-11-22"}); r["status"] != "needs_confirmation" {
		t.Fatalf("prep_rebuild через черновик без подтверждения: %v", r)
	}
	x.confirmWith(x.all, "edit_week_plan", map[string]any{"plan_id": plan["id"], "version": ap["version"], "action": "prep_move",
		"routine_id": rid, "date": "2026-11-22"})
	if got := s.cooksOf(s.o, s.prepID("2026-11-23")); !strings.HasPrefix(got, "Рагу 3 planned") {
		t.Errorf("перенесли: %s", got)
	}
}

// WP-31: «Кухня» через ИИ: правила 6.7, неверное — отказ, выключить автоплан — с подтверждением.
func TestMCPKitchenRules(t *testing.T) {
	s := newMCPWP(t, "mcp-rules")
	r := s.call(s.tok, "set_kitchen_rules", map[string]any{"budget_min": 90, "fresh_dinners": 5})
	if r["budget_min"] != 90.0 || r["fresh_dinners"] != 5.0 || r["autoplan"] != true {
		t.Fatalf("правила: %v", r)
	}
	s.fails(s.tok, "bad_rules", "set_kitchen_rules", map[string]any{"budget_min": 5})
	s.fails(s.tok, "bad_input", "set_kitchen_rules", map[string]any{"build_at": "25:00"})
	_, off := s.confirmWith(s.tok, "set_kitchen_rules", map[string]any{"autoplan": false})
	if off["autoplan"] != false || off["budget_min"] != 90.0 {
		t.Errorf("автоплан выключен: %v", off)
	}
	s.fails(s.tok, "autoplan_off", "build_week_plan", map[string]any{"week": "2026-11-23", "version": 0})
	s.fails(s.shop, "no_access", "set_kitchen_rules", map[string]any{"budget_min": 90})
}

// WP-31: запас через ИИ: положить пакет, посмотреть, отдать в еду, «Съели», «Выбросили».
func TestMCPStock(t *testing.T) {
	s := newMCPWP(t, "mcp-stock")
	if r := s.call(s.tok, "get_stock", nil); len(objs(r["packs"])) != 0 {
		t.Fatalf("запас пуст: %v", r)
	}
	p := s.call(s.tok, "add_to_stock", map[string]any{"label": "Пельмени", "servings": 2, "place": "freezer"})
	if p["label"] != "Пельмени" || p["place"] != "freezer" || p["best_before"] == "" || p["servings"] != 2.0 {
		t.Fatalf("пакет: %v", p)
	}
	var soup uint
	s.db.Model(&models.Recipe{}).Where("organization_id = ? AND name = ?", s.o.Org, "Суп").Pluck("id", &soup)
	s.fails(s.tok, "freezer_not_ok", "add_to_stock", map[string]any{"recipe_id": soup, "servings": 1, "place": "freezer"})
	s.fails(s.tok, "bad_input", "add_to_stock", map[string]any{"servings": 1, "place": "freezer"})
	s.fails(s.tok, "bad_input", "add_to_stock", map[string]any{"label": "x", "servings": 0.3, "place": "freezer"})
	f := s.call(s.tok, "add_to_stock", map[string]any{"recipe_id": soup, "servings": 1.5, "place": "fridge"})
	if f["servings"] != 1.5 || f["place"] != "fridge" {
		t.Fatalf("пакет в холодильник: %v", f)
	}
	// Задача 15: покупное в холодильник со сроком с упаковки — правило «до завтра» не действует.
	y := s.call(s.tok, "add_to_stock", map[string]any{"label": "Сырники", "servings": 1, "place": "fridge", "best_before": "2026-11-20"})
	if y["best_before"] != "2026-11-20" || y["recipe_id"] != 0.0 {
		t.Fatalf("покупное со сроком: %v", y)
	}
	s.fails(s.tok, "fridge_too_long", "add_to_stock", map[string]any{"recipe_id": soup, "servings": 1, "place": "fridge", "best_before": "2026-11-20"})
	if l := objs(s.call(s.tok, "get_stock", nil)["packs"]); len(l) != 3 {
		t.Fatalf("в запасе: %v", l)
	}
	// В еду: ужин завтра (день заведён), блюдо пакета — «из запаса».
	var dinner map[string]any
	for _, m := range objs(s.call(s.tok, "get_menu", map[string]any{"from": "2026-11-17", "days": 1})["meals"]) {
		if m["meal"] == "Ужин" {
			dinner = m
		}
	}
	put := s.call(s.tok, "update_stock_item", map[string]any{"id": f["id"], "action": "to_meal", "task_id": dinner["task_id"], "version": dinner["version"]})
	found := false
	for _, d := range objs(put["meal"].(map[string]any)["dishes"]) {
		found = found || d["source"] == "pack"
	}
	if !found {
		t.Errorf("пакет в еде: %v", put)
	}
	s.fails(s.tok, "stale", "update_stock_item", map[string]any{"id": p["id"], "action": "to_meal", "task_id": dinner["task_id"], "version": dinner["version"]})
	if _, r := s.confirmWith(s.tok, "update_stock_item", map[string]any{"id": p["id"], "action": "discarded"}); r["state"] != "discarded" {
		t.Errorf("выбросили: %v", r)
	}
	s.fails(s.tok, "not_found", "update_stock_item", map[string]any{"id": 999999, "action": "eaten"})
	// PL-B25 (CR-09): «осталось» — только дома пачки; «выбросили» и там закрывает пакет как выброшенный.
	s.fails(s.tok, "prep_link_off", "update_stock_item", map[string]any{"id": y["id"], "action": "left", "servings": 0.5})
	t.Cleanup(features.SetPrepLinkHomes(s.o.Org))
	if r := s.call(s.tok, "update_stock_item", map[string]any{"id": y["id"], "action": "left", "servings": 0.5}); r["servings"] != 0.5 {
		t.Errorf("осталось ½: %v", r)
	}
	if _, r := s.confirmWith(s.tok, "update_stock_item", map[string]any{"id": y["id"], "action": "discarded"}); r["state"] != "discarded" {
		t.Errorf("выбросили — как раньше, discarded (PL-B49): %v", r)
	}
	s.fails(s.tok, "bad_input", "update_stock_item", map[string]any{"id": f["id"], "action": "cook"})
	s.fails(s.shop, "no_access", "get_stock", nil)
	// Чужой дом: пакета нет.
	o2 := s.owner("mcp-stock-other")
	_, tok2, _ := s.consent(o2, o2.Org, "", []string{"kitchen"})
	s.fails(tok2, "not_found", "update_stock_item", map[string]any{"id": f["id"], "action": "eaten"})
}

func anys(v any) []any { l, _ := v.([]any); return l }
