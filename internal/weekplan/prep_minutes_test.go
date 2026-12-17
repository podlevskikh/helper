package weekplan_test

import (
	"testing"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

// longStewWeek — budgetWeek с готовкой впрок пн 10:00 на 60 мин (уборка 30 по умолчанию): блюда на несколько дней
// по 50–90 мин, все с морозилкой и make_ahead, чтобы без флага держало только правило минут (H6).
func longStewWeek(prepLink bool) wp.Input {
	mins := []int{50, 60, 75, 90}
	in := budgetWeek(prepLink, func(id uint) wp.Recipe {
		return wp.Recipe{ID: id, DishTypeID: tMain, Active: true, ActiveMin: intp(mins[id-1]), MakeAhead: true,
			FreezerOK: true, FridgeDays: 3, KeepsDays: 3}
	})
	in.Rules.PrepCleanupMin = 30
	in.PrepDays = []wp.PrepDay{{Date: mon, Start: wp.At(10, 0), DurationMin: 60, PersonID: lucia, Working: true}}
	return in
}

func aheadCooks(p wp.Plan) int {
	n := 0
	for _, c := range p.Cooks {
		if c.Slot == nil && len(c.Parts) > 0 {
			n++
		}
	}
	return n
}

// П-8, CR-19: с флагом минуты готовки впрок не складываем — блюдо на 50–90 мин встаёт в день на 60 мин.
// Без флага — как было: 60 − 30 уборки = 30 мин, ничего не влезает.
func TestPrepLink_PrepDayIgnoresMinutes(t *testing.T) {
	in := longStewWeek(true)
	p := wp.Build(in)
	mustValid(t, in, p)
	if aheadCooks(p) == 0 {
		t.Fatalf("flag: no dish moved into the 60-min prep day: %+v", p.Cooks)
	}
	if n := countReason(p, wp.ReasonReplacedFaster); n != 0 {
		t.Fatalf("flag: %d dishes replaced by faster ones", n)
	}

	in = longStewWeek(false)
	p = wp.Build(in)
	mustValid(t, in, p)
	if n := aheadCooks(p); n != 0 {
		t.Fatalf("no flag: %d dishes in the prep day, the minutes rule should keep them out", n)
	}
}

// С флагом «быстрее» не значит «время неизвестно»: рецепт с 0 минут не заменяет долгое блюдо.
func TestPrepLink_FasterSkipsUnknownTime(t *testing.T) {
	build := func(prepLink bool) wp.Plan {
		in := longStewWeek(prepLink)
		in.PrepDays = nil
		in.Slots = in.Slots[:1] // один обед: на два раза не с кем, остаётся только «рецепт быстрее»
		in.Slots[0].Prefer = 1  // в дне стоит рагу на 50 мин
		in.Recipes = append(in.Recipes[:1], wp.Recipe{ID: 5, DishTypeID: tMain, Active: true, FridgeDays: 3, KeepsDays: 3})
		p := wp.Build(in)
		mustValid(t, in, p)
		return p
	}
	for _, s := range build(true).Slots {
		if s.RecipeID == 5 && hasReason(s.Reasons, wp.ReasonReplacedFaster) {
			t.Fatalf("flag: unknown-time recipe picked as faster: %+v", s)
		}
	}
	unknown := 0
	for _, s := range build(false).Slots {
		if s.RecipeID == 5 && hasReason(s.Reasons, wp.ReasonReplacedFaster) {
			unknown++
		}
	}
	if unknown == 0 {
		t.Fatal("no flag: the old behaviour (unknown time counts as faster) changed")
	}
}
