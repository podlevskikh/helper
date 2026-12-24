package weekplan

import (
	"fmt"
	"slices"
	"sort"
)

// «Ничего лишнего» (NEW-02, П-3 PRD «еда без лишнего», docs/заготовки/PRD-разработка-по-коду.md): у каждой порции
// готовки есть еда, кроме заготовки в морозилку, которой план найдёт место за 4 недели; блюдо «к столу» (keeps_days = 0)
// не готовят ни на два раза, ни впрок; часть в холодильнике не лежит дольше окна П-1. NoLostFood — одна проверка для
// тестов WASTE, стенда и Validate (с флагом пачки); сборка с флагом сама чинит то, что нарушила (repair).

// Правила «ничего лишнего» (Violation.Rule).
const (
	LostPortion    = "lost_portion"     // у порции готовки нет еды (не часть и не заготовка в морозилку)
	Keeps0Ahead    = "keeps0_ahead"     // блюдо «к столу» в режиме twice или ahead
	PackNotAllowed = "pack_not_allowed" // новая заготовка, которой план не найдёт место за 4 недели (или не морозится)
	FridgeWindow   = "fridge_window"    // часть в холодильнике дольше окна П-1
)

// WarnRepaired — сборка нарушила «ничего лишнего» и сама поправила план {rule, cook_id}: сигнал нам, а не человеку.
const WarnRepaired = "plan_repaired"

// FreezerWeeks — заготовка ждёт еду не дольше стольких недель (П-3, П-5): дольше — «залежалась».
const FreezerWeeks = 4

// Violation — нарушение «ничего лишнего».
type Violation struct {
	Rule   string   `json:"rule"`
	CookID string   `json:"cook_id"`
	Slot   *SlotKey `json:"slot,omitempty"`
	Detail string   `json:"detail,omitempty"`
}

func (v Violation) String() string {
	s := v.Rule + ": cook " + v.CookID
	if v.Slot != nil {
		s += " slot " + v.Slot.String()
	}
	if v.Detail != "" {
		s += " (" + v.Detail + ")"
	}
	return s
}

// portionWindow — окно взрослой порции в днях после дня готовки (П-1, models.PortionWindow): меньшее из «безопасно»
// (fridge_days) и «вкусно» (keeps_days). Детская — 1 день всегда.
func portionWindow(r Recipe, kid bool) int {
	if kid {
		return min(1, max(r.FridgeDays, 0))
	}
	return max(0, min(r.FridgeDays, r.KeepsDays))
}

// NoLostFood — нарушения «ничего лишнего» в плане p по входу in. Приготовленное (Fixed) не проверяется: это
// настоящая еда, её учитывает ночная проверка.
func NoLostFood(in Input, p Plan) []Violation {
	recipes := map[uint]Recipe{}
	for _, r := range in.Recipes {
		recipes[r.ID] = r
	}
	kidSlot := map[SlotKey]bool{}
	for _, s := range in.Slots {
		kidSlot[s.Key] = s.ForKid
	}
	var out []Violation
	type packKey struct {
		recipe uint
		kid    bool
	}
	fresh := map[packKey]int{}
	var order []packKey
	for _, c := range p.Cooks {
		if c.Fixed {
			continue
		}
		r := recipes[c.RecipeID]
		var sum Halves
		for _, part := range c.Parts {
			sum += part.Halves
			if part.Place != Fridge {
				continue
			}
			if days := int(part.Slot.Date - c.Date); days > portionWindow(r, kidSlot[part.Slot]) {
				k := part.Slot
				out = append(out, Violation{Rule: FridgeWindow, CookID: c.ID, Slot: &k, Detail: fmt.Sprintf("%d days, recipe %d", days, r.ID)})
			}
		}
		for _, pk := range c.Packs {
			sum += pk.Halves
			switch {
			case pk.Place != Freezer:
				out = append(out, Violation{Rule: LostPortion, CookID: c.ID, Detail: fmt.Sprintf("%d halves in %s without a meal", pk.Halves, pk.Place)})
			case !r.FreezerOK:
				out = append(out, Violation{Rule: PackNotAllowed, CookID: c.ID, Detail: fmt.Sprintf("recipe %d does not freeze", r.ID)})
			case r.IsBase: // основа ждёт не места в меню, а блюд, которые из неё собирают
			default:
				k := packKey{c.RecipeID, pk.BeforeSalt}
				if fresh[k] == 0 {
					order = append(order, k)
				}
				fresh[k]++
			}
		}
		if sum != c.Total {
			out = append(out, Violation{Rule: LostPortion, CookID: c.ID, Detail: fmt.Sprintf("total %d, meals and packs %d", c.Total, sum)})
		}
		if r.KeepsDays < 1 && (c.Mode == Twice || c.Mode == Ahead) {
			out = append(out, Violation{Rule: Keeps0Ahead, CookID: c.ID, Detail: fmt.Sprintf("recipe %d in %s", r.ID, c.Mode)})
		}
	}
	used := packsUsed(p)
	for _, k := range order {
		if !freezerRoom(in, used, recipes[k.recipe], k.kid, fresh[k]) {
			out = append(out, Violation{Rule: PackNotAllowed, CookID: "-", Detail: fmt.Sprintf("recipe %d: %d new packs do not fit 4 weeks", k.recipe, fresh[k])})
		}
	}
	return out
}

func packsUsed(p Plan) map[uint]bool {
	used := map[uint]bool{}
	for _, sp := range p.Slots {
		if sp.Source.Kind == SourcePack {
			used[sp.Source.PackID] = true
		}
	}
	return used
}

// freezerRoom — П-3: n новых заготовок рецепта r план поставит в еду за 4 недели. Считаем по распорядку еды (есть еда,
// которая принимает этот тип блюда для той же аудитории) и по правилу «то же блюдо не ближе 7 дней» с учётом
// заготовок, что уже лежат без еды: взрослому — одна в неделю, малышу — до KidMaxRepeats в неделю.
func freezerRoom(in Input, used map[uint]bool, r Recipe, kid bool, n int) bool {
	limit := FreezerWeeks
	if kid {
		limit = FreezerWeeks * max(1, withDefaults(in.Rules).KidMaxRepeats)
	}
	have := 0
	for _, pk := range in.Stock {
		if pk.RecipeID == r.ID && pk.Place == Freezer && pk.ReservedFor == nil && pk.BeforeSalt == kid && !used[pk.ID] {
			have++
		}
	}
	if have+n > limit {
		return false
	}
	for _, s := range in.Slots {
		if s.ForKid == kid && slices.Contains(s.DishTypes, r.DishTypeID) {
			return true
		}
	}
	return false
}

// repair — сборка с флагом пачки чинит нарушения «ничего лишнего» (они не должны случаться: шаги их не создают, но
// план из прошлой сборки или правка могли): часть «к столу» или за окном готовится в своей еде, заготовка, которой
// некуда встать, не готовится. Каждая починка — предупреждение WarnRepaired.
func (b *builder) repair() {
	ids := make([]string, 0, len(b.cooks))
	for id := range b.cooks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	fresh := map[[2]uint]int{}
	for _, id := range ids {
		c := b.cooks[id]
		if c == nil || c.Fixed {
			continue
		}
		r := b.recipes[c.RecipeID]
		// Заготовки: только в морозилку, только морозимое, и чтобы им нашлось место за 4 недели.
		var packs []NewPack
		for _, pk := range c.Packs {
			kid := uint(0)
			if pk.BeforeSalt {
				kid = 1
			}
			k := [2]uint{c.RecipeID, kid}
			if pk.Place == Freezer && r.FreezerOK && (r.IsBase || freezerRoom(b.in, b.usedPacks(), r, pk.BeforeSalt, fresh[k]+1)) {
				fresh[k]++
				packs = append(packs, pk)
				continue
			}
			b.repaired(PackNotAllowed, c.ID)
		}
		changed := len(packs) != len(c.Packs)
		c.Packs = packs
		// Части: «к столу» — только в своей еде (и детская часть «сразу»), холодильник — в окне П-1.
		var keep []Part
		for _, part := range c.Parts {
			s := b.byKey[part.Slot]
			if s == nil || moment(s.Key.Date, s.Key.Time) <= b.now || c.Slot != nil && part.Slot == *c.Slot {
				keep = append(keep, part)
				continue
			}
			bad := part.Place == Fridge && int(part.Slot.Date-c.Date) > portionWindow(r, s.ForKid)
			if r.KeepsDays < 1 && !(c.Slot != nil && part.Slot.meal() == c.Slot.meal()) && !(s.ForKid && part.Place == Now && c.Slot != nil) {
				bad = true
			}
			if !bad {
				keep = append(keep, part)
				continue
			}
			rule := FridgeWindow
			if r.KeepsDays < 1 {
				rule = Keeps0Ahead
			}
			b.repaired(rule, c.ID)
			changed = true
			s.out.Reasons = dropSource(s.out.Reasons)
			s.out.Fixed = false
			b.newMealCook(s, c.RecipeID, Regular)
		}
		c.Parts = keep
		if len(c.Parts) == 0 && len(c.Packs) == 0 {
			delete(b.cooks, c.ID)
		} else if changed {
			b.finishCook(c) // и у готовки прошлого плана (keep): итог и режим по новым частям
		}
	}
}

func (b *builder) repaired(rule, cook string) {
	for _, w := range b.repairs {
		if w.Params["rule"] == rule && w.Params["cook_id"] == cook {
			return
		}
	}
	b.repairs = append(b.repairs, Reason{Code: WarnRepaired, Params: map[string]any{"rule": rule, "cook_id": cook}})
}

func (b *builder) usedPacks() map[uint]bool {
	used := map[uint]bool{}
	for _, s := range b.slots {
		if s.out.Source.Kind == SourcePack {
			used[s.out.Source.PackID] = true
		}
	}
	return used
}

// dropSource — причины слота без причин источника (часть, остаток, впрок, запас): слот теперь готовится здесь.
func dropSource(rs []Reason) []Reason {
	var out []Reason
	for _, r := range rs {
		switch r.Code {
		case ReasonTwiceFrom, ReasonLeftover, ReasonFromPrep, ReasonMovedToPrep, ReasonFromStock, ReasonFixed, ReasonKidFromMeal:
		default:
			out = append(out, r)
		}
	}
	return out
}
