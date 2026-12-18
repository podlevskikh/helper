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

// NEW-09 (PL-W49, PL-W52): кастрюля больше серии — остаток заготовками, если П-3 разрешает; серия — один раз для
// «любимое не чаще раза в 7–10 дней».
func TestNEW09_PotRest(t *testing.T) {
	tests := []struct {
		name      string
		yield     wp.Halves
		freezerOK bool
		wantPacks int
	}{
		{"pot for 6 portions, run eats 3: 3 packs of one lunch", 12, true, 3},
		{"pot for 3.5 portions: half a lunch over is not a pack", 7, true, 0},
		{"pot fits the run: nothing over", 6, true, 0},
		{"dish does not freeze: cook just for the run", 12, false, 0},
		{"yield unknown: cook just for the run", 0, true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := freezerWeek()
			for i := range in.Recipes {
				in.Recipes[i].Yield, in.Recipes[i].FreezerOK = tt.yield, tt.freezerOK
			}
			p := wp.Build(in)
			mustValid(t, in, p)
			c := cookOf(t, p, slotOf(t, p, key(rLunch, mon, 13, 0)).Source.CookID)
			if len(c.Parts) != 3 || len(c.Packs) != tt.wantPacks {
				t.Fatalf("run %d parts, %d packs, want 3 and %d: %+v", len(c.Parts), len(c.Packs), tt.wantPacks, c)
			}
			if tt.wantPacks == 0 {
				return
			}
			if !hasReason(c.Reasons, wp.ReasonPotRest) || c.Total != tt.yield {
				t.Fatalf("pot_rest / total %d: %+v", c.Total, c)
			}
			for _, pk := range c.Packs {
				if pk.Place != wp.Freezer || pk.Halves != c.Parts[0].Halves {
					t.Fatalf("pack: %+v", pk)
				}
			}
			if v := wp.NoLostFood(in, p); len(v) != 0 {
				t.Fatal(v)
			}
		})
	}
	t.Run("no room within 4 weeks (П-3): no pack", func(t *testing.T) {
		in := freezerWeek()
		for i := range in.Recipes {
			in.Recipes[i].Yield = 12
		}
		for id := uint(1); id <= 4; id++ { // по 4 заготовки каждого рецепта уже лежат
			for r := uint(1); r <= 9; r++ {
				in.Stock = append(in.Stock, wp.Pack{ID: r*10 + id, RecipeID: r, DishTypeID: tMain, Halves: 40, Place: wp.Freezer,
					BestBefore: mon + 90, CookedOn: mon - 2})
			}
		}
		p := wp.Build(in)
		mustValid(t, in, p)
		for _, c := range p.Cooks {
			if hasReason(c.Reasons, wp.ReasonPotRest) {
				t.Fatalf("pack with no room: %+v", c)
			}
		}
	})
	t.Run("without the flag nothing over", func(t *testing.T) {
		in := freezerWeek()
		in.PrepLink = false
		for i := range in.Recipes {
			in.Recipes[i].Yield = 12
		}
		for _, c := range wp.Build(in).Cooks {
			if len(c.Packs) > 0 {
				t.Fatalf("packs without the flag: %+v", c)
			}
		}
	})
}

func TestNEW09_LovedSeriesOnce(t *testing.T) {
	// Любимое (5★) ели серией пт–вс прошлой недели: до пн 7 дней от дня, когда сварили, — не «слишком скоро».
	in := freezerWeek()
	in.Slots = in.Slots[:1] // обед пн
	for i := range in.Recipes {
		if in.Recipes[i].ID == 1 {
			in.Recipes[i].Rating = 5
		}
	}
	in.History = []wp.Served{{RecipeID: 1, Date: mon - 7}, {RecipeID: 1, Date: mon - 6}, {RecipeID: 1, Date: mon - 5},
		{RecipeID: 2, Date: mon - 20}}
	p := wp.Build(in)
	s := slotOf(t, p, key(rLunch, mon, 13, 0))
	if s.RecipeID != 1 {
		t.Fatalf("loved dish 7 days after its series not picked: %+v", s)
	}
	for _, r := range s.Reasons {
		if r.Code == wp.ReasonRepeatClose && r.Params["loved"] == true {
			t.Fatalf("series counted by its last day: %+v", s.Reasons)
		}
	}
	t.Run("the day after the series is still a close repeat", func(t *testing.T) {
		in := in
		in.History = []wp.Served{{RecipeID: 1, Date: mon - 3}, {RecipeID: 1, Date: mon - 2}, {RecipeID: 1, Date: mon - 1}}
		if s := slotOf(t, wp.Build(in), key(rLunch, mon, 13, 0)); s.RecipeID == 1 {
			t.Fatalf("4th day of the same dish: %+v", s)
		}
	})
}
