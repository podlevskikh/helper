package recipeimport

import (
	"reflect"
	"testing"
)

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
		if len(w.Names) > 0 && w.Code != WarnNoQty {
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
