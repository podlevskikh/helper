package weekplan_test

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

// SVC-03: замер Build на доме «как у владелицы» — ~150 рецептов, завтрак, обед и ужин взрослых, три детские еды
// (из запаса, из семейного ужина), готовка впрок в вс, история 4 недель, запас и продукты «дома». Цель — до ~50 мс на
// 4 недели (четыре сборки подряд, как планировщик собирает эту и следующие недели).
//
//	go test ./internal/weekplan -run '^$' -bench Build4Weeks -benchmem
//	go test ./internal/weekplan -run '^$' -bench Build4Weeks -cpuprofile /tmp/cpu.out

var (
	benchProteins = []string{"chicken", "beef", "turkey", "salmon", "egg", "legumes", "cheese"}
	benchBases    = []string{"pasta", "rice", "buckwheat", "potato", "bread", "bulgur", ""}
	benchFormats  = []string{"soup", "stew", "oven", "wok", "salad", "patties"}
	benchCuisines = []string{"ru", "it", "asian", "med", "fr"}
)

// benchRecipes — n рецептов: 1/5 завтраки, 1/10 перекусы, остальное основные; часть детские, часть гарниры, соусы и
// фарш к блюдам, метки разнообразия, сроки и продукты (по 6–10 из 120).
func benchRecipes(rnd *rand.Rand, n int) []wp.Recipe {
	var out []wp.Recipe
	var comps []uint
	for i := 1; i <= n; i++ {
		id := uint(1000 + i)
		r := wp.Recipe{ID: id, DishTypeID: tMain, Active: rnd.IntN(10) != 0, ActiveMin: intp(5 + rnd.IntN(60)),
			FridgeDays: rnd.IntN(4), KeepsDays: []int{0, 1, 3}[rnd.IntN(3)], FreezerOK: rnd.IntN(2) == 0,
			FreezerMonths: 1 + rnd.IntN(3), MakeAhead: rnd.IntN(2) == 0, KidOK: rnd.IntN(2) == 0,
			Protein: benchProteins[rnd.IntN(len(benchProteins))], Base: benchBases[rnd.IntN(len(benchBases))],
			Format: benchFormats[rnd.IntN(len(benchFormats))], Cuisine: benchCuisines[rnd.IntN(len(benchCuisines))],
			Heavy: rnd.IntN(5) == 0, Yield: wp.Halves(4 + 2*rnd.IntN(4))}
		switch {
		case i%5 == 0:
			r.DishTypeID, r.ActiveMin, r.KeepsDays = tBreakfast, intp(5+rnd.IntN(20)), 0
		case i%10 == 1:
			r.DishTypeID = tSnack
		case i%15 == 2:
			r.Audience = wp.Child
		case i%25 == 3:
			r.Side, r.Protein = true, ""
		case i%30 == 4:
			r.Component = []string{wp.ComponentSauce, wp.ComponentMarinade, wp.ComponentMince}[rnd.IntN(3)]
			comps = append(comps, id)
		}
		if rnd.IntN(3) == 0 {
			r.ActiveMin = nil
			r.PrepMin, r.CookMin = 5+rnd.IntN(25), 10+rnd.IntN(50)
		}
		if rnd.IntN(3) != 0 {
			r.Rating = float64(1 + rnd.IntN(5))
		}
		r.RawProtein = (r.Protein == "chicken" || r.Protein == "salmon") && rnd.IntN(2) == 0
		for k := 0; k < 6+rnd.IntN(5); k++ {
			r.Products = append(r.Products, fmt.Sprintf("p%03d", rnd.IntN(120)))
		}
		if rnd.IntN(3) == 0 {
			r.Fresh = map[string]int{r.Products[0]: 1 + rnd.IntN(5)}
		}
		out = append(out, r)
	}
	for i := range out {
		if out[i].DishTypeID == tMain && out[i].Component == "" && len(comps) > 0 && rnd.IntN(6) == 0 {
			out[i].Needs = []uint{comps[rnd.IntN(len(comps))]}
		}
	}
	return out
}

// benchWeeks — 4 входа подряд с понедельника mon: слоты эталонной недели (week), сдвинутые на 7·i дней, готовка
// впрок в вс, история 4 недель, запас и продукты «дома».
func benchWeeks(flag bool) []wp.Input {
	rnd := rand.New(rand.NewPCG(2026, 1218))
	recs := benchRecipes(rnd, 150)
	base := week()
	var ins []wp.Input
	for w := 0; w < 4; w++ {
		shift := wp.Date(7 * w)
		in := base
		in.Week = mon + shift
		in.Recipes = recs
		in.Seed = uint64(42 + w)
		in.PrepLink = flag
		in.NextApproved = w%2 == 0
		in.Helpers = []uint{lucia}
		in.Rules.BudgetMin = 45
		in.Now = (mon + shift - 4).Time().Add(18 * time.Hour)
		in.Slots = nil
		for _, s := range base.Slots {
			s.Key.Date += shift
			in.Slots = append(in.Slots, s)
		}
		in.PrepDays = []wp.PrepDay{{Date: mon + shift + 6, Start: wp.At(10, 0), DurationMin: 120, PersonID: owner, Working: true},
			{Date: mon + shift + 2, Start: wp.At(12, 30), DurationMin: 90, PersonID: lucia, Working: true}}
		in.History = nil
		for d := wp.Date(1); d <= 28; d++ {
			for k := 0; k < 3; k++ {
				in.History = append(in.History, wp.Served{RecipeID: recs[rnd.IntN(len(recs))].ID, Date: in.Week - d, ForKid: k == 2})
			}
		}
		in.Stock = nil
		for id := uint(1); id <= 8; id++ {
			r := recs[rnd.IntN(len(recs))]
			place := wp.Freezer
			if id%4 == 0 {
				place = wp.Fridge
			}
			in.Stock = append(in.Stock, wp.Pack{ID: id + uint(100*w), RecipeID: r.ID, DishTypeID: r.DishTypeID,
				Halves: wp.Halves(1 + rnd.IntN(4)), Place: place, BestBefore: in.Week + wp.Date(rnd.IntN(40)),
				CookedOn: in.Week - wp.Date(rnd.IntN(30)), BeforeSalt: id%2 == 0})
		}
		in.OnHand = nil
		for k := 0; k < 10; k++ {
			in.OnHand = append(in.OnHand, wp.OnHand{Product: fmt.Sprintf("p%03d", rnd.IntN(120)), Amount: 300, Unit: "г",
				Bought: in.Week - 2, UseBy: in.Week + wp.Date(rnd.IntN(6))})
		}
		ins = append(ins, in)
	}
	return ins
}

func BenchmarkBuild4Weeks(b *testing.B) {
	for _, flag := range []bool{false, true} {
		ins := benchWeeks(flag)
		b.Run(fmt.Sprint("flag=", flag), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				for _, in := range ins {
					_ = wp.Build(in)
				}
			}
		})
	}
}

// TestBenchWeeksValid — вход бенчмарка правдоподобный: планы проходят жёсткие правила, с флагом нет потерянной еды.
func TestBenchWeeksValid(t *testing.T) {
	for _, flag := range []bool{false, true} {
		for i, in := range benchWeeks(flag) {
			p := wp.Build(in)
			if err := wp.Validate(in, p); err != nil {
				t.Errorf("flag=%v week %d: %v", flag, i, err)
			}
			if flag {
				if v := wp.NoLostFood(in, p); len(v) != 0 {
					t.Errorf("week %d: lost food %v", i, v)
				}
			}
			if len(p.Slots) != len(in.Slots) {
				t.Errorf("flag=%v week %d: %d slots of %d", flag, i, len(p.Slots), len(in.Slots))
			}
		}
	}
}

// withBases — те же недели, где у дома 5 основ и 15 блюд из них, а в запасе 12 заготовок.
func withBases(ins []wp.Input) []wp.Input {
	out := make([]wp.Input, len(ins))
	for i, in := range ins {
		in.Recipes = append([]wp.Recipe(nil), in.Recipes...)
		for b := range uint(5) {
			s := sauce()
			s.ID = 3000 + b
			in.Recipes = append(in.Recipes, s)
			for d := range uint(3) {
				p := pasta()
				p.ID, p.BaseRecipe = 3100+10*b+d, s.ID
				in.Recipes = append(in.Recipes, p)
			}
		}
		for k := range 12 {
			in.BasePacks = append(in.BasePacks, wp.BasePack{ID: uint(9000 + k), RecipeID: 3000 + uint(k%4), Halves: 4, Place: wp.Freezer,
				BestBefore: in.Week + 40})
		}
		out[i] = in
	}
	return out
}

func BenchmarkBuild4WeeksBases(b *testing.B) {
	ins := withBases(benchWeeks(true))
	b.ReportAllocs()
	for b.Loop() {
		for _, in := range ins {
			_ = wp.Build(in)
		}
	}
}

func TestBenchWeeksWithBasesValid(t *testing.T) {
	for i, in := range withBases(benchWeeks(true)) {
		p := wp.Build(in)
		checkBases(t, fmt.Sprint("week ", i), in, p)
		if v := wp.NoLostFood(in, p); len(v) != 0 {
			t.Errorf("week %d: lost food %v", i, v)
		}
	}
}
