package server

import (
	"fmt"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// TestRecipeRating — REC-14, MCP-63: оценка рецепта «как понравилось» — одна на рецепт, ставит тот, кто ведёт дом.
func TestRecipeRating(t *testing.T) {
	e := newEnv(t, 1310)
	o := e.owner("rate")
	helper := e.member(o, "helper", "rate")
	manager := e.member(o, "manager", "rate")
	rating := func(id float64) float64 {
		var r models.Recipe
		e.db.First(&r, uint(id))
		return r.Rating
	}

	w := e.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org,
		body: map[string]any{"name": "Плов", "servings": 1, "rating": 4}})
	e.expect("создать с оценкой", w, 201)
	id := e.json(w)["id"].(float64)
	if rating(id) != 4 {
		t.Fatalf("оценка при создании: %v", rating(id))
	}
	e.expect("создать с оценкой 6", e.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org,
		body: map[string]any{"name": "Суп", "servings": 1, "rating": 6}}), 400)

	// Одним касанием: 0–5 целые, 0 — убрать оценку.
	rate := func(a acct, body map[string]any) int {
		return e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/recipes/%.0f/rating", id), token: a.Token, org: a.Org, body: body}).Code
	}
	if c := rate(o, map[string]any{"rating": 2}); c != 200 || rating(id) != 2 {
		t.Fatalf("оценка 2: %d, %v", c, rating(id))
	}
	for _, bad := range []map[string]any{{"rating": 6}, {"rating": -1}, {"rating": 3.5}, {}, {"rating": "5"}} {
		if c := rate(o, bad); c != 400 {
			t.Fatalf("плохая оценка %v: %d", bad, c)
		}
	}
	if rating(id) != 2 {
		t.Fatalf("плохая оценка поменяла: %v", rating(id))
	}
	if c := rate(helper, map[string]any{"rating": 5}); c != 403 {
		t.Fatalf("помощник ставит оценку: %d", c)
	}
	if c := rate(manager, map[string]any{"rating": 5}); c != 403 {
		t.Fatalf("модератор ставит оценку: %d", c)
	}
	if c := e.do(req{method: "PUT", path: "/admin/api/recipes/999999/rating", token: o.Token, org: o.Org,
		body: map[string]any{"rating": 3}}).Code; c != 404 {
		t.Fatalf("чужой/нет рецепта: %d", c)
	}
	// Чужой дом — 404 при любом теле, оценка не меняется.
	other := e.owner("rate-other")
	if c := rate(other, map[string]any{"rating": 5}); c != 404 || rating(id) != 2 {
		t.Fatalf("чужой дом: %d, %v", c, rating(id))
	}
	if c := rate(other, map[string]any{"name": "взлом"}); c != 404 {
		t.Fatalf("чужой дом без оценки в теле: %d", c)
	}

	// Правка текста: помощник шлёт форму со своей оценкой — оценка остаётся; ведущий дом — меняет.
	path := fmt.Sprintf("/admin/api/recipes/%.0f", id)
	e.expect("помощник правит текст", e.do(req{method: "PUT", path: path, token: helper.Token, org: helper.Org,
		body: map[string]any{"name": "Плов с курицей", "servings": 1, "rating": 5}}), 200)
	if rating(id) != 2 {
		t.Fatalf("помощник поменял оценку формой: %v", rating(id))
	}
	e.expect("ведущий дом: оценка 7", e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org,
		body: map[string]any{"name": "Плов с курицей", "servings": 1, "rating": 7}}), 400)
	e.expect("ведущий дом: оценка 5", e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org,
		body: map[string]any{"name": "Плов с курицей", "servings": 1, "rating": 5}}), 200)
	if rating(id) != 5 {
		t.Fatalf("ведущий дом не поменял оценку формой: %v", rating(id))
	}

	// MCP-63: Claude видит оценку и находит низкие и неоценённые; поставить оценку через Claude нельзя.
	rate(o, map[string]any{"rating": 1})
	e.expect("второй рецепт", e.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org,
		body: map[string]any{"name": "Омлет", "servings": 1}}), 201)
	access, _ := e.connect(o, o.Org)
	if txt, _ := e.tool(access, "get_recipe", map[string]any{"id": uint(id)}); !strings.Contains(txt, `"rating": 1`) {
		t.Fatalf("в рецепте для Claude нет оценки: %s", txt)
	}
	// Оценка 1 убрала рецепт (recipe-cleanup): убранные — по cooking_now: false.
	if txt, _ := e.tool(access, "find_recipes", map[string]any{"max_rating": 2, "cooking_now": false}); !strings.Contains(txt, "Плов") || strings.Contains(txt, "Омлет") {
		t.Fatalf("низкие оценки: %s", txt)
	}
	if txt, _ := e.tool(access, "find_recipes", map[string]any{"unrated": true}); strings.Contains(txt, "Плов") || !strings.Contains(txt, "Омлет") {
		t.Fatalf("без оценки: %s", txt)
	}
	if _, isErr := e.tool(access, "find_recipes", map[string]any{"max_rating": 9}); !isErr {
		t.Fatal("max_rating 9 прошёл")
	}
	if txt, isErr := e.tool(access, "update_recipe", map[string]any{"id": uint(id), "rating": 5}); !isErr && rating(id) != 1 {
		t.Fatalf("Claude поменял оценку: %s", txt)
	}
}
