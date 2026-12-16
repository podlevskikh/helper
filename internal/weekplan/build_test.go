package weekplan_test

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

// Ритм раздела 5 PRD: неделя 14–20 декабря 2026, дни заготовки пн и чт 12:30 по 90 минут.
const (
	tBreakfast uint = 1
	tSnack     uint = 2
	tMain      uint = 3

	rKidBreakfast uint = 1 // 07:30, из запаса → без готовки
	rBreakfast    uint = 2 // 08:00, готовить
	rKidSnack1    uint = 3 // 09:45, без готовки
	rKidLunch     uint = 4 // 11:30, из запаса
	rLunch        uint = 5 // 13:00, готовить
	rKidSnack2    uint = 6 // 15:30, без готовки
	rKidDinner    uint = 7 // 17:30, часть ужина 18:30
	rDinner       uint = 9 // 18:30, готовить

	lucia uint = 10 // помощница, пн–пт
	owner uint = 20 // владелица, выходные
)

var (
	mon = wp.DateOf(2026, time.December, 14)
	thu = mon + 3
	sun = mon + 6
)

func intp(v int) *int { return &v }

func recipes() []wp.Recipe {
	return []wp.Recipe{
		// завтраки взрослых
		{ID: 101, DishTypeID: tBreakfast, Active: true, ActiveMin: intp(10)},
		{ID: 102, DishTypeID: tBreakfast, Active: true, ActiveMin: intp(15)},
		{ID: 103, DishTypeID: tBreakfast, Active: true, ActiveMin: intp(10)},
		{ID: 104, DishTypeID: tBreakfast, Active: true, ActiveMin: intp(12)},
		// взрослые основные; часть «малышу можно» (ужин малыша из семейного)
		{ID: 201, DishTypeID: tMain, Active: true, ActiveMin: intp(30), KidOK: true},
		{ID: 202, DishTypeID: tMain, Active: true, ActiveMin: intp(25), KidOK: true},
		{ID: 203, DishTypeID: tMain, Active: true, ActiveMin: intp(40), MakeAhead: true, FreezerOK: true, FridgeDays: 3},
		{ID: 204, DishTypeID: tMain, Active: true, ActiveMin: intp(20), KidOK: true, FridgeDays: 2},
		{ID: 205, DishTypeID: tMain, Active: true, ActiveMin: intp(35), KidOK: true, MakeAhead: true, FridgeDays: 2},
		{ID: 206, DishTypeID: tMain, Active: true, ActiveMin: intp(15)},
		{ID: 207, DishTypeID: tMain, Active: true, ActiveMin: intp(45), KidOK: true},
		{ID: 208, DishTypeID: tMain, Active: true, PrepMin: 20, CookMin: 30, KidOK: true}, // минуты неизвестны → 50
		{ID: 209, DishTypeID: tMain, Active: true, ActiveMin: intp(25), KidOK: true, FridgeDays: 2},
		{ID: 210, DishTypeID: tMain, Active: true, ActiveMin: intp(30), KidOK: true},
		{ID: 211, DishTypeID: tMain, Active: false, ActiveMin: intp(5), KidOK: true}, // «Сейчас готовим = нет»
		// детские впрок: суп, тефтели, рагу, котлетки
		{ID: 301, DishTypeID: tMain, Active: true, ActiveMin: intp(20), Audience: wp.Child, KidOK: true, MakeAhead: true, FreezerOK: true, FreezerMonths: 3},
		{ID: 302, DishTypeID: tMain, Active: true, ActiveMin: intp(25), Audience: wp.Child, KidOK: true, MakeAhead: true, FreezerOK: true, FreezerMonths: 3, Tags: []string{wp.TagHandsOn}},
		{ID: 303, DishTypeID: tMain, Active: true, ActiveMin: intp(20), Audience: wp.Child, KidOK: true, MakeAhead: true, FreezerOK: true, FreezerMonths: 2},
		{ID: 304, DishTypeID: tMain, Active: true, ActiveMin: intp(15), Audience: wp.Child, KidOK: true, MakeAhead: true, FreezerOK: true, FreezerMonths: 2, Tags: []string{wp.TagHandsOn}},
	}
}

func week() wp.Input {
	var slots []wp.Slot
	for d := mon; d <= sun; d++ {
		weekend := d >= mon+5
		cook := lucia
		lunch := wp.Halves(2)
		if weekend {
			cook, lunch = owner, 4
		}
		add := func(r uint, t wp.Clock, s wp.Slot) {
			s.Key = wp.SlotKey{RoutineID: r, Date: d, Time: t}
			s.CookID = cook
			slots = append(slots, s)
		}
		add(rKidBreakfast, wp.At(7, 30), wp.Slot{Servings: 1, ForKid: true, DishTypes: []uint{tBreakfast, tSnack}, Meal: wp.Breakfast, Feed: wp.FeedStock, FallbackNoCook: true})
		add(rBreakfast, wp.At(8, 0), wp.Slot{Servings: 4, DishTypes: []uint{tBreakfast}, Meal: wp.Breakfast, Feed: wp.FeedCook})
		add(rKidSnack1, wp.At(9, 45), wp.Slot{Servings: 1, ForKid: true, DishTypes: []uint{tSnack}, Meal: wp.Snack, Feed: wp.FeedNoCook})
		add(rKidLunch, wp.At(11, 30), wp.Slot{Servings: 1, ForKid: true, DishTypes: []uint{tMain}, Meal: wp.Lunch, Feed: wp.FeedStock})
		add(rLunch, wp.At(13, 0), wp.Slot{Servings: lunch, DishTypes: []uint{tMain}, Meal: wp.Lunch, Feed: wp.FeedCook})
		add(rKidSnack2, wp.At(15, 30), wp.Slot{Servings: 1, ForKid: true, DishTypes: []uint{tSnack}, Meal: wp.Snack, Feed: wp.FeedNoCook})
		add(rKidDinner, wp.At(17, 30), wp.Slot{Servings: 1, ForKid: true, DishTypes: []uint{tMain}, Meal: wp.Dinner, Feed: wp.FeedFromMeal, FeedFrom: rDinner})
		add(rDinner, wp.At(18, 30), wp.Slot{Servings: 4, DishTypes: []uint{tMain}, Meal: wp.Dinner, Feed: wp.FeedCook})
	}
	rules := wp.DefaultRules()
	rules.KidStockEnabled = true
	return wp.Input{
		Week:  mon,
		Slots: slots,
		PrepDays: []wp.PrepDay{
			{Date: mon, Start: wp.At(12, 30), DurationMin: 90, PersonID: lucia, Working: true},
			{Date: thu, Start: wp.At(12, 30), DurationMin: 90, PersonID: lucia, Working: true},
		},
		Recipes: recipes(),
		// Детские обеды пн и вт — из прошлой недели: день заготовки пн к ним не успевает (H1).
		Stock: []wp.Pack{
			{ID: 1, RecipeID: 301, DishTypeID: tMain, Halves: 1, Place: wp.Freezer, BestBefore: mon + 60, CookedOn: mon - 4, BeforeSalt: true},
			{ID: 2, RecipeID: 303, DishTypeID: tMain, Halves: 1, Place: wp.Freezer, BestBefore: mon + 50, CookedOn: mon - 4, BeforeSalt: true},
		},
		Rules:    rules,
		History:  []wp.Served{{RecipeID: 201, Date: mon - 2}, {RecipeID: 202, Date: mon - 3}},
		Now:      time.Date(2026, time.December, 10, 18, 0, 0, 0, time.UTC),
		Location: time.UTC,
		Seed:     42,
	}
}

func mustValid(t *testing.T, in wp.Input, p wp.Plan) {
	t.Helper()
	if err := wp.Validate(in, p); err != nil {
		t.Fatalf("plan breaks hard rules:\n%v", err)
	}
}

func slotOf(t *testing.T, p wp.Plan, k wp.SlotKey) wp.SlotPlan {
	t.Helper()
	for _, s := range p.Slots {
		if s.Key == k {
			return s
		}
	}
	t.Fatalf("slot %s not in plan", k)
	return wp.SlotPlan{}
}

func cookOf(t *testing.T, p wp.Plan, id string) wp.Cook {
	t.Helper()
	for _, c := range p.Cooks {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("cook %s not in plan", id)
	return wp.Cook{}
}

func key(r uint, d wp.Date, h, m int) wp.SlotKey {
	return wp.SlotKey{RoutineID: r, Date: d, Time: wp.At(h, m)}
}

func hasReason(rs []wp.Reason, code string) bool {
	for _, r := range rs {
		if r.Code == code {
			return true
		}
	}
	return false
}

func jsonOf(t *testing.T, p wp.Plan) []byte {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func shuffled(in wp.Input, rnd *rand.Rand) wp.Input {
	out := in
	out.Slots = append([]wp.Slot(nil), in.Slots...)
	out.Recipes = append([]wp.Recipe(nil), in.Recipes...)
	out.Stock = append([]wp.Pack(nil), in.Stock...)
	out.PrepDays = append([]wp.PrepDay(nil), in.PrepDays...)
	out.History = append([]wp.Served(nil), in.History...)
	out.Cooks = append([]wp.Cook(nil), in.Cooks...)
	out.OnHand = append([]wp.OnHand(nil), in.OnHand...)
	rnd.Shuffle(len(out.OnHand), func(i, j int) { out.OnHand[i], out.OnHand[j] = out.OnHand[j], out.OnHand[i] })
	for i := range out.Recipes {
		ps := append([]string(nil), out.Recipes[i].Products...)
		rnd.Shuffle(len(ps), func(a, b int) { ps[a], ps[b] = ps[b], ps[a] })
		out.Recipes[i].Products = ps
	}
	rnd.Shuffle(len(out.Slots), func(i, j int) { out.Slots[i], out.Slots[j] = out.Slots[j], out.Slots[i] })
	rnd.Shuffle(len(out.Recipes), func(i, j int) { out.Recipes[i], out.Recipes[j] = out.Recipes[j], out.Recipes[i] })
	rnd.Shuffle(len(out.Stock), func(i, j int) { out.Stock[i], out.Stock[j] = out.Stock[j], out.Stock[i] })
	rnd.Shuffle(len(out.PrepDays), func(i, j int) { out.PrepDays[i], out.PrepDays[j] = out.PrepDays[j], out.PrepDays[i] })
	rnd.Shuffle(len(out.History), func(i, j int) { out.History[i], out.History[j] = out.History[j], out.History[i] })
	for i := range out.Slots {
		ts := append([]uint(nil), out.Slots[i].DishTypes...)
		rnd.Shuffle(len(ts), func(a, b int) { ts[a], ts[b] = ts[b], ts[a] })
		out.Slots[i].DishTypes = ts
	}
	return out
}

// WP-20: чистая функция — тот же вход и seed дают побайтно тот же план; перестановка входа план не меняет.
func TestBuild_Deterministic(t *testing.T) {
	in := week()
	want := jsonOf(t, wp.Build(in))
	if got := jsonOf(t, wp.Build(in)); !bytes.Equal(got, want) {
		t.Fatal("same input gives a different plan")
	}
	rnd := rand.New(rand.NewPCG(1, 2))
	for i := 0; i < 20; i++ {
		if got := jsonOf(t, wp.Build(shuffled(in, rnd))); !bytes.Equal(got, want) {
			t.Fatalf("shuffle %d changes the plan", i)
		}
	}
}

func TestBuild_SeedChangesTieBreaksOnly(t *testing.T) {
	in := week()
	other := in
	other.Seed = 7
	a, b := wp.Build(in), wp.Build(other)
	mustValid(t, in, a)
	mustValid(t, other, b)
	if bytes.Equal(jsonOf(t, a), jsonOf(t, b)) {
		t.Log("seeds 42 and 7 happen to give the same plan")
	}
}

// WP-23: эталонная неделя С0 — детские обеды из морозилки, ужины из семейного, два дня заготовки в пределах H6.
func TestBuild_ReferenceWeek(t *testing.T) {
	in := week()
	p := wp.Build(in)
	mustValid(t, in, p)

	// Обеды малыша пн и вт — пакеты из запаса прошлой недели, ср–вс — части дней заготовки в морозилке.
	for d := mon; d <= sun; d++ {
		s := slotOf(t, p, key(rKidLunch, d, 11, 30))
		switch {
		case d <= mon+1:
			if s.Source.Kind != wp.SourcePack || !s.Source.BeforeSalt {
				t.Errorf("kid lunch %s: want pack before salt, got %+v", d, s.Source)
			}
		default:
			if s.Source.Kind != wp.SourcePart || s.Source.Place != wp.Freezer || !s.Source.BeforeSalt {
				t.Errorf("kid lunch %s: want frozen prep part, got %+v", d, s.Source)
			}
			c := cookOf(t, p, s.Source.CookID)
			if c.Slot != nil || c.Mode != wp.Ahead {
				t.Errorf("kid lunch %s: cook %s is not a prep cook", d, c.ID)
			}
		}
	}
	// Пакеты отданы по сроку: сначала тот, что истекает раньше (пакет 2), — в пн.
	if s := slotOf(t, p, key(rKidLunch, mon, 11, 30)); s.Source.PackID != 2 {
		t.Errorf("monday kid lunch: want pack 2 (expires first), got %d", s.Source.PackID)
	}
	// Ужин малыша — часть «сразу» семейного ужина до соли; готовка готова к 17:30.
	for d := mon; d <= sun; d++ {
		kid := slotOf(t, p, key(rKidDinner, d, 17, 30))
		if kid.Source.Kind != wp.SourcePart || kid.Source.Place != wp.Now || !kid.Source.BeforeSalt {
			t.Fatalf("kid dinner %s: want now part before salt, got %+v", d, kid.Source)
		}
		c := cookOf(t, p, kid.Source.CookID)
		if c.Slot == nil || c.Slot.RoutineID != rDinner || c.ReadyBy != wp.At(17, 30) {
			t.Errorf("kid dinner %s: cook %+v", d, c)
		}
	}
	// Два дня заготовки, в каждом два разных детских рецепта; в последнем — буфер пакетов.
	prep := map[wp.Date][]wp.Cook{}
	for _, c := range p.Cooks {
		if c.Slot == nil {
			prep[c.Date] = append(prep[c.Date], c)
		}
	}
	if len(prep) != 2 || len(prep[mon]) < 2 || len(prep[thu]) < 2 {
		t.Fatalf("want two prep days with ≥2 cooks, got %v", prep)
	}
	packs := 0
	for _, c := range prep[thu] {
		packs += len(c.Packs)
	}
	if packs != 2 {
		t.Errorf("want 2 buffer packs on the last prep day, got %d", packs)
	}
	// Детский перекус — без готовки; детский завтрак без запаса — без готовки.
	if s := slotOf(t, p, key(rKidSnack1, mon, 9, 45)); s.Source.Kind != wp.SourceNoCook {
		t.Errorf("kid snack: %+v", s.Source)
	}
	if s := slotOf(t, p, key(rKidBreakfast, mon, 7, 30)); s.Source.Kind != wp.SourceNoCook {
		t.Errorf("kid breakfast: %+v", s.Source)
	}
}

// Раздел 7: пока специалист не ответил, детские слоты «из запаса» выключены — малышу только «сразу» и «без готовки».
func TestBuild_KidStockDisabled(t *testing.T) {
	in := week()
	in.Rules.KidStockEnabled = false
	p := wp.Build(in)
	mustValid(t, in, p)
	for _, s := range p.Slots {
		if s.ForKid && s.Source.Kind == wp.SourcePack {
			t.Errorf("kid slot %s from stock while disabled", s.Key)
		}
		if s.ForKid && s.Source.Kind == wp.SourcePart && s.Source.Place != wp.Now {
			t.Errorf("kid slot %s: %+v", s.Key, s.Source)
		}
	}
	lunch := slotOf(t, p, key(rKidLunch, mon+2, 11, 30))
	if lunch.Source.Kind != wp.SourceCook || !hasReason(lunch.Reasons, wp.ReasonKidStockOff) {
		t.Errorf("kid lunch: want cooked here with kid_stock_disabled, got %+v", lunch)
	}
}

// Нет дней заготовки: обеды малыша, которым не хватило пакетов, — без источника с предупреждением.
func TestBuild_NoPrepDays(t *testing.T) {
	in := week()
	in.PrepDays = nil
	p := wp.Build(in)
	mustValid(t, in, p)
	s := slotOf(t, p, key(rKidLunch, mon+2, 11, 30))
	if s.Source.Kind != wp.SourceNone {
		t.Fatalf("want no source, got %+v", s.Source)
	}
	found := false
	for _, w := range p.Warnings {
		if w.Code == wp.WarnNoSource && w.Params["slot"] == s.Key.String() && w.Params["why"] == wp.WhyNoStock {
			found = true
		}
	}
	if !found {
		t.Errorf("no warning for %s: %v", s.Key, p.Warnings)
	}
}

// Пустой пул: план всё равно выдаётся, у каждого слота источник или предупреждение.
func TestBuild_EmptyPool(t *testing.T) {
	in := week()
	in.Recipes = nil
	in.Stock = nil
	p := wp.Build(in)
	mustValid(t, in, p)
	if len(p.Cooks) != 0 {
		t.Errorf("want no cooks, got %d", len(p.Cooks))
	}
}

// Все рецепты долгие: бюджет не уложить — предупреждение, но жёсткие правила целы.
func TestBuild_AllRecipesLong(t *testing.T) {
	in := week()
	for i := range in.Recipes {
		in.Recipes[i].ActiveMin = intp(80)
		in.Recipes[i].MakeAhead = false
	}
	p := wp.Build(in)
	mustValid(t, in, p)
	over := 0
	for _, w := range p.Warnings {
		if w.Code == wp.WarnOverBudget {
			over++
		}
	}
	if over == 0 {
		t.Error("want over_budget warnings")
	}
	for _, c := range p.Cooks {
		if c.Slot == nil {
			t.Errorf("prep cook %s with 80-minute recipes (H6)", c.ID)
		}
	}
}

// WP-22: истекающие пакеты первыми, просроченные и пакеты не «до соли» малышу не ставятся. Пакет «до соли» из
// холодильника малышу можно (H3, ответ специалиста 10.12.2026): срок в нём — «до завтра».
func TestBuild_StockExpiringFirst(t *testing.T) {
	in := week()
	in.PrepDays = nil
	in.Stock = []wp.Pack{
		{ID: 10, RecipeID: 301, DishTypeID: tMain, Halves: 1, Place: wp.Freezer, BestBefore: mon + 30, CookedOn: mon - 10, BeforeSalt: true},
		{ID: 11, RecipeID: 303, DishTypeID: tMain, Halves: 1, Place: wp.Freezer, BestBefore: mon + 2, CookedOn: mon - 20, BeforeSalt: true},
		{ID: 12, RecipeID: 301, DishTypeID: tMain, Halves: 1, Place: wp.Freezer, BestBefore: mon - 1, CookedOn: mon - 40, BeforeSalt: true}, // просрочен
		{ID: 13, RecipeID: 203, DishTypeID: tMain, Halves: 1, Place: wp.Freezer, BestBefore: mon + 90, CookedOn: mon - 5},                   // солёный
		{ID: 14, RecipeID: 304, DishTypeID: tMain, Halves: 1, Place: wp.Fridge, BestBefore: mon, CookedOn: mon - 1, BeforeSalt: true},       // холодильник до завтра
		{ID: 15, RecipeID: 203, DishTypeID: tMain, Halves: 1, Place: wp.Fridge, BestBefore: mon, CookedOn: mon - 1},                         // холодильник, солёный
	}
	p := wp.Build(in)
	mustValid(t, in, p)
	want := map[wp.Date]uint{mon: 14, mon + 1: 11, mon + 2: 10}
	for d, id := range want {
		if s := slotOf(t, p, key(rKidLunch, d, 11, 30)); s.Source.PackID != id {
			t.Errorf("kid lunch %s: want pack %d, got %+v", d, id, s.Source)
		}
	}
	for _, s := range p.Slots {
		if s.Source.Kind == wp.SourcePack && s.ForKid && (s.Source.PackID == 12 || s.Source.PackID == 13 || s.Source.PackID == 15) {
			t.Errorf("kid slot %s got pack %d", s.Key, s.Source.PackID)
		}
	}
}

// H3: малышу из холодильника — только размораживаемый пакет и не позже 24 ч после «Достать».
func TestBuild_KidThawedPackWithin24h(t *testing.T) {
	in := week()
	in.PrepDays = nil
	in.Stock = []wp.Pack{
		// достали в воскресенье 20:00 — к обеду пн 11:30 успевает
		{ID: 20, RecipeID: 301, DishTypeID: tMain, Halves: 1, Place: wp.Fridge, BestBefore: mon + 1, CookedOn: mon - 30, BeforeSalt: true,
			TakenOut: time.Date(2026, time.December, 13, 20, 0, 0, 0, time.UTC)},
		// достали в четверг — к понедельнику больше 24 ч
		{ID: 21, RecipeID: 303, DishTypeID: tMain, Halves: 1, Place: wp.Fridge, BestBefore: mon + 40, CookedOn: mon - 30, BeforeSalt: true,
			TakenOut: time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)},
	}
	p := wp.Build(in)
	mustValid(t, in, p)
	if s := slotOf(t, p, key(rKidLunch, mon, 11, 30)); s.Source.PackID != 20 {
		t.Errorf("monday kid lunch: want pack 20, got %+v", s.Source)
	}
	for _, s := range p.Slots {
		if s.ForKid && s.Source.PackID == 21 {
			t.Errorf("kid slot %s got a pack thawed more than 24 h ago", s.Key)
		}
	}
}

// H3 (ответ специалиста 10.12.2026): детская часть дня заготовки лежит в холодильнике до завтра, как у взрослых
// (не больше срока рецепта); дальше — морозилка.
func TestBuild_KidFridgePartNextDay(t *testing.T) {
	in := week()
	in.Stock = nil
	in.PrepDays = []wp.PrepDay{{Date: mon, Start: wp.At(9, 0), DurationMin: 90, PersonID: lucia, Working: true}}
	for i := range in.Recipes {
		if in.Recipes[i].Audience == wp.Child {
			in.Recipes[i].FridgeDays = 2
		}
	}
	p := wp.Build(in)
	mustValid(t, in, p)
	tue := slotOf(t, p, key(rKidLunch, mon+1, 11, 30))
	if tue.Source.Kind != wp.SourcePart || tue.Source.Place != wp.Fridge || !tue.Source.BeforeSalt {
		t.Fatalf("tuesday kid lunch: want fridge part before salt, got %+v", tue.Source)
	}
	if c := cookOf(t, p, tue.Source.CookID); c.Slot != nil || c.Date != mon {
		t.Errorf("tuesday kid lunch: cook %+v is not the monday prep", c)
	}
	if wed := slotOf(t, p, key(rKidLunch, mon+2, 11, 30)); wed.Source.Kind != wp.SourcePart || wed.Source.Place != wp.Freezer {
		t.Errorf("wednesday kid lunch: want frozen part (fridge only until tomorrow), got %+v", wed.Source)
	}
}

// Детские порции в морозилке — до 3 месяцев, даже если рецепт держится дольше (ответ специалиста 10.12.2026).
func TestBuild_KidBufferPacksUpTo3Months(t *testing.T) {
	in := week()
	for i := range in.Recipes {
		if in.Recipes[i].Audience == wp.Child {
			in.Recipes[i].FreezerMonths = 6
		}
	}
	p := wp.Build(in)
	mustValid(t, in, p)
	n := 0
	for _, c := range p.Cooks {
		for _, pk := range c.Packs {
			n++
			if pk.BestBefore > c.Date.AddMonths(3) {
				t.Errorf("cook %s: kid pack until %s, more than 3 months", c.ID, pk.BestBefore)
			}
		}
	}
	if n == 0 {
		t.Fatal("no buffer packs")
	}
}

// H4: пакет удалённого рецепта (6.6: пакеты остаются со снимком названия) малышу не ставится — «малышу можно» не проверить.
func TestBuild_KidPackOfDeletedRecipe(t *testing.T) {
	in := week()
	in.Stock[0].RecipeID = 999
	p := wp.Build(in)
	mustValid(t, in, p)
	for _, s := range p.Slots {
		if s.ForKid && s.Source.PackID == in.Stock[0].ID {
			t.Errorf("kid slot %s got a pack of an unknown recipe", s.Key)
		}
	}
}

// H4 важнее H8: закреплённый малышу рецепт не «малышу можно» не ставится, вместо него предупреждение.
func TestBuild_KidPinNotKidOK(t *testing.T) {
	k := key(rKidDinner, mon+2, 17, 30)
	in := pin(week(), k, 206)
	p := wp.Build(in)
	mustValid(t, in, p)
	if s := slotOf(t, p, k); s.RecipeID != 0 || s.Source.Kind != wp.SourceNone {
		t.Fatalf("salted pin for the kid: %+v", s)
	}
	found := false
	for _, w := range p.Warnings {
		found = found || w.Code == wp.WarnNoSource && w.Params["why"] == wp.WhyPinNotKid
	}
	if !found {
		t.Errorf("no pin_not_kid_ok warning: %v", p.Warnings)
	}
}

// WP-24: лимиты повторов, «Не ела», свежие ужины.
// Разнообразие (разбор 16.12.2026): одно блюдо не готовят снова раньше чем через 2 дня, пока есть другие.
func TestBuild_Variety(t *testing.T) {
	in := week()
	p := wp.Build(in)
	mustValid(t, in, p)
	for i, a := range p.Slots {
		for _, b := range p.Slots[i+1:] {
			if a.RecipeID == 0 || a.RecipeID != b.RecipeID || a.ForKid != b.ForKid || a.Source.Kind != wp.SourceCook ||
				b.Source.Kind != wp.SourceCook {
				continue
			}
			if d := b.Key.Date - a.Key.Date; d >= -2 && d <= 2 {
				t.Errorf("recipe %d cooked on %s and %s", a.RecipeID, a.Key.Date, b.Key.Date)
			}
		}
	}
	// Малышу одно блюдо не два дня подряд в одну еду.
	for _, r := range []uint{rKidLunch, rKidDinner} {
		for d := mon; d < sun; d++ {
			var a, b wp.SlotPlan
			for _, s := range p.Slots {
				if s.Key.RoutineID == r && s.Key.Date == d {
					a = s
				}
				if s.Key.RoutineID == r && s.Key.Date == d+1 {
					b = s
				}
			}
			if a.RecipeID != 0 && a.RecipeID == b.RecipeID {
				t.Errorf("routine %d: recipe %d on %s and %s", r, a.RecipeID, d, d+1)
			}
		}
	}
	fresh := 0
	for _, s := range p.Slots {
		if s.Key.RoutineID == rDinner && s.Source.Kind == wp.SourceCook {
			fresh++
		}
	}
	if fresh < in.Rules.FreshDinners {
		t.Errorf("fresh dinners %d < %d", fresh, in.Rules.FreshDinners)
	}
}

func TestBuild_KidRefusalKeepsRecipeAway(t *testing.T) {
	in := week()
	in.Refusals = []wp.Refusal{{RecipeID: 301, Date: mon - 7}, {RecipeID: 302, Date: mon - 3}}
	p := wp.Build(in)
	mustValid(t, in, p)
	for _, s := range p.Slots {
		if s.ForKid && s.Source.Kind != wp.SourcePack && (s.RecipeID == 301 || s.RecipeID == 302) {
			t.Errorf("kid slot %s got refused recipe %d", s.Key, s.RecipeID)
		}
	}
}

// Шаг 2: по кругу — рецепт, который ели вчера, не ставится, пока есть давно не стоявшие.
func TestBuild_RoundRobinPrefersOldest(t *testing.T) {
	in := week()
	in.Slots = []wp.Slot{{Key: key(rDinner, mon, 18, 30), Servings: 4, DishTypes: []uint{tMain}, Meal: wp.Dinner, Feed: wp.FeedCook, CookID: lucia}}
	in.Recipes = []wp.Recipe{
		{ID: 1, DishTypeID: tMain, Active: true, ActiveMin: intp(20)},
		{ID: 2, DishTypeID: tMain, Active: true, ActiveMin: intp(20)},
	}
	in.History = []wp.Served{{RecipeID: 1, Date: mon - 1}, {RecipeID: 2, Date: mon - 5}}
	p := wp.Build(in)
	if got := p.Slots[0].RecipeID; got != 2 {
		t.Fatalf("want recipe 2 (eaten 5 days ago), got %d", got)
	}
}

// WP-25: бюджет — перенос в день заготовки → на два раза → замена → предупреждение; закреплённое не трогается.
func TestBuild_Budget(t *testing.T) {
	base := func() wp.Input {
		in := week()
		in.Slots = nil
		in.Stock = nil
		in.History = nil
		for d := mon; d <= mon+1; d++ {
			in.Slots = append(in.Slots,
				// Еда без вида (не «обед»): остаток ужина в неё не идёт, бюджет проверяется сам по себе.
				wp.Slot{Key: key(rLunch, d, 13, 0), Servings: 2, DishTypes: []uint{tMain}, Feed: wp.FeedCook, CookID: lucia},
				wp.Slot{Key: key(rDinner, d, 18, 30), Servings: 4, DishTypes: []uint{tMain}, Meal: wp.Dinner, Feed: wp.FeedCook, CookID: lucia})
		}
		in.Rules.FreshDinners = 1
		in.Rules.BudgetMin = 40
		return in
	}
	t.Run("move to prep day", func(t *testing.T) {
		in := base()
		in.Recipes = []wp.Recipe{
			{ID: 1, DishTypeID: tMain, Active: true, ActiveMin: intp(30), MakeAhead: true, FreezerOK: true, FridgeDays: 2},
			{ID: 2, DishTypeID: tMain, Active: true, ActiveMin: intp(30), MakeAhead: true, FreezerOK: true, FridgeDays: 2},
			{ID: 3, DishTypeID: tMain, Active: true, ActiveMin: intp(30), MakeAhead: true, FreezerOK: true, FridgeDays: 2},
			{ID: 4, DishTypeID: tMain, Active: true, ActiveMin: intp(30), MakeAhead: true, FreezerOK: true, FridgeDays: 2},
		}
		p := wp.Build(in)
		mustValid(t, in, p)
		moved := 0
		for _, s := range p.Slots {
			if hasReason(s.Reasons, wp.ReasonMovedToPrep) {
				moved++
			}
		}
		if moved == 0 {
			t.Fatalf("want a dish moved to the prep day: %+v", p.Slots)
		}
		for _, m := range p.Minutes {
			if m.CookMin > m.BudgetMin {
				t.Errorf("%s over budget: %d", m.Date, m.CookMin)
			}
		}
	})
	t.Run("twice from an earlier anchor", func(t *testing.T) {
		in := base()
		in.PrepDays = nil
		in.Recipes = []wp.Recipe{
			{ID: 1, DishTypeID: tMain, Active: true, ActiveMin: intp(30), FridgeDays: 2},
			{ID: 2, DishTypeID: tMain, Active: true, ActiveMin: intp(30), FridgeDays: 2},
			{ID: 3, DishTypeID: tMain, Active: true, ActiveMin: intp(30), FridgeDays: 2},
			{ID: 4, DishTypeID: tMain, Active: true, ActiveMin: intp(30), FridgeDays: 2},
		}
		p := wp.Build(in)
		mustValid(t, in, p)
		twice := 0
		for _, s := range p.Slots {
			if hasReason(s.Reasons, wp.ReasonTwiceFrom) {
				twice++
			}
		}
		if twice == 0 {
			t.Fatalf("want a twice part: %+v", p.Slots)
		}
	})
	t.Run("replace with a faster recipe", func(t *testing.T) {
		in := base()
		in.PrepDays = nil
		in.Recipes = []wp.Recipe{
			{ID: 1, DishTypeID: tMain, Active: true, ActiveMin: intp(30)},
			{ID: 2, DishTypeID: tMain, Active: true, ActiveMin: intp(30)},
			{ID: 3, DishTypeID: tMain, Active: true, ActiveMin: intp(10)},
			{ID: 4, DishTypeID: tMain, Active: true, ActiveMin: intp(10)},
			{ID: 5, DishTypeID: tMain, Active: true, ActiveMin: intp(10)},
			{ID: 6, DishTypeID: tMain, Active: true, ActiveMin: intp(10)},
		}
		// Только ужины: «на два раза» не из чего. Быстрые ели 10 дней назад — сначала встают долгие, «дольше не стояли».
		in.Slots = slices.DeleteFunc(in.Slots, func(s wp.Slot) bool { return s.Key.RoutineID == rLunch })
		in.Rules.BudgetMin = 20
		in.History = []wp.Served{{RecipeID: 3, Date: mon - 10}, {RecipeID: 4, Date: mon - 10}, {RecipeID: 5, Date: mon - 10}, {RecipeID: 6, Date: mon - 10}}
		p := wp.Build(in)
		mustValid(t, in, p)
		replaced := 0
		for _, s := range p.Slots {
			if hasReason(s.Reasons, wp.ReasonReplacedFaster) {
				replaced++
			}
		}
		if replaced == 0 {
			t.Fatalf("want a faster replacement: %+v", p.Slots)
		}
	})
	t.Run("pinned stays, warning", func(t *testing.T) {
		in := base()
		in.PrepDays = nil
		in.Recipes = []wp.Recipe{
			{ID: 1, DishTypeID: tMain, Active: true, ActiveMin: intp(50)},
			{ID: 2, DishTypeID: tMain, Active: true, ActiveMin: intp(50)},
		}
		for i := range in.Slots {
			in.Slots[i].Pin = uint(1 + i%2)
		}
		p := wp.Build(in)
		mustValid(t, in, p)
		for i, s := range p.Slots {
			if s.RecipeID != in.Slots[i].Pin || s.Source.Kind != wp.SourceCook {
				t.Errorf("pinned slot %s changed: %+v", s.Key, s)
			}
		}
		over := 0
		for _, w := range p.Warnings {
			if w.Code == wp.WarnOverBudget {
				over++
			}
		}
		if over != 2 {
			t.Errorf("want 2 over_budget warnings, got %v", p.Warnings)
		}
	})
}

// H8: приготовленная готовка и прошедшие еды не меняются.
func TestBuild_FixedAndPast(t *testing.T) {
	in := week()
	in.Now = time.Date(2026, time.December, 15, 14, 0, 0, 0, time.UTC) // вторник 14:00
	k := key(rDinner, mon+1, 18, 30)
	in.Cooks = []wp.Cook{{ID: "cooked-1", RecipeID: 207, Mode: wp.Regular, Slot: &k, Date: mon + 1, ReadyBy: wp.At(18, 30), Total: 4, ActiveMin: 45, PersonID: lucia,
		Parts: []wp.Part{{Slot: k, Halves: 4, Place: wp.Now}}}}
	p := wp.Build(in)
	mustValid(t, in, p)
	if s := slotOf(t, p, k); s.Source.CookID != "cooked-1" || !s.Fixed {
		t.Errorf("fixed dinner: %+v", s)
	}
	if s := slotOf(t, p, key(rLunch, mon, 13, 0)); !s.Fixed || !hasReason(s.Reasons, wp.ReasonPast) {
		t.Errorf("past lunch: %+v", s)
	}
	for _, c := range p.Cooks {
		if !c.Fixed && c.Date < mon+1 {
			t.Errorf("new cook %s in the past", c.ID)
		}
	}
}

// H9: день заготовки в нерабочий день не используется.
func TestBuild_PrepDayOff(t *testing.T) {
	in := week()
	in.PrepDays[1].Working = false
	p := wp.Build(in)
	mustValid(t, in, p)
	for _, c := range p.Cooks {
		if c.Slot == nil && c.Date == thu {
			t.Errorf("cook %s on a day off", c.ID)
		}
	}
	if !hasReason(p.Warnings, wp.WarnPrepDayOff) {
		t.Error("want prep_day_off warning")
	}
}

// WP-21: свойства на случайных неделях — H1–H9 не нарушены, у каждого слота источник или предупреждение.
func TestBuild_RandomWeeksKeepHardRules(t *testing.T) {
	rnd := rand.New(rand.NewPCG(2026, 12))
	for i := 0; i < 300; i++ {
		in := randomWeek(rnd)
		p := wp.Build(in)
		if err := wp.Validate(in, p); err != nil {
			b, _ := json.Marshal(in)
			t.Fatalf("week %d: %v\ninput: %s", i, err, b)
		}
		if again := wp.Build(shuffled(in, rnd)); !bytes.Equal(jsonOf(t, again), jsonOf(t, p)) {
			t.Fatalf("week %d: shuffled input changes the plan", i)
		}
	}
}

func randomWeek(rnd *rand.Rand) wp.Input {
	in := week()
	in.Seed = rnd.Uint64()
	in.Rules.KidStockEnabled = rnd.IntN(4) != 0
	in.Rules.BudgetMin = 20 + rnd.IntN(60)
	in.Rules.FreshDinners = rnd.IntN(8)
	// Случайные рецепты и продукты «дома» (6.8).
	products := []string{"шампиньоны", "треска", "фарш", "укроп", "кабачок"}
	in.OnHand = nil
	for _, pr := range products {
		if rnd.IntN(2) == 0 {
			continue
		}
		bought := mon - wp.Date(rnd.IntN(5))
		item := wp.OnHand{Product: pr, Amount: float64(100 + rnd.IntN(500)), Unit: "г", Bought: bought, UseSoon: rnd.IntN(4) == 0}
		if rnd.IntN(5) != 0 {
			item.UseBy = bought + wp.Date(1+rnd.IntN(7))
		}
		in.OnHand = append(in.OnHand, item)
	}
	in.Recipes = nil
	for id := uint(1); id <= uint(rnd.IntN(25)); id++ {
		r := wp.Recipe{ID: id, DishTypeID: uint(1 + rnd.IntN(3)), Active: rnd.IntN(8) != 0, MakeAhead: rnd.IntN(2) == 0,
			FreezerOK: rnd.IntN(2) == 0, FreezerMonths: rnd.IntN(4), FridgeDays: rnd.IntN(4), KidOK: rnd.IntN(2) == 0,
			PrepMin: rnd.IntN(30), CookMin: rnd.IntN(60)}
		if rnd.IntN(4) != 0 {
			r.ActiveMin = intp(5 + rnd.IntN(60))
		}
		if rnd.IntN(4) == 0 {
			r.Audience = wp.Child
		}
		if rnd.IntN(5) == 0 {
			r.Tags = []string{wp.TagHandsOn}
		}
		for _, pr := range products {
			if rnd.IntN(4) == 0 {
				r.Products = append(r.Products, pr)
			}
		}
		in.Recipes = append(in.Recipes, r)
	}
	// Случайный запас.
	in.Stock = nil
	for id := uint(1); id <= uint(rnd.IntN(10)); id++ {
		place := wp.Freezer
		if rnd.IntN(3) == 0 {
			place = wp.Fridge
		}
		var taken time.Time
		if rnd.IntN(3) == 0 {
			taken = mon.Time().Add(time.Duration(rnd.IntN(96)-48) * time.Hour)
		}
		in.Stock = append(in.Stock, wp.Pack{ID: id, RecipeID: uint(1 + rnd.IntN(25)), DishTypeID: uint(1 + rnd.IntN(3)), Halves: wp.Halves(1 + rnd.IntN(4)),
			Place: place, BestBefore: mon + wp.Date(rnd.IntN(14)-3), CookedOn: mon - wp.Date(rnd.IntN(30)), BeforeSalt: rnd.IntN(2) == 0, TakenOut: taken})
	}
	// Случайные дни заготовки и рабочие дни.
	in.PrepDays = nil
	for d := mon; d <= sun; d++ {
		if rnd.IntN(3) == 0 {
			in.PrepDays = append(in.PrepDays, wp.PrepDay{Date: d, Start: wp.At(9+rnd.IntN(8), 30*rnd.IntN(2)), DurationMin: 30 + rnd.IntN(120), PersonID: lucia, Working: rnd.IntN(4) != 0})
		}
	}
	// Слоты: часть убрать, часть закрепить, «как кормим» перемешать.
	var slots []wp.Slot
	feeds := []wp.Feed{wp.FeedCook, wp.FeedStock, wp.FeedNoCook, wp.FeedFromMeal}
	for _, s := range in.Slots {
		if rnd.IntN(6) == 0 {
			continue
		}
		if rnd.IntN(5) == 0 {
			s.Feed = feeds[rnd.IntN(len(feeds))]
			s.FeedFrom = rDinner
		}
		if rnd.IntN(12) == 0 && len(in.Recipes) > 0 {
			s.Pin = in.Recipes[rnd.IntN(len(in.Recipes))].ID
		}
		s.Servings = wp.Halves(1 + rnd.IntN(5))
		slots = append(slots, s)
	}
	in.Slots = slots
	// Иногда пакет уже отдан еде (H8).
	if len(in.Stock) > 0 && len(slots) > 0 && rnd.IntN(3) == 0 {
		k := slots[rnd.IntN(len(slots))].Key
		in.Stock[0].ReservedFor = &k
	}
	// Иногда сборка посреди недели.
	if rnd.IntN(3) == 0 {
		in.Now = mon.Time().Add(time.Duration(rnd.IntN(7*24)) * time.Hour)
	}
	return in
}
