package weekplan_test

import (
	"testing"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

// longStewWeek — budgetWeek с готовкой впрок пн 10:00 на 60 мин (уборка 30 по умолчанию): блюда на несколько дней
// по 50–90 мин, все с морозилкой и make_ahead, чтобы без флага держало только правило минут (H6).
func longStewWeek(prepLink bool) wp.Input {
	mins := []int{50, 60, 75, 90}
	in := budgetWeek(prepLink, func(id uint) wp.Recipe {
		return wp.Recipe{ID: id, DishTypeID: tMain, Active: true, ActiveMin: intp(mins[id-1]), MakeAhead: true,
			FreezerOK: true, FridgeDays: 3, KeepsDays: 3}
	})
	in.Rules.PrepCleanupMin = 30
	in.PrepDays = []wp.PrepDay{{Date: mon, Start: wp.At(10, 0), DurationMin: 60, PersonID: lucia, Working: true}}
	return in
}

func aheadCooks(p wp.Plan) int {
	n := 0
	for _, c := range p.Cooks {
		if c.Slot == nil && len(c.Parts) > 0 {
			n++
		}
	}
	return n
}

// Решение 24.12.2026 (вместо П-8 для готовки впрок): готовка впрок помещается в своё время и с флагом пачки.
// 60 − 30 уборки = 30 мин — блюдо на 50 мин не влезает; 90 − 30 = 60 — влезает.
func TestPrepDayFitsItsTime(t *testing.T) {
	for _, c := range []struct {
		flag     bool
		duration int
		moved    bool
	}{{true, 60, false}, {false, 60, false}, {true, 90, true}} {
		in := longStewWeek(c.flag)
		in.PrepDays[0].DurationMin = c.duration
		p := wp.Build(in)
		mustValid(t, in, p)
		if got := aheadCooks(p) > 0; got != c.moved {
			t.Errorf("flag %v, %d min: moved %v, want %v", c.flag, c.duration, got, c.moved)
		}
		sum := 0
		for _, k := range p.Cooks {
			if k.Slot == nil {
				sum += k.ActiveMin
			}
		}
		if sum > c.duration-30 {
			t.Errorf("flag %v, %d min: %d hands-on minutes in the session", c.flag, c.duration, sum)
		}
	}
}

// Готовка, которую поставил человек, может быть дольше сессии: план остаётся верным и своего туда не добавляет.
func TestPrepDayOverfilledByPerson(t *testing.T) {
	for _, flag := range []bool{true, false} {
		in := longStewWeek(flag)
		in.PrepDays[0].DurationMin = 90
		in.Cooks = []wp.Cook{{ID: "db:1", RecipeID: 4, Mode: wp.Ahead, Date: mon, Start: wp.At(10, 0), ReadyBy: wp.At(11, 30),
			ActiveMin: 90, PersonID: lucia, Total: 2, Packs: []wp.NewPack{{Halves: 2, Place: wp.Freezer, BestBefore: mon + 60}}}}
		p := wp.Build(in)
		mustValid(t, in, p)
		for _, k := range p.Cooks {
			if k.Slot == nil && k.ID != "db:1" {
				t.Errorf("flag %v: the plan added %s to a full session", flag, k.ID)
			}
		}
	}
}

// dinnerChoice — один ужин пн на выбор из двух равных рецептов; add правит вход.
func dinnerChoice(t *testing.T, flag bool, a, b wp.Recipe, add func(*wp.Input)) map[uint]int {
	t.Helper()
	got := map[uint]int{}
	for seed := uint64(1); seed <= 20; seed++ {
		in := budgetWeek(flag, func(id uint) wp.Recipe { return wp.Recipe{ID: id} })
		in.Seed = seed
		in.Slots = []wp.Slot{{Key: key(rDinner, mon, 18, 30), Servings: 4, DishTypes: []uint{tMain}, Meal: wp.Dinner, Feed: wp.FeedCook, CookID: lucia}}
		in.PrepDays = nil
		in.Rules.BudgetMin = 60
		in.Recipes = []wp.Recipe{a, b}
		if add != nil {
			add(&in)
		}
		p := wp.Build(in)
		mustValid(t, in, p)
		for _, s := range p.Slots {
			if s.Key == key(rDinner, mon, 18, 30) {
				got[s.RecipeID]++
			}
		}
	}
	return got
}

func plain(id uint, dish uint, mins, keeps int) wp.Recipe {
	return wp.Recipe{ID: id, DishTypeID: dish, Active: true, ActiveMin: intp(mins), FridgeDays: 3, KeepsDays: keeps}
}

// Минуты дня учитываются сразу при выборе: приготовленный обед (Fixed) на 45 мин тоже занимает день.
func TestPrepLink_ChoiceCountsDayMinutes(t *testing.T) {
	busy := func(in *wp.Input) {
		k := key(rLunch, mon, 13, 0)
		in.Slots = append(in.Slots, wp.Slot{Key: k, Servings: 2, DishTypes: []uint{99}, Meal: wp.Lunch, Feed: wp.FeedCook, CookID: lucia})
		in.Recipes = append(in.Recipes, plain(9, 99, 45, 0))
		in.Cooks = []wp.Cook{{ID: "db:1", RecipeID: 9, Mode: wp.Regular, Slot: &k, Date: mon, ReadyBy: wp.At(13, 0), Total: 2,
			ActiveMin: 45, PersonID: lucia, Parts: []wp.Part{{Slot: k, Halves: 2, Place: wp.Now}}}}
	}
	if got := dinnerChoice(t, true, plain(1, tMain, 15, 0), plain(2, tMain, 34, 0), busy); got[2] != 0 {
		t.Errorf("busy day: the 34-min dinner picked %v", got)
	}
	if got := dinnerChoice(t, true, plain(1, tMain, 15, 0), plain(2, tMain, 34, 0), nil); got[2] == 0 {
		t.Errorf("free day: the longer dinner is never picked %v", got)
	}
}

// Из двух равных ужинов — тот, что накормит завтрашний обед; без флага пачки выбор прежний.
func TestPrepLink_ChoicePrefersFeedingLunch(t *testing.T) {
	lunch := func(in *wp.Input) {
		in.Slots = append(in.Slots, wp.Slot{Key: key(rLunch, mon+1, 13, 0), Servings: 2, DishTypes: []uint{99}, Meal: wp.Lunch, Feed: wp.FeedCook, CookID: lucia})
		in.Recipes = append(in.Recipes, plain(9, 99, 20, 0))
	}
	a, b := plain(1, tMain, 20, 0), plain(2, tMain, 20, 3)
	if got := dinnerChoice(t, true, a, b, lunch); got[1] != 0 {
		t.Errorf("flag: %v, want the dinner that keeps", got)
	}
	if got := dinnerChoice(t, false, a, b, lunch); got[1] == 0 {
		t.Errorf("no flag: %v, the old choice changed", got)
	}
}

// С флагом «быстрее» не значит «время неизвестно»: рецепт с 0 минут не заменяет долгое блюдо.
func TestPrepLink_FasterSkipsUnknownTime(t *testing.T) {
	build := func(prepLink bool) wp.Plan {
		in := longStewWeek(prepLink)
		in.PrepDays = nil
		in.Slots = in.Slots[:1] // один обед: на два раза не с кем, остаётся только «рецепт быстрее»
		in.Slots[0].Prefer = 1  // в дне стоит рагу на 50 мин
		in.Recipes = append(in.Recipes[:1], wp.Recipe{ID: 5, DishTypeID: tMain, Active: true, FridgeDays: 3, KeepsDays: 3})
		p := wp.Build(in)
		mustValid(t, in, p)
		return p
	}
	for _, s := range build(true).Slots {
		if s.RecipeID == 5 && hasReason(s.Reasons, wp.ReasonReplacedFaster) {
			t.Fatalf("flag: unknown-time recipe picked as faster: %+v", s)
		}
	}
	unknown := 0
	for _, s := range build(false).Slots {
		if s.RecipeID == 5 && hasReason(s.Reasons, wp.ReasonReplacedFaster) {
			unknown++
		}
	}
	if unknown == 0 {
		t.Fatal("no flag: the old behaviour (unknown time counts as faster) changed")
	}
}
