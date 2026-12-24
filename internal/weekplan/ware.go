package weekplan

import "slices"

// Посуда и техника (Р11, Р23). Рецепт, который в этом доме не приготовить (Recipe.NoWare), план сам не выбирает: его нет
// среди кандидатов. То, что уже решено, не трогаем: закреплённое, блюдо дня, запас, утверждённое. Место осталось
// пустым только из-за посуды — у слота причина no_kitchen_match рядом с no_source: прежнее приложение знает вторую.

// fits — рецепт годится слоту: тип, малышу — не то, что «Не ела», взрослым — не детское, 1–2★ не ставим.
func (b *builder) fits(s *slotState, r Recipe) bool {
	if !slices.Contains(s.DishTypes, r.DishTypeID) {
		return false
	}
	if s.ForKid && (!r.KidOK || b.refused(r.ID, s.Key.Date)) {
		return false // малышу — только «малышу можно» и не то, что «Не ела» (фильтр, а не вес: бонус его не перебьёт)
	}
	return (s.ForKid || r.Audience != Child) && rated(r)
}

// noWare — причина пустого места s, если с посудой блюдо бы нашлось: сколько рецептов скрыто. ok — чего ещё ждёт шаг.
func (b *builder) noWare(s *slotState, ok func(Recipe) bool) []Reason {
	n := 0
	for _, r := range b.hidden {
		if b.fits(s, r) && ok(r) {
			n++
		}
	}
	if n == 0 {
		return nil
	}
	return []Reason{{Code: ReasonNoKitchenMatch, Params: map[string]any{"dish_type_id": s.mainType, "hidden": n}}}
}

// unmetWare — noWare для места, которое кормит день готовки впрок: скрытые рецепты, которые туда годились бы, если
// с посудой дома не годится ни один.
func (b *builder) unmetWare(s *slotState) []Reason {
	ok := func(Recipe) bool { return true }
	if s.Feed == FeedStock {
		if s.prep == nil {
			return nil // готовить негде и некогда: посуда ни при чём
		}
		ok = func(r Recipe) bool { return b.prepCookable(s.prep, s, r) }
	}
	if len(b.candidates(s, ok)) > 0 {
		return nil
	}
	return b.noWare(s, ok)
}

// prepCookable — рецепт можно приготовить в день готовки впрок p для слота s (место, вкус, заготовка ли это).
func (b *builder) prepCookable(p *PrepDay, s *slotState, r Recipe) bool {
	if !b.in.PrepLink {
		return r.MakeAhead && r.FreezerOK
	}
	return b.componentOK(p, r) && b.aheadOK(r, b.placeFrom(p, s, r))
}

// copyWare — детская еда «часть семейной»: семейная пуста из-за посуды — причина та же.
func copyWare(anchor *slotState) []Reason {
	if anchor == nil || anchor.out.Source.Kind != SourceNone {
		return nil
	}
	for _, r := range anchor.out.Reasons {
		if r.Code == ReasonNoKitchenMatch {
			return []Reason{r}
		}
	}
	return nil
}
