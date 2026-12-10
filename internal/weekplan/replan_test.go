package weekplan_test

import (
	"bytes"
	"encoding/json"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

func pin(in wp.Input, k wp.SlotKey, recipe uint) wp.Input {
	out := in
	out.Slots = append([]wp.Slot(nil), in.Slots...)
	for i := range out.Slots {
		if out.Slots[i].Key == k {
			out.Slots[i].Pin = recipe
		}
	}
	return out
}

// outside — слоты и готовки prev вне компоненты должны перейти в next без изменений.
func assertOutsideUnchanged(t *testing.T, prev, next wp.Plan, comp map[wp.SlotKey]bool) {
	t.Helper()
	got := map[wp.SlotKey]wp.SlotPlan{}
	for _, s := range next.Slots {
		got[s.Key] = s
	}
	for _, s := range prev.Slots {
		if !comp[s.Key] && !reflect.DeepEqual(got[s.Key], s) {
			t.Errorf("slot %s outside the component changed:\nwas %+v\nnow %+v", s.Key, s, got[s.Key])
		}
	}
	cooks := map[string]wp.Cook{}
	for _, c := range next.Cooks {
		cooks[c.ID] = c
	}
	for _, c := range prev.Cooks {
		inside := false
		for _, p := range c.Parts {
			inside = inside || comp[p.Slot]
		}
		if !inside && !reflect.DeepEqual(cooks[c.ID], c) {
			t.Errorf("cook %s outside the component changed", c.ID)
		}
	}
}

// WP-26: «Заменить» ужин среды — пересобираются только ужин и детская часть от него; остальное как было.
func TestReplan_SwapTouchesOnlyItsComponent(t *testing.T) {
	in := week()
	prev := wp.Build(in)
	k := key(rDinner, mon+2, 18, 30)
	comp := wp.Component(prev, k)
	if !comp[key(rKidDinner, mon+2, 17, 30)] || len(comp) != 2 {
		t.Fatalf("component of wednesday dinner: %v", comp)
	}
	old := slotOf(t, prev, k).RecipeID
	to := uint(210)
	if old == to {
		to = 209
	}
	next := wp.Replan(prev, pin(in, k, to), k)
	mustValid(t, pin(in, k, to), next)
	if s := slotOf(t, next, k); s.RecipeID != to || !s.Fixed || s.Source.Kind != wp.SourceCook {
		t.Fatalf("swapped dinner: %+v", s)
	}
	if kid := slotOf(t, next, key(rKidDinner, mon+2, 17, 30)); kid.RecipeID != to || kid.Source.Place != wp.Now {
		t.Errorf("kid dinner follows the family dinner: %+v", kid)
	}
	assertOutsideUnchanged(t, prev, next, comp)
}

// Замена в детском обеде из дня заготовки пересобирает всю готовку дня заготовки с её частями — и только её.
func TestReplan_PrepCookComponent(t *testing.T) {
	in := week()
	prev := wp.Build(in)
	k := key(rKidLunch, mon+2, 11, 30) // ср и пт — одна готовка понедельника
	comp := wp.Component(prev, k)
	if len(comp) < 2 {
		t.Fatalf("prep part component: %v", comp)
	}
	next := wp.Replan(prev, pin(in, k, 202), k)
	mustValid(t, pin(in, k, 202), next)
	assertOutsideUnchanged(t, prev, next, comp)
}

// Replan без правки возвращает тот же план, и он детерминирован.
func TestReplan_NoChangeKeepsPlan(t *testing.T) {
	in := week()
	prev := wp.Build(in)
	k := key(rLunch, mon+1, 13, 0)
	a, b := wp.Replan(prev, in, k), wp.Replan(prev, in, k)
	if !bytes.Equal(jsonOf(t, a), jsonOf(t, b)) {
		t.Fatal("replan is not deterministic")
	}
	mustValid(t, in, a)
	assertOutsideUnchanged(t, prev, a, wp.Component(prev, k))
}

// «Заменить» посреди недели: прошедшие с прошлой сборки еды становятся зафиксированными, план проходит H1–H9.
func TestReplan_MidWeek(t *testing.T) {
	in := week()
	prev := wp.Build(in)
	in.Now = time.Date(2026, time.December, 15, 20, 0, 0, 0, time.UTC) // вторник вечером
	k := key(rDinner, mon+4, 18, 30)
	edited := pin(in, k, 210)
	next := wp.Replan(prev, edited, k)
	mustValid(t, edited, next)
	if s := slotOf(t, next, key(rLunch, mon, 13, 0)); !s.Fixed {
		t.Errorf("monday lunch is past but not fixed: %+v", s)
	}
}

// Приготовленное берётся из входа, а не из прошлого плана: «Вышло меньше» не теряется при пересборке.
func TestReplan_FixedCookFromInput(t *testing.T) {
	in := week()
	prev := wp.Build(in)
	k := key(rDinner, mon, 18, 30)
	cooked := cookOf(t, prev, slotOf(t, prev, k).Source.CookID)
	cooked.Total = 3 // вышло меньше
	cooked.Fixed = true
	in.Cooks = []wp.Cook{cooked}
	// Утверждённый план резервирует пакеты под свои еды (задача 09).
	for i := range in.Stock {
		for _, sp := range prev.Slots {
			if sp.Source.Kind == wp.SourcePack && sp.Source.PackID == in.Stock[i].ID {
				k := sp.Key
				in.Stock[i].ReservedFor = &k
			}
		}
	}
	in.Now = time.Date(2026, time.December, 14, 20, 0, 0, 0, time.UTC)
	edit := key(rDinner, mon+4, 18, 30)
	edited := pin(in, edit, 210)
	next := wp.Replan(prev, edited, edit)
	mustValid(t, edited, next)
	if got := cookOf(t, next, cooked.ID); got.Total != 3 || !got.Fixed {
		t.Errorf("fixed cook from input lost: %+v", got)
	}
}

// Свойство WP-26 на случайных неделях: правка любого слота не трогает чужие компоненты и не ломает H1–H9.
func TestReplan_RandomWeeks(t *testing.T) {
	rnd := rand.New(rand.NewPCG(26, 12))
	for i := 0; i < 300; i++ {
		in := randomWeek(rnd)
		if len(in.Slots) == 0 || len(in.Recipes) == 0 {
			continue
		}
		prev := wp.Build(in)
		k := in.Slots[rnd.IntN(len(in.Slots))].Key
		edited := pin(in, k, in.Recipes[rnd.IntN(len(in.Recipes))].ID)
		next := wp.Replan(prev, edited, k)
		if err := wp.Validate(edited, next); err != nil {
			b, _ := json.Marshal(edited)
			t.Fatalf("week %d, slot %s: %v\ninput: %s", i, k, err, b)
		}
		assertOutsideUnchanged(t, prev, next, wp.Component(prev, k))
	}
}
