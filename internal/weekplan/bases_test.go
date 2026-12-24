package weekplan_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

// Основы в подборе недели (B10, PB-21, KIT-22): «Паста» 100 минут целиком и 15 из «Соуса» (партия 12 порций, 70 минут,
// заготовки по 2).

const (
	pastaID uint = 901
	sauceID uint = 902
	saladID uint = 903
)

var tue = mon + 1

func sauce() wp.Recipe {
	return wp.Recipe{ID: sauceID, DishTypeID: tMain, Active: true, IsBase: true, ActiveMin: intp(70), KeepsDays: 3, FridgeDays: 3, FreezerOK: true,
		FreezerMonths: 3, BatchMin: 70, BatchHalves: 24, BatchPack: 4, BatchPacks: 6, BatchLeast: 16}
}

func pasta() wp.Recipe {
	return wp.Recipe{ID: pastaID, DishTypeID: tMain, Active: true, ActiveMin: intp(100), BaseWareOK: true, BaseRecipe: sauceID, BasePer: 2, BaseMin: 15,
		BaseReplaces: []string{"говядина", "томаты"}, Products: []string{"говядина", "томаты", "кабачок"}}
}

func salad() wp.Recipe {
	return wp.Recipe{ID: saladID, DishTypeID: tMain, Active: true, ActiveMin: intp(20)}
}

// saucePacks — n заготовок соуса по 2 порции в морозилке.
func saucePacks(n int, best wp.Date) []wp.BasePack {
	var out []wp.BasePack
	for i := range n {
		out = append(out, wp.BasePack{ID: uint(500 + i), RecipeID: sauceID, Halves: 4, Place: wp.Freezer, BestBefore: best})
	}
	return out
}

// baseWeek — одна еда на 4 порции в пятницу (место, рецепт закреплён, если pin не 0), готовка впрок во вторник в 10:00.
func baseWeek(pin uint, recipes ...wp.Recipe) wp.Input {
	in := week()
	in.Slots = []wp.Slot{{Key: key(rDinner, mon+4, 18, 30), Servings: 8, DishTypes: []uint{tMain}, Meal: wp.Dinner, Feed: wp.FeedCook,
		CookID: lucia, Pin: pin}}
	in.Stock, in.History = nil, nil
	in.Recipes = recipes
	in.PrepLink, in.Rules.NoFreshRule = true, true
	in.PrepDays = []wp.PrepDay{{Date: tue, Start: wp.At(10, 0), DurationMin: 180, PersonID: lucia, Working: true}}
	return in
}

func only(t *testing.T, p wp.Plan, recipe uint) wp.Cook {
	t.Helper()
	var out []wp.Cook
	for _, c := range p.Cooks {
		if c.RecipeID == recipe {
			out = append(out, c)
		}
	}
	if len(out) != 1 {
		t.Fatalf("recipe %d: %d cooks, want 1: %+v", recipe, len(out), p.Cooks)
	}
	return out[0]
}

func cooksOf(p wp.Plan, recipe uint) int {
	n := 0
	for _, c := range p.Cooks {
		if c.RecipeID == recipe {
			n++
		}
	}
	return n
}

func buildOK(t *testing.T, in wp.Input) wp.Plan {
	t.Helper()
	p := wp.Build(in)
	mustValid(t, in, p)
	return p
}

// P14: соуса нет, раньше есть готовка впрок с местом — в ней партия соуса, а пасту собирают за 15 минут.
func TestBasePlanCooksBase(t *testing.T) {
	want := func(t *testing.T, in wp.Input, packs int) wp.Plan {
		t.Helper()
		p := buildOK(t, in)
		if packs == 0 {
			if cooksOf(p, sauceID) != 0 {
				t.Errorf("sauce is planned: %+v", p.Cooks)
			}
			return p
		}
		s := only(t, p, sauceID)
		if len(s.Packs) != packs || s.Total != wp.Halves(4*packs) || s.Slot != nil || s.Date != tue || len(s.Parts) != 0 {
			t.Errorf("sauce %+v, want %d packs on Tuesday", s, packs)
		}
		c := only(t, p, pastaID)
		if c.Base == nil || *c.Base != (wp.CookBase{RecipeID: sauceID, Halves: 8, PrepCookID: s.ID}) || c.ActiveMin != 15 {
			t.Errorf("pasta %+v base %+v", c, c.Base)
		}
		return p
	}
	for _, pin := range []uint{0, pastaID} {
		p := want(t, baseWeek(pin, pasta(), sauce()), 6)
		if s := only(t, p, sauceID); s.ActiveMin != 70 {
			t.Errorf("minutes of the batch: %d", s.ActiveMin)
		}
	}
	cases := map[string]struct {
		packs int
		set   func(in *wp.Input)
	}{
		"day fits the budget":           {0, func(in *wp.Input) { in.Rules.BudgetMin = 120 }},
		"prep day is full":              {0, func(in *wp.Input) { in.PrepDays[0].DurationMin = 99 }},
		"prep day just fits":            {6, func(in *wp.Input) { in.PrepDays[0].DurationMin = 100 }},
		"prep day after the meal":       {0, func(in *wp.Input) { in.PrepDays[0].Date = mon + 5 }},
		"prep ends when the meal comes": {6, func(in *wp.Input) { in.Slots[0].Key = key(rDinner, tue, 13, 0) }},
		"prep ends after the meal":      {0, func(in *wp.Input) { in.Slots[0].Key = key(rDinner, tue, 12, 59) }},
		"a person removed it":           {0, func(in *wp.Input) { in.PrepDays[0].NoBase = []uint{sauceID} }},
		"day off":                       {0, func(in *wp.Input) { in.PrepDays[0].Working = false }},
		"sauce is removed from home":    {0, func(in *wp.Input) { in.Recipes[1].Active = false }},
		"no ware for the sauce":         {0, func(in *wp.Input) { in.Recipes[1].NoWare = true }},
		"does not freeze":               {0, func(in *wp.Input) { in.Recipes[1].FreezerOK = false }},
		"freezer is full":               {0, func(in *wp.Input) { in.FreezerRoom = intp(0) }},
		"one place, smallest batch 4":   {0, func(in *wp.Input) { in.FreezerRoom = intp(1) }},
		"room for the smallest batch":   {4, func(in *wp.Input) { in.FreezerRoom = intp(4) }},
		"smallest batch is unknown":     {0, func(in *wp.Input) { in.FreezerRoom = intp(4); in.Recipes[1].BatchLeast = 0 }},
		"not enough for the meal":       {0, func(in *wp.Input) { in.Slots[0].Servings = 26 }},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			in := baseWeek(pastaID, pasta(), sauce())
			c.set(&in)
			p := want(t, in, c.packs)
			if c.packs == 0 {
				if x := only(t, p, pastaID); x.Base != nil || x.ActiveMin != 100 {
					t.Errorf("pasta %+v", x)
				}
			}
		})
	}
	t.Run("without the flag nothing changes", func(t *testing.T) {
		in := baseWeek(pastaID, pasta(), sauce())
		in.BasePacks = saucePacks(6, mon+60)
		in.PrepLink = false
		p := buildOK(t, in)
		if c := only(t, p, pastaID); c.Base != nil || c.ActiveMin != 100 || cooksOf(p, sauceID) != 0 {
			t.Errorf("%+v", p.Cooks)
		}
	})
}

// Запас: сколько брать и кому (kitchen.PickPacks), никогда одну заготовку двум едам.
func TestBasePlanStock(t *testing.T) {
	two := func(n int) wp.Input { // Паста в среду и пятницу
		in := baseWeek(pastaID, pasta(), sauce())
		wed := in.Slots[0]
		wed.Key.Date = mon + 2
		in.Slots = append(in.Slots, wed)
		in.PrepDays = nil
		in.BasePacks = saucePacks(n, mon+60)
		return in
	}
	base := func(p wp.Plan, d wp.Date) *wp.CookBase {
		for _, c := range p.Cooks {
			if c.RecipeID == pastaID && c.Date == d {
				return c.Base
			}
		}
		return nil
	}
	for n, want := range map[int][2]bool{0: {}, 1: {}, 2: {true, false}, 3: {true, false}, 4: {true, true}} {
		p := buildOK(t, two(n))
		if got := [2]bool{base(p, mon+2) != nil, base(p, mon+4) != nil}; got != want {
			t.Errorf("%d packs: %v, want %v", n, got, want)
		}
	}
	t.Run("held by the later meal", func(t *testing.T) {
		in := two(2)
		k := key(rDinner, mon+4, 18, 30)
		for i := range in.BasePacks {
			in.BasePacks[i].HeldFor, in.BasePacks[i].HeldBy = &k, pastaID
		}
		if p := buildOK(t, in); base(p, mon+2) != nil || base(p, mon+4) == nil {
			t.Error("the reservation went to another meal")
		}
	})
	t.Run("a made day decided without a base", func(t *testing.T) {
		in := two(2)
		in.Slots[1].BaseFor = pastaID
		if p := buildOK(t, in); base(p, mon+2) != nil || base(p, mon+4) == nil {
			t.Error("the plan promises what the day did not reserve")
		}
	})
	t.Run("returned to stock by a person", func(t *testing.T) {
		in := baseWeek(pastaID, pasta(), sauce())
		in.Slots[0].BaseFor, in.Slots[0].BaseOff = pastaID, true
		if p := buildOK(t, in); base(p, mon+4) != nil || cooksOf(p, sauceID) != 0 {
			t.Error("a base again")
		}
	})
	t.Run("expired", func(t *testing.T) {
		in := two(4)
		for i := range in.BasePacks {
			in.BasePacks[i].BestBefore = mon + 3
		}
		if p := buildOK(t, in); base(p, mon+2) == nil || base(p, mon+4) != nil {
			t.Error("best before is ignored")
		}
	})
	t.Run("planned pack before it is ready", func(t *testing.T) {
		in := two(4)
		for i := range in.BasePacks {
			in.BasePacks[i].CookID, in.BasePacks[i].CookedOn, in.BasePacks[i].ReadyOn, in.BasePacks[i].ReadyAt = "db:7", mon+3, mon+3, wp.At(13, 0)
		}
		p := buildOK(t, in)
		if b := base(p, mon+4); base(p, mon+2) != nil || b == nil || b.PrepCookID != "db:7" {
			t.Errorf("%+v", b)
		}
	})
	t.Run("odd servings", func(t *testing.T) { // 3 порции, заготовки по 2: берём две, лишняя 1 порция меньше заготовки
		in := two(4)
		in.Slots = in.Slots[:1]
		in.Slots[0].Servings = 6
		if b := base(buildOK(t, in), mon+4); b == nil || b.Halves != 8 {
			t.Errorf("%+v", b)
		}
	})
}

// P17-AC27: мясорубки нет. Заготовок хватает — паста стоит, нет — не стоит, и соус план не варит.
func TestBasePlanNoWare(t *testing.T) {
	noMincer := func(n int) wp.Input {
		p, s := pasta(), sauce()
		p.NoWare, s.NoWare = true, true
		slow := salad()
		slow.ActiveMin = intp(50)
		slow.Rating = 3
		in := baseWeek(0, p, s, slow)
		in.BasePacks = saucePacks(n, mon+20)
		return in
	}
	for n, want := range map[int]uint{0: saladID, 1: saladID, 2: pastaID, 6: pastaID} {
		p := buildOK(t, noMincer(n))
		if got := p.Slots[0].RecipeID; got != want || cooksOf(p, sauceID) != 0 {
			t.Errorf("%d packs: recipe %d, want %d; sauce cooks %d", n, got, want, cooksOf(p, sauceID))
		}
	}
	in := noMincer(6) // и собрать нечем
	in.Recipes[0].BaseWareOK = false
	if p := buildOK(t, in); p.Slots[0].RecipeID != saladID {
		t.Error("assembled without the ware")
	}
	// Две еды, заготовок на одну: вторая не остаётся с пастой, которую не приготовить.
	in = noMincer(2)
	for _, d := range []wp.Date{mon, mon + 2} {
		s := in.Slots[0]
		s.Key.Date = d
		in.Slots = append(in.Slots, s)
	}
	p := buildOK(t, in)
	if n := cooksOf(p, pastaID); n != 1 {
		t.Errorf("%d pastas on 2 packs", n)
	}
}

// Бонус: основа в запасе ведёт себя как продукт «дома» — чем ближе срок, тем сильнее.
func TestBasePlanPrefersStock(t *testing.T) {
	count := func(packs int, best wp.Date) int {
		n := 0
		for seed := range uint64(20) {
			quick := pasta()
			quick.ActiveMin = intp(30)
			other := salad()
			in := baseWeek(0, quick, sauce(), other)
			in.PrepDays, in.Seed = nil, seed
			in.BasePacks = saucePacks(packs, best)
			if buildOK(t, in).Slots[0].RecipeID == pastaID {
				n++
			}
		}
		return n
	}
	if n := count(0, 0); n == 0 || n == 20 {
		t.Errorf("without stock the choice is not free: %d of 20", n)
	}
	if n := count(2, mon+5); n != 20 {
		t.Errorf("sauce expires this week, pasta %d of 20", n)
	}
	if n := count(2, mon+80); n != 20 {
		t.Errorf("sauce in stock, pasta %d of 20", n)
	}
}

// Готовка впрок считается по партии, если данные о ней есть (С13).
func TestPrepMinutesByBatch(t *testing.T) {
	in := prepWeek()
	for i := range in.Recipes {
		in.Recipes[i].BatchMin, in.Recipes[i].BatchHalves = 60, 24
	}
	p := buildOK(t, in)
	n := 0
	for _, c := range prepCooks(p) {
		if n++; c.Total < 24 && c.ActiveMin >= 60 {
			t.Errorf("%d halves take %d min, the batch of 24 takes 60", c.Total, c.ActiveMin)
		}
	}
	if n == 0 {
		t.Fatal("nothing is cooked ahead")
	}
}

// Правка недели: блюдо сменили — партия соуса, которая ещё только в плане, не готовится; уже стоящая в днях остаётся.
func TestBasePlanReplan(t *testing.T) {
	in := baseWeek(pastaID, pasta(), sauce(), salad())
	p := buildOK(t, in)
	swapped := in
	swapped.Slots = slices.Clone(in.Slots)
	swapped.Slots[0].Pin = saladID
	q := wp.Replan(p, swapped, in.Slots[0].Key)
	mustValid(t, swapped, q)
	if cooksOf(q, sauceID) != 0 {
		t.Errorf("sauce for nobody: %+v", q.Cooks)
	}

	// Соус встал в день готовки впрок: в плане он один, паста ждёт его заготовки.
	day := in
	day.Cooks = []wp.Cook{{ID: "db:7", RecipeID: sauceID, Mode: wp.Ahead, Date: tue, Start: wp.At(10, 0), ReadyBy: wp.At(13, 0), Total: 24, ActiveMin: 70, PersonID: lucia}}
	k := in.Slots[0].Key
	for i := range 6 {
		pk := wp.BasePack{ID: uint(700 + i), RecipeID: sauceID, Halves: 4, Place: wp.Freezer, BestBefore: mon + 90, CookID: "db:7",
			CookedOn: tue, ReadyOn: tue, ReadyAt: wp.At(13, 0)}
		if i < 2 {
			pk.HeldFor, pk.HeldBy = &k, pastaID
		}
		day.BasePacks = append(day.BasePacks, pk)
	}
	for name, got := range map[string]wp.Plan{"rebase": wp.Rebase(p, day), "replan": wp.Replan(p, day)} {
		mustValid(t, day, got)
		s, c := only(t, got, sauceID), only(t, got, pastaID)
		if s.ID != "db:7" || !s.Fixed || c.Base == nil || c.Base.PrepCookID != "db:7" || c.ActiveMin != 15 {
			t.Errorf("%s: sauce %s, pasta %+v", name, s.ID, c.Base)
		}
	}
	after := wp.Rebase(p, day)

	// Соус из дня убрали: паста снова целиком, и её минуты — в предупреждении.
	gone := in
	gone.PrepDays = slices.Clone(in.PrepDays)
	gone.PrepDays[0].NoBase = []uint{sauceID}
	got := wp.Rebase(after, gone)
	mustValid(t, gone, got)
	if c := only(t, got, pastaID); c.Base != nil || c.ActiveMin != 100 || cooksOf(got, sauceID) != 0 {
		t.Errorf("after the prep is cancelled: %+v", got.Cooks)
	}
	if !slices.ContainsFunc(got.Warnings, func(r wp.Reason) bool { return r.Code == wp.WarnOverBudget }) {
		t.Error("no over_budget warning")
	}
	if again := wp.Rebase(got, gone); !bytes.Equal(jsonOf(t, got), jsonOf(t, again)) {
		t.Error("the second rebase changes the plan")
	}

	// Флаг пачки сняли: паста целиком, соуса, которого нет в днях, не будет.
	off := in
	off.PrepLink = false
	if got := wp.Rebase(p, off); cooksOf(got, sauceID) != 0 || only(t, got, pastaID).Base != nil {
		t.Errorf("without the flag: %+v", got.Cooks)
	}
}

// ned — «Нед» из 03-тестов: завтраки, обеды и ужины на двоих, 5 завтраков (3 — с вафельницей, которой нет), 8 блюд на
// 15–55 минут, Паста и Соус, готовка впрок во вторник на 180 минут.
func ned(seed uint64, budget int) wp.Input {
	in := week()
	in.Slots, in.Stock, in.History, in.Recipes = nil, nil, nil, nil
	for d := mon; d <= sun; d++ {
		for _, m := range []struct {
			r    uint
			h    int
			typ  uint
			meal wp.Meal
		}{{rBreakfast, 8, tBreakfast, wp.Breakfast}, {rLunch, 13, tMain, wp.Lunch}, {rDinner, 19, tMain, wp.Dinner}} {
			in.Slots = append(in.Slots, wp.Slot{Key: key(m.r, d, m.h, 0), Servings: 4, DishTypes: []uint{m.typ}, Meal: m.meal, Feed: wp.FeedCook, CookID: lucia})
		}
	}
	for i := range uint(5) {
		in.Recipes = append(in.Recipes, wp.Recipe{ID: 910 + i, DishTypeID: tBreakfast, Active: true, ActiveMin: intp(5 + 5*int(i%2)), NoWare: i >= 2})
	}
	for i := range uint(8) {
		in.Recipes = append(in.Recipes, wp.Recipe{ID: 920 + i, DishTypeID: tMain, Active: true, ActiveMin: intp([]int{15, 20, 25, 30, 35, 40, 50, 55}[i]),
			KeepsDays: []int{0, 1, 3}[i%3], FridgeDays: []int{0, 1, 3}[i%3], FreezerOK: i%2 == 0, FreezerMonths: 3})
	}
	in.Recipes = append(in.Recipes, pasta(), sauce())
	in.PrepLink, in.Rules.NoFreshRule, in.Rules.BudgetMin, in.Seed = true, true, budget, seed
	in.PrepDays = []wp.PrepDay{{Date: tue, Start: wp.At(10, 0), DurationMin: 180, PersonID: lucia, Working: true}}
	return in
}

// P14-AC1: при 30 минутах из заготовок и впрок не меньше, чем при 90.
func TestBasePlanBudget(t *testing.T) {
	ready := func(p wp.Plan) (n int) {
		for _, s := range p.Slots {
			if s.Source.Kind == wp.SourcePack {
				n++
			}
		}
		for _, c := range p.Cooks {
			if c.Slot == nil || c.Base != nil {
				n++
			}
		}
		return n
	}
	for seed := range uint64(20) {
		var got [2]int
		for i, budget := range []int{30, 90} {
			in := ned(seed, budget)
			in.BasePacks = saucePacks(6, mon+100)
			got[i] = ready(buildOK(t, in))
		}
		if got[0] < got[1] {
			t.Errorf("seed %d: %d ready at 30 min, %d at 90", seed, got[0], got[1])
		}
	}
}

// P14-AC2: запаса хватает — ни один обычный день не дольше бюджета. P14-AC3: fresh_dinners план не меняет. P14-AC5:
// вафель без вафельницы нет. P14-AC6: один вход — один план, порядок рецептов не важен.
func TestBasePlanWeek(t *testing.T) {
	rnd := rand.New(rand.NewPCG(7, 7))
	for seed := range uint64(20) {
		in := ned(seed, 60)
		in.BasePacks = saucePacks(6, mon+100)
		for i := range uint(10) { // 20 готовых порций
			in.Stock = append(in.Stock, wp.Pack{ID: 1 + i, RecipeID: 920 + 2*(i%4), DishTypeID: tMain, Halves: 4, Place: wp.Freezer, BestBefore: mon + 60, CookedOn: mon - 3})
		}
		p := buildOK(t, in)
		for _, m := range p.Minutes {
			if m.CookMin > 60 {
				t.Errorf("seed %d: %s takes %d min", seed, m.Date, m.CookMin)
			}
		}
		for _, c := range p.Cooks {
			if c.RecipeID >= 912 && c.RecipeID < 915 {
				t.Errorf("seed %d: waffles without a waffle maker", seed)
			}
		}
		want := jsonOf(t, p)
		if got := jsonOf(t, wp.Build(reordered(in, rnd))); !bytes.Equal(got, want) {
			t.Errorf("seed %d: another order, another plan", seed)
		}
		for _, n := range []int{0, 4, 7} {
			x := in
			x.Rules.FreshDinners = n
			if got := jsonOf(t, wp.Build(x)); !bytes.Equal(got, want) {
				t.Errorf("seed %d: fresh_dinners %d changes the plan", seed, n)
			}
		}
	}
}

// reordered — тот же вход в другом порядке. Виды блюд места остаются: первый из них — основной, порядок там значит.
func reordered(in wp.Input, rnd *rand.Rand) wp.Input {
	out := shuffled(in, rnd)
	out.BasePacks = slices.Clone(in.BasePacks)
	rnd.Shuffle(len(out.BasePacks), func(i, j int) { out.BasePacks[i], out.BasePacks[j] = out.BasePacks[j], out.BasePacks[i] })
	for i := range out.Slots {
		for _, s := range in.Slots {
			if s.Key == out.Slots[i].Key {
				out.Slots[i].DishTypes = s.DishTypes
			}
		}
	}
	return out
}

// randomBases — случайная неделя дома пачки, где часть рецептов — основы и блюда из них.
func randomBases(rnd *rand.Rand) wp.Input {
	in := randomWeek(rnd)
	in.PrepLink, in.Rules.NoFreshRule = true, true
	in.Rules.BudgetMin = 15 + rnd.IntN(50)
	for i := range in.Recipes {
		in.Recipes[i].KeepsDays = []int{0, 1, 3}[rnd.IntN(3)]
		in.Recipes[i].NoWare = rnd.IntN(6) == 0
	}
	for id := uint(601); id <= 602; id++ {
		r := sauce()
		r.ID, r.BatchPack, r.BatchLeast = id, wp.Halves(2+rnd.IntN(4)), wp.Halves(rnd.IntN(3)*4)
		r.BatchPacks = max(1, int(r.BatchHalves/r.BatchPack))
		r.NoWare, r.Active, r.KidOK = rnd.IntN(5) == 0, rnd.IntN(8) != 0, rnd.IntN(2) == 0
		in.Recipes = append(in.Recipes, r)
		for j := uint(0); j < uint(1+rnd.IntN(2)); j++ {
			d := pasta()
			d.ID, d.BaseRecipe, d.BasePer, d.KidOK = 10*id+j, id, wp.Halves(1+rnd.IntN(3)), rnd.IntN(2) == 0
			d.NoWare, d.BaseWareOK, d.Rating = rnd.IntN(3) == 0, rnd.IntN(4) != 0, float64(rnd.IntN(2)*4)
			d.KeepsDays = []int{0, 1, 3}[rnd.IntN(3)]
			d.FridgeDays = d.KeepsDays
			if rnd.IntN(2) == 0 {
				d.Products = append(d.Products, "фарш")
				d.BaseReplaces = append(d.BaseReplaces, "фарш")
			}
			if !in.Recipes[len(in.Recipes)-1].Active && rnd.IntN(2) == 0 {
				d.BaseRecipe = 0
			}
			in.Recipes = append(in.Recipes, d)
		}
		for range rnd.IntN(8) {
			pk := wp.BasePack{ID: uint(1000 + len(in.BasePacks)), RecipeID: id, Halves: wp.Halves(1 + rnd.IntN(5)), Place: wp.Freezer,
				BestBefore: mon + wp.Date(rnd.IntN(40)-3), BeforeSalt: rnd.IntN(2) == 0}
			if rnd.IntN(4) == 0 {
				pk.Place = wp.Fridge
			}
			in.BasePacks = append(in.BasePacks, pk)
		}
	}
	if rnd.IntN(2) == 0 {
		in.FreezerRoom = intp(rnd.IntN(8))
	}
	return in
}

// diffPlans — чем отличаются готовки, места и минуты двух планов.
func diffPlans(a, b wp.Plan) string {
	lines := func(p wp.Plan) (out []string) {
		for _, x := range p.Cooks {
			j, _ := json.Marshal(x)
			out = append(out, string(j))
		}
		for _, x := range p.Slots {
			j, _ := json.Marshal(x)
			out = append(out, string(j))
		}
		for _, x := range p.Minutes {
			j, _ := json.Marshal(x)
			out = append(out, string(j))
		}
		for _, x := range p.Warnings {
			j, _ := json.Marshal(x)
			out = append(out, string(j))
		}
		return out
	}
	var sb strings.Builder
	x, y := lines(a), lines(b)
	for _, l := range x {
		if !slices.Contains(y, l) {
			sb.WriteString("- " + l + "\n")
		}
	}
	for _, l := range y {
		if !slices.Contains(x, l) {
			sb.WriteString("+ " + l + "\n")
		}
	}
	return sb.String()
}

// checkBases — правила, которые держатся в любом плане.
func checkBases(t *testing.T, name string, in wp.Input, p wp.Plan) {
	t.Helper()
	if err := wp.Validate(in, p); err != nil {
		t.Errorf("%s: %v", name, err)
	}
	rec := map[uint]wp.Recipe{}
	for _, r := range in.Recipes {
		rec[r.ID] = r
	}
	slots := map[wp.SlotKey]wp.Slot{}
	for _, s := range in.Slots {
		slots[s.Key] = s
	}
	now := in.Now
	future := func(k wp.SlotKey) bool {
		return k.Date.Time().Add(time.Duration(k.Time) * time.Minute).After(now)
	}
	have, promised := map[uint]wp.Halves{}, map[uint]wp.Halves{}
	for _, b := range in.BasePacks {
		have[b.RecipeID] += b.Halves
	}
	wanted := map[string]bool{}
	for _, c := range p.Cooks {
		if c.Base == nil {
			continue
		}
		r := rec[c.RecipeID]
		if c.ActiveMin != r.BaseMin || c.Base.RecipeID != r.BaseRecipe || c.Base.Halves < (c.Total*r.BasePer+1)/2 {
			t.Errorf("%s: %s: %+v min %d total %d", name, c.ID, c.Base, c.ActiveMin, c.Total)
		}
		promised[c.Base.RecipeID] += c.Base.Halves
		wanted[c.Base.PrepCookID] = true
	}
	for _, c := range p.Cooks {
		r := rec[c.RecipeID]
		if r.IsBase && c.Slot == nil && !c.Fixed {
			for _, k := range c.Packs {
				have[c.RecipeID] += k.Halves
			}
			if !wanted[c.ID] {
				t.Errorf("%s: base %s is cooked for nobody", name, c.ID)
			}
		}
		if c.Slot != nil && r.NoWare && r.BaseRecipe != 0 && c.Base == nil && !c.Fixed && future(*c.Slot) {
			if s := slots[*c.Slot]; s.Pin != r.ID && s.Prefer != r.ID {
				t.Errorf("%s: %s: recipe %d has neither ware nor a base", name, c.ID, r.ID)
			}
		}
	}
	for id, n := range promised {
		if n > have[id] {
			t.Errorf("%s: base %d: %d promised of %d", name, id, n, have[id])
		}
	}
	// Пересчёт после сверки на тех же данных ничего не меняет: план и раздача заготовок согласны.
	if a, b := jsonOf(t, p), jsonOf(t, wp.Rebase(p, in)); !bytes.Equal(a, b) {
		t.Errorf("%s: rebase changes the plan\n%s", name, diffPlans(p, wp.Rebase(p, in)))
	}
}

// Случайные недели и правки: BASE_SEEDS — сколько недель (по умолчанию немного).
func TestBasePlanRandomWalk(t *testing.T) {
	n := 150
	if v, err := strconv.Atoi(os.Getenv("BASE_SEEDS")); err == nil {
		n = v
	}
	withBase, cooked := 0, 0
	for i := range n {
		rnd := rand.New(rand.NewPCG(1224, uint64(i)))
		in := randomBases(rnd)
		p := wp.Build(in)
		name := fmt.Sprintf("week %d", i)
		checkBases(t, name, in, p)
		if got := jsonOf(t, wp.Build(reordered(in, rnd))); !bytes.Equal(got, jsonOf(t, p)) {
			t.Errorf("%s: another order, another plan\n%s", name, diffPlans(p, wp.Build(reordered(in, rnd))))
		}
		for step := range 4 {
			if len(in.Slots) == 0 {
				break
			}
			in.Slots, in.BasePacks = slices.Clone(in.Slots), slices.Clone(in.BasePacks)
			j := rnd.IntN(len(in.Slots))
			k := in.Slots[j].Key
			switch rnd.IntN(4) {
			case 0: // замена
				in.Slots[j].Pin = in.Recipes[rnd.IntN(len(in.Recipes))].ID
			case 1: // сняли закрепление
				in.Slots[j].Pin = 0
			case 2: // заготовки ушли из запаса
				in.BasePacks = in.BasePacks[:rnd.IntN(len(in.BasePacks)+1)]
			case 3: // соус положили
				in.BasePacks = append(in.BasePacks, wp.BasePack{ID: uint(2000 + 10*i + step), RecipeID: 601, Halves: 4, Place: wp.Freezer, BestBefore: mon + 30})
			}
			p = wp.Replan(p, in, k)
			// Готовка вне пересборки остаётся как есть и без посуды: проверяем остальное.
			relaxed := in
			relaxed.Recipes = slices.Clone(in.Recipes)
			for x := range relaxed.Recipes {
				relaxed.Recipes[x].NoWare = false
			}
			checkBases(t, fmt.Sprintf("%s step %d", name, step), relaxed, p)
		}
		for _, c := range p.Cooks {
			if c.Base != nil {
				withBase++
				if c.Base.PrepCookID != "" {
					cooked++
				}
			}
		}
	}
	if n >= 100 && (withBase < n/10 || cooked < n/50) {
		t.Errorf("the walk checks little: %d dishes from bases, %d of them cooked ahead", withBase, cooked)
	}
}

// Планы домов с основами: случайная правка подбора не меняет их незаметно. Файл — testdata/bases_hashes.txt, снят
// вместе с B10 (UPDATE_BASES=1 пишет заново).
func TestBasePlanHashes(t *testing.T) {
	const file = "testdata/bases_hashes.txt"
	var got []string
	for i := range 20 {
		in := ned(uint64(i), 30+10*(i%4))
		in.BasePacks = saucePacks(i%5, mon+wp.Date(4+i))
		b, _ := json.Marshal(wp.Build(in))
		got = append(got, fmt.Sprintf("%x", sha256.Sum256(b)))
	}
	if os.Getenv("UPDATE_BASES") == "1" {
		if err := os.WriteFile(file, []byte(strings.Join(got, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(strings.Fields(string(raw)), got) {
		t.Error("plans with bases changed")
	}
}
