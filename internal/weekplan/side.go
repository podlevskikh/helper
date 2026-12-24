package weekplan

import "slices"

// Гарнир к готовой еде (NEW-06, PRD «еда без лишнего»): заготовка или покупное с ролью «Нужен гарнир» (котлеты,
// покупные пельмени) стоит в еде, а гарнир к ней план готовит свежим в этой же еде. Его готовка — обычная готовка еды
// (id side:<слот>, часть «сразу» в той же еде): продукты — в покупки (Purchases), минуты — в день. Только с флагом пачки.

const (
	// ReasonSideAdded — к готовому в этой еде план добавил свежий гарнир {cook_id, recipe_id, pack_id}.
	ReasonSideAdded = "side_added"
	// ReasonSideNeeded — готовому нужен гарнир, а рецепта гарнира в доме нет {pack_id}: «Добавьте рецепт гарнира».
	ReasonSideNeeded = "side_needed"
)

// SideCookPrefix — начало id готовки гарнира к готовому.
const SideCookPrefix = "side:"

// SideCookID — id готовки гарнира к готовому в еде k.
func SideCookID(k SlotKey) string { return SideCookPrefix + k.String() }

// stepSides — у каждой будущей еды из готового «нужен гарнир» — своя готовка гарнира (или причина side_needed).
func (b *builder) stepSides() {
	for _, s := range b.slots {
		if s.out.Source.Kind != SourcePack || moment(s.Key.Date, s.Key.Time) <= b.now || s.ForKid {
			continue
		}
		i := slices.IndexFunc(b.packs, func(p *packState) bool { return p.ID == s.out.Source.PackID })
		if i < 0 || !b.packs[i].NeedsSide {
			continue
		}
		id := SideCookID(s.Key)
		s.out.Reasons = slices.DeleteFunc(s.out.Reasons, func(r Reason) bool { return r.Code == ReasonSideAdded || r.Code == ReasonSideNeeded })
		if c := b.cooks[id]; c != nil { // гарнир прошлой сборки (Replan) остаётся
			s.out.Reasons = append(s.out.Reasons, Reason{Code: ReasonSideAdded, Params: map[string]any{"cook_id": id,
				"recipe_id": c.RecipeID, "pack_id": s.out.Source.PackID}})
			continue
		}
		var cands []Recipe
		for _, r := range b.pool {
			if r.Side && r.Audience != Child && rated(r) {
				cands = append(cands, r)
			}
		}
		r, _ := b.pick(s, cands)
		if r == nil {
			s.out.Reasons = append(s.out.Reasons, Reason{Code: ReasonSideNeeded, Params: map[string]any{"pack_id": s.out.Source.PackID}})
			continue
		}
		k := s.Key
		b.cooks[id] = &Cook{ID: id, RecipeID: r.ID, Mode: Regular, Slot: &k, Date: k.Date, ActiveMin: r.Minutes(), PersonID: s.CookID,
			Parts: []Part{{Slot: k, Halves: s.Servings, Place: Now}}}
		s.out.Reasons = append(s.out.Reasons, Reason{Code: ReasonSideAdded, Params: map[string]any{"cook_id": id, "recipe_id": r.ID,
			"pack_id": s.out.Source.PackID}})
	}
}
