package server

import (
	"fmt"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// TestRecipeKcal — REC-10, MCP-47: «ккал на порцию» у рецепта — в форме (POST/PUT), в загрузке списком и через Claude.
func TestRecipeKcal(t *testing.T) {
	e := newEnv(t, 1300)
	o := e.owner("kcal")
	recipe := func(id float64) models.Recipe {
		var r models.Recipe
		e.db.First(&r, uint(id))
		return r
	}

	// REC-10: создать с калориями; старый клиент без поля не стирает; 0 — убрать; мусор — 400.
	e.expect("больше предела", e.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org,
		body: map[string]any{"name": "Суп", "servings": 1, "kcal": 99999}}), 400)
	w := e.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org,
		body: map[string]any{"name": "Суп", "servings": 1, "kcal": 320}})
	e.expect("создать", w, 201)
	id := e.json(w)["id"].(float64)
	if r := recipe(id); r.Kcal != 320 {
		t.Fatalf("ккал при создании: %d", r.Kcal)
	}
	path := fmt.Sprintf("/admin/api/recipes/%.0f", id)
	e.expect("без поля", e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org, body: map[string]any{"name": "Суп", "servings": 1}}), 200)
	if r := recipe(id); r.Kcal != 320 {
		t.Fatalf("старый клиент стёр ккал: %d", r.Kcal)
	}
	e.expect("отрицательные", e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org, body: map[string]any{"name": "Суп", "kcal": -1}}), 400)
	e.expect("убрать", e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org, body: map[string]any{"name": "Суп", "servings": 1, "kcal": 0}}), 200)
	if r := recipe(id); r.Kcal != 0 {
		t.Fatalf("ккал не убрались: %d", r.Kcal)
	}

	// MCP-47: Claude видит и правит ккал; загрузка списком понимает «Ккал: 450».
	access, _ := e.connect(o, o.Org)
	if txt, isErr := e.tool(access, "update_recipe", map[string]any{"id": uint(id), "kcal": 410}); isErr || recipe(id).Kcal != 410 {
		t.Fatalf("правка ккал через Claude: %s", txt)
	}
	if txt, isErr := e.tool(access, "update_recipe", map[string]any{"id": uint(id), "kcal": 6000}); !isErr {
		t.Fatalf("ккал больше предела прошли: %s", txt)
	}
	if txt, _ := e.tool(access, "get_recipe", map[string]any{"id": uint(id)}); !strings.Contains(txt, `"kcal": 410`) {
		t.Fatalf("в рецепте для Claude нет ккал: %s", txt)
	}
	if txt, _ := e.tool(access, "find_recipes", map[string]any{"query": "суп"}); !strings.Contains(txt, `"kcal": 410`) {
		t.Fatalf("в поиске нет ккал: %s", txt)
	}
	text := "## Плов\nПорций: 1 · Ккал: 520\nИнгредиенты:\nРис — 70 г\nКурица — 150 г\nКак готовить:\nЖарить."
	if txt, isErr := e.tool(access, "preview_recipe_import", map[string]any{"text": text}); isErr || !strings.Contains(txt, `"kcal": 520`) {
		t.Fatalf("предпросмотр без ккал: %s", txt)
	}
	if txt, isErr := e.tool(access, "import_recipes", map[string]any{"text": text}); isErr {
		t.Fatalf("загрузка: %s", txt)
	}
	var plov models.Recipe
	e.db.Where("organization_id = ? AND name = ?", o.Org, "Плов").First(&plov)
	if plov.Kcal != 520 {
		t.Fatalf("ккал из загрузки: %+v", plov)
	}
	// Замена дубля текстом без ккал — прежние ккал остаются.
	again := strings.Replace(text, " · Ккал: 520", "", 1)
	if txt, isErr := e.tool(access, "import_recipes", map[string]any{"text": again,
		"decisions": []map[string]any{{"index": 1, "action": "replace"}}}); isErr {
		t.Fatalf("замена: %s", txt)
	}
	e.db.First(&plov, plov.ID)
	if plov.Kcal != 520 {
		t.Fatalf("замена без ккал стёрла их: %d", plov.Kcal)
	}
}
