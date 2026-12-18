package weekplan_test

import (
	"testing"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

// bought — покупное без рецепта (NEW-06): пельмени, 4 порции, тип «основное», в морозилке до конца срока.
func bought(needsSide bool) wp.Pack {
	return wp.Pack{ID: 77, DishTypeID: tMain, Halves: 4, Place: wp.Freezer, BestBefore: mon + 60, CookedOn: mon - 1, NeedsSide: needsSide}
}

func withSides(in wp.Input) wp.Input {
	in.Recipes = append(in.Recipes, wp.Recipe{ID: 50, DishTypeID: 40, Active: true, ActiveMin: intp(20), Side: true},
		wp.Recipe{ID: 51, DishTypeID: 40, Active: true, ActiveMin: intp(15), Side: true, Audience: wp.Child})
	return in
}

// NEW-06 (PL-W53…W56): покупное без рецепта ставится планом, как заготовка; «нужен гарнир» — свежий гарнир в ту же еду.
func TestNEW06_BoughtFood(t *testing.T) {
	t.Run("STOCK-1: bought dumplings with a dish type go into a meal, nothing to buy for them", func(t *testing.T) {
		in := freezerWeek()
		in.Stock = []wp.Pack{bought(false)}
		p := wp.Build(in)
		mustValid(t, in, p)
		got := packSlots(p, 77)
		if len(got) != 1 || got[0].RecipeID != 0 || !hasReason(got[0].Reasons, wp.ReasonFromStock) {
			t.Fatalf("bought pack not placed: %+v", got)
		}
		for _, c := range p.Cooks {
			if c.Slot != nil && *c.Slot == got[0].Key {
				t.Fatalf("a cook in the meal of the bought pack: %+v", c)
			}
		}
		if v := wp.NoLostFood(in, p); len(v) != 0 {
			t.Fatal(v)
		}
	})
	t.Run("STOCK-2: without a dish type it stays in stock", func(t *testing.T) {
		in := freezerWeek()
		pk := bought(false)
		pk.DishTypeID = 0
		in.Stock = []wp.Pack{pk}
		if got := packSlots(wp.Build(in), 77); len(got) != 0 {
			t.Fatalf("pack without a type placed: %+v", got)
		}
	})
	t.Run("never to the kid", func(t *testing.T) {
		in := week()
		in.PrepLink = true
		pk := bought(false)
		pk.Halves, pk.BeforeSalt = 1, true
		in.Stock = append(in.Stock, pk)
		p := wp.Build(in)
		mustValid(t, in, p)
		for _, s := range packSlots(p, 77) {
			if s.ForKid {
				t.Fatalf("bought food to the kid: %+v", s)
			}
		}
	})
	t.Run("needs a side: a fresh side cooked in the same meal, its products bought", func(t *testing.T) {
		in := withSides(freezerWeek())
		in.Stock = []wp.Pack{bought(true)}
		p := wp.Build(in)
		mustValid(t, in, p)
		got := packSlots(p, 77)
		if len(got) != 1 || !hasReason(got[0].Reasons, wp.ReasonSideAdded) {
			t.Fatalf("no side_added: %+v", got)
		}
		k := got[0].Key
		side := cookOf(t, p, "side:"+k.String())
		if side.RecipeID != 50 || side.Slot == nil || *side.Slot != k || side.Total != got[0].Servings || side.Date != k.Date {
			t.Fatalf("side cook: %+v", side)
		}
		bought := false
		for _, pu := range p.Purchases() {
			bought = bought || pu.RecipeID == 50 && pu.Date == k.Date
		}
		if !bought {
			t.Fatalf("side not in purchases: %+v", p.Purchases())
		}
		if v := wp.NoLostFood(in, p); len(v) != 0 {
			t.Fatal(v)
		}
		// Пересборка соседней еды гарнир не теряет и не удваивает.
		q := wp.Replan(p, in, key(rDinner, mon, 18, 30))
		mustValid(t, in, q)
		n := 0
		for _, c := range q.Cooks {
			if c.RecipeID == 50 {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("sides after replan: %d", n)
		}
	})
	t.Run("whole dish: no side", func(t *testing.T) {
		in := withSides(freezerWeek())
		in.Stock = []wp.Pack{bought(false)}
		for _, c := range wp.Build(in).Cooks {
			if c.RecipeID == 50 {
				t.Fatalf("side for a whole dish: %+v", c)
			}
		}
	})
	t.Run("needs a side, no side recipe in the home: side_needed", func(t *testing.T) {
		in := freezerWeek()
		in.Stock = []wp.Pack{bought(true)}
		p := wp.Build(in)
		mustValid(t, in, p)
		if got := packSlots(p, 77); len(got) != 1 || !hasReason(got[0].Reasons, wp.ReasonSideNeeded) {
			t.Fatalf("no side_needed: %+v", got)
		}
	})
	t.Run("without the flag bought food is not placed", func(t *testing.T) {
		in := withSides(freezerWeek())
		in.PrepLink = false
		in.Stock = []wp.Pack{bought(true)}
		p := wp.Build(in)
		if got := packSlots(p, 77); len(got) != 0 || countReason(p, wp.ReasonSideAdded) != 0 {
			t.Fatalf("placed without the flag: %+v", got)
		}
	})
}
