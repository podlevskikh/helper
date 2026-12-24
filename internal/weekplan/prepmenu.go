package weekplan

import (
	"slices"
	"sort"
)

// Состав готовки впрок из меню (CR-16, PRD «еда без лишнего»). Только с флагом пачки:
//   - окно — от конца готовки впрок до конца дня d+3;
//   - еда на несколько дней — блюда keeps_days ≥ 3 из меню недели переезжают в готовку впрок, их порции остаются в
//     своих едах (холодильник в окне П-1, в тот же день — «сразу»);
//   - не больше prepMaxPositions позиций, минуты — в длительность (H6);
//   - одна заготовка вдвое, если на следующую неделю меньше двух взрослых заготовок и П-3 разрешает;
//   - окно заходит в следующую неделю, а её меню не утверждено — предупреждение approve_for_fridge_food: блюда
//     следующей недели в готовку впрок не попадут, пока меню не утвердят (проекция идёт только из утверждённого плана);
//   - помощница не работает в этот день — задачи ей нет, админ видит prep_day_off (H9, как раньше).
//   - соус, маринад и фарш (Recipe.Component) — только когда их ждёт рецепт меню в окне готовки (Recipe.Needs), никогда
//     вдвое и не в запас сами по себе (componentOK);
//   - сырая рыба и курица (Recipe.RawProtein) — только маринад или морозилка: в холодильник впрок не готовим (aheadOK).

const (
	// prepMaxPositions — позиций в готовке впрок с флагом (models.MaxPrepCooks): решение 16.12 «не больше 6».
	prepMaxPositions = 6
	// prepWindowDays — окно готовки впрок: до конца дня d+3.
	prepWindowDays = 3
	// prepKeepsDays — еда на несколько дней: держит вкус 2–3 дня (keeps_days = 3).
	prepKeepsDays = 3

	ReasonPrepDouble     = "prep_double"             // {packs}: позицию готовят вдвое, лишнее — заготовка в морозилку
	WarnApproveForFridge = "approve_for_fridge_food" // {date, week}: утвердите меню следующей недели — добавим еду на несколько дней
)

// prepMax — позиций в дне готовки впрок.
func (b *builder) prepMax() int {
	if b.in.PrepLink {
		return max(b.r.PrepMaxCooks, prepMaxPositions)
	}
	return b.r.PrepMaxCooks
}

// stepPrepFromMenu — шаг 5б: блюда на несколько дней из меню — в готовку впрок, потом заготовка вдвое.
func (b *builder) stepPrepFromMenu() {
	last := -1
	for i := range b.preps {
		if b.prepUsable(&b.preps[i]) {
			last = i
		}
	}
	for i := range b.preps {
		p := &b.preps[i]
		if !b.prepUsable(p) {
			continue
		}
		for _, c := range b.menuCooksFor(p) {
			b.toPrep(p, c)
		}
		if i == last {
			b.prepDouble(p)
		}
	}
}

// menuCooksFor — готовки в еде, которые можно унести в готовку впрок p: свежие (не закреплённые, не приготовленные),
// рецепт держит вкус 3 дня, все порции взрослые и в окне после конца сессии, место каждой — по окну П-1.
func (b *builder) menuCooksFor(p *PrepDay) []*Cook {
	var out []*Cook
	for _, c := range b.sortedCooks() {
		if c.Slot == nil || b.keep[c.ID] || b.pinned[c.ID] || b.holdsHardOnHand(c) {
			continue
		}
		r := b.recipes[c.RecipeID]
		if r.NoWare || c.Base != nil || r.KeepsDays < prepKeepsDays || r.Audience == Child || !b.componentOK(p, r) {
			continue
		}
		ok := true
		for _, part := range c.Parts {
			s := b.byKey[part.Slot]
			if s == nil || s.ForKid || s.locked || part.Slot.Date < p.Date || part.Slot.Date > p.Date+prepWindowDays ||
				moment(part.Slot.Date, part.Slot.Time) < p.end() || !b.aheadOK(r, b.placeFrom(p, s, r)) || b.placeFrom(p, s, r) == Freezer {
				ok = false
				break
			}
		}
		if own := b.byKey[*c.Slot]; ok && own != nil && own.Meal == Dinner && b.keepsFresh() {
			ok = false // шаг 6: свежих ужинов не меньше правила «Кухни»
		}
		if ok {
			out = append(out, c)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Slot.less(*out[j].Slot) })
	return out
}

// toPrep — готовка c переезжает в готовку впрок p целиком: порции в тех же едах, из холодильника или «сразу».
func (b *builder) toPrep(p *PrepDay, c *Cook) bool {
	r := b.recipes[c.RecipeID]
	total := cookTotal(c)
	if b.cooks[prepCookID(p, r.ID)] != nil || !b.prepFits(p, r, total) {
		return false
	}
	n := &Cook{ID: prepCookID(p, r.ID), RecipeID: r.ID, Mode: Ahead, Date: p.Date, Start: p.Start, ActiveMin: b.prepMin(r, total),
		PersonID: p.PersonID, Reasons: c.Reasons}
	for _, part := range c.Parts {
		s := b.byKey[part.Slot]
		place := b.placeFrom(p, s, r)
		n.Parts = append(n.Parts, Part{Slot: part.Slot, Halves: part.Halves, Place: place})
		s.out.Source = Source{Kind: SourcePart, CookID: n.ID, Place: place}
		s.out.Reasons = append(s.out.Reasons, Reason{Code: ReasonFromPrep,
			Params: map[string]any{"cook_id": n.ID, "prep_date": p.Date.String(), "date": p.Date.String()}})
	}
	delete(b.cooks, c.ID)
	b.cooks[n.ID] = n
	return true
}

// prepDouble — одна позиция готовки впрок вдвое (порция одной еды — в морозилку), если на следующую неделю меньше двух
// взрослых заготовок, а П-3 даёт ей место в 4 недели.
func (b *builder) prepDouble(p *PrepDay) {
	next := b.in.Week + 7
	have := 0
	for _, pk := range b.packs {
		if !pk.used && pk.ReservedFor == nil && pk.Place == Freezer && !pk.BeforeSalt && pk.BestBefore >= next && !b.recipes[pk.RecipeID].IsBase {
			have++
		}
	}
	for _, c := range b.cooks {
		if c.Slot == nil && !b.recipes[c.RecipeID].IsBase { // основа — не готовая еда
			for _, pk := range c.Packs {
				if !pk.BeforeSalt {
					have++
				}
			}
		}
	}
	if have >= 2 || b.freezerLeft() < 1 {
		return
	}
	var ids []string
	for id, c := range b.cooks {
		// Готовка из дней (уже стоит в дне заготовки, вход Cooks) и вне пересборки не меняется (H8): вдвое — только новая.
		if c.Slot == nil && c.Date == p.Date && c.Start == p.Start && len(c.Parts) > 0 && !c.Fixed && !b.keep[id] {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		c := b.cooks[id]
		r := b.recipes[c.RecipeID]
		s := b.byKey[c.Parts[0].Slot]
		if s == nil || s.ForKid || !r.FreezerOK || r.Audience == Child || r.Component != "" || !freezerRoom(b.in, b.usedPacks(), r, false, 1) {
			continue
		}
		m := r.FreezerMonths
		if m <= 0 {
			m = 1
		}
		if !b.addPack(c, NewPack{Halves: c.Parts[0].Halves, Place: Freezer, BestBefore: p.Date.AddMonths(m)}) {
			continue
		}
		c.Reasons = append(c.Reasons, Reason{Code: ReasonPrepDouble, Params: map[string]any{"packs": 1}})
		return
	}
}

// approveWarnings — готовка впрок недели, чьё окно заходит в следующую неделю, а меню той ещё не утверждено.
func (b *builder) approveWarnings() []Reason {
	if !b.in.PrepLink || b.in.NextApproved {
		return nil
	}
	var out []Reason
	for i := range b.preps {
		p := &b.preps[i]
		if p.Working && p.Date >= b.in.Week && p.Date < b.in.Week+7 && p.Date+prepWindowDays >= b.in.Week+7 && moment(p.Date, p.Start) > b.now {
			out = append(out, Reason{Code: WarnApproveForFridge, Params: map[string]any{"date": p.Date.String(), "week": (b.in.Week + 7).String()}})
		}
	}
	return out
}

// componentOK — рецепт-заготовка (соус, маринад, фарш) идёт в готовку впрок p, только если его ждёт блюдо меню в окне
// готовки: еда после конца готовки и не позже конца дня d+3. Обычное блюдо — всегда.
func (b *builder) componentOK(p *PrepDay, r Recipe) bool {
	if !b.in.PrepLink || r.Component == "" {
		return true
	}
	for _, s := range b.slots {
		if s.out.RecipeID == 0 || s.out.RecipeID == r.ID || s.Key.Date > p.Date+prepWindowDays || moment(s.Key.Date, s.Key.Time) < p.end() {
			continue
		}
		if slices.Contains(b.recipes[s.out.RecipeID].Needs, r.ID) {
			return true
		}
	}
	return false
}
