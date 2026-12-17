package weekplan_test

import (
	"testing"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

// NEW-09 (PL-W40…W43): блюдо на несколько дней стоит в обеде до 3 дней подряд, готовим один раз.
func TestNEW09_LunchRun(t *testing.T) {
	t.Run("keeps 3: one cook feeds 3 lunches in a row", func(t *testing.T) {
		in := freezerWeek()
		p := wp.Build(in)
		mustValid(t, in, p)
		mon13 := slotOf(t, p, key(rLunch, mon, 13, 0))
		c := cookOf(t, p, mon13.Source.CookID)
		if len(c.Parts) != 3 {
			t.Fatalf("run of %d days: %+v", len(c.Parts), c)
		}
		for i, part := range c.Parts {
			s := slotOf(t, p, part.Slot)
			if part.Slot.Date != mon+wp.Date(i) || s.Key.RoutineID != rLunch || !hasReason(s.Reasons, wp.ReasonLeftoverDay) {
				t.Errorf("day %d: %+v", i+1, s)
			}
			if i > 0 && (part.Place != wp.Fridge || hasReason(s.Reasons, wp.ReasonRepeatClose)) {
				t.Errorf("day %d place %s / repeat penalty: %+v", i+1, part.Place, s.Reasons)
			}
		}
		if v := wp.NoLostFood(in, p); len(v) != 0 {
			t.Fatal(v)
		}
	})
	t.Run("keeps 2 or short fridge window: no run beyond it", func(t *testing.T) {
		in := freezerWeek()
		for i := range in.Recipes {
			in.Recipes[i].KeepsDays = 2
		}
		p := wp.Build(in)
		mustValid(t, in, p)
		for _, s := range p.Slots {
			for _, r := range s.Reasons {
				if r.Code == wp.ReasonLeftoverDay && r.Params["of"] == 3 {
					t.Fatalf("3-day run with keeps 2: %+v", s)
				}
			}
		}
	})
	t.Run("a dish already in the day breaks the run", func(t *testing.T) {
		in := freezerWeek()
		for i := range in.Slots {
			if s := &in.Slots[i]; s.Key.Date == mon+1 && s.Meal == wp.Lunch {
				s.Prefer = 5
			}
		}
		p := wp.Build(in)
		mustValid(t, in, p)
		if s := slotOf(t, p, key(rLunch, mon+1, 13, 0)); s.RecipeID != 5 || s.Source.Kind != wp.SourceCook {
			t.Fatalf("shown dish replaced by the run: %+v", s)
		}
	})
	t.Run("without the flag no runs", func(t *testing.T) {
		in := freezerWeek()
		in.PrepLink = false
		if countReason(wp.Build(in), wp.ReasonLeftoverDay) != 0 {
			t.Fatal("run without the flag")
		}
	})
}
