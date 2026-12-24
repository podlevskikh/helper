package weekplan_test

import (
	"math/rand/v2"
	"testing"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

// Правила недели в доме пачки (P14, Р16): «Свежих ужинов» не читаем, время у плиты решает, что готовить впрок;
// место в морозилке (P6-AC12) ограничивает новые заготовки у всех.

// stoveWeek — «Нед» из 03-тестов: завтраки, обеды и ужины взрослых на 2, ужины по 15–55 минут, готовка впрок вт, 180 минут.
func stoveWeek(seed uint64) wp.Input {
	in := wp.Input{Week: mon, Seed: seed, PrepLink: true, Rules: wp.DefaultRules()}
	in.Rules.NoFreshRule = true
	for d := mon; d <= sun; d++ {
		in.Slots = append(in.Slots,
			wp.Slot{Key: key(rBreakfast, d, 8, 0), Servings: 4, DishTypes: []uint{tBreakfast}, Meal: wp.Breakfast, Feed: wp.FeedCook, CookID: lucia},
			wp.Slot{Key: key(rLunch, d, 13, 0), Servings: 4, DishTypes: []uint{tMain}, Meal: wp.Lunch, Feed: wp.FeedCook, CookID: lucia},
			wp.Slot{Key: key(rDinner, d, 18, 30), Servings: 4, DishTypes: []uint{tMain}, Meal: wp.Dinner, Feed: wp.FeedCook, CookID: lucia})
	}
	for i := range uint(5) {
		in.Recipes = append(in.Recipes, wp.Recipe{ID: 100 + i, DishTypeID: tBreakfast, Active: true, ActiveMin: intp(10)})
	}
	for i := range 9 {
		in.Recipes = append(in.Recipes, wp.Recipe{ID: 200 + uint(i), DishTypeID: tMain, Active: true, ActiveMin: intp(15 + 5*i), KeepsDays: 1,
			FridgeDays: 1, FreezerOK: true, FreezerMonths: 3})
	}
	in.PrepDays = []wp.PrepDay{{Date: mon + 1, Start: wp.At(10, 0), DurationMin: 180, PersonID: lucia, Working: true}}
	return in
}

// ahead — еды из готового (заготовка, часть готовки впрок) и готовок впрок в плане.
func ahead(p wp.Plan) (meals, cooks int) {
	prep := map[string]bool{}
	for _, c := range p.Cooks {
		if c.Slot == nil {
			prep[c.ID] = true
		}
	}
	for _, s := range p.Slots {
		if s.Source.Kind == wp.SourcePack || prep[s.Source.CookID] {
			meals++
		}
	}
	return meals, len(prep)
}

// P14-AC1, P14-AC6: впрок уходит то, что не помещается во «Время у плиты». Блюда держат вкус день: блюда на 2–3 дня план
// уносит в готовку впрок при любом бюджете (CR-16), и там сравнение ничего не говорит о правиле.
func TestBasePlan_LessStoveTimeMoreAhead(t *testing.T) {
	more := 0
	for seed := range uint64(20) {
		in := stoveWeek(seed + 1)
		in.Rules.BudgetMin = 30
		tight := wp.Build(in)
		mustValid(t, in, tight)
		if string(jsonOf(t, tight)) != string(jsonOf(t, wp.Build(shuffled(in, rand.New(rand.NewPCG(seed, 1)))))) {
			t.Errorf("seed %d: повторная сборка дала другой план", seed)
		}
		in.Rules.BudgetMin = 90
		wide := wp.Build(in)
		mustValid(t, in, wide)
		tm, tc := ahead(tight)
		wm, wc := ahead(wide)
		if tm < wm || tc < wc {
			t.Errorf("seed %d: при 30 минутах еды из готового %d и готовок впрок %d, при 90 — %d и %d", seed, tm, tc, wm, wc)
		}
		if tm > wm {
			more++
		}
	}
	if more == 0 {
		t.Error("при 30 минутах готового ни разу не больше: проверка ничего не значит")
	}
}

// P14-AC3: число свежих ужинов план дома пачки не меняет; без NoFreshRule — меняет, как раньше.
func TestBasePlan_FreshDinnersIgnored(t *testing.T) {
	differ := false
	for seed := range uint64(10) {
		plan := func(fresh int, ignore bool) string {
			in := stoveWeek(seed + 1)
			in.Rules.BudgetMin, in.Rules.FreshDinners, in.Rules.NoFreshRule = 30, fresh, ignore
			p := wp.Build(in)
			mustValid(t, in, p)
			for _, w := range p.Warnings {
				if ignore && w.Code == wp.WarnFewFresh {
					t.Errorf("seed %d: предупреждение о свежих ужинах", seed)
				}
			}
			return string(jsonOf(t, p))
		}
		if a := plan(0, true); a != plan(4, true) || a != plan(7, true) {
			t.Errorf("seed %d: свежих ужинов 0, 4 и 7 дают разные планы", seed)
		}
		differ = differ || plan(1, false) != plan(7, false)
	}
	if !differ {
		t.Error("без NoFreshRule число ни на что не влияет: проверка ничего не значит")
	}
}

// P6-AC12: заготовок не больше, чем войдёт в морозилку; nil — как раньше.
func TestBuild_FreezerRoom(t *testing.T) {
	kid := week()
	kid.Rules.KidBuffer = 4
	pot := stoveWeek(3)
	for i := range pot.Recipes {
		pot.Recipes[i].Yield, pot.Recipes[i].KeepsDays, pot.Recipes[i].FridgeDays = 24, 3, 3
	}
	packs := func(in wp.Input, room *int) int {
		in.FreezerRoom = room
		p := wp.Build(in)
		mustValid(t, in, p)
		n := 0
		for _, c := range p.Cooks {
			for _, pk := range c.Packs {
				if pk.Place == wp.Freezer {
					n++
				}
			}
		}
		return n
	}
	for name, in := range map[string]wp.Input{"детский буфер": kid, "остаток кастрюли и вдвое": pot} {
		free := packs(in, nil)
		if free < 2 {
			t.Fatalf("%s: без предела %d заготовок, проверять нечего", name, free)
		}
		for _, room := range []int{0, 1, free + 5} {
			if got := packs(in, &room); got != min(room, free) {
				t.Errorf("%s: место на %d, заготовок %d (без предела %d)", name, room, got, free)
			}
		}
	}
}
