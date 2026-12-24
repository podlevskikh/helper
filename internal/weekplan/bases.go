package weekplan

import (
	"cmp"
	"reflect"
	"slices"

	"podlevskikh/awesomeProject/internal/kitchen"
)

// Основы в подборе недели (docs/заготовки/разработка-24-12/02-контракт.md, §6), только с флагом пачки. Паста стоит в
// неделе своим рецептом, а соус для неё берут из запаса: у плиты 15 минут, а не 100. Заготовки еде откладывает сверка
// в базе; ядро прикидывает тем же правилом (kitchen.PickPacks, сначала ранняя еда, сначала то, что уже лежит), хватит
// ли их, чтобы верно посчитать минуты и не обещать одну заготовку двум едам.

// link — блюдо собирают из основы.
func (r Recipe) link() bool { return r.BaseRecipe != 0 && r.BasePer > 0 }

// baseNeed — сколько основы нужно на total порций блюда; неровное — вверх до половинки (kitchen.MadeFrom.Need).
func (r Recipe) baseNeed(total Halves) Halves { return (total*r.BasePer + 1) / 2 }

// assembled — блюдо, собранное из основы: меньше минут, посуда только для сборки, заменённые продукты не нужны.
func (r Recipe) assembled() Recipe {
	m := r.BaseMin
	r.ActiveMin, r.NoWare = &m, false
	gone := func(p string) bool {
		return slices.ContainsFunc(r.BaseReplaces, func(x string) bool { return productKey(x) == productKey(p) })
	}
	r.Products = slices.DeleteFunc(slices.Clone(r.Products), gone)
	fresh := map[string]int{}
	for k, d := range r.Fresh {
		if !gone(k) {
			fresh[k] = d
		}
	}
	r.Fresh = fresh
	return r
}

// AheadMin — минуты готовки впрок на total порций: по партии (С13), а без данных о ней — как у рецепта.
func (r Recipe) AheadMin(total Halves) int {
	if r.BatchMin <= 0 || r.BatchHalves <= 0 {
		return r.Minutes()
	}
	return kitchen.BatchMin(r.BatchMin, kitchen.Halves(total), kitchen.Halves(r.BatchHalves))
}

// supply — заготовка основы для расчёта: из базы или из готовки впрок, которую ставит этот план.
type supply struct {
	BasePack
	plan bool // ещё не в базе
	used bool
}

// ready — когда заготовку можно взять.
func (p *supply) ready() int64 { return moment(p.ReadyOn, p.ReadyAt) }

// dealer — расчёт основ. Один и тот же для сборки, проверки плана и пересчёта после сверки.
type dealer struct {
	in      Input
	now     int64
	kidOn   bool
	recipes map[uint]Recipe
	slots   map[SlotKey]Slot
	served  map[uint]bool // эти заготовки по плану едят сами по себе (так решил человек)
	// feeds — готовые планы: какая готовка кормит слот (nil — идёт сборка). Блюдо дня сменили руками — прежняя готовка в
	// плане остаётся без своей еды (plans.Plan.pin), основа ей не нужна.
	feeds map[SlotKey]string
}

// newDealer — nil: дом без флага пачки или в нём нет блюд из основ.
func newDealer(in Input) *dealer {
	if !in.PrepLink || !slices.ContainsFunc(in.Recipes, Recipe.link) {
		return nil
	}
	d := &dealer{in: in, kidOn: in.Rules.KidStockEnabled, recipes: map[uint]Recipe{}, slots: map[SlotKey]Slot{}, served: map[uint]bool{}}
	if !in.Now.IsZero() {
		d.now = momentOf(in.Now, in.Location)
	}
	for _, r := range in.Recipes {
		d.recipes[r.ID] = r
	}
	for _, s := range in.Slots {
		d.slots[s.Key] = s
	}
	return d
}

// read — слоты готового плана: что едят из запаса и какая готовка кормит еду.
func (d *dealer) read(p Plan) {
	d.feeds = map[SlotKey]string{}
	for _, sp := range p.Slots {
		if d.feeds[sp.Key] = sp.Source.CookID; sp.Source.Kind == SourcePack {
			d.served[sp.Source.PackID] = true
		}
	}
}

// slot — еда, в которой готовят c, если основа ей ещё может понадобиться: блюдо из основы, еда недели и впереди.
func (d *dealer) slot(c *Cook) (Slot, bool) {
	if c.Slot == nil || !d.recipes[c.RecipeID].link() {
		return Slot{}, false
	}
	if d.feeds != nil && d.feeds[*c.Slot] != c.ID {
		return Slot{}, false
	}
	s, ok := d.slots[*c.Slot]
	return s, ok && moment(s.Key.Date, s.Key.Time) > d.now
}

func cookTotal(c *Cook) Halves {
	n := Halves(0)
	for _, p := range c.Parts {
		n += p.Halves
	}
	for _, p := range c.Packs {
		n += p.Halves
	}
	return n
}

// total — сколько порций готовят в c. Порции еды берём из входа: в плане готовка могла остаться с прежним числом.
func (d *dealer) total(c *Cook) Halves {
	n := cookTotal(c)
	for _, p := range c.Parts {
		if s, ok := d.slots[p.Slot]; ok {
			n += s.Servings - p.Halves
		}
	}
	return n
}

// supplies — все заготовки основ: из базы и из готовок впрок плана, которых в базе ещё нет.
func (d *dealer) supplies(cooks []*Cook) []*supply {
	var out []*supply
	for _, p := range d.in.BasePacks {
		out = append(out, &supply{BasePack: p, used: d.served[p.ID]})
	}
	for _, c := range cooks {
		if !d.pending(c) {
			continue
		}
		day, ok := d.prepDay(c)
		if !ok {
			continue
		}
		for _, p := range c.Packs {
			out = append(out, &supply{plan: true, BasePack: BasePack{RecipeID: c.RecipeID, Halves: p.Halves, Place: p.Place,
				BestBefore: p.BestBefore, BeforeSalt: p.BeforeSalt, CookID: c.ID, CookedOn: c.Date, ReadyOn: c.Date,
				ReadyAt: day.Start + Clock(day.DurationMin)}})
		}
	}
	return out
}

func (d *dealer) prepDay(c *Cook) (PrepDay, bool) {
	for _, p := range d.in.PrepDays {
		if p.Date == c.Date && p.Start == c.Start {
			return p, true
		}
	}
	return PrepDay{}, false
}

// baseCook — готовка впрок самой основы.
func (d *dealer) baseCook(c *Cook) bool { return c.Slot == nil && d.recipes[c.RecipeID].IsBase }

// pending — основу готовит план, а в днях её готовки ещё нет: день впереди, её оттуда не убирали.
func (d *dealer) pending(c *Cook) bool {
	if !d.baseCook(c) || c.Fixed || c.Date < Date(d.now/1440) {
		return false
	}
	p, ok := d.prepDay(c)
	return ok && !slices.Contains(p.NoBase, c.RecipeID) && !slices.ContainsFunc(d.in.Cooks, func(x Cook) bool {
		return x.Slot == nil && x.RecipeID == c.RecipeID && x.Date == c.Date
	})
}

// deal — кому из готовок хватает основы. Отложенное в базе остаётся за своим блюдом, пока годится (batches.keep);
// остальное — по порядку еды.
func (d *dealer) deal(cooks []*Cook) map[*Cook]*CookBase {
	out := map[*Cook]*CookBase{}
	var takers []*Cook
	for _, c := range cooks {
		if _, ok := d.slot(c); ok {
			takers = append(takers, c)
		}
	}
	if len(takers) == 0 {
		return out
	}
	packs := d.supplies(cooks)
	if len(packs) == 0 {
		return out
	}
	slices.SortFunc(takers, func(x, y *Cook) int {
		a, b := *x.Slot, *y.Slot
		if a.Date == b.Date && (a.Time == 0) != (b.Time == 0) { // еда без времени — последней в дне
			return cmp.Compare(b.Time, a.Time)
		}
		return cmp.Or(cmpKey(a, b), cmp.Compare(x.ID, y.ID))
	})
	for _, c := range takers {
		var held []*supply
		for _, p := range packs {
			if !p.used && p.HeldFor != nil && *p.HeldFor == *c.Slot && p.HeldBy == c.RecipeID {
				held = append(held, p)
			}
		}
		if len(held) == 0 || !c.Fixed && !d.enough(c, held) { // готовку из базы не пересматриваем: сверка уже решила
			continue
		}
		out[c] = baseOf(held)
	}
	for _, p := range packs {
		if p.HeldFor == nil || p.used {
			continue
		}
		s, ok := d.slots[*p.HeldFor]
		// Еда прошла — заготовку ещё не списали, но она её. Блюдо стоит в дне, а в плане его готовки нет — тоже.
		p.used = !ok || moment(s.Key.Date, s.Key.Time) <= d.now ||
			s.BaseFor == p.HeldBy && (d.feeds != nil || s.Pin == p.HeldBy) && !slices.ContainsFunc(takers, func(c *Cook) bool {
				return *c.Slot == *p.HeldFor && c.RecipeID == p.HeldBy
			})
	}
	for _, c := range takers {
		if out[c] != nil {
			continue
		}
		if free := d.pick(c, packs); free != nil {
			out[c] = baseOf(free)
		}
	}
	return out
}

func cmpKey(a, b SlotKey) int {
	switch {
	case a.less(b):
		return -1
	case b.less(a):
		return 1
	}
	return 0
}

// enough — отложенных заготовок хватает и лишних среди них нет.
func (d *dealer) enough(c *Cook, held []*supply) bool {
	r := d.recipes[c.RecipeID]
	need, sum, least := r.baseNeed(d.total(c)), Halves(0), Halves(0)
	for _, p := range held {
		if p.RecipeID != r.BaseRecipe {
			return false
		}
		sum += p.Halves
		if least == 0 || p.Halves < least {
			least = p.Halves
		}
	}
	return need > 0 && sum >= need && sum-need < least
}

// pick — свободные заготовки для готовки c: сначала то, что лежит, потом по сроку.
func (d *dealer) pick(c *Cook, packs []*supply) []*supply {
	s, _ := d.slot(c)
	r := d.recipes[c.RecipeID]
	made := s.BaseFor == c.RecipeID
	if made && s.BaseOff {
		return nil
	}
	var fit []*supply
	for _, p := range packs {
		if !p.used && p.RecipeID == r.BaseRecipe && (p.plan || !made) && d.fits(s, c, p) {
			fit = append(fit, p)
		}
	}
	slices.SortStableFunc(fit, func(x, y *supply) int {
		if (x.CookID == "") != (y.CookID == "") {
			if x.CookID == "" {
				return -1
			}
			return 1
		}
		if n := cmp.Compare(x.BestBefore, y.BestBefore); n != 0 {
			return n
		}
		if x.plan != y.plan { // в базе номер у новой заготовки больше
			if y.plan {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(x.ID, y.ID), cmp.Compare(x.CookID, y.CookID))
	})
	sizes := make([]Halves, len(fit))
	for i, p := range fit {
		sizes[i] = p.Halves
	}
	var out []*supply
	for _, i := range kitchen.PickPacks(sizes, r.baseNeed(d.total(c))) {
		out = append(out, fit[i])
	}
	return out
}

// fits — заготовка годится блюду c еды s (как batches: срок, конец готовки впрок до еды, детям — до соли).
func (d *dealer) fits(s Slot, c *Cook, p *supply) bool {
	at := moment(s.Key.Date, s.Key.Time)
	if s.Key.Date > p.BestBefore || !thawedInTime(Pack{TakenOut: p.TakenOut}, s.Key, d.in.Location) {
		return false
	}
	if p.CookID != "" && (p.ready() > at || s.Key.Time == 0 && s.Key.Date <= p.ReadyOn) {
		return false
	}
	kid, late := s.ForKid, s.Key.Date // late — последний день, когда это ест ребёнок
	for _, x := range c.Parts {
		if o, ok := d.slots[x.Slot]; x.BeforeSalt || ok && o.ForKid {
			kid = true
			late = max(late, x.Slot.Date)
		}
	}
	if !kid {
		return true
	}
	if !d.kidOn || !p.BeforeSalt || p.Place == Freezer && takeOut(s.Key) < d.now {
		return false
	}
	if p.CookID != "" && int(late-p.CookedOn) > 1 && !d.recipes[p.RecipeID].FreezerOK {
		return false
	}
	return late == s.Key.Date || p.Place != Freezer && p.TakenOut.IsZero() && late <= p.BestBefore
}

// baseOf — занять заготовки и записать, что обещано.
func baseOf(packs []*supply) *CookBase {
	b := &CookBase{}
	ready := int64(0)
	for _, p := range packs {
		p.used = true
		b.RecipeID = p.RecipeID
		b.Halves += p.Halves
		if p.CookID != "" && (b.PrepCookID == "" || p.ready() > ready) {
			b.PrepCookID, ready = p.CookID, p.ready()
		}
	}
	return b
}

// settle — раздать основу заново и записать в готовки: собирать из заготовок — BaseMin, пропала — снова целиком.
// Прошедшее и готовки базы (Fixed) не трогаем: у них основа из базы. Возвращает готовки, у которых что-то сменилось.
func (d *dealer) settle(cooks []*Cook) []*Cook {
	var changed []*Cook
	got := d.deal(cooks)
	for _, c := range cooks {
		if c.Fixed {
			continue
		}
		if c.Slot != nil {
			if s, ok := d.slots[*c.Slot]; !ok || moment(s.Key.Date, s.Key.Time) <= d.now {
				continue
			}
		}
		b, r := got[c], d.recipes[c.RecipeID]
		mins := c.ActiveMin
		switch {
		case b != nil:
			mins = r.BaseMin
		case c.Base != nil:
			mins = r.Minutes()
		}
		if reflect.DeepEqual(b, c.Base) && mins == c.ActiveMin {
			continue
		}
		c.Base, c.ActiveMin = b, mins
		changed = append(changed, c)
	}
	return changed
}

// --- сборка ---

// applyBases — раздать основу готовкам недели заново. Зовём после каждого шага, который меняет готовки.
func (b *builder) applyBases() {
	if b.bases == nil {
		return
	}
	for _, s := range b.slots {
		if s.out.Source.Kind == SourcePack {
			b.bases.served[s.out.Source.PackID] = true
		}
	}
	for _, c := range b.bases.settle(b.sortedCooks()) {
		if c.Base == nil {
			continue
		}
		// Продукт «дома», который заменила основа, блюдо больше не тратит.
		r := b.recipes[c.RecipeID].assembled()
		spent := func(x Reason) bool {
			p, _ := x.Params["product"].(string)
			return (x.Code == ReasonUsesOnHand || x.Code == ReasonSharesFresh) && !usesProduct(r, productKey(p))
		}
		for _, p := range c.Parts {
			if s := b.byKey[p.Slot]; s != nil && s.out.Source.CookID == c.ID {
				s.out.Reasons = slices.DeleteFunc(slices.Clone(s.out.Reasons), spent)
			}
		}
	}
}

// cooked — рецепт готовки c, каким его готовят: из основы или целиком.
func (b *builder) cooked(c *Cook) Recipe {
	r := b.recipes[c.RecipeID]
	if c.Base != nil {
		return r.assembled()
	}
	return r
}

// withBase — что будет, если поставить r в еду s (и части also вместо готовки own): ok — основы хватит и никто своей
// не лишится; harm — блюдо, которое без основы здесь не приготовить, останется без неё. До — ближайший срок запаса.
func (b *builder) withBase(s *slotState, r Recipe, also []*slotState, own string) (got *CookBase, harm bool) {
	if b.bases == nil || !r.link() {
		return nil, false
	}
	k := s.Key
	try := &Cook{ID: mealCookID(k), RecipeID: r.ID, Slot: &k, Date: k.Date, Parts: []Part{{Slot: k, Halves: s.Servings, Place: Now, BeforeSalt: s.ForKid}}}
	for _, o := range also {
		try.Parts = append(try.Parts, Part{Slot: o.Key, Halves: o.Servings, Place: Now, BeforeSalt: o.ForKid})
	}
	cooks := []*Cook{try}
	for _, c := range b.sortedCooks() {
		if c.ID != own && c.ID != try.ID {
			cooks = append(cooks, c)
		}
	}
	deal := b.bases.deal(cooks)
	got = deal[try]
	for _, c := range cooks[1:] {
		if c.Base != nil && !c.Fixed && deal[c] == nil {
			got = nil
			harm = harm || b.recipes[c.RecipeID].NoWare
		}
	}
	return got, harm
}

// baseCands — кандидаты шага с учётом основ: блюдо, для которого нет посуды, годится, если его соберут из запаса (С1), а
// блюдо, которое отняло бы такую основу у другого, — нет.
func (b *builder) baseCands(s *slotState, cands []Recipe, own string, ok func(Recipe) bool, also ...*slotState) []Recipe {
	if b.bases == nil {
		return cands
	}
	cands = slices.DeleteFunc(slices.Clone(cands), func(r Recipe) bool {
		_, harm := b.withBase(s, r, also, own)
		return harm
	})
	for _, r := range b.hidden {
		if !r.BaseWareOK || !r.link() || !b.fits(s, r) || !ok(r) {
			continue
		}
		if got, harm := b.withBase(s, r, also, own); got != nil && !harm {
			cands = append(cands, r)
		}
	}
	return cands
}

// baseBonus — основа блюда r лежит в запасе: плюс, как у продуктов «дома», тем больше, чем ближе её срок.
func (b *builder) baseBonus(day Date, r Recipe) int {
	best := Date(0)
	for _, p := range b.in.BasePacks {
		if p.RecipeID == r.BaseRecipe && p.CookID == "" && p.BestBefore >= day && (best == 0 || p.BestBefore < best) {
			best = p.BestBefore
		}
	}
	if best == 0 {
		return 0
	}
	return max(1, onHandSoftMax-int(best-day))
}

// keepsBase — с частями more готовка c не потеряет основу, из которой её собирают.
func (b *builder) keepsBase(c *Cook, more ...Part) bool {
	if b.bases == nil || c.Base == nil {
		return true
	}
	big := cloneCook(*c)
	big.Parts = append(big.Parts, more...)
	cooks := []*Cook{&big}
	for _, x := range b.sortedCooks() {
		if x.ID != c.ID {
			cooks = append(cooks, x)
		}
	}
	return b.bases.deal(cooks)[&big] != nil
}

// cookBase — день не укладывается в бюджет, а блюдо можно собрать из основы: раньше этой еды есть готовка впрок с
// местом — в ней партия основы, заготовками в морозилку (P14). Партия — по рецепту; морозилка меньше — сколько войдёт, но
// не меньше наименьшей разумной (С31). Под посуду партию не уменьшаем: про неё скажет предупреждение (P11).
func (b *builder) cookBase(c *Cook, _ int) bool {
	r := b.recipes[c.RecipeID]
	if b.bases == nil || !r.link() || c.Base != nil || r.BaseMin >= c.ActiveMin || b.holdsHardOnHand(c) || r.NoWare && !r.BaseWareOK {
		return false
	}
	base, ok := b.recipes[r.BaseRecipe]
	if !ok || !base.Active || base.NoWare || !base.IsBase || base.BatchPack <= 0 || base.BatchPacks <= 0 || !b.aheadOK(base, Freezer) {
		return false
	}
	n := min(base.BatchPacks, b.freezerLeft())
	if n < base.BatchPacks && (base.BatchLeast <= 0 || Halves(n)*base.BatchPack < base.BatchLeast) || n < 1 {
		return false
	}
	total := Halves(n) * base.BatchPack
	for i := len(b.preps) - 1; i >= 0; i-- {
		p := &b.preps[i]
		if !b.prepUsable(p) || p.end() > moment(c.Slot.Date, c.Slot.Time) || slices.Contains(p.NoBase, base.ID) || b.ahead(p, base.ID) ||
			!b.prepFits(p, base, total) {
			continue
		}
		cook := &Cook{ID: prepCookID(p, base.ID), RecipeID: base.ID, Mode: Ahead, Date: p.Date, Start: p.Start,
			ActiveMin: base.AheadMin(total), PersonID: p.PersonID}
		for range n {
			cook.Packs = append(cook.Packs, NewPack{Halves: base.BatchPack, Place: Freezer, BestBefore: p.Date.AddMonths(max(1, base.FreezerMonths))})
		}
		b.cooks[cook.ID] = cook
		b.applyBases()
		if c.Base != nil {
			return true
		}
		delete(b.cooks, cook.ID)
		b.applyBases()
	}
	return false
}

// ahead — рецепт в этот день уже готовят впрок: план или дом сам.
func (b *builder) ahead(p *PrepDay, recipe uint) bool {
	for _, c := range b.cooks {
		if c.Slot == nil && c.Date == p.Date && c.RecipeID == recipe {
			return true
		}
	}
	return false
}

// settleBases — итог: блюдо, которое план взял ради запаса, а основы ему не осталось и посуды нет, меняется на другое;
// новая партия основы, которая никому не нужна, не готовится.
func (b *builder) settleBases() {
	if b.bases == nil {
		return
	}
	for range len(b.cooks) + 1 {
		b.applyBases()
		again := false
		for _, c := range b.sortedCooks() {
			r := b.recipes[c.RecipeID]
			switch {
			case b.bases.pending(c):
				if !slices.ContainsFunc(b.sortedCooks(), func(x *Cook) bool { return x.Base != nil && x.Base.PrepCookID == c.ID }) {
					delete(b.cooks, c.ID)
					again = true
				}
			case b.keep[c.ID] || c.Fixed:
			case c.Slot != nil && r.NoWare && r.link() && c.Base == nil && !b.pinned[c.ID]:
				if own := b.byKey[*c.Slot]; own != nil && own.Prefer != r.ID {
					b.replaceBaseless(c, own)
					again = true
				}
			}
			if again {
				break
			}
		}
		if !again {
			return
		}
	}
}

// replaceBaseless — другое блюдо вместо c для всех её еды; нет такого — место пустое, с причиной.
func (b *builder) replaceBaseless(c *Cook, own *slotState) {
	var slots, also []*slotState
	for _, p := range c.Parts {
		if s := b.byKey[p.Slot]; s != nil {
			slots = append(slots, s)
			if s != own {
				also = append(also, s)
			}
		}
	}
	r, why := b.pick(own, b.candidates(own, func(r Recipe) bool {
		for _, p := range c.Parts {
			s := b.byKey[p.Slot]
			if s == nil || !slices.Contains(s.DishTypes, r.DishTypeID) || s.ForKid && !r.KidOK ||
				p.Place == Fridge && int(s.Key.Date-c.Date) > portionWindow(r, s.ForKid) ||
				r.KeepsDays < 1 && p.Slot.meal() != c.Slot.meal() && !(s.ForKid && p.Place == Now) {
				return false
			}
		}
		return true
	}), also...)
	if r == nil {
		delete(b.cooks, c.ID)
		for _, s := range slots {
			s.out.Reasons = nil
			b.set(s, Source{Kind: SourceNone}, 0, noSource(s, WhyNoRecipe))
		}
		return
	}
	c.RecipeID, c.ActiveMin, c.Base = r.ID, r.Minutes(), nil
	for _, s := range slots {
		s.out.RecipeID = r.ID
	}
	own.out.Reasons = repicked(own.out.Reasons, why)
}

// --- план после сверки ---

// liveBases — готовки основ плана: ту, что уже стоит в днях, берём оттуда, а убранную, прошедшую и потерявшую день
// готовки впрок — убираем.
func (d *dealer) liveBases(cooks []Cook) []Cook {
	var out []Cook
	for _, c := range cooks {
		if !d.baseCook(&c) || len(c.Parts) > 0 || d.pending(&c) {
			out = append(out, c)
		}
	}
	return out
}

// withoutBases — связей больше нет (основу убрали из дома, флаг пачки сняли): блюда снова готовят целиком, а готовок
// основ, которых нет в днях, не будет.
func withoutBases(in Input, cooks []Cook) []Cook {
	if !slices.ContainsFunc(cooks, func(c Cook) bool { return c.Base != nil }) {
		return cooks
	}
	recipes := map[uint]Recipe{}
	for _, r := range in.Recipes {
		recipes[r.ID] = r
	}
	var out []Cook
	for _, c := range cooks {
		if c.Slot == nil && len(c.Parts) == 0 && !c.Fixed && recipes[c.RecipeID].IsBase {
			continue
		}
		if c.Base != nil && !c.Fixed {
			c.Base, c.ActiveMin = nil, recipes[c.RecipeID].Minutes()
		}
		out = append(out, c)
	}
	return out
}

// Rebase приводит план к тому, что решила сверка (batches.syncBases): кому отложена основа, сколько минут, какие готовки
// основ стоят в днях. Блюда, источники и остальные готовки не меняются. Дом без основ — план как был.
func Rebase(p Plan, in Input) Plan {
	d := newDealer(in)
	if d == nil {
		if out := withoutBases(in, p.Cooks); !reflect.DeepEqual(out, p.Cooks) {
			p.Cooks = out
			return p.recount(in)
		}
		return p
	}
	d.read(p)
	days := map[string]Cook{}
	for _, c := range in.Cooks {
		days[c.ID] = c
	}
	live := d.liveBases(p.Cooks)
	changed := len(live) != len(p.Cooks)
	var ptrs []*Cook
	for _, c := range live {
		c = cloneCook(c)
		if x, ok := days[c.ID]; ok && c.Fixed && (!reflect.DeepEqual(c.Base, x.Base) || c.Base != nil && c.ActiveMin != x.ActiveMin) {
			c.Base, c.ActiveMin, changed = x.Base, x.ActiveMin, true
		}
		ptrs = append(ptrs, &c)
	}
	for _, c := range in.Cooks {
		if d.baseCook(&c) && len(c.Parts) == 0 {
			c = cloneCook(c)
			c.Fixed = true
			ptrs = append(ptrs, &c)
			changed = changed || !slices.ContainsFunc(p.Cooks, func(x Cook) bool { return x.ID == c.ID })
		}
	}
	if len(d.settle(ptrs)) == 0 && !changed {
		return p
	}
	out := p
	out.Cooks = make([]Cook, 0, len(ptrs))
	for _, c := range ptrs {
		out.Cooks = append(out.Cooks, *c)
	}
	slices.SortStableFunc(out.Cooks, func(x, y Cook) int {
		return cmp.Or(cmp.Compare(x.Date, y.Date), cmp.Compare(x.ReadyBy, y.ReadyBy), cmp.Compare(x.ID, y.ID))
	})
	return out.recount(in)
}

// recount — минуты дней и «больше бюджета» по готовкам плана.
func (p Plan) recount(in Input) Plan {
	b := &builder{in: in, r: withDefaults(in.Rules), cooks: map[string]*Cook{}}
	for i := range p.Cooks {
		b.cooks[p.Cooks[i].ID] = &p.Cooks[i]
	}
	p.Minutes = b.minutes()
	p.Warnings = slices.DeleteFunc(slices.Clone(p.Warnings), func(r Reason) bool { return r.Code == WarnOverBudget })
	p.Warnings = append(p.Warnings, overBudget(p.Minutes)...)
	return p
}

// --- проверка ---

// bases — основа не блюдо (кроме решения человека), а обещанного едам не больше, чем есть и будет приготовлено.
func (v *validator) bases() {
	d := newDealer(v.in)
	if !v.in.PrepLink {
		return
	}
	chosen := map[string]bool{} // готовки, чьё блюдо решил человек; их части — тоже его решение
	for _, c := range v.p.Cooks {
		if c.Slot != nil {
			s := v.slots[*c.Slot]
			chosen[c.ID] = c.Fixed || s.Pin == c.RecipeID || s.Prefer == c.RecipeID
		}
	}
	for _, sp := range v.p.Slots {
		s, ok := v.slots[sp.Key]
		if ok && !sp.Fixed && v.recipes[sp.RecipeID].IsBase && s.Pin != sp.RecipeID && s.Prefer != sp.RecipeID && !chosen[sp.Source.CookID] &&
			(sp.Source.Kind == SourceCook || sp.Source.Kind == SourcePart) {
			v.fail("base", "slot %s: recipe %d is a base, not a dish", sp.Key, sp.RecipeID)
		}
	}
	if d == nil {
		return
	}
	d.read(v.p)
	var cooks []*Cook
	for i := range v.p.Cooks {
		cooks = append(cooks, &v.p.Cooks[i])
	}
	have, promised := map[uint]Halves{}, map[uint]Halves{}
	var order []uint
	for _, p := range d.supplies(cooks) {
		if !p.used {
			have[p.RecipeID] += p.Halves
		}
	}
	for _, c := range cooks {
		if _, ok := d.slot(c); !ok || c.Base == nil {
			continue
		}
		if c.Base.RecipeID != d.recipes[c.RecipeID].BaseRecipe || c.Base.Halves < d.recipes[c.RecipeID].baseNeed(d.total(c)) {
			v.fail("base", "cook %s: %d halves of recipe %d promised", c.ID, c.Base.Halves, c.Base.RecipeID)
		}
		if promised[c.Base.RecipeID] == 0 {
			order = append(order, c.Base.RecipeID)
		}
		promised[c.Base.RecipeID] += c.Base.Halves
	}
	for _, id := range order {
		if promised[id] > have[id] {
			v.fail("base", "recipe %d: %d halves promised, %d available", id, promised[id], have[id])
		}
	}
}
