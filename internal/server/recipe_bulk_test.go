package server

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// TestRecipeBulk — большая база рецептов через Claude: «Сейчас готовим: нет» при загрузке (RIMP-14, MCP-48),
// поиск по типу, «сейчас готовим» и «нет ккал» (MCP-49), правка многих рецептов одним вызовом (MCP-50).
func TestRecipeBulk(t *testing.T) {
	e := newEnv(t, 1400)
	o := e.owner("bulk")
	other := e.owner("bulkOther")
	foreign := uint(e.recipe(other, "Чужой торт", e.dishType(other, "Десерт")))
	dessert := uint(e.dishType(o, "Десерт"))
	lunch := uint(e.dishType(o, "Обед"))
	access, _ := e.connect(o, o.Org)
	byName := func(name string) models.Recipe {
		var r models.Recipe
		e.db.Where("organization_id = ? AND name = ?", o.Org, name).First(&r)
		return r
	}

	// MCP-48: «Сейчас готовим: нет» — рецепт сохраняется выключенным (у is_active в базе default:true); без строки — включён.
	text := "## Торт\nТип: Десерт\nСейчас готовим: нет\nИнгредиенты:\nМука — 50 г\n\n" +
		"## Сырники\nType: Десерт\nCooking now: no · Kcal: 380\nIngredients:\nCottage cheese — 150 g\n\n" +
		"## Плов\nТип: Обед\nИнгредиенты:\nРис — 70 г\n\n" +
		"## Пирог\nТип: Десерт\nСейчас готовим: иногда\nИнгредиенты:\nМука — 50 г\n"
	m, c := e.toolJSON(access, "preview_recipe_import", map[string]any{"text": text})
	if c != "" {
		t.Fatalf("предпросмотр: %s", c)
	}
	items := m["items"].([]any)
	got := []any{}
	for _, x := range items {
		got = append(got, x.(map[string]any)["cooking_now"])
	}
	if fmt.Sprint(got) != "[false false true true]" || items[3].(map[string]any)["status"] != "error" {
		t.Fatalf("предпросмотр «сейчас готовим»: %v %v", got, items[3])
	}
	if _, c := e.toolJSON(access, "import_recipes", map[string]any{"text": text}); c != "" {
		t.Fatalf("загрузка: %s", c)
	}
	if r := byName("Торт"); r.ID == 0 || r.IsActive || r.RemovedReason != "manual" || r.RemovedAt == nil {
		t.Fatalf("«Сейчас готовим: нет» не убрал рецепт: %+v", r)
	}
	if r := byName("Сырники"); r.IsActive || r.Kcal != 380 {
		t.Fatalf("Cooking now: no: %+v", r)
	}
	if r := byName("Плов"); !r.IsActive {
		t.Fatalf("без строки рецепт должен быть включён: %+v", r)
	}
	if byName("Пирог").ID != 0 {
		t.Fatal("рецепт с непонятным «Сейчас готовим» сохранился")
	}
	// Замена дубля: строка есть — меняет, строки нет — остаётся как было.
	for _, step := range []struct {
		text string
		want bool
	}{{"## Торт\nСейчас готовим: да\nИнгредиенты:\nМука — 60 г\n", true}, {"## Торт\nИнгредиенты:\nМука — 70 г\n", true},
		{"## Торт\nСейчас готовим: нет\nИнгредиенты:\nМука — 80 г\n", false}} {
		if _, c := e.toolJSON(access, "import_recipes", map[string]any{"text": step.text,
			"decisions": []map[string]any{{"index": 1, "action": "replace"}}}); c != "" {
			t.Fatalf("замена: %s", c)
		}
		if r := byName("Торт"); r.IsActive != step.want {
			t.Fatalf("замена %q: is_active=%v", step.text, r.IsActive)
		}
	}

	// RIMP-14: то же в загрузке файлом в приложении.
	table := "Название;Тип блюда;Ингредиенты;Сейчас готовим\nЭклер;Десерт;Мука — 40 г;нет\nСуп;Обед;Свёкла — 80 г;\n"
	w := e.do(req{method: "POST", path: "/admin/api/recipe-imports/csv", token: o.Token, org: o.Org,
		body: map[string]any{"data": base64.StdEncoding.EncodeToString([]byte(table))}})
	e.expect("файл", w, 200)
	if byName("Эклер").IsActive || !byName("Суп").IsActive {
		t.Fatalf("столбец «Сейчас готовим» в файле: %+v %+v", byName("Эклер"), byName("Суп"))
	}

	// MCP-49: фильтры поиска.
	find := func(args map[string]any) []string {
		t.Helper()
		txt, isErr := e.tool(access, "find_recipes", args)
		if isErr {
			t.Fatalf("поиск %v: %s", args, txt)
		}
		var names []string
		for _, part := range strings.Split(txt, `"name": "`)[1:] {
			names = append(names, part[:strings.Index(part, `"`)])
		}
		return names
	}
	// Убранные (recipe-cleanup) — только по cooking_now: false; по умолчанию — рецепты дома.
	if n := find(map[string]any{"dish_type_id": dessert}); fmt.Sprint(n) != "[]" {
		t.Fatalf("десерты по умолчанию — все убраны: %v", n)
	}
	if n := find(map[string]any{"cooking_now": false}); fmt.Sprint(n) != "[Сырники Торт Эклер]" {
		t.Fatalf("не готовим: %v", n)
	}
	if n := find(map[string]any{"cooking_now": true, "dish_type_id": lunch}); fmt.Sprint(n) != "[Плов Суп]" {
		t.Fatalf("обеды, которые готовим: %v", n)
	}
	if n := find(map[string]any{"no_kcal": true, "dish_type_id": dessert, "cooking_now": false}); fmt.Sprint(n) != "[Торт Эклер]" {
		t.Fatalf("десерты без ккал: %v", n)
	}
	if n := find(map[string]any{"offset": 4, "cooking_now": false}); fmt.Sprint(n) != "[]" {
		t.Fatalf("offset: %v", n)
	}
	if _, isErr := e.tool(access, "find_recipes", map[string]any{"offset": -1}); !isErr {
		t.Fatal("отрицательный offset прошёл")
	}

	// MCP-50: правка многих рецептов одним вызовом.
	tort, syr, plov, soup := byName("Торт").ID, byName("Сырники").ID, byName("Плов").ID, byName("Суп").ID
	m, c = e.toolJSON(access, "update_recipes", map[string]any{"recipes": []map[string]any{
		{"id": tort, "is_active": true, "kcal": 450, "tags": []string{"праздник"}},
		{"id": plov, "is_active": false, "dish_type_id": dessert},
		{"id": soup, "kcal": 210}}})
	if c != "" || m["updated"] != 3.0 {
		t.Fatalf("правка пачкой: %s %v", c, m)
	}
	if r := byName("Торт"); !r.IsActive || r.Kcal != 450 || r.Tags != "праздник" || r.UpdatedByName == "" {
		t.Fatalf("торт: %+v", r)
	}
	if r := byName("Плов"); r.IsActive || r.DishTypeID == nil || *r.DishTypeID != dessert {
		t.Fatalf("плов: %+v", r)
	}
	if r := byName("Суп"); !r.IsActive || r.Kcal != 210 {
		t.Fatalf("суп: %+v", r)
	}
	// Всё или ничего: одна ошибка — не меняется ни один.
	for name, args := range map[string][]map[string]any{
		"плохие ккал":     {{"id": syr, "is_active": true}, {"id": soup, "kcal": 99999}},
		"чужой рецепт":    {{"id": syr, "is_active": true}, {"id": foreign, "is_active": false}},
		"нет такого":      {{"id": syr, "is_active": true}, {"id": 999999999, "is_active": false}},
		"чужой тип":       {{"id": syr, "is_active": true}, {"id": soup, "dish_type_id": 999999999}},
		"дважды один":     {{"id": syr, "is_active": true}, {"id": syr, "kcal": 1}},
		"пустое название": {{"id": syr, "is_active": true}, {"id": soup, "name": " "}},
	} {
		if _, c := e.toolJSON(access, "update_recipes", map[string]any{"recipes": args}); c == "" {
			t.Fatalf("%s: прошло", name)
		}
		if byName("Сырники").IsActive || byName("Суп").Kcal != 210 {
			t.Fatalf("%s: часть пачки сохранилась", name)
		}
	}
	var fr models.Recipe
	e.db.First(&fr, foreign)
	if !fr.IsActive {
		t.Fatal("чужой рецепт изменился")
	}
	if _, c := e.toolJSON(access, "update_recipes", map[string]any{"recipes": []map[string]any{}}); c != "bad_input" {
		t.Fatalf("пустой список: %s", c)
	}
	many := make([]map[string]any, 101)
	for i := range many {
		many[i] = map[string]any{"id": i + 1, "is_active": false}
	}
	if _, c := e.toolJSON(access, "update_recipes", map[string]any{"recipes": many}); c != "too_many" {
		t.Fatalf("больше 100: %s", c)
	}

	// Права — как у update_recipe: без права на рецепты инструмента нет и вызов отклоняется.
	t.Setenv("MCP_RIGHTS", allRights)
	_, shop, _ := e.consent(o, o.Org, "", []string{"shopping"})
	if e.toolNames(shop)["update_recipes"] {
		t.Fatal("update_recipes виден без права на рецепты")
	}
	if txt, isErr := e.tool(shop, "update_recipes", map[string]any{"recipes": []map[string]any{{"id": syr, "is_active": true}}}); !isErr || code(txt) != "no_access" {
		t.Fatalf("без права: %s", txt)
	}
	if byName("Сырники").IsActive {
		t.Fatal("без права рецепт изменился")
	}
}
