package plans

import (
	"testing"

	"podlevskikh/awesomeProject/internal/weekplan"
)

// WP-40: причина «Блюдо побыстрее вместо «…»» называет заменённый рецепт, которого в плане уже нет (выкатка 17).
func TestWithRecipeNames(t *testing.T) {
	core := []weekplan.Reason{
		{Code: weekplan.ReasonReplacedFaster, Params: map[string]any{"from_recipe": uint(7), "over_budget_min": 25}},
		{Code: weekplan.ReasonAnchorForKid, Params: map[string]any{"from_recipe": float64(8)}}, // так приходит из JSON
		{Code: weekplan.ReasonKidRefused, Params: map[string]any{"recipe_id": uint(9)}},
	}
	if got := fromRecipes(core); len(got) != 2 || got[0] != 7 || got[1] != 8 {
		t.Fatalf("fromRecipes = %v, want [7 8]", got)
	}
	out := withRecipeNames(core, map[uint]string{7: "Гуляш", 8: "Суп"})
	if out[0].Params["from_recipe_name"] != "Гуляш" || out[1].Params["from_recipe_name"] != "Суп" {
		t.Fatalf("names not filled: %v", out)
	}
	if _, ok := out[2].Params["from_recipe_name"]; ok {
		t.Fatal("reason without from_recipe must not get a name")
	}
	if _, ok := core[0].Params["from_recipe_name"]; ok {
		t.Fatal("core reasons must stay unchanged")
	}
	if withRecipeNames(nil, nil) == nil {
		t.Fatal("no reasons must be an empty list, not null")
	}
}
