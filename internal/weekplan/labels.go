package weekplan

import (
	"maps"
	"slices"
	"sort"
)

// Строки «откуда еда» на карточках (CR-12, PRD «еда без лишнего»). Только с флагом пачки; старые коды остаются
// (leftover, twice_from, from_stock, from_prep …), новые добавляются рядом, приложение показывает новый, если знает его.
// Метки — функция готового плана: при каждой сборке и пересборке снимаются и считаются заново.

const (
	// ReasonFromFreezer — еда из заготовки {pack_id, cooked?}: «Из морозилки, готовили 02.11».
	ReasonFromFreezer = "from_freezer"
	// ReasonServeFresh — блюдо не лежит (keeps_days = 0): «Подать сразу».
	ReasonServeFresh = "serve_fresh"
	// ReasonTwiceTo — готовка кормит и другие еды {slot, date, routine_id, slots}: «Готовим на 2 раза: и на обед ср».
	// Только в задаче дня, где готовят.
	ReasonTwiceTo = "twice_to"
)

// labelCodes — коды, которые этот шаг ставит сам (снимаются перед пересчётом).
var labelCodes = []string{ReasonLeftoverDay, ReasonFromFreezer, ReasonServeFresh, ReasonTwiceTo}

// labels — пересчитать метки CR-12 у всех слотов плана.
func (b *builder) labels() {
	if !b.in.PrepLink {
		return
	}
	for _, s := range b.slots {
		s.out.Reasons = slices.DeleteFunc(slices.Clone(s.out.Reasons), func(r Reason) bool { return slices.Contains(labelCodes, r.Code) })
		for i, r := range s.out.Reasons {
			if r.Code == ReasonFromPrep && r.Params["date"] == nil && r.Params["prep_date"] != nil {
				p := maps.Clone(r.Params)
				p["date"] = p["prep_date"]
				s.out.Reasons[i].Params = p
			}
		}
		if s.out.Source.Kind == SourcePack {
			if i := slices.IndexFunc(b.packs, func(p *packState) bool { return p.ID == s.out.Source.PackID }); i >= 0 && b.packs[i].Place == Freezer {
				p := b.packs[i]
				params := map[string]any{"pack_id": p.ID}
				if p.CookedOn != 0 {
					params["cooked"] = p.CookedOn.String()
				}
				s.out.Reasons = append(s.out.Reasons, Reason{Code: ReasonFromFreezer, Params: params})
			}
		}
	}
	ids := slices.Sorted(maps.Keys(b.cooks))
	for _, id := range ids {
		c := b.cooks[id]
		if c.Slot == nil {
			continue
		}
		own := b.byKey[*c.Slot]
		if own == nil || own.out.Source.CookID != c.ID {
			continue
		}
		if b.recipes[c.RecipeID].KeepsDays == 0 {
			own.out.Reasons = append(own.out.Reasons, Reason{Code: ReasonServeFresh})
		}
		var dates []Date
		var later []SlotKey
		for _, part := range c.Parts {
			s := b.byKey[part.Slot]
			if s == nil || s.ForKid {
				continue
			}
			if !slices.Contains(dates, part.Slot.Date) {
				dates = append(dates, part.Slot.Date)
			}
			if part.Slot.Date != c.Slot.Date || part.Slot.Time != c.Slot.Time {
				later = append(later, part.Slot)
			}
		}
		if len(later) > 0 {
			sort.Slice(later, func(i, j int) bool { return later[i].less(later[j]) })
			keys := make([]string, len(later))
			for i, k := range later {
				keys[i] = k.String()
			}
			own.out.Reasons = append(own.out.Reasons, Reason{Code: ReasonTwiceTo, Params: map[string]any{"slot": keys[0],
				"date": later[0].Date.String(), "routine_id": later[0].RoutineID, "slots": keys}})
		}
		if len(dates) < 2 {
			continue
		}
		slices.Sort(dates)
		for _, part := range c.Parts {
			if s := b.byKey[part.Slot]; s != nil && !s.ForKid && s.out.Source.CookID == c.ID {
				s.out.Reasons = append(s.out.Reasons, Reason{Code: ReasonLeftoverDay, Params: map[string]any{"cook_id": c.ID,
					"day": slices.Index(dates, part.Slot.Date) + 1, "of": len(dates)}})
			}
		}
	}
}
