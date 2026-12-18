package plans

import (
	"testing"

	"podlevskikh/awesomeProject/internal/weekplan"
)

// CR-20, проверка безопасности 115147de: сравнение черновика с утверждённым видит, кто готовит. Черновик, где поменялся
// только повар, — изменение: сверка и обход планировщика его не убирают. Причины и минуты — не изменение.
func TestSameFromSeesCook(t *testing.T) {
	wed := weekplan.DateOf(2026, 11, 25)
	k := weekplan.SlotKey{RoutineID: 1, Date: wed, Time: weekplan.At(19, 0), Position: 1}
	plan := func(person uint, mins int, why string) weekplan.Plan {
		return weekplan.Plan{
			Slots: []weekplan.SlotPlan{{Key: k, Servings: 4, RecipeID: 7, Source: weekplan.Source{Kind: weekplan.SourceCook, CookID: "m:1"}}},
			Cooks: []weekplan.Cook{{ID: "m:1", RecipeID: 7, Mode: weekplan.Regular, Slot: &k, Date: wed, Total: 4, ActiveMin: mins,
				PersonID: person, Parts: []weekplan.Part{{Slot: k, Halves: 4}}, Reasons: []weekplan.Reason{{Code: why}}}},
		}
	}
	if !SameFrom(plan(3, 30, "picked"), plan(3, 45, "loved"), wed) {
		t.Error("минуты и причины посчитаны изменением")
	}
	if SameFrom(plan(3, 30, "picked"), plan(4, 30, "picked"), wed) {
		t.Error("другой повар не посчитан изменением: черновик убрали бы")
	}
	if !SameFrom(plan(3, 30, "picked"), plan(4, 30, "picked"), wed+1) {
		t.Error("прошедший день посчитан изменением")
	}
}
