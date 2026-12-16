package weekplan_test

import (
	"strings"
	"testing"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

// Продукты «дома» (PRD 6.8, F-P3, F-P7, WP-33).

func withProducts(in wp.Input, products map[uint][]string) wp.Input {
	in.Recipes = append([]wp.Recipe(nil), in.Recipes...)
	for i := range in.Recipes {
		if p, ok := products[in.Recipes[i].ID]; ok {
			in.Recipes[i].Products = p
		}
	}
	return in
}

// onHandSlots — слоты с причиной uses_on_hand.
func onHandSlots(p wp.Plan) []wp.SlotPlan {
	var out []wp.SlotPlan
	for _, s := range p.Slots {
		if hasReason(s.Reasons, wp.ReasonUsesOnHand) {
			out = append(out, s)
		}
	}
	return out
}

func reasonOf(rs []wp.Reason, code string) wp.Reason {
	for _, r := range rs {
		if r.Code == code {
			return r
		}
	}
	return wp.Reason{}
}

// cookDate — когда готовится еда слота (продукт тратится в день готовки, а не еды).
func cookDate(t *testing.T, p wp.Plan, s wp.SlotPlan) wp.Date {
	t.Helper()
	return cookOf(t, p, s.Source.CookID).Date
}

// WP-33: шампиньоны «дома» до вт — рецепт с ними ставится не позже вт, причина uses_on_hand {продукт, сколько, до}.
// Пачки хватает на два блюда (разбор 16.12.2026): второе получает половину бонуса, оба — до срока.
func TestBuild_OnHandUsedBeforeUseBy(t *testing.T) {
	in := withProducts(week(), map[uint][]string{206: {"шампиньоны", "лук"}, 210: {"Шампиньоны"}})
	// По кругу оба рецепта встали бы в конец недели: их только что ели.
	in.History = append(in.History, wp.Served{RecipeID: 206, Date: mon - 1}, wp.Served{RecipeID: 210, Date: mon - 1})
	in.OnHand = []wp.OnHand{{Product: "шампиньоны", Amount: 370, Unit: "г", Bought: mon - 3, UseBy: mon + 1}}
	p := wp.Build(in)
	mustValid(t, in, p)
	got := onHandSlots(p)
	if len(got) == 0 || len(got) > 2 {
		t.Fatalf("want one or two slots using the mushrooms, got %d: %+v", len(got), got)
	}
	for _, s := range got {
		if s.RecipeID != 206 && s.RecipeID != 210 {
			t.Fatalf("slot %s: recipe %d does not use the mushrooms", s.Key, s.RecipeID)
		}
		if d := cookDate(t, p, s); d > mon+1 {
			t.Fatalf("mushrooms cooked %s, use by %s", d, mon+1)
		}
	}
	s := got[0]
	r := reasonOf(s.Reasons, wp.ReasonUsesOnHand)
	if r.Params["product"] != "шампиньоны" || r.Params["amount"] != 370.0 || r.Params["unit"] != "г" || r.Params["use_by"] != (mon+1).String() {
		t.Fatalf("reason params: %+v", r.Params)
	}
	if r.Params["hard"] == true {
		t.Fatalf("4-day product is a soft rule: %+v", r.Params)
	}
}

// Ближе «использовать до» — больше бонус: рыба до пн важнее грибов до чт в одном и том же слоте.
func TestBuild_OnHandNearerUseByWins(t *testing.T) {
	in := week()
	in.Slots = []wp.Slot{{Key: key(rDinner, mon, 18, 30), Servings: 4, DishTypes: []uint{tMain}, Meal: wp.Dinner, Feed: wp.FeedCook, CookID: lucia}}
	in.Recipes = []wp.Recipe{
		{ID: 1, DishTypeID: tMain, Active: true, ActiveMin: intp(20), Products: []string{"шампиньоны"}},
		{ID: 2, DishTypeID: tMain, Active: true, ActiveMin: intp(20), Products: []string{"кабачок"}},
	}
	in.History = nil
	in.OnHand = []wp.OnHand{
		{Product: "шампиньоны", Bought: mon - 1, UseBy: mon + 3},
		{Product: "кабачок", Bought: mon - 5, UseBy: mon + 1},
	}
	p := wp.Build(in)
	mustValid(t, in, p)
	if got := p.Slots[0].RecipeID; got != 2 {
		t.Fatalf("want recipe 2 (use by Tue), got %d", got)
	}
}

// Жёстко для продуктов со сроком ≤ 3 дней (рыба, фарш, мясо): рыбу (куплена в вс, до пн) не уносит ни бюджет, ни лимит повторов.
func TestBuild_OnHandHardDeadline(t *testing.T) {
	in := withProducts(week(), map[uint][]string{207: {"треска"}})
	in.Rules.BudgetMin = 40 // 207 — 45 минут: шаг 4 заменил бы её на быстрее
	in.History = append(in.History, wp.Served{RecipeID: 207, Date: mon - 1})
	in.OnHand = []wp.OnHand{{Product: "треска", Amount: 500, Unit: "г", Bought: mon - 1, UseBy: mon}}
	p := wp.Build(in)
	mustValid(t, in, p)
	got := onHandSlots(p)
	if len(got) != 1 || got[0].RecipeID != 207 {
		t.Fatalf("want the cod recipe placed with uses_on_hand, got %+v", got)
	}
	if d := cookDate(t, p, got[0]); d > mon {
		t.Fatalf("cod cooked %s, use by %s", d, mon)
	}
	if r := reasonOf(got[0].Reasons, wp.ReasonUsesOnHand); r.Params["hard"] != true {
		t.Fatalf("1-day product is a hard rule: %+v", r.Params)
	}
}

// Задача 15: мясо и птица хранятся 3 дня — это ещё жёсткий срок (4 дня, как у грибов, — мягкий, см. выше).
func TestBuild_OnHandHardMeat(t *testing.T) {
	if wp.HardShelfDays != 3 {
		t.Fatalf("HardShelfDays = %d: meat and poultry keep 3 days and stay a hard rule", wp.HardShelfDays)
	}
	in := withProducts(week(), map[uint][]string{207: {"говядина"}})
	in.Rules.BudgetMin = 40
	in.History = append(in.History, wp.Served{RecipeID: 207, Date: mon - 1})
	in.OnHand = []wp.OnHand{{Product: "говядина", Amount: 500, Unit: "г", Bought: mon - 1, UseBy: mon + 2}}
	p := wp.Build(in)
	mustValid(t, in, p)
	got := onHandSlots(p)
	if len(got) != 1 || got[0].RecipeID != 207 {
		t.Fatalf("want the beef recipe placed with uses_on_hand, got %+v", got)
	}
	if d := cookDate(t, p, got[0]); d > mon+2 {
		t.Fatalf("beef cooked %s, use by %s", d, mon+2)
	}
	if r := reasonOf(got[0].Reasons, wp.ReasonUsesOnHand); r.Params["hard"] != true {
		t.Fatalf("3-day product is a hard rule: %+v", r.Params)
	}
}

// Просроченное и купленное без срока бонуса не дают; «Использовать на этой неделе» даёт и без записи «дома».
func TestBuild_OnHandExpiredAndUseSoon(t *testing.T) {
	t.Run("expired", func(t *testing.T) {
		in := withProducts(week(), map[uint][]string{206: {"шампиньоны"}})
		in.OnHand = []wp.OnHand{{Product: "шампиньоны", Amount: 370, Unit: "г", Bought: mon - 6, UseBy: mon - 1}}
		if got := onHandSlots(wp.Build(in)); len(got) != 0 {
			t.Fatalf("expired product gives no bonus: %+v", got)
		}
	})
	t.Run("no use-by", func(t *testing.T) {
		in := withProducts(week(), map[uint][]string{206: {"рис"}})
		in.OnHand = []wp.OnHand{{Product: "рис", Amount: 1, Unit: "кг", Bought: mon - 2}}
		if got := onHandSlots(wp.Build(in)); len(got) != 0 {
			t.Fatalf("shelf-stable product gives no bonus: %+v", got)
		}
	})
	t.Run("use this week", func(t *testing.T) {
		in := withProducts(week(), map[uint][]string{206: {"шампиньоны"}})
		// Ели 8 дней назад: без бонуса по кругу встали бы рецепты, которых не было никогда. Слабый бонус (1) не
		// перебивает повтор вчерашнего — разнообразие важнее (разбор 16.12.2026).
		in.History = append(in.History, wp.Served{RecipeID: 206, Date: mon - 8})
		in.OnHand = []wp.OnHand{{Product: "шампиньоны", UseSoon: true}}
		p := wp.Build(in)
		mustValid(t, in, p)
		got := onHandSlots(p)
		if len(got) != 1 || got[0].RecipeID != 206 || got[0].Key.Date < mon || got[0].Key.Date > sun {
			t.Fatalf("want recipe 206 this week for «use this week», got %+v", got)
		}
		if r := reasonOf(got[0].Reasons, wp.ReasonUsesOnHand); r.Params["use_soon"] != true {
			t.Fatalf("reason params: %+v", r.Params)
		}
	})
}

// Без продуктов «дома» план прежний: бонус ничего не трогает.
func TestBuild_OnHandEmptyKeepsPlan(t *testing.T) {
	in := week()
	want := jsonOf(t, wp.Build(in))
	in = withProducts(in, map[uint][]string{206: {"шампиньоны"}, 207: {"треска"}})
	if got := jsonOf(t, wp.Build(in)); string(got) != string(want) {
		t.Fatal("recipe products without anything on hand change the plan")
	}
}

// Validate ловит жёсткий продукт, приготовленный позже «использовать до».
func TestValidate_OnHandDeadline(t *testing.T) {
	in := withProducts(week(), map[uint][]string{207: {"треска"}})
	in.OnHand = []wp.OnHand{{Product: "треска", Bought: mon - 1, UseBy: mon}}
	p := wp.Build(in)
	mustValid(t, in, p)
	for i := range p.Slots {
		for j := range p.Slots[i].Reasons {
			if p.Slots[i].Reasons[j].Code == wp.ReasonUsesOnHand {
				p.Slots[i].Reasons[j].Params["use_by"] = (mon - 1).String()
			}
		}
	}
	if err := wp.Validate(in, p); err == nil || !strings.Contains(err.Error(), "FP3:") {
		t.Fatalf("want FP3 violation, got %v", err)
	}
}
