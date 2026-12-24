package weekplan

import "sort"

// «Готовим раз — едим дважды» (разбор подбора 16.12.2026): обед взрослых на следующий день — остаток вчерашнего ужина,
// даже если тип блюда ужина не входит в типы обеда.

// leftoverFits — взрослый обед можно накормить готовкой взрослого ужина (тип блюда не важен).
func leftoverFits(s, cookSlot Slot) bool {
	return !s.ForKid && s.Meal == Lunch && !cookSlot.ForKid && cookSlot.Meal == Dinner
}

// stepLeftovers — обед, который готовится отдельно, получает остаток ужина накануне: ужин готовят на больше порций.
// Не трогает закреплённое, приготовленное, обед, который тратит продукт «дома», и обед с детской частью.
func (b *builder) stepLeftovers() {
	var lunches []*slotState
	for _, s := range b.slots {
		if !s.locked && !s.ForKid && s.Meal == Lunch && s.out.Source.Kind == SourceCook {
			lunches = append(lunches, s)
		}
	}
	sort.Slice(lunches, func(i, j int) bool { return lunches[i].Key.less(lunches[j].Key) })
	for _, s := range lunches {
		c := b.cooks[s.out.Source.CookID]
		if c == nil || len(c.Parts) != 1 || b.keep[c.ID] || b.pinned[c.ID] || c.Base != nil || spendsOnHand(s.out.Reasons) {
			continue // обед тратит продукт или основу из запаса — его не заменяем остатком
		}
		e := b.dinnerBefore(s)
		if e == nil {
			continue
		}
		delete(b.cooks, c.ID)
		s.out.Reasons = nil
		e.Parts = append(e.Parts, Part{Slot: s.Key, Halves: s.Servings, Place: Fridge})
		b.set(s, Source{Kind: SourcePart, CookID: e.ID, Place: Fridge}, e.RecipeID,
			Reason{Code: ReasonLeftover, Params: map[string]any{"cook_id": e.ID}})
	}
}

// dinnerBefore — готовка взрослого ужина накануне, которая может дать обед: свежая (не закреплённая и не
// приготовленная), рецепт лежит в холодильнике день и держит вкус до завтра (keeps_days ≥ 1, CR-01: рис, паста и рыба
// на обед не уходят; без метки — нельзя), всего не больше 3 еды (H7).
func (b *builder) dinnerBefore(s *slotState) *Cook {
	var best *Cook
	for _, e := range b.sortedCooks() {
		if e.Slot == nil || e.Date != s.Key.Date-1 || b.keep[e.ID] || b.pinned[e.ID] {
			continue
		}
		own := b.byKey[*e.Slot]
		r := b.recipes[e.RecipeID]
		fridge := min(r.FridgeDays, b.r.FridgeDays)
		if b.in.PrepLink {
			fridge = portionWindow(r, s.ForKid) // окно П-1 (дома пачки)
		}
		if own == nil || !leftoverFits(s.Slot, own.Slot) || r.NoWare || r.IsBase || r.Audience == Child || fridge < 1 || r.KeepsDays < 1 ||
			mealsFed(e, s.Key) > 3 {
			continue
		}
		if !b.keepsBase(e, Part{Slot: s.Key, Halves: s.Servings, Place: Fridge}) {
			continue
		}
		if best == nil || e.Slot.less(*best.Slot) {
			best = e
		}
	}
	return best
}

func spendsOnHand(rs []Reason) bool {
	for _, r := range rs {
		if r.Code == ReasonUsesOnHand {
			return true
		}
	}
	return false
}
