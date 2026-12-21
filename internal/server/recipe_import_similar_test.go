package server

import (
	"encoding/base64"
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// RIMP-20, RIMP-22: предпросмотр и файл CSV предупреждают о похожих продуктах дома и о названиях не на английском.
func TestRecipeImportSimilarProducts(t *testing.T) {
	e := newEnv(t, 1320)
	o := e.owner("rsim")
	other := e.owner("rsimOther")
	lunch := e.dishType(o, "Lunch")
	for name, ings := range map[string]string{
		"Salmon bowl":  "Salmon fillet — 150 g\nRice — 70 g",
		"Salmon pasta": "Salmon fillet — 120 g\nPasta — 80 g",
		"Yogurt bowl":  "Lactose-free Greek yogurt — 150 g\nBlueberries — 50 g",
	} {
		id := e.recipe(o, name, lunch)
		e.db.Model(&models.Recipe{}).Where("id = ?", uint(id)).Update("ingredients", ings)
	}
	// Чужой дом: его продукты не подсказываем.
	oid := e.recipe(other, "Chicken soup", e.dishType(other, "Lunch"))
	e.db.Model(&models.Recipe{}).Where("id = ?", uint(oid)).Update("ingredients", "Chicken breast fillet — 150 g")

	text := `## Salmon salad
Type: Lunch

Ingredients:
Salmon — 150 g
Greek yogurt — 100 g
Chicken breast — 100 g
Лимон — 1 шт

How to cook:
1. Mix.
`
	w := e.do(req{method: "POST", path: "/admin/api/recipe-imports", token: o.Token, org: o.Org, body: map[string]any{"text": text, "dry_run": true}})
	e.expect("предпросмотр", w, 200)
	items := objs(e.json(w)["items"])
	if len(items) != 1 {
		t.Fatalf("предпросмотр: %v", e.json(w))
	}
	var got []string
	for _, x := range objs(items[0]["warnings"]) {
		switch x["code"] {
		case "similar_product":
			got = append(got, fmt.Sprintf("%v→%v(%v)", x["value"], x["product"], x["recipes"]))
		case "not_english":
			got = append(got, fmt.Sprintf("not_english:%v", x["names"]))
		}
	}
	// Greek yogurt — не Lactose-free Greek yogurt; Chicken breast — только в чужом доме.
	if fmt.Sprint(got) != "[Salmon→Salmon fillet(2) not_english:[Лимон]]" {
		t.Fatalf("предупреждения: %v", got)
	}

	// Файл CSV: рецепт сохраняется, похожий продукт — в name_rows, не в check_rows (старый экран показал бы пустую строку).
	csv := "Название (обязательно);Тип блюда (обязательно);Ингредиенты (обязательно)\nSalmon toast;Lunch;Salmon — 100 g\n"
	w = e.do(req{method: "POST", path: "/admin/api/recipe-imports/csv", token: o.Token, org: o.Org,
		body: map[string]any{"data": base64.StdEncoding.EncodeToString([]byte(csv))}})
	e.expect("csv", w, 200)
	m := e.json(w)
	rows := objs(m["name_rows"])
	if m["created"] != 1.0 || len(objs(m["check_rows"])) != 0 || len(rows) != 1 ||
		fmt.Sprint(rows[0]["similar"], rows[0]["not_english"]) != "[map[name:Salmon product:Salmon fillet recipes:2]] []" {
		t.Fatalf("csv: %v", m)
	}
}
