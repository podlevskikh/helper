package weekplan_test

import (
	"testing"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

// prepWeek — freezerWeek с готовкой впрок в пн 10:00 на 4 часа: обеды и ужины, рецепты держат вкус 3 дня.
func prepWeek() wp.Input {
	in := freezerWeek()
	in.Rules.FreshDinners = 0
	in.PrepDays = []wp.PrepDay{{Date: mon, Start: wp.At(10, 0), DurationMin: 240, PersonID: lucia, Working: true}}
	return in
}

func prepCooks(p wp.Plan) []wp.Cook {
	var out []wp.Cook
	for _, c := range p.Cooks {
		if c.Slot == nil {
			out = append(out, c)
		}
	}
	return out
}

// CR-16 (PL-W30…W36): состав готовки впрок из меню.
func TestCR16_PrepFromMenu(t *testing.T) {
	t.Run("keeps 3 dishes of mon..thu move in, portions stay in their meals", func(t *testing.T) {
		in := prepWeek()
		p := wp.Build(in)
		mustValid(t, in, p)
		cooks := prepCooks(p)
		if len(cooks) == 0 || len(cooks) > 6 {
			t.Fatalf("prep cooks: %d", len(cooks))
		}
		for _, c := range cooks {
			for _, part := range c.Parts {
				if part.Slot.Date > mon+3 || part.Place == wp.Freezer {
					t.Errorf("part outside the window d+3: %+v", part)
				}
				s := slotOf(t, p, part.Slot)
				if !hasReason(s.Reasons, wp.ReasonFromPrep) {
					t.Errorf("slot %s without from_prep: %+v", s.Key, s.Reasons)
				}
			}
		}
		if v := wp.NoLostFood(in, p); len(v) != 0 {
			t.Fatal(v)
		}
	})
	t.Run("keeps 0 and keeps 1 stay in their meals", func(t *testing.T) {
		in := prepWeek()
		for i := range in.Recipes {
			in.Recipes[i].KeepsDays = i % 2 // 0 и 1
		}
		p := wp.Build(in)
		mustValid(t, in, p)
		for _, c := range prepCooks(p) {
			if c.Parts != nil {
				t.Fatalf("short-lived dish cooked ahead: %+v", c)
			}
		}
	})
	t.Run("at most 6 positions", func(t *testing.T) {
		in := prepWeek()
		in.PrepDays[0].DurationMin = 600
		for _, s := range in.Slots { // второе блюдо ужина: кандидатов больше 6
			if s.Meal == wp.Dinner {
				s.Key.Position = 1
				in.Slots = append(in.Slots, s)
			}
		}
		p := wp.Build(in)
		mustValid(t, in, p)
		if n := len(prepCooks(p)); n != 6 {
			t.Fatalf("positions %d, want 6", n)
		}
	})
	t.Run("busy day: positions of another week's plan count", func(t *testing.T) {
		in := prepWeek()
		in.PrepDays[0].DurationMin = 600
		in.PrepDays[0].Busy = 4
		p := wp.Build(in)
		mustValid(t, in, p)
		if n := len(prepCooks(p)); n != 2 {
			t.Fatalf("positions %d, want 2", n)
		}
	})
	t.Run("one position doubled into the freezer when next week has < 2 packs", func(t *testing.T) {
		in := prepWeek()
		p := wp.Build(in)
		mustValid(t, in, p)
		packs := 0
		for _, c := range prepCooks(p) {
			packs += len(c.Packs)
			if len(c.Packs) > 0 && !hasReason(c.Reasons, wp.ReasonPrepDouble) {
				t.Errorf("pack without prep_double: %+v", c)
			}
		}
		if packs != 1 {
			t.Fatalf("packs %d, want 1", packs)
		}
		in.Stock = []wp.Pack{
			{ID: 1, RecipeID: 9, DishTypeID: tMain, Halves: 4, Place: wp.Freezer, BestBefore: mon + 90, CookedOn: mon - 2},
			{ID: 2, RecipeID: 8, DishTypeID: tMain, Halves: 4, Place: wp.Freezer, BestBefore: mon + 90, CookedOn: mon - 2},
		}
		in.Slots = in.Slots[:4] // заготовки остаются на следующую неделю: место им в этой не даём
		for _, c := range prepCooks(wp.Build(in)) {
			if len(c.Packs) > 0 {
				t.Fatalf("doubled with 2 packs waiting: %+v", c)
			}
		}
	})
	t.Run("helper off that day: nothing for her, admin sees prep_day_off", func(t *testing.T) {
		in := prepWeek()
		in.PrepDays[0].Working = false
		p := wp.Build(in)
		mustValid(t, in, p)
		if len(prepCooks(p)) != 0 || !hasReason(p.Warnings, wp.WarnPrepDayOff) {
			t.Fatalf("prep on a day off: %+v / %+v", prepCooks(p), p.Warnings)
		}
	})
	t.Run("window into an unapproved next week: approve_for_fridge_food", func(t *testing.T) {
		in := prepWeek()
		in.PrepDays[0].Date = sun
		if p := wp.Build(in); !hasReason(p.Warnings, wp.WarnApproveForFridge) {
			t.Fatalf("no warning: %+v", p.Warnings)
		}
		in.NextApproved = true
		if p := wp.Build(in); hasReason(p.Warnings, wp.WarnApproveForFridge) {
			t.Fatal("warning while next week is approved")
		}
	})
	t.Run("without the flag nothing moves", func(t *testing.T) {
		in := prepWeek()
		in.PrepLink = false
		for _, c := range prepCooks(wp.Build(in)) {
			t.Fatalf("prep cook without the flag: %+v", c)
		}
	})
}
