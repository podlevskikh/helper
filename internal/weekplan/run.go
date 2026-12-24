package weekplan

import "slices"

// Блюдо на несколько дней «как у родителей» (NEW-09, П-6). Только с флагом пачки: обед взрослых, чей рецепт держит
// вкус 3 дня (keeps_days ≥ 3) и лежит в холодильнике, кормит тот же обед следующих дней — до 3 дней подряд
// (H7: готовка кормит не больше 3 еды). Готовим ровно на эти дни: порции дней 2 и 3 — части готовки (холодильник).
// Штрафа повтора внутри этих дней нет — их не подбирают заново. Вторые блюда тех же обедов подбираются как обычно,
// штраф повтора разводит их по разным рецептам.

const (
	// ReasonLeftoverDay — день блюда на несколько дней {cook_id, day, of}: «2-й день из 3».
	ReasonLeftoverDay = "leftover_day"
	// runDays — дней подряд у блюда на несколько дней (П-6).
	runDays = 3
	// ReasonPotRest — кастрюля по рецепту больше серии: остаток — заготовки в морозилку {packs} (NEW-09, NEW-04).
	ReasonPotRest = "pot_rest"
)

// extendRun — готовка c обеда s кормит тот же обед следующих дней, пока он свободен и принимает блюдо.
func (b *builder) extendRun(s *slotState, c *Cook) {
	r := b.recipes[c.RecipeID]
	if !b.in.PrepLink || s.ForKid || s.Meal != Lunch || r.KeepsDays < runDays || r.Audience == Child || r.NoWare && c.Base == nil || r.IsBase {
		return
	}
	var run []*slotState
	for d := 1; d < runDays && d <= portionWindow(r, false); d++ {
		t := b.sameMeal(s, s.Key.Date+Date(d))
		if t == nil || t.locked || t.out.Source.Kind != "" || t.Feed != FeedCook || t.ForKid || t.Prefer != 0 && t.Prefer != r.ID ||
			!slices.Contains(t.DishTypes, r.DishTypeID) || mealsFed(c, t.Key) > 3 ||
			!b.keepsBase(c, Part{Slot: t.Key, Halves: t.Servings, Place: Fridge}) {
			break
		}
		run = append(run, t)
		c.Parts = append(c.Parts, Part{Slot: t.Key, Halves: t.Servings, Place: Fridge})
	}
	if len(run) == 0 {
		return
	}
	for _, t := range run { // «2-й день из 3» (leftover_day) ставят метки плана (CR-12)
		b.set(t, Source{Kind: SourcePart, CookID: c.ID, Place: Fridge}, c.RecipeID)
	}
}

// joinShownRun — блюдо «уже в дне» (Shown, не правка человека) на несколько дней стоит и в том же обеде накануне:
// это одна кастрюля, а не новая готовка каждый день (CR-16: готовка впрок не состоялась, её суп вернулся в обеды —
// одна готовка супа на несколько обедов, а не три). Слот становится частью готовки первого дня, пока серия не
// длиннее П-6 и порция в окне П-1. Только с флагом пачки.
func (b *builder) joinShownRun(s *slotState, why Reason) bool {
	r := b.recipes[s.Pin]
	if !b.in.PrepLink || !s.Shown || s.ForKid || s.Meal != Lunch || s.Feed != FeedCook || r.KeepsDays < runDays || r.Audience == Child {
		return false
	}
	t := b.sameMeal(s, s.Key.Date-1)
	if t == nil || !t.Shown || t.Pin != s.Pin || t.out.Source.CookID == "" {
		return false
	}
	c := b.cooks[t.out.Source.CookID]
	if c == nil || !b.pinned[c.ID] || c.Slot == nil || c.RecipeID != s.Pin || mealsFed(c, s.Key) > runDays ||
		int(s.Key.Date-c.Slot.Date) > portionWindow(r, false) {
		return false
	}
	c.Parts = append(c.Parts, Part{Slot: s.Key, Halves: s.Servings, Place: Fridge})
	b.set(s, Source{Kind: SourcePart, CookID: c.ID, Place: Fridge}, c.RecipeID, why)
	s.locked, s.out.Fixed = true, true
	return true
}

// sameMeal — слот того же распорядка и места в еде в день d.
func (b *builder) sameMeal(s *slotState, d Date) *slotState {
	for _, t := range b.slots {
		if t.Key.Date == d && t.Key.RoutineID == s.Key.RoutineID && t.Key.Position == s.Key.Position {
			return t
		}
	}
	return nil
}

// stepPotRest — блюдо на несколько дней готовят на свою серию; если по рецепту выходит больше (Recipe.Yield), остаток
// целыми порциями одной еды серии уходит заготовками в морозилку — пока П-3 даёт каждой место за 4 недели
// (freezerRoom). Остаток меньше еды или без места — готовим ровно на серию. Только с флагом пачки.
func (b *builder) stepPotRest() {
	planned := map[uint]int{} // взрослых заготовок рецепта уже в плане
	cooks := b.sortedCooks()
	for _, c := range cooks {
		for _, pk := range c.Packs {
			if !pk.BeforeSalt {
				planned[c.RecipeID]++
			}
		}
	}
	for _, c := range cooks {
		r := b.recipes[c.RecipeID]
		if c.Fixed || b.keep[c.ID] || c.Base != nil || r.IsBase || r.Yield <= 0 || r.KeepsDays < prepKeepsDays || !r.FreezerOK || r.Audience == Child ||
			r.Component != "" {
			continue
		}
		var days []Date
		meal, total := Halves(0), Halves(0)
		for _, part := range c.Parts {
			total += part.Halves
			if s := b.byKey[part.Slot]; s == nil || s.ForKid {
				continue
			}
			if !slices.Contains(days, part.Slot.Date) {
				days = append(days, part.Slot.Date)
			}
			if meal == 0 || part.Halves < meal {
				meal = part.Halves
			}
		}
		for _, pk := range c.Packs {
			total += pk.Halves
		}
		if len(days) < 2 || meal <= 0 || r.Yield-total < meal {
			continue
		}
		m := r.FreezerMonths
		if m <= 0 {
			m = 1
		}
		added := 0
		for n := min(int((r.Yield-total)/meal), b.freezerLeft()); added < n && freezerRoom(b.in, b.usedPacks(), r, false, planned[r.ID]+1); added++ {
			if !b.addPack(c, NewPack{Halves: meal, Place: Freezer, BestBefore: c.Date.AddMonths(m)}) {
				break
			}
			planned[r.ID]++
		}
		if added > 0 {
			c.Reasons = append(c.Reasons, Reason{Code: ReasonPotRest, Params: map[string]any{"packs": added}})
		}
	}
}
