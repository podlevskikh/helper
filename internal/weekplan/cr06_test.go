package weekplan_test

import (
	"testing"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

// freezerWeek — дом с флагом: обед и ужин пн–вс (будни готовит помощница, выходные — владелица), без дней готовки
// впрок; рецепты 1–4 на 30 мин, тефтели (9) морозятся.
func freezerWeek() wp.Input {
	in := week()
	in.PrepLink, in.PrepDays, in.Stock, in.History = true, nil, nil, nil
	in.Helpers = []uint{lucia}
	var slots []wp.Slot
	for _, s := range in.Slots {
		if !s.ForKid && (s.Meal == wp.Lunch || s.Meal == wp.Dinner) {
			slots = append(slots, s)
		}
	}
	in.Slots = slots
	in.Rules.FreshDinners = 0
	in.Recipes = nil
	for id := uint(1); id <= 9; id++ {
		in.Recipes = append(in.Recipes, wp.Recipe{ID: id, DishTypeID: tMain, Active: true, ActiveMin: intp(30), FreezerOK: true, FridgeDays: 3, KeepsDays: 3})
	}
	return in
}

func packSlots(p wp.Plan, id uint) []wp.SlotPlan {
	var out []wp.SlotPlan
	for _, s := range p.Slots {
		if s.Source.Kind == wp.SourcePack && s.Source.PackID == id {
			out = append(out, s)
		}
	}
	return out
}

// CR-06 (PL-W20…W25): заготовка встаёт в любую подходящую еду по П-5.
func TestCR06_PackGoesAnywhere(t *testing.T) {
	pack := func(halves wp.Halves, cooked wp.Date) wp.Pack {
		return wp.Pack{ID: 7, RecipeID: 9, DishTypeID: tMain, Halves: halves, Place: wp.Freezer, BestBefore: mon + 90, CookedOn: cooked}
	}
	t.Run("day without the helper first", func(t *testing.T) {
		in := freezerWeek()
		in.Stock = []wp.Pack{pack(4, mon-10)}
		p := wp.Build(in)
		mustValid(t, in, p)
		got := packSlots(p, 7)
		if len(got) != 1 || got[0].Key.Date < mon+5 || !hasReason(got[0].Reasons, wp.ReasonFromStock) {
			t.Fatalf("pack not on the weekend: %+v", got)
		}
	})
	t.Run("no helper in the home: nearest date", func(t *testing.T) {
		in := freezerWeek()
		in.Helpers = nil
		in.Stock = []wp.Pack{pack(2, mon-10)}
		p := wp.Build(in)
		if got := packSlots(p, 7); len(got) != 1 || got[0].Key.Date != mon || got[0].Key.RoutineID != rLunch {
			t.Fatalf("pack not in the first meal: %+v", got)
		}
	})
	t.Run("more than half over is not placed", func(t *testing.T) {
		in := freezerWeek()
		in.Stock = []wp.Pack{pack(8, mon-10)} // 8 halves = 4 portions into 2 portions
		in.Slots = in.Slots[:2]               // только пн, обед 2 и ужин 4 порции (половинки)
		for i := range in.Slots {
			in.Slots[i].Servings = 4
		}
		if got := packSlots(wp.Build(in), 7); len(got) != 0 {
			t.Fatalf("4 portions into a meal for 2: %+v", got)
		}
	})
	t.Run("same dish not closer than 7 days", func(t *testing.T) {
		in := freezerWeek()
		in.Stock = []wp.Pack{pack(4, mon-10)}
		in.History = []wp.Served{{RecipeID: 9, Date: mon - 1}}
		p := wp.Build(in)
		got := packSlots(p, 7)
		if len(got) != 1 || got[0].Key.Date < mon+6 {
			t.Fatalf("tefteli again within 7 days: %+v", got)
		}
	})
	t.Run("overdue pack goes first with pack_overdue", func(t *testing.T) {
		in := freezerWeek()
		in.Helpers = nil
		late := pack(2, mon-40)
		late.ID = 8
		in.Stock = []wp.Pack{pack(2, mon-10), late}
		in.History = []wp.Served{{RecipeID: 9, Date: mon - 1}}
		p := wp.Build(in)
		mustValid(t, in, p)
		got := packSlots(p, 8)
		if len(got) != 1 || got[0].Key.Date != mon || !hasReason(got[0].Reasons, wp.ReasonPackOverdue) {
			t.Fatalf("overdue pack: %+v", got)
		}
	})
	t.Run("without the flag only stock meals take packs", func(t *testing.T) {
		in := freezerWeek()
		in.PrepLink = false
		in.Stock = []wp.Pack{pack(4, mon-10)}
		if got := packSlots(wp.Build(in), 7); len(got) != 0 {
			t.Fatalf("pack placed without the flag: %+v", got)
		}
	})
}

// CR-06: детские еды «Из запаса» работают как раньше, детский пакет взрослым не уходит.
func TestCR06_KidStockStillWorks(t *testing.T) {
	in := week()
	in.PrepLink = true
	in.Rules.FreshDinners = 0
	p := wp.Build(in)
	mustValid(t, in, p)
	for _, id := range []uint{1, 2} {
		got := packSlots(p, id)
		if len(got) != 1 || !got[0].ForKid {
			t.Fatalf("kid pack %d: %+v", id, got)
		}
	}
}
