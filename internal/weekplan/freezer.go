package weekplan

import (
	"math"
	"slices"
	"sort"
)

// Готовое само встаёт в любую подходящую еду (CR-06, П-2, П-5 PRD «еда без лишнего»): заготовки из морозилки и порции
// холодильника без еды (часть, которая осталась от отменённой еды, CR-04) — не только в еды «Из запаса». Только с
// флагом пачки. Детские еды «Из запаса» — как раньше, шагом 1 до этого.

const (
	// ReasonPackOverdue — заготовка лежит без еды дольше 4 недель («залежалась»): план ставит её первой
	// {pack_id, recipe_id, cooked}. Строка «Тефтели от 02.11 поставили в ужин ср».
	ReasonPackOverdue = "pack_overdue"
	// packGapDays — то же блюдо из запаса не ближе стольких дней к тому же блюду в плане и истории (П-5).
	packGapDays = 7
)

// packLimit — ближняя граница заготовки (П-5): срок или 4 недели от готовки; у холодильника — срок окна.
func packLimit(p Pack) Date {
	if p.Place == Freezer && p.CookedOn != 0 {
		return min(p.BestBefore, p.CookedOn+7*FreezerWeeks)
	}
	return p.BestBefore
}

// overdue — заготовка лежит без еды дольше 4 недель к дню сборки.
func (b *builder) overdue(p Pack) bool {
	return p.Place == Freezer && p.CookedOn != 0 && p.CookedOn+7*FreezerWeeks < Date(b.now/1440)
}

// servingsFit — порций ровно или больше не более чем на ½ (П-5): лишнее — не больше половины еды.
func servingsFit(p Pack, s *slotState) bool {
	return p.Halves >= s.Servings && 2*p.Halves <= 3*s.Servings
}

// stepPacksAnywhere — шаг 1б: готовое без еды по порядку П-5 (ближняя граница → залежалое первым → дата
// готовки → id) встаёт в еду, которую план ещё не занял: день без помощницы → дата → ещё не в дне → слот. То же блюдо
// не ближе 7 дней (залежалое — без этого правила), свежих ужинов не меньше правила «Кухни». Лимита в день нет.
func (b *builder) stepPacksAnywhere() {
	var packs []*packState
	for _, p := range b.packs {
		// Покупное без рецепта (NEW-06, STOCK-1: пельмени) — тоже, если у него есть тип блюда.
		if !p.used && p.ReservedFor == nil && (p.Place == Freezer || p.Place == Fridge) && (p.RecipeID != 0 || p.DishTypeID != 0) {
			packs = append(packs, p)
		}
	}
	sort.SliceStable(packs, func(i, j int) bool {
		x, y := packs[i], packs[j]
		if ox, oy := b.overdue(x.Pack), b.overdue(y.Pack); ox != oy {
			return ox
		}
		if lx, ly := packLimit(x.Pack), packLimit(y.Pack); lx != ly {
			return lx < ly
		}
		if x.CookedOn != y.CookedOn {
			return x.CookedOn < y.CookedOn
		}
		return x.ID < y.ID
	})
	helpers := map[uint]bool{}
	for _, id := range b.in.Helpers {
		helpers[id] = true
	}
	for _, p := range packs {
		late := b.overdue(p.Pack)
		var cands []*slotState
		for _, s := range b.free() {
			if s.Feed != FeedCook || s.ForKid && !b.r.KidStockEnabled || !b.packFits(s, p.Pack) || !servingsFit(p.Pack, s) {
				continue
			}
			if r := b.recipes[p.RecipeID]; !s.ForKid && (p.BeforeSalt || r.Audience == Child) {
				continue // детская порция и детский рецепт — малышу (буфер), не взрослым
			}
			if s.Meal == Dinner && !s.ForKid && !b.dinnerFree(s) {
				continue
			}
			if d, _ := b.gap(s, p.RecipeID, nil); !late && p.RecipeID != 0 && d < packGapDays { // без рецепта блюдо не сравнить
				continue
			}
			cands = append(cands, s)
		}
		if len(cands) == 0 {
			continue
		}
		sort.SliceStable(cands, func(i, j int) bool {
			x, y := cands[i], cands[j]
			if p.Place == Freezer {
				if hx, hy := helpers[x.CookID], helpers[y.CookID]; hx != hy {
					return !hx
				}
			}
			if x.Key.Date != y.Key.Date {
				return x.Key.Date < y.Key.Date
			}
			if (x.Prefer == 0) != (y.Prefer == 0) {
				return x.Prefer == 0
			}
			return x.Key.less(y.Key)
		})
		var extra []Reason
		if late {
			extra = append(extra, Reason{Code: ReasonPackOverdue, Params: map[string]any{"pack_id": p.ID, "recipe_id": p.RecipeID,
				"cooked": p.CookedOn.String()}})
		}
		b.usePack(cands[0], p, extra...)
	}
}

// freezerLeft — сколько ещё заготовок план может положить в морозилку (Input.FreezerRoom). Заготовки готовок из входа
// уже сочтены в нём; остальные готовки плана занимают место здесь.
func (b *builder) freezerLeft() int {
	if b.in.FreezerRoom == nil {
		return math.MaxInt
	}
	left := *b.in.FreezerRoom
	for id, c := range b.cooks {
		if slices.ContainsFunc(b.in.Cooks, func(x Cook) bool { return x.ID == id }) {
			continue
		}
		for _, pk := range c.Packs {
			if pk.Place == Freezer {
				left--
			}
		}
	}
	return max(left, 0)
}

// dinnerFree — взрослый ужин можно закрыть готовым: свежих ужинов останется не меньше правила «Кухни» (шаг 6).
func (b *builder) dinnerFree(s *slotState) bool {
	if b.r.NoFreshRule {
		return true
	}
	all, taken := map[SlotKey]bool{}, map[SlotKey]bool{}
	for _, o := range b.slots {
		if o.Meal != Dinner || o.ForKid || moment(o.Key.Date, o.Key.Time) <= b.now {
			continue
		}
		all[o.Key.meal()] = true
		if o.out.Source.Kind == SourcePack || o.out.Source.Kind == SourcePart {
			taken[o.Key.meal()] = true
		}
	}
	if taken[s.Key.meal()] {
		return true
	}
	return len(all)-len(taken)-1 >= b.r.FreshDinners
}
