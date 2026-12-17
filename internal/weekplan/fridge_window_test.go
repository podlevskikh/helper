package weekplan_test

import (
	"testing"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

// maxFridgeDays — самая дальняя часть холодильника в плане (дней после готовки).
func maxFridgeDays(p wp.Plan) int {
	n := 0
	for _, c := range p.Cooks {
		for _, part := range c.Parts {
			if part.Place == wp.Fridge {
				n = max(n, int(part.Slot.Date-c.Date))
			}
		}
	}
	return n
}

// PL-B36: с флагом пачки готовка на несколько раз держит часть в холодильнике по окну порции П-1 (keeps 3 → до d+3),
// а не по общему Rules.FridgeDays = 1; без флага — как было.
func TestPrepLink_TwiceUsesPortionWindow(t *testing.T) {
	stew := func(id uint) wp.Recipe {
		return wp.Recipe{ID: id, DishTypeID: tMain, Active: true, ActiveMin: intp(30), FridgeDays: 3, KeepsDays: 3}
	}
	build := func(flag bool) wp.Plan {
		in := budgetWeek(flag, stew)
		// Ужины пн и ср, во вторник еды нет; бюджет меньше одной готовки — ср кормит готовка пн (через 2 дня).
		in.Slots = nil
		for _, d := range []wp.Date{mon, mon + 2} {
			in.Slots = append(in.Slots,
				wp.Slot{Key: key(rDinner, d, 18, 30), Servings: 4, DishTypes: []uint{tMain}, Meal: wp.Dinner, Feed: wp.FeedCook, CookID: lucia})
		}
		in.Rules.BudgetMin = 20
		in.PrepDays = nil
		p := wp.Build(in)
		mustValid(t, in, p)
		return p
	}
	if n := maxFridgeDays(build(false)); n > 1 {
		t.Errorf("без флага часть холодильника через %d дня", n)
	}
	if n := maxFridgeDays(build(true)); n < 2 {
		t.Errorf("с флагом окно П-1 не используется: самая дальняя часть через %d дн.", n)
	}
}
