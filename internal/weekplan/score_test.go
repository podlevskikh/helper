package weekplan_test

import (
	"testing"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

// Подбор после разбора 16.12.2026 (docs/меню-без-отходов/разбор-подбора-16-12.md).

func dinners(days int) []wp.Slot {
	var out []wp.Slot
	for d := mon; d < mon+wp.Date(days); d++ {
		out = append(out, wp.Slot{Key: key(rDinner, d, 18, 30), Servings: 4, DishTypes: []uint{tMain}, Meal: wp.Dinner,
			Feed: wp.FeedCook, CookID: lucia})
	}
	return out
}

func oneDinner(recipes ...wp.Recipe) wp.Input {
	in := week()
	in.Slots, in.Stock, in.PrepDays, in.History = dinners(1), nil, nil, nil
	in.Recipes = recipes
	return in
}

func main(id uint, more ...func(*wp.Recipe)) wp.Recipe {
	r := wp.Recipe{ID: id, DishTypeID: tMain, Active: true, ActiveMin: intp(20), KidOK: true}
	for _, f := range more {
		f(&r)
	}
	return r
}

// Ошибка 3: «Не ела» — фильтр. Рецепт с рыбой «дома» до сегодня всё равно не идёт малышу, которого он не устроил.
func TestBuild_RefusalBeatsOnHand(t *testing.T) {
	in := oneDinner(main(1, func(r *wp.Recipe) { r.Products = []string{"треска", "лук", "морковь"} }), main(2))
	in.Slots = append(in.Slots, wp.Slot{Key: key(rKidDinner, mon, 17, 30), Servings: 1, ForKid: true, DishTypes: []uint{tMain},
		Meal: wp.Dinner, Feed: wp.FeedFromMeal, FeedFrom: rDinner, CookID: lucia})
	in.Refusals = []wp.Refusal{{RecipeID: 1, Date: mon - 7}}
	in.OnHand = []wp.OnHand{{Product: "треска", Bought: mon - 1, UseBy: mon}, {Product: "лук", UseBy: mon}, {Product: "морковь", UseBy: mon}}
	p := wp.Build(in)
	mustValid(t, in, p)
	for _, s := range p.Slots {
		if s.ForKid && s.RecipeID == 1 {
			t.Fatalf("kid got the refused recipe: %+v", p.Slots)
		}
	}
}

// 1–2★ не ставим, даже если других нет.
func TestBuild_LowRatingNeverPicked(t *testing.T) {
	in := oneDinner(main(1, func(r *wp.Recipe) { r.Rating = 2 }))
	p := wp.Build(in)
	if p.Slots[0].RecipeID != 0 {
		t.Fatalf("2★ recipe placed: %+v", p.Slots[0])
	}
}

// Любимое (4–5★) — бонус и причина loved, но не чаще раза в 7 дней.
func TestBuild_LovedGap(t *testing.T) {
	in := oneDinner(main(1, func(r *wp.Recipe) { r.Rating = 5 }), main(2), main(3))
	in.History = []wp.Served{{RecipeID: 1, Date: mon - 9}, {RecipeID: 2, Date: mon - 20}, {RecipeID: 3, Date: mon - 20}}
	p := wp.Build(in)
	if s := p.Slots[0]; s.RecipeID != 1 || !hasReason(s.Reasons, wp.ReasonLoved) {
		t.Fatalf("want loved recipe 1 (9 days ago): %+v", s)
	}
	if got := reasonOf(p.Slots[0].Reasons, wp.ReasonLoved).Params["last_used_days"]; got != 9 {
		t.Fatalf("loved reason: last_used_days %v", got)
	}
	in.History[0].Date = mon - 4
	if s := wp.Build(in).Slots[0]; s.RecipeID == 1 {
		t.Fatalf("loved recipe 4 days later: %+v", s)
	}
}

// Новых рецептов на пробу — не больше 2 в неделю, пока есть знакомые.
func TestBuild_NewRecipesCap(t *testing.T) {
	in := oneDinner()
	in.Slots = dinners(5)
	for id := uint(1); id <= 10; id++ {
		in.Recipes = append(in.Recipes, main(id))
	}
	for id := uint(6); id <= 10; id++ {
		in.History = append(in.History, wp.Served{RecipeID: id, Date: mon - 20})
	}
	p := wp.Build(in)
	mustValid(t, in, p)
	n := 0
	for _, s := range p.Slots {
		if s.RecipeID >= 1 && s.RecipeID <= 5 {
			n++
			if !hasReason(s.Reasons, wp.ReasonNewRecipe) {
				t.Errorf("new recipe without reason: %+v", s)
			}
		}
	}
	if n > 2 {
		t.Fatalf("%d new recipes in a week: %+v", n, p.Slots)
	}
}

// Ошибка 2: обед — остаток вчерашнего ужина, хотя тип блюда ужина обеду не задан.
func TestBuild_LeftoverLunch(t *testing.T) {
	const tLunch, tDinner uint = 16, 17
	in := week()
	in.Stock, in.PrepDays, in.History = nil, nil, nil
	in.Slots = []wp.Slot{
		{Key: key(rDinner, mon, 18, 30), Servings: 4, DishTypes: []uint{tDinner}, Meal: wp.Dinner, Feed: wp.FeedCook, CookID: lucia},
		{Key: key(rLunch, mon+1, 13, 0), Servings: 2, DishTypes: []uint{tLunch}, Meal: wp.Lunch, Feed: wp.FeedCook, CookID: lucia},
	}
	in.Recipes = []wp.Recipe{
		{ID: 1, DishTypeID: tDinner, Active: true, ActiveMin: intp(30), FridgeDays: 1, KeepsDays: 3},
		{ID: 2, DishTypeID: tLunch, Active: true, ActiveMin: intp(20), FridgeDays: 1},
	}
	p := wp.Build(in)
	mustValid(t, in, p)
	lunch := slotOf(t, p, in.Slots[1].Key)
	if lunch.RecipeID != 1 || lunch.Source.Kind != wp.SourcePart || lunch.Source.Place != wp.Fridge ||
		!hasReason(lunch.Reasons, wp.ReasonLeftover) || len(lunch.Reasons) != 1 {
		t.Fatalf("want lunch from yesterday's dinner: %+v", lunch)
	}
	if c := cookOf(t, p, lunch.Source.CookID); c.Total != 6 {
		t.Fatalf("dinner cooked for %d halves, want 6", c.Total)
	}
}

// CR-01 (PL-10, WASTE-1): с флагом пачки остаток ужина на обед — только у блюд, которые держат вкус до завтра
// (keeps_days ≥ 1). Рис, паста, рыба (0) и рецепт без метки на завтрашний обед не уходят; суп и рагу (3) уходят.
// Без флага — как в main (REG-00): keeps_days не смотрим.
func TestBuild_LeftoverLunchNeedsKeeps(t *testing.T) {
	const tLunch, tDinner uint = 16, 17
	for _, c := range []struct {
		name     string
		flag     bool
		keeps    int
		leftover bool
	}{
		{"rice/pasta/fish", true, 0, false}, {"next day", true, 1, true}, {"soup/stew", true, 3, true},
		{"no flag, rice/pasta/fish", false, 0, true},
	} {
		in := week()
		in.PrepLink = c.flag
		in.Stock, in.PrepDays, in.History = nil, nil, nil
		in.Slots = []wp.Slot{
			{Key: key(rDinner, mon, 18, 30), Servings: 4, DishTypes: []uint{tDinner}, Meal: wp.Dinner, Feed: wp.FeedCook, CookID: lucia},
			{Key: key(rLunch, mon+1, 13, 0), Servings: 2, DishTypes: []uint{tLunch}, Meal: wp.Lunch, Feed: wp.FeedCook, CookID: lucia},
		}
		in.Recipes = []wp.Recipe{
			{ID: 1, DishTypeID: tDinner, Active: true, ActiveMin: intp(30), FridgeDays: 3, KeepsDays: c.keeps},
			{ID: 2, DishTypeID: tLunch, Active: true, ActiveMin: intp(20), FridgeDays: 3},
		}
		p := wp.Build(in)
		mustValid(t, in, p)
		lunch := slotOf(t, p, in.Slots[1].Key)
		if got := lunch.Source.Kind == wp.SourcePart && hasReason(lunch.Reasons, wp.ReasonLeftover); got != c.leftover {
			t.Errorf("%s (keeps %d): leftover %v, want %v: %+v", c.name, c.keeps, got, c.leftover, lunch)
		}
	}
}

// Ошибка 1: блюдо, которое уже стоит в дне, а не закреплено человеком, — причина «уже в дне».
func TestBuild_ShownIsNotPinned(t *testing.T) {
	in := oneDinner(main(1), main(2))
	in.Slots[0].Pin, in.Slots[0].Shown = 2, true
	s := wp.Build(in).Slots[0]
	if s.RecipeID != 2 || !hasReason(s.Reasons, wp.ReasonInDay) || hasReason(s.Reasons, wp.ReasonPinned) {
		t.Fatalf("want shown recipe kept with in_day: %+v", s)
	}
}

// Метки: один белок не два ужина подряд, пока есть другой.
func TestBuild_ProteinNotTwiceInARow(t *testing.T) {
	in := oneDinner(
		main(1, func(r *wp.Recipe) { r.Protein = "chicken" }),
		main(2, func(r *wp.Recipe) { r.Protein = "chicken" }),
		main(3, func(r *wp.Recipe) { r.Protein = "fish" }),
		main(4, func(r *wp.Recipe) { r.Protein = "beef" }))
	in.Slots = dinners(4)
	p := wp.Build(in)
	mustValid(t, in, p)
	prot := map[uint]string{1: "chicken", 2: "chicken", 3: "fish", 4: "beef"}
	for i := 1; i < len(p.Slots); i++ {
		if prot[p.Slots[i].RecipeID] == prot[p.Slots[i-1].RecipeID] {
			t.Fatalf("same protein two dinners in a row: %+v", p.Slots)
		}
	}
}

// Закупка раз в неделю: скоропорт (рыба 2 дня) — в начале недели, в конце — то, что хранится.
func TestBuild_LateFreshAvoided(t *testing.T) {
	in := oneDinner(main(1, func(r *wp.Recipe) { r.Fresh = map[string]int{"лосось": 2} }), main(2))
	in.Slots = []wp.Slot{{Key: key(rDinner, mon+5, 18, 30), Servings: 4, DishTypes: []uint{tMain}, Meal: wp.Dinner,
		Feed: wp.FeedCook, CookID: owner}}
	in.History = []wp.Served{{RecipeID: 2, Date: mon - 10}} // по кругу встал бы рецепт 1 (не стоял никогда)
	if s := wp.Build(in).Slots[0]; s.RecipeID != 2 {
		t.Fatalf("salmon on Saturday after a Monday shop: %+v", s)
	}
}

// Общий скоропорт: рецепт, который делит пучок зелени с соседним днём, лучше.
func TestBuild_SharedFresh(t *testing.T) {
	in := oneDinner(
		main(1, func(r *wp.Recipe) { r.Fresh = map[string]int{"укроп": 4} }),
		main(2, func(r *wp.Recipe) { r.Fresh = map[string]int{"укроп": 4} }),
		main(3))
	in.Slots = dinners(2)
	in.Slots[0].Pin = 1
	in.History = []wp.Served{{RecipeID: 2, Date: mon - 12}} // без бонуса встал бы рецепт 3 (не стоял никогда)
	p := wp.Build(in)
	if s := p.Slots[1]; s.RecipeID != 2 || !hasReason(s.Reasons, wp.ReasonSharesFresh) {
		t.Fatalf("want recipe 2 sharing the dill: %+v", s)
	}
}

// Ошибка 7: «стояло N дней назад» — только прошлое; будущее — next_in_days.
func TestBuild_PickedReasonPastOnly(t *testing.T) {
	in := oneDinner(main(1, func(r *wp.Recipe) { r.ActiveMin = nil })) // время неизвестно: без «быстрое»
	in.Slots = dinners(2)
	in.Slots[1].Pin = 1
	p := wp.Build(in)
	r := reasonOf(p.Slots[0].Reasons, wp.ReasonPicked)
	if _, ok := r.Params["last_used_days"]; ok || r.Params["next_in_days"] != 1 || r.Params["never"] != true {
		t.Fatalf("picked reason: %+v", p.Slots[0].Reasons)
	}
}

// Один подборщик: дом без автоплана берёт рецепт для блюда дня той же оценкой.
func TestChoose(t *testing.T) {
	in := oneDinner(main(1), main(2, func(r *wp.Recipe) { r.Rating = 1 }), main(3), main(4))
	in.History = []wp.Served{{RecipeID: 1, Date: mon - 1}, {RecipeID: 3, Date: mon - 10}}
	// 1 ели вчера, 2 — 1★, 4 исключён: остаётся 3.
	if id, why := wp.Choose(in, map[uint]bool{4: true}); id != 3 || len(why) == 0 {
		t.Fatalf("want 3, got %d %+v", id, why)
	}
	if id, _ := wp.Choose(in, map[uint]bool{1: true, 3: true, 4: true}); id != 0 {
		t.Fatalf("only a 1★ recipe left, got %d", id)
	}
}
