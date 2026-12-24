package weekplan

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
)

// Validate проверяет план на жёсткие правила H1–H9 (PRD 6.4) и полноту: у каждого слота источник
// или предупреждение. План с нарушением не выдаётся: хранение плана (задача 09) вызывает Validate перед записью.
// Зафиксированное (H8) проверяется только на неизменность: его правила проверялись, когда его ставили.
func Validate(in Input, p Plan) error {
	v := &validator{in: in, p: p, r: withDefaults(in.Rules), recipes: map[uint]Recipe{}, slots: map[SlotKey]Slot{},
		cooks: map[string]Cook{}, packs: map[uint]Pack{}, given: map[string]bool{}}
	if !in.Now.IsZero() {
		v.now = momentOf(in.Now, in.Location)
	}
	// Ключи и id во входе уникальны: иначе результат зависел бы от порядка входа (WP-20).
	for _, r := range in.Recipes {
		if _, dup := v.recipes[r.ID]; dup {
			v.fail("input", "recipe %d twice", r.ID)
		}
		v.recipes[r.ID] = r
	}
	for _, s := range in.Slots {
		if _, dup := v.slots[s.Key]; dup {
			v.fail("input", "slot %s twice", s.Key)
		}
		v.slots[s.Key] = s
	}
	preps := map[[2]int64]bool{}
	for _, p := range in.PrepDays {
		k := [2]int64{int64(p.Date), int64(p.Start)}
		if preps[k] {
			v.fail("input", "prep day %s %s twice", p.Date, p.Start)
		}
		preps[k] = true
	}
	for _, c := range p.Cooks {
		v.cooks[c.ID] = c
	}
	for _, c := range in.Cooks {
		v.given[c.ID] = true
	}
	for _, pk := range in.Stock {
		if _, dup := v.packs[pk.ID]; dup {
			v.fail("input", "pack %d twice", pk.ID)
		}
		v.packs[pk.ID] = pk
	}
	v.coverage()
	v.sources()
	v.cookRules()
	v.prepDays()
	v.fixed()
	v.onHand()
	v.bases()
	if in.PrepLink {
		for _, x := range NoLostFood(in, p) { // NEW-02: ничего лишнего (П-3), с флагом пачки
			v.fail("P3", "%s", x)
		}
	}
	return errors.Join(v.errs...)
}

type validator struct {
	in      Input
	p       Plan
	r       Rules
	now     int64
	recipes map[uint]Recipe
	slots   map[SlotKey]Slot
	cooks   map[string]Cook
	packs   map[uint]Pack
	given   map[string]bool // готовки входа: уже в днях (H8)
	errs    []error
}

func (v *validator) fail(rule, format string, args ...any) {
	v.errs = append(v.errs, fmt.Errorf("%s: %s", rule, fmt.Sprintf(format, args...)))
}

// coverage — у каждого слота ровно один ответ; «нет источника» — с предупреждением.
func (v *validator) coverage() {
	seen := map[SlotKey]bool{}
	warned := map[string]bool{}
	for _, w := range v.p.Warnings {
		if w.Code == WarnNoSource {
			warned[fmt.Sprint(w.Params["slot"])] = true
		}
	}
	for _, sp := range v.p.Slots {
		if seen[sp.Key] {
			v.fail("slots", "slot %s twice", sp.Key)
		}
		seen[sp.Key] = true
		if sp.Source.Kind == SourceNone && !sp.Fixed && !warned[sp.Key.String()] {
			v.fail("slots", "slot %s has no source and no warning", sp.Key)
		}
	}
	for k := range v.slots {
		if !seen[k] {
			v.fail("slots", "slot %s missing from plan", k)
		}
	}
}

// sources — правила источника слота: H1 (успевает), H2 (холодильник), H3–H5 (малыш, пакет).
func (v *validator) sources() {
	packUsed := map[uint]SlotKey{}
	for _, sp := range v.p.Slots {
		s, ok := v.slots[sp.Key]
		if !ok {
			continue
		}
		if sp.Fixed {
			// Закреплённое человеком на будущее — всё равно не солёное малышу (H4 важнее H8). Готовка, которая уже
			// в днях (вход), — выбор человека там: план её не меняет и из-за неё не падает (QA 12.12.2026: удаление
			// любой еды давало «нужно пересобрать» всей неделе).
			if c, isCook := v.cooks[sp.Source.CookID]; s.ForKid && s.Pin != 0 && isCook && !v.given[c.ID] && sp.Source.Kind == SourceCook &&
				moment(sp.Key.Date, sp.Key.Time) > v.now && !v.recipes[c.RecipeID].KidOK {
				v.fail("H4", "pinned kid slot %s: recipe %d not kid_ok", sp.Key, c.RecipeID)
			}
			continue
		}
		at := moment(sp.Key.Date, sp.Key.Time)
		switch sp.Source.Kind {
		case SourceCook, SourcePart:
			c, ok := v.cooks[sp.Source.CookID]
			if !ok {
				v.fail("plan", "slot %s: cook %s missing", sp.Key, sp.Source.CookID)
				continue
			}
			part, ok := partOf(c, sp.Key)
			if !ok {
				v.fail("plan", "slot %s: not a part of %s", sp.Key, c.ID)
				continue
			}
			if c.RecipeID != sp.RecipeID {
				v.fail("plan", "slot %s: recipe %d, cook %d", sp.Key, sp.RecipeID, c.RecipeID)
			}
			if !slices.Contains(s.DishTypes, v.recipes[c.RecipeID].DishTypeID) && !(c.Slot != nil && leftoverFits(s, v.slots[*c.Slot])) {
				v.fail("plan", "slot %s: dish type of recipe %d not allowed", sp.Key, c.RecipeID)
			}
			if part.Halves != s.Servings {
				v.fail("plan", "slot %s: part %d halves, slot %d", sp.Key, part.Halves, s.Servings)
			}
			v.partRules(s, c, part, at)
		case SourcePack:
			pk, ok := v.packs[sp.Source.PackID]
			if !ok {
				v.fail("H5", "slot %s: pack %d not in stock", sp.Key, sp.Source.PackID)
				continue
			}
			if prev, dup := packUsed[pk.ID]; dup {
				v.fail("H5", "pack %d feeds %s and %s", pk.ID, prev, sp.Key)
			}
			packUsed[pk.ID] = sp.Key
			if !slices.Contains(s.DishTypes, pk.DishTypeID) {
				v.fail("plan", "slot %s: pack %d dish type not allowed", sp.Key, pk.ID)
			}
			if pk.Halves < s.Servings {
				v.fail("H5", "slot %s: pack %d too small", sp.Key, pk.ID)
			}
			if sp.Key.Date > pk.BestBefore {
				v.fail("H5", "slot %s: pack %d expired %s", sp.Key, pk.ID, pk.BestBefore)
			}
			if pk.ReservedFor != nil && *pk.ReservedFor != sp.Key {
				v.fail("H8", "slot %s: pack %d reserved for %s", sp.Key, pk.ID, *pk.ReservedFor)
			}
			if pk.Place == Freezer && takeOut(sp.Key) < v.now {
				v.fail("H1", "slot %s: pack %d cannot thaw in time", sp.Key, pk.ID)
			}
			if s.ForKid {
				if !v.r.KidStockEnabled {
					v.fail("H3", "kid slot %s: pack %d while kid stock is off", sp.Key, pk.ID)
				}
				if pk.Place == Fridge && !thawedInTime(pk, sp.Key, v.in.Location) {
					v.fail("H3", "kid slot %s: pack %d thawed over 24 h ago", sp.Key, pk.ID)
				}
				if r, ok := v.recipes[pk.RecipeID]; !ok || !r.KidOK {
					v.fail("H4", "kid slot %s: pack %d of recipe %d not kid_ok", sp.Key, pk.ID, pk.RecipeID)
				}
				if !pk.BeforeSalt {
					v.fail("H4", "kid slot %s: pack %d not before salt", sp.Key, pk.ID)
				}
			}
		case SourceNoCook, SourceNone:
		default:
			v.fail("plan", "slot %s: source %q", sp.Key, sp.Source.Kind)
		}
	}
}

func partOf(c Cook, k SlotKey) (Part, bool) {
	for _, p := range c.Parts {
		if p.Slot == k {
			return p, true
		}
	}
	return Part{}, false
}

func (v *validator) partRules(s Slot, c Cook, part Part, at int64) {
	r := v.recipes[c.RecipeID]
	ready := moment(c.Date, c.ReadyBy)
	if ready > at {
		v.fail("H1", "slot %s: cook %s ready %s %s", s.Key, c.ID, c.Date, c.ReadyBy)
	}
	days := int(s.Key.Date - c.Date)
	switch part.Place {
	case Now:
		if days != 0 {
			v.fail("H2", "slot %s: «now» part from %s", s.Key, c.Date)
		}
	case Fridge:
		// Малышу так же, как взрослым (H3 после ответа специалиста 10.12.2026). С флагом пачки — окно П-1 (NoLostFood).
		limit := min(r.FridgeDays, v.r.FridgeDays)
		if v.in.PrepLink {
			limit = max(limit, portionWindow(r, s.ForKid))
		}
		if days < 1 || days > limit {
			v.fail("H2", "slot %s: fridge part %d days (recipe %d)", s.Key, days, r.ID)
		}
	case Freezer:
		if !r.FreezerOK {
			v.fail("H2", "slot %s: recipe %d cannot be frozen", s.Key, r.ID)
		}
		if s.ForKid && !v.r.KidStockEnabled {
			v.fail("H3", "kid slot %s: freezer part while kid stock is off", s.Key)
		}
		if takeOut(s.Key) < ready {
			v.fail("H1", "slot %s: frozen part ready after take-out", s.Key)
		}
	default:
		v.fail("plan", "slot %s: place %q", s.Key, part.Place)
	}
	if s.ForKid && (!r.KidOK || !part.BeforeSalt) {
		v.fail("H4", "kid slot %s: recipe %d kid_ok=%v before_salt=%v", s.Key, r.ID, r.KidOK, part.BeforeSalt)
	}
}

// cookRules — H1 (готовка в еде к самой ранней еде частей) и H7 (не больше 3 еды).
func (v *validator) cookRules() {
	for _, c := range v.p.Cooks {
		if c.Fixed {
			continue
		}
		var total Halves
		meals := map[SlotKey]bool{}
		for _, p := range c.Parts {
			total += p.Halves
			meals[p.Slot.meal()] = true
		}
		for _, p := range c.Packs {
			total += p.Halves
			if p.Place != Freezer {
				v.fail("H5", "cook %s: stock pack not in freezer", c.ID)
			}
		}
		if total != c.Total {
			v.fail("plan", "cook %s: total %d, parts %d", c.ID, c.Total, total)
		}
		if c.Slot != nil {
			if c.ReadyBy > c.Slot.Time {
				v.fail("H1", "cook %s ready after its own meal", c.ID)
			}
			if len(meals) > 3 {
				v.fail("H7", "cook %s feeds %d meals", c.ID, len(meals))
			}
		}
	}
}

// prepDays — H6 (вместимость) и H9 (рабочий день); части дня заготовки — только после конца сессии (H1).
func (v *validator) prepDays() {
	type load struct{ min, n, hands int }
	loads := map[[2]int64]*load{}
	for _, c := range v.p.Cooks {
		if c.Slot != nil {
			continue
		}
		var day *PrepDay
		for i := range v.in.PrepDays {
			if p := &v.in.PrepDays[i]; p.Date == c.Date && p.Start == c.Start {
				day = p
			}
		}
		if day == nil {
			v.fail("H9", "cook %s: no prep day %s %s", c.ID, c.Date, c.Start)
			continue
		}
		if !day.Working && !c.Fixed {
			v.fail("H9", "cook %s on a day off", c.ID)
		}
		for _, p := range c.Parts {
			if moment(p.Slot.Date, p.Slot.Time) < day.end() {
				v.fail("H1", "cook %s: part %s before the session ends", c.ID, p.Slot)
			}
		}
		if c.Fixed && len(c.Parts) == 0 && v.recipes[c.RecipeID].IsBase {
			continue // основа уже стоит в днях: места в готовке впрок она себе не просит
		}
		k := [2]int64{int64(day.Date), int64(day.Start)}
		if loads[k] == nil {
			loads[k] = &load{}
		}
		l := loads[k]
		if !c.Fixed { // готовку, которую поставил или уже сделал человек, вместимость не запрещает
			l.min += c.ActiveMin
		}
		l.n++
		if v.recipes[c.RecipeID].has(TagHandsOn) {
			l.hands++
		}
		maxCooks := v.r.PrepMaxCooks
		if v.in.PrepLink {
			maxCooks = max(maxCooks, prepMaxPositions) // CR-16: не больше 6 позиций
		}
		if l.min > max(0, day.DurationMin-v.r.PrepCleanupMin) || l.n+day.Busy > maxCooks || l.hands > 1 {
			v.fail("H6", "prep day %s %s: %d min, %d cooks, %d hands-on", day.Date, day.Start, l.min, l.n, l.hands)
		}
	}
}

// fixed — H8: закреплённое, приготовленное и прошедшее не меняются.
func (v *validator) fixed() {
	for _, c := range v.in.Cooks {
		want := cloneCook(c)
		want.Fixed = true
		if got, ok := v.cooks[c.ID]; !ok || !reflect.DeepEqual(got, want) {
			v.fail("H8", "fixed cook %s changed", c.ID)
		}
	}
	for _, sp := range v.p.Slots {
		s, ok := v.slots[sp.Key]
		if !ok {
			continue
		}
		past := moment(sp.Key.Date, sp.Key.Time) <= v.now
		if s.Pin != 0 && !past && sp.RecipeID != s.Pin && sp.Source.Kind != SourceNone {
			v.fail("H8", "pinned slot %s: recipe %d instead of %d", sp.Key, sp.RecipeID, s.Pin)
		}
		if past && !sp.Fixed {
			v.fail("H8", "past slot %s not fixed", sp.Key)
		}
	}
}

// onHand — F-P3: продукт «дома» с жёстким сроком готовится не позже «использовать до».
func (v *validator) onHand() {
	check := func(where string, c Cook, rs []Reason) {
		for _, r := range rs {
			if r.Code != ReasonUsesOnHand || r.Params["hard"] != true {
				continue
			}
			by, err := ParseDate(fmt.Sprint(r.Params["use_by"]))
			if err != nil {
				v.fail("FP3", "%s: uses_on_hand without use_by: %v", where, r.Params)
				continue
			}
			if c.Date > by {
				v.fail("FP3", "%s: %v cooked %s, use by %s", where, r.Params["product"], c.Date, by)
			}
		}
	}
	for _, c := range v.p.Cooks {
		if !c.Fixed {
			check("cook "+c.ID, c, c.Reasons)
		}
	}
	for _, sp := range v.p.Slots {
		if sp.Fixed || !hasHard(sp.Reasons) {
			continue
		}
		c, ok := v.cooks[sp.Source.CookID]
		if !ok || (sp.Source.Kind != SourceCook && sp.Source.Kind != SourcePart) {
			v.fail("FP3", "slot %s: uses_on_hand without a cook", sp.Key)
			continue
		}
		check("slot "+sp.Key.String(), c, sp.Reasons)
	}
}
