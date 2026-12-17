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
)

// extendRun — готовка c обеда s кормит тот же обед следующих дней, пока он свободен и принимает блюдо.
func (b *builder) extendRun(s *slotState, c *Cook) {
	r := b.recipes[c.RecipeID]
	if !b.in.PrepLink || s.ForKid || s.Meal != Lunch || r.KeepsDays < runDays || r.Audience == Child {
		return
	}
	var run []*slotState
	for d := 1; d < runDays && d <= portionWindow(r, false); d++ {
		t := b.sameMeal(s, s.Key.Date+Date(d))
		if t == nil || t.locked || t.out.Source.Kind != "" || t.Feed != FeedCook || t.ForKid || t.Prefer != 0 ||
			!slices.Contains(t.DishTypes, r.DishTypeID) || mealsFed(c, t.Key) > 3 {
			break
		}
		run = append(run, t)
		c.Parts = append(c.Parts, Part{Slot: t.Key, Halves: t.Servings, Place: Fridge})
	}
	if len(run) == 0 {
		return
	}
	of := len(run) + 1
	s.out.Reasons = append(s.out.Reasons, Reason{Code: ReasonLeftoverDay, Params: map[string]any{"cook_id": c.ID, "day": 1, "of": of}})
	for i, t := range run {
		b.set(t, Source{Kind: SourcePart, CookID: c.ID, Place: Fridge}, c.RecipeID,
			Reason{Code: ReasonLeftoverDay, Params: map[string]any{"cook_id": c.ID, "day": i + 2, "of": of}})
	}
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
