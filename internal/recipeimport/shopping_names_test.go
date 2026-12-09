package recipeimport

import (
	"reflect"
	"testing"

	"podlevskikh/awesomeProject/internal/menu"
)

// knownOnly — предупреждения без check_product, пока словарь отделов не знает английских продуктов (до слияния
// claude/shopping-departments, где словарь на 10 языков). После слияния проверка полная сама.
func knownOnly(ws []Issue) []Issue {
	if menu.Category("Carrot") != menu.CatOther {
		return ws
	}
	var out []Issue
	for _, w := range ws {
		if w.Code != WarnCheck {
			out = append(out, w)
		}
	}
	return out
}

// RIMP-17: названия, с которыми список покупок неудобен, — предупреждения со строками; рецепт сохраняется.
func TestShoppingNameWarnings(t *testing.T) {
	items := Parse(`## Kharcho
Type: Lunch

Ingredients:
Beef — 400 g
Sour cream 10% — 100 g
Boiled chicken breast — 200 g
Pecans/peanuts — 20 g
Vegetable oil for frying and Parmesan (20 g)
Salt and pepper — to taste
Fried onions (crispy) — 10 g
Beef brisket — 400 g

How to cook:
1. Cook.`)
	if len(items) != 1 {
		t.Fatalf("рецептов %d", len(items))
	}
	got := map[string][]string{}
	for _, w := range items[0].Warnings {
		if len(w.Names) > 0 && w.Code != WarnNoQty && w.Code != WarnCheck {
			got[w.Code] = w.Names
		}
	}
	want := map[string][]string{
		WarnMeatCut:      {"Beef"},
		WarnFatPercent:   {"Sour cream 10%"},
		WarnCooked:       {"Boiled chicken breast"},
		WarnAlternatives: {"Pecans/peanuts"},
		WarnTwoProducts:  {"Vegetable oil for frying and Parmesan (20 g)"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("предупреждения %v, ждали %v", got, want)
	}
	if len(items[0].Errors) > 0 {
		t.Errorf("ошибки %v — рецепт должен сохраниться", items[0].Errors)
	}
}

// RIMP-18: продукты, которые сервер не узнал, — предупреждение «проверьте» со строками; подзаголовки и «;» —
// не продукты и не одна строка; рецепт сохраняется.
func TestCheckProducts(t *testing.T) {
	items := Parse(`## Salad
Type: Lunch

Ingredients:
Marinade:
Hot-smoked chiken (thing or breast) — 100 g
Курица — 100 г
Соль
Вода — 100 мл
Qwerty mix — 1 tbsp; Курица — 50 г
(optional)

How to cook:
1. Cook.`)
	if len(items) != 1 || len(items[0].Errors) > 0 {
		t.Fatalf("рецепт должен сохраниться: %+v", items)
	}
	var got []string
	for _, w := range items[0].Warnings {
		if w.Code == WarnCheck {
			got = w.Names
		}
		if w.Code == WarnNoQty {
			t.Errorf("подзаголовки — не продукты без количества: %v", w.Names)
		}
	}
	if want := []string{"Hot-smoked chiken (thing or breast)", "Qwerty mix"}; !reflect.DeepEqual(got, want) {
		t.Errorf("проверить %v, ждали %v", got, want)
	}
	want := "Marinade:\nHot-smoked chiken (thing or breast) — 100 g\nКурица — 100 г\nСоль\nВода — 100 мл\nQwerty mix — 1 tbsp\nКурица — 50 г\n(optional)"
	if items[0].Ingredients != want {
		t.Errorf("ингредиенты %q, ждали %q", items[0].Ingredients, want)
	}
}
