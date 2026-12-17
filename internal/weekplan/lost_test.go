package weekplan_test

import (
	"encoding/json"
	"math/rand/v2"
	"slices"
	"testing"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

// NEW-02 «ничего лишнего» (П-3): NoLostFood — одна проверка для тестов WASTE и стенда; с флагом её же требует Validate,
// а сборка сама чинит нарушение (plan_repaired).

func rules(vs []wp.Violation) []string {
	var out []string
	for _, v := range vs {
		out = append(out, v.Rule)
	}
	return out
}

// stewWeek — дом с флагом, бюджет 40, рагу keeps 3 и морозится: часть уходит в готовку впрок или на два раза.
func stewWeek() wp.Input {
	in := budgetWeek(true, func(id uint) wp.Recipe {
		return wp.Recipe{ID: id, DishTypeID: tMain, Active: true, ActiveMin: intp(30), FreezerOK: true, FridgeDays: 3, KeepsDays: 3}
	})
	in.PrepDays = nil // перебор бюджета — на два раза
	return in
}

func multiPart(t *testing.T, p wp.Plan) int {
	t.Helper()
	for i, c := range p.Cooks {
		if len(c.Parts) > 1 {
			return i
		}
	}
	t.Fatal("no cook with several meals")
	return -1
}

func TestNoLostFood_Rules(t *testing.T) {
	in := stewWeek()
	base := wp.Build(in)
	mustValid(t, in, base)
	if v := wp.NoLostFood(in, base); len(v) != 0 {
		t.Fatalf("clean plan: %v", v)
	}
	clone := func() wp.Plan {
		b, _ := json.Marshal(base)
		var p wp.Plan
		_ = json.Unmarshal(b, &p)
		return p
	}
	for _, c := range []struct {
		name   string
		break_ func(in *wp.Input, p *wp.Plan)
		want   string
	}{
		{"portion without a meal", func(_ *wp.Input, p *wp.Plan) { p.Cooks[0].Total += 2 }, wp.LostPortion},
		{"pack in the fridge", func(_ *wp.Input, p *wp.Plan) {
			p.Cooks[0].Packs = append(p.Cooks[0].Packs, wp.NewPack{Halves: 2, Place: wp.Fridge, BestBefore: mon + 2})
			p.Cooks[0].Total += 2
		}, wp.LostPortion},
		{"keeps 0 cooked for several meals", func(in *wp.Input, p *wp.Plan) {
			id := p.Cooks[multiPart(t, *p)].RecipeID
			for i := range in.Recipes {
				if in.Recipes[i].ID == id {
					in.Recipes[i].KeepsDays = 0
				}
			}
		}, wp.Keeps0Ahead},
		{"pack of a recipe that does not freeze", func(in *wp.Input, p *wp.Plan) {
			for i := range in.Recipes {
				in.Recipes[i].FreezerOK = false
			}
			p.Cooks[0].Packs = append(p.Cooks[0].Packs, wp.NewPack{Halves: 2, Place: wp.Freezer, BestBefore: mon + 60})
			p.Cooks[0].Total += 2
		}, wp.PackNotAllowed},
		{"five packs of one dish: no room in 4 weeks", func(_ *wp.Input, p *wp.Plan) {
			for i := 0; i < 5; i++ {
				p.Cooks[0].Packs = append(p.Cooks[0].Packs, wp.NewPack{Halves: 2, Place: wp.Freezer, BestBefore: mon + 60})
				p.Cooks[0].Total += 2
			}
		}, wp.PackNotAllowed},
		{"fridge part past the window", func(_ *wp.Input, p *wp.Plan) {
			i := multiPart(t, *p)
			for j := range p.Cooks[i].Parts {
				if p.Cooks[i].Parts[j].Place == wp.Fridge {
					p.Cooks[i].Date -= 5
					return
				}
			}
			p.Cooks[i].Parts[1].Place = wp.Fridge
			p.Cooks[i].Date -= 5
		}, wp.FridgeWindow},
	} {
		t.Run(c.name, func(t *testing.T) {
			in2 := in
			in2.Recipes = slices.Clone(in.Recipes)
			p := clone()
			c.break_(&in2, &p)
			got := rules(wp.NoLostFood(in2, p))
			if !slices.Contains(got, c.want) {
				t.Fatalf("violations %v, want %s", got, c.want)
			}
			if err := wp.Validate(in2, p); err == nil {
				t.Fatal("flagged Validate let it through")
			}
		})
	}
}

// WASTE-3: на любой неделе с флагом нет порции без еды, кроме заготовки по П-3.
func TestNoLostFood_RandomFlaggedWeeks(t *testing.T) {
	rnd := rand.New(rand.NewPCG(17, 12))
	for i := 0; i < 300; i++ {
		in := randomWeek(rnd)
		in.PrepLink = true
		for j := range in.Recipes {
			in.Recipes[j].KeepsDays = []int{0, 1, 3}[rnd.IntN(3)]
		}
		p := wp.Build(in)
		if err := wp.Validate(in, p); err != nil {
			b, _ := json.Marshal(in)
			t.Fatalf("week %d: %v\ninput: %s", i, err, b)
		}
		if v := wp.NoLostFood(in, p); len(v) != 0 {
			t.Fatalf("week %d: %v", i, v)
		}
	}
}

// Прошлый план (до флага) готовил рис на два раза: пересборка другой еды чинит его сама и пишет plan_repaired.
func TestNoLostFood_ReplanRepairsOldPlan(t *testing.T) {
	in := stewWeek()
	in.PrepDays = nil
	in.PrepLink = false
	prev := wp.Build(in)
	i := multiPart(t, prev)
	rice := prev.Cooks[i].RecipeID
	in.PrepLink = true
	for j := range in.Recipes {
		if in.Recipes[j].ID == rice {
			in.Recipes[j].KeepsDays = 0
		}
	}
	// Правка в другой еде: компонента риса остаётся замороженной, но нарушает П-3.
	var other wp.SlotKey
	for _, s := range prev.Slots {
		if s.Source.CookID != prev.Cooks[i].ID {
			other = s.Key
			break
		}
	}
	next := wp.Replan(prev, in, other)
	mustValid(t, in, next)
	if v := wp.NoLostFood(in, next); len(v) != 0 {
		t.Fatalf("not repaired: %v", v)
	}
	found := false
	for _, w := range next.Warnings {
		found = found || w.Code == wp.WarnRepaired
	}
	if !found {
		t.Fatalf("no %s warning: %+v", wp.WarnRepaired, next.Warnings)
	}
}
