package weekplan_test

import (
	"testing"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

func labelOf(rs []wp.Reason, code string) *wp.Reason {
	for i := range rs {
		if rs[i].Code == code {
			return &rs[i]
		}
	}
	return nil
}

// CR-12 (PL-W50…W54): метки «откуда еда» с параметрами; старые коды на месте.
func TestCR12_Labels(t *testing.T) {
	in := freezerWeek()
	in.Helpers = nil
	in.Stock = []wp.Pack{{ID: 7, RecipeID: 9, DishTypeID: tMain, Halves: 2, Place: wp.Freezer, BestBefore: mon + 90, CookedOn: mon - 10}}
	in.Recipes[3].KeepsDays = 0 // рецепт 4 не лежит
	p := wp.Build(in)
	mustValid(t, in, p)

	mon13 := slotOf(t, p, key(rLunch, mon, 13, 0))
	if r := labelOf(mon13.Reasons, wp.ReasonFromFreezer); r == nil || r.Params["cooked"] != (mon-10).String() ||
		!hasReason(mon13.Reasons, wp.ReasonFromStock) {
		t.Fatalf("from_freezer: %+v", mon13.Reasons)
	}
	var run *wp.Cook
	for i, c := range p.Cooks {
		if len(c.Parts) == 3 && c.Slot != nil {
			run = &p.Cooks[i]
			break
		}
	}
	if run == nil {
		t.Fatal("no 3-day run")
	}
	own := slotOf(t, p, *run.Slot)
	if r := labelOf(own.Reasons, wp.ReasonTwiceTo); r == nil || r.Params["slot"] != run.Parts[1].Slot.String() {
		t.Errorf("twice_to on the cooking slot: %+v", own.Reasons)
	}
	for i, part := range run.Parts {
		r := labelOf(slotOf(t, p, part.Slot).Reasons, wp.ReasonLeftoverDay)
		if r == nil || r.Params["day"] != i+1 || r.Params["of"] != 3 {
			t.Errorf("day %d: %+v", i+1, r)
		}
	}
	for _, s := range p.Slots {
		if s.RecipeID == 4 && s.Source.Kind == wp.SourceCook && !hasReason(s.Reasons, wp.ReasonServeFresh) {
			t.Errorf("keeps 0 without serve_fresh: %+v", s)
		}
	}
	// Пересборка не удваивает метки.
	again := wp.Replan(p, in, wp.SlotKey{})
	for _, s := range again.Slots {
		if countIn(s.Reasons, wp.ReasonLeftoverDay) > 1 || countIn(s.Reasons, wp.ReasonFromFreezer) > 1 || countIn(s.Reasons, wp.ReasonTwiceTo) > 1 {
			t.Fatalf("labels doubled after replan: %+v", s)
		}
	}
	in.PrepLink = false
	for _, code := range []string{wp.ReasonLeftoverDay, wp.ReasonFromFreezer, wp.ReasonServeFresh, wp.ReasonTwiceTo} {
		if countReason(wp.Build(in), code) != 0 {
			t.Errorf("%s without the flag", code)
		}
	}
}

// CR-12: from_prep несёт date (день готовки впрок) рядом со старым prep_date.
func TestCR12_FromPrepDate(t *testing.T) {
	in := prepWeek()
	p := wp.Build(in)
	n := 0
	for _, s := range p.Slots {
		if r := labelOf(s.Reasons, wp.ReasonFromPrep); r != nil {
			n++
			if r.Params["date"] != mon.String() || r.Params["prep_date"] != mon.String() {
				t.Errorf("from_prep params: %+v", r.Params)
			}
		}
	}
	if n == 0 {
		t.Fatal("no from_prep")
	}
}

func countIn(rs []wp.Reason, code string) int {
	n := 0
	for _, r := range rs {
		if r.Code == code {
			n++
		}
	}
	return n
}
