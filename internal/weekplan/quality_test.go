package weekplan_test

import (
	"testing"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

// Метрики стенда считаются по входу и готовому плану: повторы, обеды из остатка, перебор времени, оценки.
func TestMeasure(t *testing.T) {
	lunch := func(d wp.Date) wp.SlotKey { return wp.SlotKey{RoutineID: 5, Date: d, Time: wp.At(13, 0), Position: 1} }
	dinner := func(d wp.Date) wp.SlotKey { return wp.SlotKey{RoutineID: 9, Date: d, Time: wp.At(18, 30), Position: 1} }
	in := wp.Input{
		Week: mon,
		Slots: []wp.Slot{
			{Key: dinner(mon), Meal: wp.Dinner, Feed: wp.FeedCook},
			{Key: lunch(mon + 1), Meal: wp.Lunch, Feed: wp.FeedCook},
			{Key: dinner(mon + 2), Meal: wp.Dinner, Feed: wp.FeedCook},
			{Key: lunch(mon + 3), Meal: wp.Lunch, Feed: wp.FeedCook},
		},
		Recipes: []wp.Recipe{
			{ID: 1, Rating: 5, Products: []string{"Salmon", "Lemon"}, Protein: "fish"},
			{ID: 2, Products: []string{"Lemon"}, Protein: "fish"},
		},
		History: []wp.Served{{RecipeID: 1, Date: mon - 3}},
		OnHand:  []wp.OnHand{{Product: "salmon", UseBy: mon + 1}},
	}
	d0, l3 := dinner(mon), lunch(mon+3)
	p := wp.Plan{
		Slots: []wp.SlotPlan{
			{Key: dinner(mon), RecipeID: 1, Source: wp.Source{Kind: wp.SourceCook, CookID: "a"}},
			{Key: lunch(mon + 1), RecipeID: 1, Source: wp.Source{Kind: wp.SourcePart, CookID: "a"}},
			{Key: dinner(mon + 2), RecipeID: 1, Source: wp.Source{Kind: wp.SourceCook, CookID: "b"}},
			{Key: lunch(mon + 3), RecipeID: 2, Source: wp.Source{Kind: wp.SourceCook, CookID: "c"}},
		},
		Cooks: []wp.Cook{
			{ID: "a", RecipeID: 1, Date: mon, Slot: &d0, Parts: []wp.Part{{Slot: dinner(mon)}, {Slot: lunch(mon + 1)}}},
			{ID: "b", RecipeID: 1, Date: mon + 2, Parts: []wp.Part{{Slot: dinner(mon + 2)}}},
			{ID: "c", RecipeID: 2, Date: mon + 3, Slot: &l3, Parts: []wp.Part{{Slot: lunch(mon + 3)}}},
		},
		Minutes: []wp.DayMinutes{{Date: mon, CookMin: 90, BudgetMin: 60}, {Date: mon + 1, CookMin: 30, BudgetMin: 60}},
	}
	q := wp.Measure(in, p)
	want := wp.Quality{Slots: 4, AdultRepeats: 1, CloseRepeats: 1, LastWeekOverlap: 1, DaysOverBudget: 1, OverMinSum: 30,
		OverMinMax: 30, LunchFromScratch: 1, LunchFromOther: 1, OnHandWithDate: 1, OnHandSpentInTime: 1,
		SingleUseProducts: 0, Products: 2, Cooks: 3, AvgRating: 5, Loved: 2, NewRecipes: 1, Proteins: 1, ProteinStreak: 1}
	if q != want {
		t.Fatalf("метрики:\n got %+v\nwant %+v", q, want)
	}
}
