package weekplan_test

import (
	"testing"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

// CR-15 и П-3 (PL-20…PL-23): с флагом пачки план не читает make_ahead. Впрок — keeps_days ≥ 2 (холодильник) или
// freezer_ok (морозилка); keeps_days = 0 не бывает в twice и ahead. Без флага — как было (REG-00).

// noKeeps0Ahead — П-3: у готовки «к столу» (keeps 0) нет режима twice или ahead.
func noKeeps0Ahead(t *testing.T, in wp.Input, p wp.Plan) {
	t.Helper()
	keeps := map[uint]int{}
	for _, r := range in.Recipes {
		keeps[r.ID] = r.KeepsDays
	}
	for _, c := range p.Cooks {
		if (c.Mode == wp.Twice || c.Mode == wp.Ahead) && keeps[c.RecipeID] < 1 {
			t.Errorf("cook %s of recipe %d (keeps 0) in mode %s", c.ID, c.RecipeID, c.Mode)
		}
	}
}

func countReason(p wp.Plan, code string) int {
	n := 0
	for _, s := range p.Slots {
		if hasReason(s.Reasons, code) {
			n++
		}
	}
	return n
}

// budgetWeek — два дня: обед без вида и ужин, бюджет 40 мин, все рецепты по 30 мин (как в TestBuild_Budget).
func budgetWeek(prepLink bool, recipe func(id uint) wp.Recipe) wp.Input {
	in := week()
	in.Slots, in.Stock, in.History = nil, nil, nil
	for d := mon; d <= mon+1; d++ {
		in.Slots = append(in.Slots,
			wp.Slot{Key: key(rLunch, d, 13, 0), Servings: 2, DishTypes: []uint{tMain}, Feed: wp.FeedCook, CookID: lucia},
			wp.Slot{Key: key(rDinner, d, 18, 30), Servings: 4, DishTypes: []uint{tMain}, Meal: wp.Dinner, Feed: wp.FeedCook, CookID: lucia})
	}
	in.Rules.FreshDinners = 1
	in.Rules.BudgetMin = 40
	in.Recipes = nil
	for id := uint(1); id <= 4; id++ {
		in.Recipes = append(in.Recipes, recipe(id))
	}
	in.PrepLink = prepLink
	return in
}

func TestPrepLink_MoveToPrepByKeeps(t *testing.T) {
	stew := func(makeAhead bool, keeps int) func(uint) wp.Recipe {
		return func(id uint) wp.Recipe {
			return wp.Recipe{ID: id, DishTypeID: tMain, Active: true, ActiveMin: intp(30), MakeAhead: makeAhead,
				FreezerOK: true, FridgeDays: 3, KeepsDays: keeps}
		}
	}
	for _, c := range []struct {
		name      string
		flag      bool
		makeAhead bool
		keeps     int
		moved     bool
	}{
		{"flag: keeps 3 without make_ahead moves", true, false, 3, true},
		{"flag: keeps 0 with make_ahead never moves", true, true, 0, false},
		{"no flag: make_ahead decides as before", false, true, 0, true},
		{"no flag: without make_ahead stays", false, false, 3, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := budgetWeek(c.flag, stew(c.makeAhead, c.keeps))
			p := wp.Build(in)
			mustValid(t, in, p)
			// С флагом еда на несколько дней уходит в готовку впрок и без перебора бюджета (CR-16, from_prep).
			if got := countReason(p, wp.ReasonMovedToPrep)+countReason(p, wp.ReasonFromPrep) > 0; got != c.moved {
				t.Fatalf("moved %v, want %v: %+v", got, c.moved, p.Slots)
			}
			if c.flag {
				noKeeps0Ahead(t, in, p)
			}
		})
	}
	// Холодильник — только keeps ≥ 2: keeps 1 без морозилки в день готовки впрок не идёт.
	in := budgetWeek(true, func(id uint) wp.Recipe {
		return wp.Recipe{ID: id, DishTypeID: tMain, Active: true, ActiveMin: intp(30), FridgeDays: 3, KeepsDays: 1}
	})
	for _, c := range wp.Build(in).Cooks {
		if c.Mode == wp.Ahead {
			for _, part := range c.Parts {
				if part.Place == wp.Fridge {
					t.Errorf("keeps 1 in the fridge from a prep day: %+v", c)
				}
			}
		}
	}
}

func TestPrepLink_NoTwiceForKeeps0(t *testing.T) {
	for _, c := range []struct {
		name  string
		flag  bool
		keeps int
		twice bool
	}{
		{"flag: rice (keeps 0) is not cooked twice", true, 0, false},
		{"flag: stew (keeps 3) is", true, 3, true},
		{"no flag: as before", false, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := budgetWeek(c.flag, func(id uint) wp.Recipe {
				return wp.Recipe{ID: id, DishTypeID: tMain, Active: true, ActiveMin: intp(30), FridgeDays: 2, KeepsDays: c.keeps}
			})
			in.PrepDays = nil
			p := wp.Build(in)
			mustValid(t, in, p)
			if got := countReason(p, wp.ReasonTwiceFrom) > 0; got != c.twice {
				t.Fatalf("twice %v, want %v: %+v", got, c.twice, p.Slots)
			}
			if c.flag {
				noKeeps0Ahead(t, in, p)
			}
		})
	}
}

// День готовки впрок наполняется без make_ahead: детские рецепты с keeps 3 и морозилкой; keeps 0 — пусто.
func TestPrepLink_FillPrepIgnoresMakeAhead(t *testing.T) {
	prepCooks := func(in wp.Input) int {
		p := wp.Build(in)
		mustValid(t, in, p)
		if in.PrepLink {
			noKeeps0Ahead(t, in, p)
		}
		n := 0
		for _, c := range p.Cooks {
			if c.Slot == nil {
				n++
			}
		}
		return n
	}
	in := week()
	in.PrepLink = true
	for i := range in.Recipes {
		in.Recipes[i].MakeAhead = false
		if in.Recipes[i].Audience == wp.Child {
			in.Recipes[i].KeepsDays = 3
		}
	}
	if prepCooks(in) == 0 {
		t.Fatal("flag: keeps 3 + freezer kid recipes should fill the prep day")
	}
	in = week()
	in.PrepLink = true
	for i := range in.Recipes {
		in.Recipes[i].KeepsDays = 0 // make_ahead и морозилка есть, но «к столу»
	}
	if n := prepCooks(in); n != 0 {
		t.Fatalf("flag: keeps 0 recipes in the prep day: %d cooks", n)
	}
	if prepCooks(week()) == 0 {
		t.Fatal("no flag: make_ahead recipes fill the prep day as before")
	}
}
