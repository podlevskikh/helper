package recipeimport

import (
	"encoding/json"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/kitchen"
)

// KIT-16 (P17-AC15, AC16): строка «Нужно» — группы через «;», замены через or/или; непонятое слово — ни одной метки.
func TestImportNeedsLine(t *testing.T) {
	for _, x := range []struct{ line, want, word string }{
		{"waffle maker; hand blender or blender or food processor", `[["waffle_maker"],["hand_blender","blender","food_processor"]]`, ""},
		{"вафельница; погружной блендер или комбайн", `[["waffle_maker"],["hand_blender","food_processor"]]`, ""},
		{"Hand Blender", `[["hand_blender"]]`, ""}, // не blender
		{"immersion blender", `[["hand_blender"]]`, ""},
		{"blender", `[["blender"]]`, ""},
		{"блендер", `[["blender"]]`, ""},
		{"waffle_maker OR air_fryer ;", `[["waffle_maker","air_fryer"]]`, ""}, // коды
		{"Тёрка; «разъёмная форма».", `[["grater"],["round_dish"]]`, ""},
		{"oven; oven", `[["oven"]]`, ""},
		{"nothing special", `[]`, ""},
		{"Ничего особенного.", `[]`, ""},
		{"ничего", `[]`, ""},
		{"духовка; вафельница бельгийская", `null`, "вафельница бельгийская"},
		{"oven or sous vide", `null`, "sous vide"},
		{"oven, blender", `null`, "oven, blender"},
		{";", `null`, ";"},
	} {
		n, word := Needs(x.line)
		if got := asJSON(n); got != x.want || word != x.word {
			t.Errorf("%q: %s, слово %q; ждали %s, %q", x.line, got, word, x.want, x.word)
		}
	}
	// Каждый код понимаем и кодом, и словами через пробел.
	for _, code := range kitchen.Codes() {
		if n, _ := Needs(strings.ReplaceAll(code, "_", " ")); asJSON(n) != `[["`+code+`"]]` {
			t.Errorf("%s: %s", code, asJSON(n))
		}
	}
}

func TestImportNeedsParse(t *testing.T) {
	const tail = "\nIngredients:\nFlour — 50 g\nHow to cook:\n1. Mix.\n"
	items := Parse("## A\nNeeds: waffle maker · Fridge: 3 days" + tail + "\n## B\nНужно: ничего" + tail +
		"\n## C\nНужно: духовка; тандыр" + tail + "\n## D\nType: Lunch" + tail + "\n### Storage\nNeeds: oven\n")
	if len(items) != 4 {
		t.Fatalf("рецептов %d: блок только с «Needs» — не рецепт", len(items))
	}
	if a := items[0]; a.Needs == nil || asJSON(*a.Needs) != `[["waffle_maker"]]` || a.FridgeDays == nil || a.Description != "" {
		t.Errorf("A: %+v", a)
	}
	if b := items[1]; b.Needs == nil || *b.Needs == nil || len(*b.Needs) != 0 {
		t.Errorf("B: «ничего» — пустой список: %+v", b.Needs)
	}
	c := items[2]
	if c.Needs != nil || !c.OK() || c.Description != "Нужно: духовка; тандыр" || len(c.Warnings) == 0 ||
		c.Warnings[0].Code != WarnPlanValue || c.Warnings[0].Field != "needs" || c.Warnings[0].Value != "тандыр" {
		t.Errorf("C: %+v", c)
	}
	if items[3].Needs != nil {
		t.Errorf("D: строки не было — nil: %+v", items[3].Needs)
	}

	for _, head := range []string{"Нужно", "Needs (optional)", "Что нужно"} {
		rows, err := ParseCSV([]byte("Name,Type,Ingredients," + head + "\nA,Lunch,Flour — 50 g,oven; blender or hand blender\nB,Lunch,Flour — 50 g,\n"))
		if err != nil || len(rows) != 2 || rows[0].Item.Needs == nil || rows[1].Item.Needs != nil ||
			asJSON(*rows[0].Item.Needs) != `[["oven"],["blender","hand_blender"]]` {
			t.Errorf("CSV %q: %v %+v", head, err, rows)
		}
	}
}

func asJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
