package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// TestRecipeShortName — WP-62 (задача 16): короткое название рецепта для подписи под фото в сетке проверки меню.
// Форма (POST/PUT): пробелы убираются, до 40 знаков, старый клиент без поля его не стирает, "" — убрать.
// Список и карточка отдают short_name; Claude видит и правит его (update_recipe, update_recipes), загрузка понимает подпись.
func TestRecipeShortName(t *testing.T) {
	e := newEnv(t, 1600)
	o := e.owner("shortname")
	recipe := func(id float64) models.Recipe {
		var r models.Recipe
		e.db.First(&r, uint(id))
		return r
	}
	long := strings.Repeat("я", 41)

	w := e.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org,
		body: map[string]any{"name": "Суп", "servings": 1, "short_name": long}})
	e.expect("длиннее 40", w, 400)
	if code := e.json(w)["code"]; code != "bad_short_name" {
		t.Fatalf("код ошибки: %v", code)
	}
	full := "Бирьяни с креветками по-хайдарабадски с шафрановым рисом"
	w = e.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org,
		body: map[string]any{"name": full, "servings": 1, "short_name": "  Бирьяни\n с креветками "}})
	e.expect("создать", w, 201)
	created := e.json(w)
	id := created["id"].(float64)
	if created["short_name"] != "Бирьяни с креветками" || recipe(id).ShortName != "Бирьяни с креветками" {
		t.Fatalf("короткое название при создании: %v / %q", created["short_name"], recipe(id).ShortName)
	}
	path := fmt.Sprintf("/admin/api/recipes/%.0f", id)

	// Карточка и список отдают поле.
	w = e.do(req{method: "GET", path: path, token: o.Token, org: o.Org})
	e.expect("карточка", w, 200)
	if got := e.json(w)["short_name"]; got != "Бирьяни с креветками" {
		t.Fatalf("в карточке short_name=%v", got)
	}
	w = e.do(req{method: "GET", path: "/admin/api/recipes", token: o.Token, org: o.Org})
	e.expect("список", w, 200)
	var list []map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	found := false
	for _, r := range list {
		if r["id"] == id {
			found = r["short_name"] == "Бирьяни с креветками"
		}
	}
	if !found {
		t.Fatalf("в списке нет short_name: %s", w.Body.String())
	}

	// Старый клиент без поля не стирает; длинное — 400; "" — убрать.
	e.expect("без поля", e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org, body: map[string]any{"name": full, "servings": 1}}), 200)
	if r := recipe(id); r.ShortName != "Бирьяни с креветками" {
		t.Fatalf("старый клиент стёр короткое название: %q", r.ShortName)
	}
	w = e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org, body: map[string]any{"name": full, "servings": 1, "short_name": long}})
	e.expect("правка длиннее 40", w, 400)
	if code := e.json(w)["code"]; code != "bad_short_name" {
		t.Fatalf("код ошибки правки: %v", code)
	}
	w = e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org, body: map[string]any{"name": full, "servings": 1, "short_name": "Бирьяни"}})
	e.expect("сменить", w, 200)
	if got := e.json(w)["short_name"]; got != "Бирьяни" {
		t.Fatalf("ответ правки: short_name=%v", got)
	}
	var change models.RecipeChange
	e.db.Where("organization_id = ? AND action = 'recipe_edited' AND new_recipe_id = ?", o.Org, uint(id)).Order("id DESC").First(&change)
	if change.Fields != "short_name" {
		t.Fatalf("журнал рецептов: fields=%q", change.Fields)
	}
	e.expect("убрать", e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org, body: map[string]any{"name": full, "servings": 1, "short_name": " "}}), 200)
	if r := recipe(id); r.ShortName != "" {
		t.Fatalf("короткое название не убралось: %q", r.ShortName)
	}

	// Claude: правка одного и многих, проверка длины, видно в get_recipe и find_recipes.
	access, _ := e.connect(o, o.Org)
	if txt, isErr := e.tool(access, "update_recipe", map[string]any{"id": uint(id), "short_name": "Бирьяни с креветками"}); isErr ||
		recipe(id).ShortName != "Бирьяни с креветками" {
		t.Fatalf("правка через Claude: %s", txt)
	}
	if txt, isErr := e.tool(access, "update_recipe", map[string]any{"id": uint(id), "short_name": long}); !isErr || !strings.Contains(txt, "bad_short_name") {
		t.Fatalf("длинное короткое название прошло: %s", txt)
	}
	if txt, _ := e.tool(access, "get_recipe", map[string]any{"id": uint(id)}); !strings.Contains(txt, `"short_name": "Бирьяни с креветками"`) {
		t.Fatalf("в рецепте для Claude нет short_name: %s", txt)
	}
	if txt, _ := e.tool(access, "find_recipes", map[string]any{"query": "бирьяни"}); !strings.Contains(txt, `"short_name": "Бирьяни с креветками"`) {
		t.Fatalf("в поиске нет short_name: %s", txt)
	}
	other := e.recipe(o, "Плов с курицей и нутом по-узбекски", 0)
	m, c := e.toolJSON(access, "update_recipes", map[string]any{"recipes": []map[string]any{
		{"id": uint(id), "short_name": ""}, {"id": uint(other), "short_name": "Плов с нутом"}}})
	if c != "" {
		t.Fatalf("update_recipes: %s", c)
	}
	if recipe(id).ShortName != "" || recipe(other).ShortName != "Плов с нутом" {
		t.Fatalf("update_recipes: %v", m)
	}
	if rs := m["recipes"].([]any); rs[1].(map[string]any)["short_name"] != "Плов с нутом" {
		t.Fatalf("ответ update_recipes без short_name: %v", m)
	}
	// Всё или ничего: длинное у одного — не меняется ни один.
	if _, c := e.toolJSON(access, "update_recipes", map[string]any{"recipes": []map[string]any{
		{"id": uint(id), "short_name": "Бирьяни"}, {"id": uint(other), "short_name": long}}}); c != "bad_short_name" {
		t.Fatalf("update_recipes с длинным: %q", c)
	}
	if recipe(id).ShortName != "" {
		t.Fatal("update_recipes с ошибкой изменил рецепт")
	}

	// Загрузка списком: «Короткое название» сохраняется; замена дубля без строки его не стирает.
	text := "## Хайдарабадский бирьяни с креветками\nКороткое название: Бирьяни\nИнгредиенты:\nРис — 80 г\nКреветки — 150 г\nКак готовить:\nВарить."
	if txt, isErr := e.tool(access, "preview_recipe_import", map[string]any{"text": text}); isErr || !strings.Contains(txt, `"short_name": "Бирьяни"`) {
		t.Fatalf("предпросмотр без short_name: %s", txt)
	}
	if txt, isErr := e.tool(access, "import_recipes", map[string]any{"text": text}); isErr {
		t.Fatalf("загрузка: %s", txt)
	}
	var imported models.Recipe
	e.db.Where("organization_id = ? AND name = ?", o.Org, "Хайдарабадский бирьяни с креветками").First(&imported)
	if imported.ShortName != "Бирьяни" {
		t.Fatalf("short_name из загрузки: %+v", imported)
	}
	again := strings.Replace(text, "Короткое название: Бирьяни\n", "", 1)
	if txt, isErr := e.tool(access, "import_recipes", map[string]any{"text": again,
		"decisions": []map[string]any{{"index": 1, "action": "replace"}}}); isErr {
		t.Fatalf("замена: %s", txt)
	}
	e.db.First(&imported, imported.ID)
	if imported.ShortName != "Бирьяни" {
		t.Fatalf("замена без строки стёрла короткое название: %q", imported.ShortName)
	}
}
