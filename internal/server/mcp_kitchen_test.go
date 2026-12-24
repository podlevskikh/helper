package server

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/analytics"
	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/models"
)

// Посуда, «Что нужно», партии и день готовки впрок через ИИ-приложение (docs/заготовки/разработка-24-12: P16, P17-AC29,
// PB-23, PB-24).

// confirm — первый шаг просит подтверждение, второй с кодом делает.
func (s *mcpCooks) confirm(tok, name string, args map[string]any) (first, second map[string]any) {
	s.t.Helper()
	first = s.ok(tok, name, args)
	if first["status"] != "needs_confirmation" || first["confirm_token"] == nil {
		s.t.Fatalf("%s %v: ждали needs_confirmation: %v", name, args, first)
	}
	b := map[string]any{"confirm_token": first["confirm_token"]}
	for k, v := range args {
		b[k] = v
	}
	return first, s.ok(tok, name, b)
}

// failDetails — отказ и его подробности.
func (s *mcpCooks) failDetails(tok, want, name string, args map[string]any) map[string]any {
	s.t.Helper()
	txt, isErr := s.tool(tok, name, args)
	if !isErr || code(txt) != want {
		s.t.Fatalf("%s %v: %s, ждали %s", name, args, txt, want)
	}
	var e struct{ Details map[string]any }
	_ = json.Unmarshal([]byte(txt), &e)
	return e.Details
}

func (s *mcpCooks) stored(id uint) models.Recipe {
	s.t.Helper()
	var r models.Recipe
	if err := s.db.First(&r, id).Error; err != nil {
		s.t.Fatal(err)
	}
	return r
}

// needsBatchMade — всё, что прежний клиент не должен стереть.
func needsBatchMade(r models.Recipe) string {
	return asJSON([]any{r.Needs, r.Batch, r.MadeFrom})
}

// P16-AC2, AC3, AC4, P10-AC7: ответ — как у приложения, пишутся только переданные поля, null — не «снять», чужой дом цел.
func TestMCPKitchenEquipment(t *testing.T) {
	s := newMCPCooks(t, "mcpkit")
	other := s.owner("mcpkit2")
	setKitchen(t, s.db, other.Org, `{"pots":7}`)
	sink := withSink(t)

	r := s.ok(s.tok, "get_kitchen_equipment", nil)
	if r["filled"] != false || r["equipment"].(map[string]any)["oven"] != nil {
		t.Fatalf("пустой дом: %v", r)
	}
	codes := []string{}
	for _, c := range objs(r["codes"]) {
		if c["name"] == "" || c["field"] == "" {
			t.Errorf("вещь без имени или поля: %v", c)
		}
		codes = append(codes, c["code"].(string))
	}
	if !slices.Equal(codes, kitchen.Codes()) {
		t.Errorf("коды: %v", codes)
	}

	r = s.ok(s.tok, "set_kitchen_equipment", map[string]any{"pots": 1, "max_pot_l": 5, "oven": true, "pans": map[string]any{"28": 1}, "items": []string{"scale"}})
	if r["filled"] != true || r["recheck"] == nil || r["hidden"] == nil {
		t.Errorf("ответ: %v", r)
	}
	if e, ok := sink.find("kitchen_ware_saved", byHome(s.o.Org)); !ok || e.Props["from"] != "mcp" {
		t.Errorf("событие: %v %v", ok, e.Props)
	}
	// Прочее цело; null от ИИ ничего не снимает.
	s.ok(s.tok, "set_kitchen_equipment", map[string]any{"trays": 2, "oven": nil, "items": nil, "pans": map[string]any{"24": 1, "28": nil}})
	s.kitchenIs("частичная правка", s.o, map[string]any{"filled": true, "ask": false, "pots": 1, "max_pot_l": 5, "oven": true, "trays": 2,
		"pans": map[string]any{"24": 1, "28": 1, "32": nil}, "items": []string{"scale"}})
	s.ok(s.tok, "set_kitchen_equipment", map[string]any{"clear": []string{"oven"}})
	s.kitchenIs("снять ответ", s.o, map[string]any{"oven": nil, "pots": 1})

	app, ai := s.must("GET", kitchenPath, nil), s.ok(s.tok, "get_kitchen_equipment", nil)
	delete(app, "_code")
	delete(ai, "codes")
	if asJSON(app) != asJSON(ai) {
		t.Errorf("приложение: %s\nMCP: %s", asJSON(app), asJSON(ai))
	}

	d := s.failDetails(s.tok, "bad_equipment", "set_kitchen_equipment", map[string]any{"pots": 2, "items": []string{"spaceship"}})
	if d["field"] == nil || !strings.Contains(asJSON(d["codes"]), "waffle_maker") {
		t.Errorf("неизвестная вещь: %v", d)
	}
	for name, args := range map[string]map[string]any{"ничего": {}, "только null": {"oven": nil}, "чужое поле": {"clear": []string{"filled_at"}},
		"и так и так": {"pots": 1, "clear": []string{"pots"}}} {
		if _, c := s.toolJSON(s.tok, "set_kitchen_equipment", args); c != "bad_input" {
			t.Errorf("%s: %q", name, c)
		}
	}
	// Без права «Рецепты и меню» посуды не видно и не поменять.
	have := s.toolNames(s.shop)
	for _, n := range []string{"get_kitchen_equipment", "set_kitchen_equipment", "update_prep"} {
		if have[n] {
			t.Errorf("«Покупкам» виден %s", n)
		}
		s.fail(s.shop, "no_access", n, map[string]any{"pots": 9})
	}
	s.kitchenIs("после отказов", s.o, map[string]any{"pots": 1})
	s.kitchenIs("чужой дом", other, map[string]any{"pots": 7})
}

// Подключение только к рецептам: правит метки, посуду не видит и не меняет.
func TestMCPKitchenRecipesOnly(t *testing.T) {
	s := newMCPCooks(t, "mcpkitrec")
	t.Setenv("MCP_RIGHTS", "")
	_, legacy, _ := s.consentVia(grokRedirect, s.o, s.o.Org, "recipes offline_access", nil)
	t.Setenv("MCP_RIGHTS", allRights)
	for _, n := range []string{"get_kitchen_equipment", "set_kitchen_equipment", "get_prep", "update_prep"} {
		s.fail(legacy, "no_access", n, map[string]any{"pots": 9})
	}
	s.kitchenIs("посуда", s.o, map[string]any{"filled": false, "pots": nil})
	id := s.recipe("Вафли", "Мука — 100 г")
	if r := s.ok(legacy, "update_recipe", map[string]any{"id": id, "needs": [][]string{{"waffle_maker"}}}); asJSON(r["needs"]) != `[["waffle_maker"]]` {
		t.Errorf("метки: %v", r["needs"])
	}
	if r := s.ok(legacy, "get_guide", nil); len(objs(r["topics"])) != 9 {
		t.Errorf("темы: %v", r)
	}
}

// Правка посуды через MCP перебирает черновик недели, как и в приложении; утверждённое не трогает.
func TestMCPKitchenDraftSwap(t *testing.T) {
	t.Setenv("MCP_RIGHTS", allRights)
	h := newWareHome(t, "mcpkitswap", waffle, true)
	s := &mcpCooks{twice: h.twice}
	_, s.tok, _ = s.consent(s.o, s.o.Org, "", []string{"kitchen"})
	h.only(h.waffles)
	h.build(wareNext, 0)
	names := func() (n int) {
		for _, sl := range objs(s.ok(s.tok, "get_week_plan", map[string]any{"week": wareNext})["draft"].(map[string]any)["slots"]) {
			if sl["recipe_name"] == "Вафли" {
				n++
			}
		}
		return n
	}
	if names() == 0 {
		t.Fatal("вафель в черновике нет — проверять нечего")
	}
	s.db.Model(&models.Recipe{}).Where("id = ?", h.shakshuka).Update("is_active", true)
	r := s.ok(s.tok, "set_kitchen_equipment", map[string]any{"items": []string{"mixer"}})
	if asJSON(r["hidden"]) != `{"after":1,"before":0}` {
		t.Errorf("hidden: %v", r["hidden"])
	}
	if n := names(); n != 0 {
		t.Errorf("вафли остались в %d местах черновика", n)
	}
}

// Нет посуды ни для одного рецепта: причина в плане, событие одно, отметка в меню.
func TestMCPNoKitchenMatch(t *testing.T) {
	t.Setenv("MCP_RIGHTS", allRights)
	h := newWareHome(t, "mcpnomatch", noWaffle, true)
	s := &mcpCooks{twice: h.twice}
	_, s.tok, _ = s.consent(s.o, s.o.Org, "", []string{"kitchen"})
	h.only(h.waffles)
	s.ok(s.tok, "build_week_plan", map[string]any{"week": wareNext, "version": 0})
	p := s.ok(s.tok, "get_week_plan", map[string]any{"week": wareNext})["draft"].(map[string]any)
	if !strings.Contains(asJSON(p["slots"]), "no_kitchen_match") {
		t.Errorf("причины нет: %v", p["slots"])
	}
	if _, ok := p["preps"].([]any); !ok {
		t.Errorf("preps: %v", p["preps"])
	}
	var n int64
	s.db.Model(&models.AppEvent{}).Where("organization_id = ? AND name = 'slot_empty_ware'", s.o.Org).Count(&n)
	if n != 1 {
		t.Errorf("событий slot_empty_ware: %d", n)
	}
	// Поставить руками можно: блюдо встаёт, а ответ говорит, чего нет.
	slot := objs(p["slots"])[0]["key"]
	r := s.ok(s.tok, "edit_week_plan", map[string]any{"plan_id": p["id"], "version": p["version"], "action": "replace", "slot": slot, "recipe_id": h.waffles})
	if asJSON(r["missing"]) != `[["waffle_maker"]]` {
		t.Errorf("missing после замены: %v", r["missing"])
	}
}

// Без автоплана: пустое место дня, замена блюда и меню руками.
func TestMCPMenuMissing(t *testing.T) {
	t.Setenv("MCP_RIGHTS", allRights)
	h := newWareHome(t, "mcpmissing", noWaffle, false)
	s := &mcpCooks{twice: h.twice}
	_, s.tok, _ = s.consent(s.o, s.o.Org, "", []string{"kitchen"})
	_, s.all, _ = s.consentVia(chatgptRedirect, s.o, s.o.Org, "", []string{"kitchen", "tasks"})
	h.only(h.waffles)
	h.clearDays()
	meal := func() map[string]any {
		return objs(s.ok(s.tok, "get_menu", map[string]any{"from": "2026-11-18", "days": 1})["meals"])[0]
	}
	m := meal()
	if m["empty_reason"] != "no_kitchen_match" {
		t.Fatalf("пустая еда: %v", m)
	}
	if d := s.ok(s.all, "get_day", map[string]any{"date": "2026-11-18"}); !strings.Contains(asJSON(d["tasks"]), `"empty_reason":"no_kitchen_match"`) {
		t.Errorf("get_day: %v", d["tasks"])
	}
	id := uint(m["task_id"].(float64))
	r := objs(s.ok(s.tok, "set_menu", map[string]any{"meals": []map[string]any{{"task_id": id, "version": m["version"], "recipe_ids": []uint{h.shakshuka}}}})["meals"])[0]
	if r["status"] != "done" || r["missing"] != nil {
		t.Errorf("шакшука: %v", r)
	}
	s.db.Model(&models.Recipe{}).Where("id = ?", h.shakshuka).Update("is_active", true)
	w := s.ok(s.tok, "swap_dish", map[string]any{"task_id": id, "version": meal()["version"], "from_recipe_id": h.shakshuka, "to_recipe_id": h.waffles})
	if d := objs(w["dishes"]); len(d) != 1 || asJSON(d[0]["missing"]) != `[["waffle_maker"]]` {
		t.Errorf("вафли после замены: %v", w)
	}
	s.ok(s.tok, "set_menu", map[string]any{"meals": []map[string]any{{"task_id": id, "version": meal()["version"], "recipe_ids": []uint{h.shakshuka}}}})
	r = objs(s.ok(s.tok, "set_menu", map[string]any{"meals": []map[string]any{{"task_id": id, "version": meal()["version"], "recipe_ids": []uint{h.waffles}}}})["meals"])[0]
	if asJSON(r["missing"]) != fmt.Sprintf(`{"%d":[["waffle_maker"]]}`, h.waffles) {
		t.Errorf("вафли руками: %v", r)
	}
}

// «Что нужно», партия и основа: запись, снятие, прежние клиенты, события, поиск, чужие рецепты.
func TestMCPRecipeWare(t *testing.T) {
	s := newMCPCooks(t, "mcpware")
	s.putKitchen(k5()) // мясорубка и весы есть, остальной «Техники» нет
	sink := withSink(t)
	event := func(n int, kind string, count int) {
		t.Helper()
		got := sink.count("recipe_needs_set", byHome(s.o.Org))
		e, _ := sink.find("recipe_needs_set", func(e analytics.Event) bool { return e.HomeID == s.o.Org })
		if got != n || n > 0 && (e.Props["kind"] != kind || e.Props["from"] != "mcp" || fmt.Sprint(e.Props["count"]) != fmt.Sprint(count)) {
			t.Errorf("события recipe_needs_set: %d %v, ждали %d %s %d", got, e.Props, n, kind, count)
		}
	}
	base := s.recipe("Соус", "Лопатка — 150 г\nТоматы — 200 г")
	pasta := s.recipe("Паста", "Макароны — 80 г\nЛопатка — 150 г\nТоматы — 200 г")
	waffles := s.recipe("Вафли", "Мука — 100 г")
	plain := s.recipe("Каша", "Овсянка — 50 г")

	var batch map[string]any
	_ = json.Unmarshal([]byte(prepSauceBatch), &batch)
	if r := s.ok(s.tok, "update_recipe", map[string]any{"id": base, "batch": batch, "needs": [][]string{{"meat_grinder", "food_processor"}}}); r["batch"].(map[string]any)["default"] != 12.0 || asJSON(r["missing"]) != "[]" {
		t.Errorf("партия: %v", r)
	}
	event(1, "some", 1)
	made := map[string]any{"base_recipe_id": base, "servings": 1, "replaces": []string{"Лопатка", "Томаты"}, "active_min": 10, "steps": "Сварить пасту, разогреть соус."}
	r := s.ok(s.tok, "update_recipe", map[string]any{"id": pasta, "made_from": made, "needs": [][]string{}})
	if b, _ := r["base_recipe"].(map[string]any); b == nil || b["id"] != float64(base) || asJSON(r["needs"]) != "[]" {
		t.Errorf("из основы: %v", r)
	}
	event(2, "none", 1)
	if r := s.ok(s.tok, "get_recipe", map[string]any{"id": base}); len(objs(r["used_in"])) != 1 {
		t.Errorf("used_in: %v", r["used_in"])
	}

	// Прежний клиент: новых полей не знает или шлёт null — всё цело, события нет.
	was := needsBatchMade(s.stored(base)) + needsBatchMade(s.stored(pasta))
	s.ok(s.tok, "update_recipe", map[string]any{"id": base, "kcal": 300})
	s.ok(s.tok, "update_recipe", map[string]any{"id": pasta, "kcal": 500, "needs": nil, "batch": nil, "made_from": nil})
	s.ok(s.tok, "update_recipes", map[string]any{"recipes": []map[string]any{{"id": base, "active_min": 40}, {"id": pasta, "active_min": 15}}})
	if now := needsBatchMade(s.stored(base)) + needsBatchMade(s.stored(pasta)); now != was {
		t.Errorf("было %s, стало %s", was, now)
	}
	s.ok(s.tok, "update_recipe", map[string]any{"id": base, "needs": [][]string{{"meat_grinder", "food_processor"}}}) // то же самое
	event(2, "none", 1)

	// P17-AC29: метки сразу многим — меняются только метки, событие одно.
	before := s.stored(waffles)
	s.ok(s.tok, "update_recipes", map[string]any{"recipes": []map[string]any{{"id": waffles, "needs": [][]string{{"waffle_maker"}}}, {"id": plain, "needs": [][]string{}}}})
	event(3, "some", 2)
	after := s.stored(waffles)
	if asJSON(after.Needs) != `[["waffle_maker"]]` {
		t.Errorf("метки: %v", after.Needs)
	}
	after.Needs, after.UpdatedAt, after.UpdatedByID, after.UpdatedByName = before.Needs, before.UpdatedAt, before.UpdatedByID, before.UpdatedByName // кто и когда — не данные рецепта
	if asJSON(before) != asJSON(after) {
		t.Errorf("изменились не только метки:\n%s\n%s", asJSON(before), asJSON(after))
	}

	find := func(args map[string]any) []map[string]any {
		t.Helper()
		txt, isErr := s.tool(s.tok, "find_recipes", args)
		var list []any
		if err := json.Unmarshal([]byte(txt), &list); isErr || err != nil {
			t.Fatalf("find_recipes %v: %s", args, txt)
		}
		return objs(list)
	}
	names := func(args map[string]any) string {
		out := []string{}
		for _, x := range find(args) {
			out = append(out, x["name"].(string))
		}
		slices.Sort(out)
		return strings.Join(out, ",")
	}
	s.recipe("Новый", "Рис — 50 г")
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"needs": "waffle_maker"}, "Вафли"}, {map[string]any{"needs": "food_processor"}, "Соус"}, {map[string]any{"needs": "blender"}, ""},
		{map[string]any{"needs_unchecked": true}, "Новый"}, {map[string]any{"missing_in_kitchen": true}, "Вафли"},
		{map[string]any{"missing_in_kitchen": false}, "Каша,Новый,Паста,Соус"},
		{map[string]any{"missing_in_kitchen": false, "uses": "Томаты"}, "Паста,Соус"},
	} {
		if got := names(c.args); got != c.want {
			t.Errorf("find_recipes %v: %q, ждали %q", c.args, got, c.want)
		}
	}
	for _, x := range find(nil) {
		switch x["name"] {
		case "Вафли":
			if asJSON(x["missing"]) != `[["waffle_maker"]]` {
				t.Errorf("вафли: %v", x)
			}
		case "Соус":
			if x["batch_kind"] != "base" {
				t.Errorf("соус: %v", x)
			}
		case "Паста":
			if x["made_from_recipe_id"] != float64(base) {
				t.Errorf("паста: %v", x)
			}
		case "Новый":
			if v, ok := x["needs"]; !ok || v != nil {
				t.Errorf("не проверен: %v", x)
			}
		}
	}

	// Отказы: ничего не меняют и говорят, что не так.
	if d := s.failDetails(s.tok, "bad_needs", "find_recipes", map[string]any{"needs": "spaceship"}); d["codes"] == nil {
		t.Errorf("поиск: %v", d)
	}
	if d := s.failDetails(s.tok, "bad_needs", "update_recipe", map[string]any{"id": plain, "needs": [][]string{{"spaceship"}}}); d["codes"] == nil || d["field"] == nil {
		t.Errorf("метка: %v", d)
	}
	if d := s.failDetails(s.tok, "bad_batch", "update_recipe", map[string]any{"id": plain, "batch": map[string]any{"kind": "base"}}); d["field"] != "default" {
		t.Errorf("партия: %v", d)
	}
	if d := s.failDetails(s.tok, "bad_made_from", "update_recipe", map[string]any{"id": plain, "made_from": made}); d["field"] == nil {
		t.Errorf("основа с чужими продуктами: %v", d)
	}
	s.fail(s.tok, "bad_input", "update_recipe", map[string]any{"id": plain, "needs": [][]string{}, "clear_needs": true})
	other := s.owner("mcpware2")
	foreign := s.env.recipe(other, "Чужой", s.dishType(other, "Обед"))
	s.fail(s.tok, "not_found", "update_recipe", map[string]any{"id": foreign, "needs": [][]string{}})
	event(3, "some", 2)

	// Снять — clear_*.
	s.ok(s.tok, "update_recipe", map[string]any{"id": pasta, "clear_made_from": true, "clear_needs": true})
	s.ok(s.tok, "update_recipe", map[string]any{"id": base, "clear_batch": true})
	if p, b := s.stored(pasta), s.stored(base); p.Needs != nil || p.MadeFrom != nil || b.Batch != nil || b.Needs == nil {
		t.Errorf("снять: %s %s", needsBatchMade(p), needsBatchMade(b))
	}
	event(3, "some", 2)

	// Импорт: строка Needs — событие, посуды нет — счётчик, замена без строки метки не трогает.
	s.dishType(s.o, "Обед")
	text := func(name, needs string) string {
		return "## " + name + "\nType: Обед\n" + needs + "\n\nIngredients:\nМука — 100 г\n\nHow to cook:\n1. Печь.\n\n"
	}
	two := text("Вафли сырные", "Needs: waffle maker") + text("Оладьи", "Needs: nothing special")
	if p := s.ok(s.tok, "preview_recipe_import", map[string]any{"text": two}); !strings.Contains(asJSON(p), `"missing":[["waffle_maker"]]`) {
		t.Errorf("просмотр: %v", p)
	}
	if r := s.ok(s.tok, "import_recipes", map[string]any{"text": two}); r["missing_count"] != 1.0 {
		t.Errorf("импорт: %v", r)
	}
	event(4, "some", 2)
	s.ok(s.tok, "import_recipes", map[string]any{"text": text("Вафли", ""), "decisions": []map[string]any{{"index": 1, "action": "replace"}}})
	if asJSON(s.stored(waffles).Needs) != `[["waffle_maker"]]` {
		t.Errorf("замена импортом стёрла метки: %v", s.stored(waffles).Needs)
	}
	event(4, "some", 2)
}

// mcpSauce — sauceDay с подключениями.
func mcpSauce(t *testing.T, tag string) (s *mcpCooks, prep, cook uint) {
	t.Setenv("MCP_RIGHTS", allRights)
	tw, prep, cook := sauceDay(t, tag, 6)
	s = &mcpCooks{twice: tw}
	_, s.tok, _ = s.consent(s.o, s.o.Org, "", []string{"kitchen"})
	_, s.all, _ = s.consentVia(chatgptRedirect, s.o, s.o.Org, "", []string{"kitchen", "tasks", "shopping", "team"})
	_, s.shop, _ = s.consentVia(grokRedirect, s.o, s.o.Org, "", []string{"shopping"})
	return s, prep, cook
}

func (s *mcpCooks) sauceNow(prep uint) string {
	s.t.Helper()
	c := cookByName(s.twice, prep, "Соус")
	return fmt.Sprint(c["packs"], "×", c["pack_servings"], " ", c["place"])
}

// PB-23, P16-AC1: посуда → рецепт → готовить 12 → предупреждение → 8; количество, пересчёт, чужие номера.
func TestMCPPrepKitchen(t *testing.T) {
	s := newMCPCooks(t, "mcpprep")
	other := s.owner("mcpprep2")
	_, foreign, _ := s.consentVia(claudeRedirect, other, other.Org, "", []string{"kitchen", "shopping"})
	s.prepRoutine(1)
	prep := s.prepID("2026-11-16")
	s.ok(s.tok, "set_kitchen_equipment", map[string]any{"pots": 1, "max_pot_l": 5})
	sauce := s.sauce()
	if r := s.ok(s.tok, "get_recipe", map[string]any{"id": sauce}); r["batch"] == nil {
		t.Fatalf("рецепт: %v", r)
	}
	day := s.ok(s.tok, "update_prep", map[string]any{"action": "add_cook", "task_id": prep, "recipe_id": sauce, "packs": 6, "pack_servings": 2})
	c := objs(day["cooks"])[0]
	fit, _ := c["fit"].(map[string]any)
	if fit == nil || fit["code"] != "pot_small" || fit["holds"] != 8.0 || c["batch"] == nil {
		t.Fatalf("12 порций в 5 л: %v", c)
	}
	cook := uint(c["id"].(float64))
	up := func(tok string, args map[string]any) (map[string]any, string) {
		args["cook_id"] = cook
		return s.toolJSON(tok, "update_prep", args)
	}

	// Чужой дом и подключение без права ничего не меняют.
	for _, a := range []map[string]any{{"action": "set_quantity", "packs": 1}, {"action": "fit_choice", "choice": "reduce"},
		{"action": "fit_choice", "choice": "keep"}, {"action": "fit_choice", "choice": "buy_pot", "item": pot8, "quantity": "1 шт.", "request_id": uniq()},
		{"action": "recalculate", "cook_ids": []uint{cook}}, {"action": "move", "task_id": prep, "date": "2026-11-17"}, {"action": "cancel_day", "task_id": prep}} {
		if _, c := up(foreign, a); c != "not_found" {
			t.Errorf("чужой дом, %v: %q", a, c)
		}
		if _, c := up(s.shop, a); c != "no_access" {
			t.Errorf("без права, %v: %q", a, c)
		}
	}
	s.eq("после отказов", s.sauceNow(prep), "6×2 freezer")

	for want, a := range map[string]map[string]any{"bad_choice": {"action": "fit_choice", "choice": "explode"}, "bad_input": {"action": "set_quantity"},
		"bad_place": {"action": "set_quantity", "place": "shelf"}} {
		if _, c := up(s.tok, a); c != want {
			t.Errorf("%v: %q, ждали %s", a, c, want)
		}
	}
	if _, c := up(s.tok, map[string]any{"action": "fit_choice", "choice": "reduce"}); c != "" {
		t.Fatalf("меньше порций: %s", c)
	}
	s.eq("восемь порций", s.sauceNow(prep), "4×2 freezer")
	if _, c := up(s.tok, map[string]any{"action": "set_quantity", "packs": 2, "pack_servings": 1.5, "place": "fridge"}); c != "" {
		t.Fatalf("количество: %s", c)
	}
	s.eq("количество", s.sauceNow(prep), "2×1.5 fridge")
	if _, c := up(s.tok, map[string]any{"action": "set_quantity", "packs": 6, "pack_servings": 2, "place": "freezer"}); c != "" {
		t.Fatalf("снова 12: %s", c)
	}

	// Посуда другая: recheck, само ничего не пересчитано, recalculate — по согласию.
	r := s.ok(s.tok, "set_kitchen_equipment", map[string]any{"max_pot_l": 4})
	line := objs(r["recheck"])
	if len(line) != 1 || line[0]["cook_id"] != float64(cook) || line[0]["to"] == nil {
		t.Fatalf("recheck: %v", r["recheck"])
	}
	s.eq("само не меняется", s.sauceNow(prep), "6×2 freezer")
	to := line[0]["to"].(map[string]any)
	if r := s.ok(s.tok, "update_prep", map[string]any{"action": "recalculate", "cook_ids": []uint{cook}}); len(objs(r["changed"])) != 1 {
		t.Errorf("пересчёт: %v", r)
	}
	s.eq("пересчитали", s.sauceNow(prep), fmt.Sprint(to["packs"], "×2 freezer"))

	d := s.ok(s.all, "get_day", map[string]any{"date": "2026-11-16"})
	if !strings.Contains(asJSON(d["tasks"]), `"cook_id":`+fmt.Sprint(cook)) {
		t.Errorf("get_day: %v", d["tasks"])
	}
	s.must("POST", fmt.Sprintf("/prep-cooks/%d/done", cook), map[string]any{})
	if _, c := up(s.tok, map[string]any{"action": "set_quantity", "packs": 1}); c != "answered" {
		t.Errorf("приготовленное: %q", c)
	}
}

// «Купить кастрюлю»: пункт в покупках — только с правом на покупки; повтор второго не заводит.
func TestMCPBuyPot(t *testing.T) {
	s, prep, cook := mcpSauce(t, "mcppot")
	buy := map[string]any{"action": "fit_choice", "cook_id": cook, "choice": "buy_pot", "item": pot8, "quantity": "1 шт.", "request_id": "r1"}
	s.fail(s.tok, "no_permission", "update_prep", buy)
	s.eq("без права на покупки", s.pots(), "")
	s.ok(s.all, "update_prep", buy)
	s.ok(s.all, "update_prep", buy)
	s.eq("один пункт", s.pots(), "pot8 Кастрюля на 8 л 1 шт.")
	s.eq("партия прежняя", s.sauceNow(prep), "6×2 freezer")
	s.eq("уже в покупках", s.inShopping(prep), "8 true")
	list := objs(s.ok(s.shop, "get_shopping_list", nil)["items"])
	if len(list) != 1 || asJSON(list[0]["equipment"]) != `{"code":"pot","size":8}` {
		t.Errorf("список: %v", list)
	}
	delete(buy, "request_id")
	s.fail(s.all, "bad_input", "update_prep", buy)
	buy["request_id"], buy["item"] = "r2", "Кастрюля на 10 л"
	s.fail(s.all, "fit_changed", "update_prep", buy)
	buy["request_id"], buy["item"] = "r3", " "
	s.fail(s.all, "bad_item", "update_prep", buy)
}

// Утверждённая неделя: количество, «меньше порций» и пересчёт — сначала вопрос; пока ждали ответа, изменилось — спросить снова.
func TestMCPPrepApprovedWeek(t *testing.T) {
	s, prep, cook := mcpSauce(t, "mcpprepweek")
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true})
	p := &wp{twice: s.twice}
	p.approve(p.build("2026-11-16", 0))
	s.eq("готовка на месте", s.sauceNow(prep), "6×2 freezer")

	q := map[string]any{"action": "set_quantity", "cook_id": cook, "packs": 5}
	first := s.ok(s.tok, "update_prep", q)
	if first["status"] != "needs_confirmation" || first["dish"] != "Соус" {
		t.Fatalf("вопрос: %v", first)
	}
	s.eq("до ответа", s.sauceNow(prep), "6×2 freezer")
	s.wantCode("тем временем в приложении", s.change(s.o, cook, map[string]any{"pack_servings": 1.5}), 200, "")
	q["confirm_token"] = first["confirm_token"]
	s.fail(s.tok, "confirmation_expired", "update_prep", q)
	delete(q, "confirm_token")
	s.confirm(s.tok, "update_prep", q)
	s.eq("после согласия", s.sauceNow(prep), "5×1.5 freezer")

	s.wantCode("снова 12", s.change(s.o, cook, map[string]any{"packs": 6, "pack_servings": 2}), 200, "")
	first, _ = s.confirm(s.tok, "update_prep", map[string]any{"action": "fit_choice", "cook_id": cook, "choice": "reduce"})
	if will, _ := first["will"].(map[string]any); will == nil || will["packs"] != 4.0 {
		t.Errorf("что станет: %v", first)
	}
	s.eq("меньше порций", s.sauceNow(prep), "4×2 freezer")
	s.ok(s.tok, "set_kitchen_equipment", map[string]any{"max_pot_l": 3})
	s.confirm(s.tok, "update_prep", map[string]any{"action": "recalculate", "cook_ids": []uint{cook}})
	if got := s.sauceNow(prep); got == "4×2 freezer" {
		t.Errorf("не пересчитали: %s", got)
	}
}

// Перенос и отмена дня. Пока ручки отвечают 501 (B6), пропускаем; после слияния тест работает сам.
func TestMCPPrepMove(t *testing.T) {
	s, prep, _ := mcpSauce(t, "mcpprepmove")
	if r := s.api(s.o, "GET", fmt.Sprintf("/tasks/%d/prep/days", prep), nil); r["_code"] == 501 {
		t.Skip("включится после слияния B6: перенос и отмена ещё не готовы")
	}
	days := map[string]map[string]any{}
	for _, d := range objs(s.ok(s.tok, "get_prep", map[string]any{"task_id": prep, "days": true})["days"]) {
		days[d["date"].(string)] = d
	}
	if d := days["2026-11-18"]; d == nil || d["open"] != true {
		t.Fatalf("среда открыта: %v", days)
	}
	if d := days["2026-11-22"]; d == nil || d["open"] != false {
		t.Fatalf("воскресенье — выходной: %v", days)
	}
	move := func(date string) map[string]any {
		return map[string]any{"action": "move", "task_id": prep, "date": date}
	}
	if d := s.failDetails(s.tok, "day_closed", "update_prep", move("2026-11-22")); d["reason"] != "day_off" {
		t.Errorf("закрытый день: %v", d)
	}
	s.fail(s.tok, "bad_date", "update_prep", move("среда"))
	r := s.ok(s.tok, "update_prep", move("2026-11-18"))
	if r["date"] != "2026-11-18" {
		t.Fatalf("перенос: %v", r)
	}
	moved := uint(r["task_id"].(float64))
	first, done := s.confirm(s.tok, "update_prep", map[string]any{"action": "cancel_day", "task_id": moved})
	if first["date"] != "2026-11-18" || !strings.Contains(asJSON(first["cookings"]), "Соус") || done["date"] != "2026-11-18" {
		t.Errorf("отмена: %v %v", first, done)
	}
	var n int64
	s.db.Model(&models.Cook{}).Where("organization_id = ? AND prep AND state = ?", s.o.Org, models.CookPlanned).Count(&n)
	if n != 0 {
		t.Errorf("готовок осталось: %d", n)
	}
}

// §14.34: прежних настроек в описании нет, но от старых клиентов они принимаются; approve_auto — читается и пишется.
func TestMCPOldRules(t *testing.T) {
	s := newMCPCooks(t, "mcpoldrules")
	for _, tl := range s.tools(s.tok) {
		b := asJSON(tl)
		for _, f := range []string{"kid_simple", "fresh_dinner", "refusal", "fresh dinner"} {
			if strings.Contains(b, f) {
				t.Errorf("%s в описании %s", f, tl["name"])
			}
		}
	}
	if r := s.ok(s.tok, "set_kitchen_rules", map[string]any{"fresh_dinners": 3, "refusal_weeks": 2}); r["fresh_dinners"] != 3.0 || r["refusal_weeks"] != 2.0 {
		t.Errorf("прежние поля: %v", r)
	}
	if r := s.ok(s.tok, "set_kitchen_rules", map[string]any{"kid_simple_days": 2}); r["status"] != "needs_confirmation" {
		t.Errorf("kid_simple_days: %v", r)
	}
	if r := s.ok(s.tok, "get_kitchen_rules", nil); r["approve_auto"] != true {
		t.Errorf("approve_auto по умолчанию: %v", r)
	}
	if r := s.ok(s.tok, "set_kitchen_rules", map[string]any{"approve_auto": false}); r["approve_auto"] != false || r["fresh_dinners"] != 3.0 {
		t.Errorf("approve_auto: %v", r)
	}
	if txt, isErr := s.tool(s.tok, "set_kitchen_rules", map[string]any{"budget_minutes": 60, "kid_buffer": 9}); !isErr {
		t.Errorf("незнакомое поле принято: %s", txt)
	}
	if r := s.ok(s.tok, "get_kitchen_rules", nil); r["kid_buffer"] == 9.0 {
		t.Error("отказ, а правило записали")
	}
}

// tools — инструменты подключения с описаниями и схемами.
func (s *mcpCooks) tools(tok string) []map[string]any {
	s.t.Helper()
	_, m, _ := s.mcpCall(tok, "tools/list", map[string]any{})
	res, _ := m["result"].(map[string]any)
	return objs(res["tools"])
}

var (
	guideName  = regexp.MustCompile("`([a-z][a-z0-9_]*(?:\\.[a-z_]+)?)`")
	guideBlock = regexp.MustCompile("(?s)```json (\\w+)\n(.*?)```")
	quoted     = regexp.MustCompile(`"([a-z][a-z0-9_]*)[,"]`)
)

// PB-24, P16-AC5: инструменты, поля и коды из инструкции есть на самом деле, примеры проходят проверку сервера.
func TestMCPGuide(t *testing.T) {
	s := newMCPCooks(t, "mcpguide")
	known := map[string]bool{}
	for _, tl := range s.tools(s.all) {
		known[tl["name"].(string)] = true
	}
	// Поля и коды — слова в кавычках в коде сервера (json-имена, коды, действия), без самих текстов и тестов.
	for _, dir := range []string{"mcpserver", "handlers", "kitchen", "plans", "batches", "models", "weekplan", "recipestore", "shopping"} {
		files, _ := filepath.Glob("internal/" + dir + "/*.go")
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			raw, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range quoted.FindAllStringSubmatch(string(raw), -1) {
				known[m[1]] = true
			}
		}
	}
	for _, a := range []string{"add_cook", "set_quantity", "to_meal", "null", "true"} { // действия названы в описаниях
		known[a] = true
	}
	topics := objs(s.ok(s.shop, "get_guide", nil)["topics"])
	if len(topics) != 9 {
		t.Fatalf("темы: %v", topics)
	}
	examples := map[string]bool{}
	for _, tp := range topics {
		name := tp["topic"].(string)
		known[name] = true
	}
	for _, tp := range topics {
		name := tp["topic"].(string)
		txt, isErr := s.tool(s.shop, "get_guide", map[string]any{"topic": name})
		if isErr || !strings.HasPrefix(txt, "# ") {
			t.Fatalf("%s: %s", name, txt)
		}
		for _, m := range guideName.FindAllStringSubmatch(txt, -1) {
			for _, part := range strings.Split(m[1], ".") {
				if !known[part] {
					t.Errorf("%s: в инструкции есть %q, а на сервере нет", name, m[1])
				}
			}
		}
		for _, m := range guideBlock.FindAllStringSubmatch(txt, -1) {
			examples[m[1]] = true
			var err error
			if m[1] == "batch" {
				_, err = kitchen.ParseBatch([]byte(m[2]))
			} else {
				_, err = kitchen.ParseMadeFrom([]byte(m[2]))
			}
			if err != nil {
				t.Errorf("%s: пример %s: %v", name, m[1], err)
			}
		}
		if name == "kitchen" {
			for _, c := range kitchen.Codes() {
				if !strings.Contains(txt, "`"+c+"`") {
					t.Errorf("в теме kitchen нет кода %s", c)
				}
			}
		}
	}
	if !examples["batch"] || !examples["made_from"] {
		t.Errorf("примеры: %v", examples)
	}
	s.fail(s.shop, "bad_input", "get_guide", map[string]any{"topic": "../server"})
}
