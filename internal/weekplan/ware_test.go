package weekplan_test

import (
	"math/rand/v2"
	"testing"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

func wareReason(rs []wp.Reason) *wp.Reason {
	for i := range rs {
		if rs[i].Code == wp.ReasonNoKitchenMatch {
			return &rs[i]
		}
	}
	return nil
}

// Посуда и техника (Р11): рецепт без посуды сам не встаёт никуда — ни в еду, ни впрок, ни вдвое, ни гарниром.
func TestWare_NeverPicked(t *testing.T) {
	for _, link := range []bool{false, true} {
		for seed := uint64(1); seed <= 20; seed++ {
			in := week()
			in.PrepLink, in.Seed = link, seed
			for i := range in.Recipes {
				in.Recipes[i].NoWare = i%2 == 1
			}
			no := map[uint]bool{}
			for _, r := range in.Recipes {
				no[r.ID] = r.NoWare
			}
			p := wp.Build(in)
			mustValid(t, in, p)
			for _, s := range p.Slots {
				if no[s.RecipeID] && s.Source.Kind != wp.SourcePack && !s.Fixed {
					t.Fatalf("link %v seed %d: slot %s got recipe %d without ware", link, seed, s.Key, s.RecipeID)
				}
			}
			for _, c := range p.Cooks {
				if no[c.RecipeID] && !c.Fixed {
					t.Fatalf("link %v seed %d: cook %s of recipe %d without ware", link, seed, c.ID, c.RecipeID)
				}
			}
			if string(jsonOf(t, p)) != string(jsonOf(t, wp.Build(shuffled(in, rand.New(rand.NewPCG(seed, 1)))))) {
				t.Fatalf("link %v seed %d: order of recipes changes the plan", link, seed)
			}
		}
	}
}

// Пустое место: no_kitchen_match с основным типом и числом скрытых — рядом с no_source, и у детской части пустой еды.
// Рецептов нет и без фильтра — обычная причина.
func TestWare_EmptySlotReason(t *testing.T) {
	in := week()
	for i := range in.Recipes {
		in.Recipes[i].NoWare = true
	}
	p := wp.Build(in)
	mustValid(t, in, p)
	main := map[wp.SlotKey]wp.Slot{}
	for _, s := range in.Slots {
		main[s.Key] = s
	}
	cook, kid := 0, 0
	for _, s := range p.Slots {
		r := wareReason(s.Reasons)
		if s.Source.Kind != wp.SourceNone || s.Fixed {
			if r != nil {
				t.Errorf("%s is fed and still has the reason", s.Key)
			}
			continue
		}
		if !hasReason(s.Reasons, wp.ReasonNoSource) {
			t.Errorf("%s: no_source lost for the old app", s.Key)
		}
		switch main[s.Key].Feed {
		case wp.FeedCook:
			cook++
			if r == nil || r.Params["dish_type_id"] != main[s.Key].DishTypes[0] || r.Params["hidden"].(int) < 1 {
				t.Errorf("%s: %+v", s.Key, s.Reasons)
			}
		case wp.FeedFromMeal:
			kid++
			if r == nil {
				t.Errorf("kid part %s: %+v", s.Key, s.Reasons)
			}
		}
	}
	if cook == 0 || kid == 0 {
		t.Fatalf("nothing checked: cook %d kid %d", cook, kid)
	}
	in.Recipes = nil
	for _, s := range wp.Build(in).Slots {
		if wareReason(s.Reasons) != nil {
			t.Errorf("%s: the reason without hidden recipes", s.Key)
		}
	}
}

// Решённое не трогаем: закреплённое остаётся; показанное в дне (Prefer, дома пачки) остаётся, но на другие дни не едет.
func TestWare_KeepsDecided(t *testing.T) {
	in := week()
	var k wp.SlotKey
	at := 0
	for i, s := range in.Slots {
		if s.Feed == wp.FeedCook && !s.ForKid && s.Meal == wp.Lunch && s.Key.Date > mon+1 {
			k, at = s.Key, i
			break
		}
	}
	if at == 0 {
		t.Skip("no free lunch in the reference week")
	}
	var id uint
	for i, r := range in.Recipes {
		if r.Audience != wp.Child && r.Active && containsType(in.Slots[at].DishTypes, r.DishTypeID) {
			in.Recipes[i].NoWare, in.Recipes[i].KeepsDays, in.Recipes[i].FridgeDays, in.Recipes[i].ActiveMin = true, 3, 3, intp(5)
			id = r.ID
			break
		}
	}
	if id == 0 {
		t.Fatal("no recipe for the lunch")
	}
	in.Slots[at].Pin = id
	p := wp.Build(in)
	mustValid(t, in, p)
	if got := slotOf(t, p, k); got.RecipeID != id {
		t.Errorf("pinned dish changed: %+v", got)
	}
	in.Slots[at].Pin, in.Slots[at].Prefer, in.PrepLink = 0, id, true
	in.Rules.BudgetMin = 1000
	p = wp.Build(in)
	mustValid(t, in, p)
	if got := slotOf(t, p, k); got.RecipeID != id {
		t.Errorf("dish of the day changed: %+v", got)
	}
	for _, c := range p.Cooks {
		if c.RecipeID == id && (len(c.Parts) > 1 || len(c.Packs) > 0) {
			t.Errorf("dish without ware is cooked for other meals: %+v", c)
		}
	}
}

func containsType(l []uint, v uint) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}
