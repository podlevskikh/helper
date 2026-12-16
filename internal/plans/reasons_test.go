package plans

import (
	"testing"

	"podlevskikh/awesomeProject/internal/weekplan"
)

// Блюдо уже в дне: новая сборка берёт из прошлого плана только причины о рецепте, а не об источнике (остаток ужина).
func TestCarryReasons(t *testing.T) {
	k := weekplan.SlotKey{RoutineID: 1, Date: weekplan.DateOf(2026, 12, 15), Time: weekplan.At(13, 0), Position: 1}
	prev := weekplan.Plan{Slots: []weekplan.SlotPlan{{Key: k, RecipeID: 7, Reasons: []weekplan.Reason{
		{Code: weekplan.ReasonLoved, Params: map[string]any{"rating": 5.0}},
		{Code: weekplan.ReasonLeftover, Params: map[string]any{"cook_id": "m:x"}}}}}}
	core := weekplan.Plan{Slots: []weekplan.SlotPlan{{Key: k, RecipeID: 7, Reasons: []weekplan.Reason{{Code: weekplan.ReasonInDay}}}}}
	carryReasons(prev, &core)
	if rs := core.Slots[0].Reasons; len(rs) != 1 || rs[0].Code != weekplan.ReasonLoved {
		t.Fatalf("reasons: %+v", rs)
	}
	// Другой рецепт — причина остаётся «уже в дне».
	core.Slots[0].RecipeID, core.Slots[0].Reasons = 8, []weekplan.Reason{{Code: weekplan.ReasonInDay}}
	carryReasons(prev, &core)
	if rs := core.Slots[0].Reasons; rs[0].Code != weekplan.ReasonInDay {
		t.Fatalf("other recipe: %+v", rs)
	}
}

// Обед — остаток ужина: сверка считает его частью другой еды и не пересобирает из-за типа блюда.
func TestFedByOtherMeal(t *testing.T) {
	d := weekplan.SlotKey{RoutineID: 9, Date: weekplan.DateOf(2026, 12, 14), Time: weekplan.At(18, 30), Position: 1}
	l := weekplan.SlotKey{RoutineID: 5, Date: weekplan.DateOf(2026, 12, 15), Time: weekplan.At(13, 0), Position: 1}
	p := &Plan{}
	p.Core.Cooks = []weekplan.Cook{{ID: "m:d", Slot: &d}}
	if !p.fedByOtherMeal(weekplan.SlotPlan{Key: l, Source: weekplan.Source{Kind: weekplan.SourcePart, CookID: "m:d"}}) {
		t.Fatal("leftover lunch is fed by the dinner")
	}
	if p.fedByOtherMeal(weekplan.SlotPlan{Key: d, Source: weekplan.Source{Kind: weekplan.SourceCook, CookID: "m:d"}}) {
		t.Fatal("the dinner itself is not")
	}
}
