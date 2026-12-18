package weekplan_test

import (
	"slices"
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

// prefer — блюдо «уже в дне» черновика (CR-02) у еды r в день d: план его оставляет, пока ничего лучше нет.
func prefer(in *wp.Input, r uint, d wp.Date, recipe uint) {
	for i := range in.Slots {
		if s := &in.Slots[i]; s.Key.RoutineID == r && s.Key.Date == d {
			s.Prefer = recipe
		}
	}
}

func prepRecipes(p wp.Plan, id uint) (cooks, packs int) {
	for _, c := range prepCooks(p) {
		if c.RecipeID == id {
			cooks++
			packs += len(c.Packs)
		}
	}
	return cooks, packs
}

// CR-16 (PL-W38, PL-W39, PL-W48): соус, маринад и фарш — только к блюду меню; сырая рыба и курица — не в холодильник
// впрок; готовка впрок не состоялась — одна готовка супа на несколько обедов.
func TestCR16_PrepRules(t *testing.T) {
	const sauce = 9
	sauceWeek := func(needed bool) wp.Input {
		in := prepWeek()
		for i := range in.Recipes {
			if in.Recipes[i].ID == sauce {
				in.Recipes[i].Component = wp.ComponentSauce
			} else {
				in.Recipes[i].FreezerOK = false // вдвое можно только соус
			}
			if needed && in.Recipes[i].ID == 8 {
				in.Recipes[i].Needs = []uint{sauce}
			}
		}
		prefer(&in, rDinner, mon+1, sauce) // соус стоит в ужине вт: без правила он ушёл бы в готовку впрок
		prefer(&in, rDinner, mon+2, 8)     // блюдо, которому соус нужен, — ужин ср
		return in
	}
	tests := []struct {
		name       string
		needed     bool
		wantCooked int
	}{
		{"sauce nobody in the window needs stays out of the prep day", false, 0},
		{"sauce for a menu dish in the window goes in, never doubled into stock", true, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := sauceWeek(tt.needed)
			p := wp.Build(in)
			mustValid(t, in, p)
			cooks, packs := prepRecipes(p, sauce)
			if cooks != tt.wantCooked || packs != 0 {
				t.Fatalf("sauce in the prep day: cooks %d packs %d, want %d and 0", cooks, packs, tt.wantCooked)
			}
		})
	}
	t.Run("sauce needed only after the window stays out", func(t *testing.T) {
		in := sauceWeek(false)
		for i := range in.Recipes {
			if in.Recipes[i].ID == 8 {
				in.Recipes[i].Needs = []uint{sauce}
			}
		}
		for i := range in.Slots { // блюдо с соусом — только в сб, за окном d+3
			if s := &in.Slots[i]; s.Prefer == 8 {
				s.Prefer = 0
			}
		}
		prefer(&in, rDinner, mon+5, 8)
		in.Recipes = append(in.Recipes[:7], in.Recipes[8:]...) // 8 — только там, где его поставили (Prefer)
		in.Recipes = append(in.Recipes, wp.Recipe{ID: 8, DishTypeID: tMain, Active: true, ActiveMin: intp(30), FridgeDays: 3,
			KeepsDays: 3, Needs: []uint{sauce}, Rating: 1.5})
		p := wp.Build(in)
		mustValid(t, in, p)
		if cooks, _ := prepRecipes(p, sauce); cooks != 0 {
			t.Fatalf("sauce cooked for a dish beyond d+3: %+v", prepCooks(p))
		}
	})
	t.Run("raw fish and chicken: no fridge part from the prep day", func(t *testing.T) {
		in := prepWeek()
		for i := range in.Recipes {
			in.Recipes[i].RawProtein = true
		}
		p := wp.Build(in)
		mustValid(t, in, p)
		for _, c := range prepCooks(p) {
			for _, part := range c.Parts {
				if part.Place == wp.Fridge {
					t.Fatalf("raw fish/chicken cooked ahead to the fridge: %+v", c)
				}
			}
		}
		if v := wp.NoLostFood(in, p); len(v) != 0 {
			t.Fatal(v)
		}
	})
	t.Run("raw chicken as a marinade for a menu dish may wait in the fridge", func(t *testing.T) {
		in := sauceWeek(true)
		for i := range in.Recipes {
			if in.Recipes[i].ID == sauce {
				in.Recipes[i].Component, in.Recipes[i].RawProtein = wp.ComponentMarinade, true
			}
		}
		p := wp.Build(in)
		mustValid(t, in, p)
		if cooks, _ := prepRecipes(p, sauce); cooks != 1 {
			t.Fatalf("marinade not in the prep day: %+v", prepCooks(p))
		}
	})
}

// lunchCooks — готовки, которые кормят взрослые обеды пн–ср.
func lunchCooks(p wp.Plan) map[string]int {
	out := map[string]int{}
	for _, s := range p.Slots {
		if s.Key.RoutineID == rLunch && s.Key.Date <= mon+2 {
			out[s.Source.CookID]++
		}
	}
	return out
}

// CR-16 (PL-W39): готовка впрок не состоялась — её суп на пн–ср варят один раз, а не три.
func TestCR16_PrepMissedOneSoup(t *testing.T) {
	in := freezerWeek()
	in.PrepDays = []wp.PrepDay{{Date: mon, Start: wp.At(8, 0), DurationMin: 120, PersonID: lucia, Working: true}}
	t.Run("rebuilt without the prep day: one pot for the lunches", func(t *testing.T) {
		p := wp.Build(in)
		var changed []wp.SlotKey
		for _, c := range prepCooks(p) {
			for _, part := range c.Parts {
				changed = append(changed, part.Slot)
			}
		}
		if len(changed) == 0 {
			t.Fatal("nothing in the prep day")
		}
		gone := in
		gone.PrepDays = nil
		for _, k := range changed {
			p = wp.Replan(p, gone, k)
		}
		mustValid(t, gone, p)
		if got := lunchCooks(p); len(got) != 1 {
			t.Fatalf("lunches mon..wed fed by %d cooks: %v", len(got), got)
		}
	})
	t.Run("the soup came back into the days (approved week): one pot, not three", func(t *testing.T) {
		gone := in
		gone.PrepDays = nil
		gone.Slots = slices.Clone(in.Slots)
		for i := range gone.Slots {
			if s := &gone.Slots[i]; s.Key.RoutineID == rLunch && s.Key.Date <= mon+2 {
				s.Pin, s.Shown = 4, true
			}
		}
		p := wp.Build(gone)
		mustValid(t, gone, p)
		got := lunchCooks(p)
		if len(got) != 1 {
			t.Fatalf("lunches mon..wed fed by %d cooks: %v", len(got), got)
		}
		for id := range got {
			if c := cookOf(t, p, id); c.RecipeID != 4 || len(c.Parts) != 3 {
				t.Fatalf("soup cook: %+v", c)
			}
		}
		if v := wp.NoLostFood(gone, p); len(v) != 0 {
			t.Fatal(v)
		}
	})
	t.Run("draft week: the soup shown in three lunches is one pot", func(t *testing.T) {
		gone := in
		gone.PrepDays = nil
		gone.Slots = slices.Clone(in.Slots)
		for i := range gone.Slots {
			if s := &gone.Slots[i]; s.Key.RoutineID == rLunch && s.Key.Date <= mon+2 {
				s.Prefer = 4
			}
		}
		p := wp.Build(gone)
		mustValid(t, gone, p)
		if got := lunchCooks(p); len(got) != 1 {
			t.Fatalf("lunches mon..wed fed by %d cooks: %v", len(got), got)
		}
		if s := slotOf(t, p, key(rLunch, mon+1, 13, 0)); s.RecipeID != 4 || hasReason(s.Reasons, wp.ReasonDishChanged) {
			t.Fatalf("tue lunch: %+v", s)
		}
	})
	t.Run("a pin made by a person keeps its own cook", func(t *testing.T) {
		gone := in
		gone.PrepDays = nil
		gone.Slots = slices.Clone(in.Slots)
		for i := range gone.Slots {
			if s := &gone.Slots[i]; s.Key.RoutineID == rLunch && s.Key.Date <= mon+2 {
				s.Pin = 4
			}
		}
		if got := lunchCooks(wp.Build(gone)); len(got) != 3 {
			t.Fatalf("person's pins merged: %v", got)
		}
	})
}
