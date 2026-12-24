package weekplan

import (
	"fmt"
	"slices"
	"sort"
	"time"
)

// Build собирает план недели (PRD 6.4): фаза А (спрос) и фаза Б (шаги 1–8) в фиксированном порядке.
// Один и тот же вход и seed дают тот же план; порядок входных списков не важен.
func Build(in Input) Plan {
	b := newBuilder(in, nil)
	b.run()
	return b.plan()
}

type slotState struct {
	Slot
	out    SlotPlan
	locked bool // зафиксировано (H8): закреплено, приготовлено, прошло или вне пересобираемой компоненты
	// mainType — основной тип блюда (первый во входе; DishTypes отсортированы).
	mainType uint
	prep     *PrepDay // шаг 1: пакета нет — спрос на этот день заготовки
	kidOff   bool     // детский запас выключен → готовим здесь
}

type packState struct {
	Pack
	used bool
}

type builder struct {
	in      Input
	r       Rules
	now     int64
	slots   []*slotState
	byKey   map[SlotKey]*slotState
	recipes map[uint]Recipe
	pool    []Recipe // «Сейчас готовим» и посуды хватает, по id
	hidden  []Recipe // «Сейчас готовим», но посуды нет (NoWare)
	packs   []*packState
	preps   []PrepDay
	cooks   map[string]*Cook
	keep    map[string]bool // готовки, которые не меняются: приготовленные и вне компоненты Replan
	pinned  map[string]bool // готовки закреплённых слотов: рецепт и место не меняются
	history []Served
	onHand  []onHandItem // продукты «дома» (6.8), по ключу
	bases   *dealer      // раздача основ; nil — в доме их нет
	repairs []Reason     // починки «ничего лишнего» (NEW-02): предупреждения плана
}

func newBuilder(in Input, frozen *Plan) *builder {
	b := &builder{in: in, r: withDefaults(in.Rules), byKey: map[SlotKey]*slotState{}, recipes: map[uint]Recipe{},
		cooks: map[string]*Cook{}, keep: map[string]bool{}, pinned: map[string]bool{}}
	if !in.Now.IsZero() {
		b.now = momentOf(in.Now, in.Location)
	}
	// Фаза А: всё по фиксированному порядку, независимо от порядка входа.
	for _, s := range in.Slots {
		if _, dup := b.byKey[s.Key]; dup {
			continue
		}
		main := uint(0)
		if len(s.DishTypes) > 0 {
			main = s.DishTypes[0]
		}
		s.DishTypes = slices.Clone(s.DishTypes)
		slices.Sort(s.DishTypes)
		st := &slotState{Slot: s, mainType: main, out: SlotPlan{Key: s.Key, Servings: s.Servings, ForKid: s.ForKid}}
		b.slots = append(b.slots, st)
		b.byKey[s.Key] = st
	}
	sort.Slice(b.slots, func(i, j int) bool { return b.slots[i].Key.less(b.slots[j].Key) })
	for _, r := range in.Recipes {
		if _, dup := b.recipes[r.ID]; dup {
			continue
		}
		b.recipes[r.ID] = r
		switch {
		case r.IsBase:
		case r.Active && r.NoWare:
			b.hidden = append(b.hidden, r)
		case r.Active:
			b.pool = append(b.pool, r)
		}
	}
	sort.Slice(b.pool, func(i, j int) bool { return b.pool[i].ID < b.pool[j].ID })
	for _, p := range in.Stock {
		b.packs = append(b.packs, &packState{Pack: p})
	}
	sort.Slice(b.packs, func(i, j int) bool {
		x, y := b.packs[i], b.packs[j]
		if x.BestBefore != y.BestBefore {
			return x.BestBefore < y.BestBefore
		}
		if x.CookedOn != y.CookedOn {
			return x.CookedOn < y.CookedOn
		}
		return x.ID < y.ID
	})
	b.preps = slices.Clone(in.PrepDays)
	sort.Slice(b.preps, func(i, j int) bool {
		return moment(b.preps[i].Date, b.preps[i].Start) < moment(b.preps[j].Date, b.preps[j].Start)
	})
	b.history = slices.Clone(in.History)
	b.onHand = onHandItems(in.OnHand, Date(b.now/1440))
	b.bases = newDealer(in)
	b.lock(frozen)
	b.applyBases()
	return b
}

func withDefaults(r Rules) Rules {
	d := DefaultRules()
	if r.BudgetMin == 0 {
		r.BudgetMin = d.BudgetMin
	}
	if r.FreshDinners == 0 {
		r.FreshDinners = d.FreshDinners
	}
	if r.AdultMaxRepeats == 0 {
		r.AdultMaxRepeats = d.AdultMaxRepeats
	}
	if r.KidMaxRepeats == 0 {
		r.KidMaxRepeats = d.KidMaxRepeats
	}
	if r.RefusalWeeks == 0 {
		r.RefusalWeeks = d.RefusalWeeks
	}
	if r.FridgeDays == 0 {
		r.FridgeDays = d.FridgeDays
	}
	if r.PrepCleanupMin == 0 {
		r.PrepCleanupMin = d.PrepCleanupMin
	}
	if r.PrepMaxCooks == 0 {
		r.PrepMaxCooks = d.PrepMaxCooks
	}
	return r
}

// lock — фаза А: зафиксированное (H8) выходит из подбора. frozen — для Replan: всё вне компоненты.
func (b *builder) lock(frozen *Plan) {
	if frozen != nil {
		for _, c := range frozen.Cooks {
			c := cloneCook(c)
			b.cooks[c.ID] = &c
			b.keep[c.ID] = true
		}
		for _, sp := range frozen.Slots {
			if s := b.byKey[sp.Key]; s != nil {
				s.out = cloneSlotPlan(sp)
				s.locked = true
				// Время идёт: еда, прошедшая с прошлой сборки, теперь зафиксирована (H8).
				if moment(sp.Key.Date, sp.Key.Time) <= b.now {
					s.out.Fixed = true
				}
			}
		}
	}
	fixed := slices.Clone(b.in.Cooks)
	sort.Slice(fixed, func(i, j int) bool { return fixed[i].ID < fixed[j].ID })
	for _, c := range fixed {
		c := cloneCook(c)
		c.Fixed = true
		b.cooks[c.ID] = &c // свежая версия приготовленного важнее копии из прошлого плана («Вышло меньше»)
		b.keep[c.ID] = true
		for _, p := range c.Parts {
			s := b.byKey[p.Slot]
			if s == nil || s.locked {
				continue
			}
			src := Source{Kind: SourcePart, CookID: c.ID, Place: p.Place, BeforeSalt: p.BeforeSalt}
			if c.Slot != nil && *c.Slot == p.Slot {
				src = Source{Kind: SourceCook, CookID: c.ID}
			}
			s.out.Source, s.out.RecipeID, s.out.Fixed, s.locked = src, c.RecipeID, true, true
			s.out.Reasons = []Reason{{Code: ReasonFixed}}
		}
	}
	for _, p := range b.packs {
		if p.ReservedFor == nil {
			continue
		}
		p.used = true
		if s := b.byKey[*p.ReservedFor]; s != nil && s.locked && s.out.Source.Kind == SourcePack && s.out.Source.PackID == p.ID {
			s.out.Fixed = true // пакет из прошлого плана с тех пор зарезервирован (H8)
		}
		// Закреплённый рецепт — правка человека, она важнее резерва; пакет остаётся занятым (его отпускает хранение плана).
		if s := b.byKey[*p.ReservedFor]; s != nil && !s.locked && (s.Pin == 0 || moment(s.Key.Date, s.Key.Time) <= b.now) {
			s.out.Source = Source{Kind: SourcePack, PackID: p.ID, Place: p.Place, BeforeSalt: p.BeforeSalt}
			s.out.RecipeID, s.out.Fixed, s.locked = p.RecipeID, true, true
			s.out.Reasons = []Reason{{Code: ReasonFixed}}
		}
	}
	// Пакеты, которые уже стоят в замороженных слотах Replan, заняты.
	for _, s := range b.slots {
		if s.locked && s.out.Source.Kind == SourcePack {
			for _, p := range b.packs {
				if p.ID == s.out.Source.PackID {
					p.used = true
				}
			}
		}
	}
	for _, s := range b.slots {
		if s.locked {
			continue
		}
		if moment(s.Key.Date, s.Key.Time) <= b.now {
			s.locked, s.out.Fixed = true, true
			s.out.Source = Source{Kind: SourceNone}
			if s.Feed == FeedNoCook {
				s.out.Source = Source{Kind: SourceNoCook}
			}
			s.out.Reasons = []Reason{{Code: ReasonPast}}
			continue
		}
		if s.Pin != 0 {
			if r, ok := b.recipes[s.Pin]; s.ForKid && (!ok || !r.KidOK) {
				s.locked, s.out.Fixed = true, true // солёное малышу не ставится никогда (H4), даже закреплённое
				b.set(s, Source{Kind: SourceNone}, 0, noSource(s, WhyPinNotKid))
				continue
			}
			why := Reason{Code: ReasonPinned}
			if s.Shown {
				why = Reason{Code: ReasonInDay} // уже стоит в дне, а не закреплено человеком: причина честная
			}
			if b.joinShownRun(s, why) {
				continue
			}
			c := b.newMealCook(s, s.Pin, Once, why)
			b.pinned[c.ID] = true
			s.locked, s.out.Fixed = true, true
		}
	}
}

func (b *builder) run() {
	for _, s := range b.free() {
		if s.Feed == FeedNoCook {
			b.set(s, Source{Kind: SourceNoCook}, 0, Reason{Code: ReasonNoCook})
		}
	}
	b.stepStock()    // шаг 1
	b.stepAnchors()  // шаг 2
	b.stepFromMeal() // шаг 3
	b.stepPrep()     // шаг 5 раньше шага 4: детское место в дне заготовки занимается первым
	if b.in.PrepLink {
		b.stepPrepFromMenu() // CR-16: еда на несколько дней из меню — в готовку впрок
	}
	b.applyBases()
	b.stepBudget()    // шаги 4 и 6
	b.stepLeftovers() // обед — остаток вчерашнего ужина: после бюджета, чтобы ужин с остатком бюджет ещё мог поменять
	b.stepUnmet()
	if b.in.PrepLink {
		b.stepSides()   // NEW-06: к готовой еде «нужен гарнир» — свежий гарнир
		b.stepPotRest() // NEW-09: остаток большой кастрюли — заготовками, если П-3 разрешает
		b.repair()      // NEW-02: ничего лишнего, даже если шаг или прошлый план нарушили П-3
		b.settleBases() // после починок: от частей готовки зависит, сколько ей нужно основы
	}
}

// free — слоты без источника, которые автоплан может менять, по порядку фазы А.
func (b *builder) free() []*slotState {
	var out []*slotState
	for _, s := range b.slots {
		if !s.locked && s.out.Source.Kind == "" {
			out = append(out, s)
		}
	}
	return out
}

func (b *builder) set(s *slotState, src Source, recipe uint, reasons ...Reason) {
	s.out.Source, s.out.RecipeID = src, recipe
	s.out.Reasons = append(s.out.Reasons, reasons...)
}

// --- шаг 1: из запаса ---

func (b *builder) stepStock() {
	for _, s := range b.free() {
		if s.Feed != FeedStock {
			continue
		}
		if s.ForKid && !b.r.KidStockEnabled {
			if s.FallbackNoCook {
				b.set(s, Source{Kind: SourceNoCook}, 0, Reason{Code: ReasonKidStockOff})
			} else {
				s.kidOff = true // готовим здесь «сразу» на шаге 2
			}
			continue
		}
		if p, pen := b.pickPack(s); p != nil {
			b.usePack(s, p, pen...)
			continue
		}
		s.prep = b.prepFor(s)
	}
	if b.in.PrepLink {
		b.stepPacksAnywhere() // CR-06: готовое — в любую подходящую еду
	}
}

func (b *builder) usePack(s *slotState, p *packState, extra ...Reason) {
	p.used = true
	b.set(s, Source{Kind: SourcePack, PackID: p.ID, Place: p.Place, BeforeSalt: p.BeforeSalt}, p.RecipeID,
		append([]Reason{{Code: ReasonFromStock, Params: map[string]any{"pack_id": p.ID, "best_before": p.BestBefore.String()}}}, extra...)...)
}

// pickPack — пакет по порядку «съесть до» ↑, приготовлено ↑, id ↑; пакеты со штрафом — после.
func (b *builder) pickPack(s *slotState) (*packState, []Reason) {
	var best *packState
	var bestPen []Reason
	for _, p := range b.packs {
		if p.used || !b.packFits(s, p.Pack) {
			continue
		}
		pen := b.penalties(s, p.RecipeID)
		if best == nil || cost(pen) < cost(bestPen) {
			best, bestPen = p, pen
		}
	}
	return best, bestPen
}

// packFits — пакет годится еде целиком: тип, количество, срок (H5), малышу — до соли (H4), размороженный — не дольше
// 24 ч после «Достать» (H3). Холодильник «до завтра» малышу можно (ответ специалиста 10.12.2026): срок — в BestBefore.
func (b *builder) packFits(s *slotState, p Pack) bool {
	if b.recipes[p.RecipeID].IsBase { // основу сами блюдом не ставим
		return false
	}
	if !slices.Contains(s.DishTypes, p.DishTypeID) || p.Halves < s.Servings || s.Key.Date > p.BestBefore {
		return false
	}
	if b.in.PrepLink && !servingsFit(p, s) { // П-5: порций ровно или больше не более чем на ½
		return false
	}
	switch p.Place {
	case Freezer:
		if takeOut(s.Key) < b.now {
			return false
		}
	case Fridge:
		if s.ForKid && !thawedInTime(p, s.Key, b.in.Location) {
			return false
		}
	default:
		return false
	}
	if s.ForKid {
		if !p.BeforeSalt {
			return false
		}
		if r, ok := b.recipes[p.RecipeID]; !ok || !r.KidOK { // рецепт удалён — малышу такой пакет не ставим
			return false
		}
	}
	return true
}

// thawedInTime — пакет не размораживается или до еды малыша не больше 24 ч после «Достать» (H3). Время прошедшее, а
// не «по стенке», как у models.PackExpired: в ночь перевода часов на зимнее время 23,5 ч по стенке — это 24,5 ч.
func thawedInTime(p Pack, k SlotKey, loc *time.Location) bool {
	if p.TakenOut.IsZero() {
		return true
	}
	if loc == nil {
		loc = time.UTC
	}
	d := k.Date.Time()
	meal := time.Date(d.Year(), d.Month(), d.Day(), int(k.Time)/60, int(k.Time)%60, 0, 0, loc)
	return !meal.After(p.TakenOut.Add(thawLimit * time.Minute))
}

// prepFor — ближайший предыдущий день заготовки, пакет которого успеет к еде (H1): конец сессии не позже «Достать».
func (b *builder) prepFor(s *slotState) *PrepDay {
	var out *PrepDay
	for i := range b.preps {
		p := &b.preps[i]
		if b.prepUsable(p) && p.end() <= takeOut(s.Key) {
			out = p
		}
	}
	return out
}

func (b *builder) prepUsable(p *PrepDay) bool {
	return p.Working && moment(p.Date, p.Start) > b.now && p.DurationMin > 0
}

// --- шаг 2: взрослые якоря ---

func (b *builder) stepAnchors() {
	for _, s := range b.free() {
		if s.Feed != FeedCook && !s.kidOff || s.out.Source.Kind != "" { // занят днём блюда на несколько дней (NEW-09)
			continue
		}
		cands := b.candidates(s, func(Recipe) bool { return true })
		if p, ok := b.recipes[s.Prefer]; ok && p.Active && (p.NoWare || p.IsBase) && b.fits(s, p) {
			cands = append(cands, p) // блюдо уже показано в дне: ни посуда, ни то, что это основа, его не убирает
		}
		cands = b.baseCands(s, cands, "", func(Recipe) bool { return true }, b.dependents(s)...)
		r, why := b.pick(s, cands, b.dependents(s)...)
		if i := slices.IndexFunc(cands, func(c Recipe) bool { return c.ID == s.Prefer }); s.Prefer != 0 && i >= 0 {
			r, why = &cands[i], []Reason{{Code: ReasonInDay}} // CR-02: блюдо дня остаётся, пока ничего лучше нет
		}
		if r == nil {
			b.set(s, Source{Kind: SourceNone}, 0, append([]Reason{noSource(s, WhyNoRecipe)}, b.noWare(s, func(Recipe) bool { return true })...)...)
			continue
		}
		extra := why
		if s.kidOff {
			extra = append([]Reason{{Code: ReasonKidStockOff}}, extra...)
		}
		c := b.newMealCook(s, r.ID, Regular, extra...)
		b.applyBases()
		if !s.kidOff {
			b.extendRun(s, c)
		}
	}
}

func noSource(s *slotState, why string) Reason {
	return Reason{Code: ReasonNoSource, Params: map[string]any{"slot": s.Key.String(), "why": why}}
}

// candidates — рецепты пула, которые можно поставить в слот (fits) и которые принимает шаг (ok).
func (b *builder) candidates(s *slotState, ok func(Recipe) bool) []Recipe {
	var out []Recipe
	for _, r := range b.pool {
		if b.fits(s, r) && ok(r) {
			out = append(out, r)
		}
	}
	return out
}

// dependents — детские слоты «часть этой еды» (шаг 3): их штрафы считаются при выборе якоря.
func (b *builder) dependents(s *slotState) []*slotState {
	var out []*slotState
	for _, o := range b.slots {
		if o.Feed == FeedFromMeal && !o.locked && o.out.Source.Kind == "" && o.Key.Date == s.Key.Date && o.FeedFrom == s.Key.RoutineID && b.anchorOf(o) == s {
			out = append(out, o)
		}
	}
	return out
}

// pick — рецепт с лучшей оценкой (rate: штрафы минус бонусы), при равенстве — дольше всех не стоял, случайно с
// seed, id. also — другие слоты той же готовки (детская часть): их штрафы тоже считаются.
func (b *builder) pick(s *slotState, cands []Recipe, also ...*slotState) (*Recipe, []Reason) {
	return b.pickOn(s.Key.Date, s, cands, also...)
}

// pickOn — pick для готовки в день day (день заготовки раньше еды): продукты «дома» тратятся в день готовки.
func (b *builder) pickOn(day Date, s *slotState, cands []Recipe, also ...*slotState) (*Recipe, []Reason) {
	type ranked struct {
		r     Recipe
		why   []Reason
		score int
		near  int
		rnd   uint64
	}
	own := ""
	if s.out.Source.Kind == SourceCook {
		own = s.out.Source.CookID
	}
	var best *ranked
	for _, r := range cands {
		near, _ := b.gap(s, r.ID, also)
		c := ranked{r: r, near: near, rnd: mix(b.in.Seed, s.Key, r.ID)}
		c.score, c.why = b.rate(day, s, r, also, own)
		if best == nil || c.score < best.score ||
			c.score == best.score && (c.near > best.near || c.near == best.near && (c.rnd < best.rnd || c.rnd == best.rnd && c.r.ID < best.r.ID)) {
			cc := c
			best = &cc
		}
	}
	if best == nil {
		return nil, nil
	}
	return &best.r, best.why
}

const never = 1 << 30

// repicked — причины после повторного выбора рецепта: прежние «выбран» и штрафы заменяются новыми, остальные остаются.
func repicked(old, why []Reason) []Reason {
	var out []Reason
	for _, r := range old {
		switch r.Code {
		case ReasonPicked, ReasonRepeatOverLimit, ReasonKidRefused, ReasonKidConsecutive, ReasonUsesOnHand, ReasonLoved,
			ReasonNewRecipe, ReasonQuick, ReasonRepeatClose, ReasonNewOverCap, ReasonSlowWeekday, ReasonProteinClose,
			ReasonBaseRepeat, ReasonHeavyClose, ReasonSharesFresh, ReasonLateFresh:
		default:
			out = append(out, r)
		}
	}
	return append(out, why...)
}

// mix — детерминированное «случайно» от seed, слота и рецепта (splitmix64).
func mix(seed uint64, k SlotKey, recipe uint) uint64 {
	x := seed ^ uint64(k.RoutineID)*0x9E3779B97F4A7C15 ^ uint64(uint32(k.Date))<<20 ^ uint64(k.Time)<<8 ^ uint64(k.Position) ^ uint64(recipe)*0xBF58476D1CE4E5B9
	x += 0x9E3779B97F4A7C15
	x = (x ^ x>>30) * 0xBF58476D1CE4E5B9
	x = (x ^ x>>27) * 0x94D049BB133111EB
	return x ^ x>>31
}

func mealCookID(k SlotKey) string { return "m:" + k.String() }

func prepCookID(p *PrepDay, recipe uint) string {
	return fmt.Sprintf("p:%s/%s/%d", p.Date, p.Start, recipe)
}

func (b *builder) newMealCook(s *slotState, recipe uint, mode Mode, reasons ...Reason) *Cook {
	k := s.Key
	c := &Cook{ID: mealCookID(k), RecipeID: recipe, Mode: mode, Slot: &k, Date: k.Date, ActiveMin: b.recipes[recipe].Minutes(),
		PersonID: s.CookID, Parts: []Part{{Slot: k, Halves: s.Servings, Place: Now, BeforeSalt: s.ForKid}}}
	b.cooks[c.ID] = c
	b.set(s, Source{Kind: SourceCook, CookID: c.ID}, recipe, reasons...)
	return c
}

// --- шаг 3: детский ужин из семейного ---

func (b *builder) stepFromMeal() {
	for _, s := range b.free() {
		if s.Feed != FeedFromMeal {
			continue
		}
		anchor := b.anchorOf(s)
		var c *Cook
		if anchor != nil && anchor.out.Source.Kind == SourceCook {
			c = b.cooks[anchor.out.Source.CookID]
		}
		why := WhyNoAnchor
		if c != nil && mealsFed(c, s.Key) > 3 { // H7
			c, why = nil, WhyAnchorFull
		}
		if c != nil && !b.keep[c.ID] {
			if !b.fitsKidPart(s, b.recipes[c.RecipeID]) && !b.pinned[c.ID] && !anchor.locked {
				b.swapForKid(s, anchor, c)
			}
			kid := Part{Slot: s.Key, Halves: s.Servings, Place: Now, BeforeSalt: s.ForKid}
			if b.fitsKidPart(s, b.recipes[c.RecipeID]) && (!b.recipes[c.RecipeID].NoWare || b.keepsBase(c, kid)) {
				c.Parts = append(c.Parts, kid)
				b.set(s, Source{Kind: SourcePart, CookID: c.ID, Place: Now, BeforeSalt: s.ForKid}, c.RecipeID,
					Reason{Code: ReasonKidFromMeal, Params: map[string]any{"cook_id": c.ID}})
				continue
			}
			why = WhyNotKidOK
		}
		// Якорь не годится: пакет из запаса, иначе предупреждение.
		if s.ForKid && b.r.KidStockEnabled {
			if p, pen := b.pickPack(s); p != nil {
				b.usePack(s, p, append(pen, Reason{Code: WarnKidNoKidOK, Params: map[string]any{"why": why}})...)
				continue
			}
		}
		reasons := []Reason{noSource(s, why)}
		if why == WhyNoAnchor {
			reasons = append(reasons, copyWare(anchor)...)
		}
		b.set(s, Source{Kind: SourceNone}, 0, reasons...)
	}
}

func (b *builder) fitsKidPart(s *slotState, r Recipe) bool {
	if !slices.Contains(s.DishTypes, r.DishTypeID) {
		return false
	}
	return !s.ForKid || r.KidOK
}

// anchorOf — блюдо еды FeedFrom того же дня: с тем же номером, иначе первое подходящее по типу.
func (b *builder) anchorOf(s *slotState) *slotState {
	var first *slotState
	for _, o := range b.slots {
		if o == s || o.Key.RoutineID != s.FeedFrom || o.Key.Date != s.Key.Date || o.ForKid {
			continue
		}
		if o.Key.Position == s.Key.Position {
			return o
		}
		if first == nil && o.out.RecipeID != 0 && slices.Contains(s.DishTypes, b.recipes[o.out.RecipeID].DishTypeID) {
			first = o
		}
	}
	return first
}

// swapForKid — якорь не «малышу можно»: другой рецепт по шагу 2 (с причиной замены).
func (b *builder) swapForKid(kid, anchor *slotState, c *Cook) {
	if len(c.Parts) != 1 {
		return
	}
	ok := func(r Recipe) bool { return b.fitsKidPart(kid, r) }
	r, why := b.pick(anchor, b.baseCands(anchor, b.candidates(anchor, ok), c.ID, ok, kid), kid)
	if r == nil {
		return
	}
	from := c.RecipeID
	c.RecipeID, c.ActiveMin, c.Base = r.ID, r.Minutes(), nil
	anchor.out.RecipeID = r.ID
	anchor.out.Reasons = append(repicked(anchor.out.Reasons, why), Reason{Code: ReasonAnchorForKid, Params: map[string]any{"from_recipe": from}})
	b.applyBases()
}

// --- шаг 5: содержимое дня заготовки ---

func (b *builder) stepPrep() {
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
		var groups [][]*slotState
		for _, s := range b.free() {
			if s.prep != p {
				continue
			}
			placed := false
			for gi, g := range groups {
				if g[0].ForKid == s.ForKid && slices.Equal(g[0].DishTypes, s.DishTypes) {
					groups[gi] = append(g, s)
					placed = true
					break
				}
			}
			if !placed {
				groups = append(groups, []*slotState{s})
			}
		}
		for _, g := range groups {
			b.fillPrep(p, g, i == last)
		}
	}
}

func (b *builder) fillPrep(p *PrepDay, group []*slotState, last bool) {
	head := group[0]
	ok := func(r Recipe) bool { return r.MakeAhead && r.FreezerOK && b.cooks[prepCookID(p, r.ID)] == nil }
	if b.in.PrepLink { // CR-15: каждая часть по месту, где лежит до еды; детский буфер — в морозилку
		buffer := last && head.ForKid && b.r.KidBuffer > 0
		ok = func(r Recipe) bool {
			if b.cooks[prepCookID(p, r.ID)] != nil || buffer && !b.aheadOK(r, Freezer) || !b.componentOK(p, r) {
				return false
			}
			for _, s := range group {
				if !b.aheadOK(r, b.placeFrom(p, s, r)) {
					return false
				}
			}
			return true
		}
	}
	var chosen []Recipe
	var why [][]Reason
	most := Halves(0) // столько порций у рецепта точно не больше: по ним считаем минуты партии
	for _, s := range group {
		most += s.Servings
	}
	if last && head.ForKid {
		most += Halves(max(0, b.r.KidBuffer)) * head.Servings
	}
	for len(chosen) < 2 {
		var fit []Recipe
		for _, r := range b.candidates(head, ok) {
			if !slices.ContainsFunc(chosen, func(c Recipe) bool { return c.ID == r.ID }) && b.prepFits(p, r, most, chosen...) {
				fit = append(fit, r)
			}
		}
		r, w := b.pickOn(p.Date, head, fit)
		if r == nil {
			break
		}
		chosen, why = append(chosen, *r), append(why, w)
	}
	if len(chosen) == 0 {
		return
	}
	cooks := make([]*Cook, len(chosen))
	for i, r := range chosen {
		c := &Cook{ID: prepCookID(p, r.ID), RecipeID: r.ID, Mode: Ahead, Date: p.Date, Start: p.Start,
			ActiveMin: b.prepMin(r, most), PersonID: p.PersonID, Reasons: why[i]}
		if len(chosen) == 1 && head.ForKid {
			c.Reasons = append(c.Reasons, Reason{Code: ReasonSingleKidRecipe})
		}
		b.cooks[c.ID] = c
		cooks[i] = c
	}
	for i, s := range group {
		c, r := cooks[i%len(cooks)], chosen[i%len(chosen)]
		place := b.placeFrom(p, s, r)
		c.Parts = append(c.Parts, Part{Slot: s.Key, Halves: s.Servings, Place: place, BeforeSalt: s.ForKid})
		b.set(s, Source{Kind: SourcePart, CookID: c.ID, Place: place, BeforeSalt: s.ForKid}, r.ID,
			Reason{Code: ReasonFromPrep, Params: map[string]any{"cook_id": c.ID, "prep_date": p.Date.String()}})
	}
	if !last || !head.ForKid {
		return
	}
	// Буфер детских пакетов — в последний день заготовки недели, за вычетом того, что уже лежит в запасе.
	n := b.r.KidBuffer
	for _, pk := range b.packs {
		if !pk.used && pk.ReservedFor == nil && pk.BestBefore >= b.in.Week+7 && b.packFits(head, pk.Pack) {
			n--
		}
	}
	n = min(n, b.freezerLeft())
	for i := 0; i < n; i++ {
		c, r := cooks[(len(group)+i)%len(cooks)], chosen[(len(group)+i)%len(chosen)]
		c.Packs = append(c.Packs, NewPack{Halves: head.Servings, Place: Freezer, BestBefore: kidFreezerUntil(p.Date, r), BeforeSalt: true})
	}
	if n > 0 {
		cooks[0].Reasons = append(cooks[0].Reasons, Reason{Code: ReasonBuffer, Params: map[string]any{"packs": n}})
	}
}

// kidFreezerUntil — до какого дня детский пакет лежит в морозилке: срок рецепта (неизвестен — месяц), но не больше
// KidFreezerMonths (ответ специалиста 10.12.2026).
func kidFreezerUntil(d Date, r Recipe) Date {
	m := r.FreezerMonths
	if m <= 0 {
		m = 1
	}
	return d.AddMonths(min(m, KidFreezerMonths))
}

// aheadOK — рецепт можно приготовить в день готовки впрок, если часть лежит до еды в place (CR-15). Без флага
// пачки — по make_ahead, как было. С флагом make_ahead не читаем: keeps_days = 0 — никогда (П-3), в холодильник —
// keeps_days ≥ 2 и не сырая рыба или курица (CR-16: их впрок только маринуют или морозят), в морозилку — freezer_ok,
// в тот же день — keeps_days ≥ 1.
func (b *builder) aheadOK(r Recipe, place Place) bool {
	if !b.in.PrepLink {
		return r.MakeAhead
	}
	switch {
	case r.KeepsDays < 1:
		return false
	case place == Freezer:
		return r.FreezerOK
	case place == Fridge:
		return r.KeepsDays >= 2 && (!r.RawProtein || r.Component == ComponentMarinade)
	}
	return true
}

// placeFrom — где лежит часть дня заготовки до еды: в тот же день «сразу», назавтра холодильник (H2; малышу тоже —
// H3 после ответа специалиста 10.12.2026), иначе морозилка.
func (b *builder) placeFrom(p *PrepDay, s *slotState, r Recipe) Place {
	fridge := min(r.FridgeDays, b.r.FridgeDays)
	if b.in.PrepLink {
		fridge = max(fridge, portionWindow(r, s.ForKid)) // окно П-1: еда на несколько дней лежит до d+3
	}
	switch days := int(s.Key.Date - p.Date); {
	case days == 0:
		return Now
	case days <= fridge:
		return Fridge
	default:
		return Freezer
	}
}

// prepFits — H6: минуты ≤ длительность − уборка, не больше N готовок, не больше одной «hands-on».
// Минуты считаем и с флагом (решение 24.12.2026, заменяет П-8 для готовки впрок): она помещается в своё время.
// total — сколько порций готовим (у каждого из extra столько же): по нему — минуты партии.
func (b *builder) prepFits(p *PrepDay, r Recipe, total Halves, extra ...Recipe) bool {
	mins, n, hands := b.prepMin(r, total), 1, 0
	if r.has(TagHandsOn) {
		hands++
	}
	for _, x := range extra {
		mins += b.prepMin(x, total)
		n++
		if x.has(TagHandsOn) {
			hands++
		}
	}
	for _, c := range b.cooks {
		if c.Slot == nil && c.Date == p.Date && c.Start == p.Start {
			mins += c.ActiveMin
			n++
			if b.recipes[c.RecipeID].has(TagHandsOn) {
				hands++
			}
		}
	}
	if n+p.Busy > b.prepMax() || hands > 1 {
		return false
	}
	return mins <= p.DurationMin-b.r.PrepCleanupMin
}

// prepMin — минуты готовки впрок; без флага пачки — как у рецепта, на любое количество.
func (b *builder) prepMin(r Recipe, total Halves) int {
	if !b.in.PrepLink {
		return r.Minutes()
	}
	return r.AheadMin(total)
}

// addPack — ещё заготовка в готовку c; false — из-за неё готовка впрок не уложится в своё время.
func (b *builder) addPack(c *Cook, pk NewPack) bool {
	if c.Slot == nil {
		mins := b.prepMin(b.recipes[c.RecipeID], cookTotal(c)+pk.Halves)
		if mins > c.ActiveMin {
			used, limit := 0, 0
			for _, x := range b.cooks {
				if x.Slot == nil && x.Date == c.Date && x.Start == c.Start {
					used += x.ActiveMin
				}
			}
			for _, p := range b.preps {
				if p.Date == c.Date && p.Start == c.Start {
					limit = p.DurationMin - b.r.PrepCleanupMin
				}
			}
			if used-c.ActiveMin+mins > limit {
				return false
			}
			c.ActiveMin = mins
		}
	}
	c.Packs = append(c.Packs, pk)
	return true
}

// --- шаг 4: бюджет по дням (и шаг 6: свежие ужины) ---

type dayPerson struct {
	date   Date
	person uint
}

func (b *builder) dayMinutes() map[dayPerson]int {
	m := map[dayPerson]int{}
	for _, c := range b.cooks {
		if c.Slot != nil {
			m[dayPerson{c.Date, c.PersonID}] += c.ActiveMin
		}
	}
	return m
}

func (b *builder) stepBudget() {
	for pass := 0; pass < 3; pass++ {
		mins := b.dayMinutes()
		days := make([]dayPerson, 0, len(mins))
		for d := range mins {
			days = append(days, d)
		}
		sort.Slice(days, func(i, j int) bool {
			return days[i].date < days[j].date || days[i].date == days[j].date && days[i].person < days[j].person
		})
		changed := false
		for _, d := range days {
			over := b.dayMinutes()[d] - b.r.budget(d.person)
			if over <= 0 {
				continue
			}
			if b.reduce(d, over) {
				b.applyBases()
				changed = true
			}
		}
		if !changed {
			return
		}
	}
}

// reduce — одно действие для дня: сначала (с флагом пачки) сварить основу раньше, чтобы блюдо только собрать; (а) в день заготовки, (б) на два раза, (в) рецепт быстрее. Каждое только уменьшает минуты дня.
func (b *builder) reduce(d dayPerson, over int) bool {
	var cands []*Cook
	for _, c := range b.cooks {
		if c.Slot != nil && c.Date == d.date && c.PersonID == d.person && !b.keep[c.ID] && !b.pinned[c.ID] {
			cands = append(cands, c)
		}
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].ActiveMin != cands[j].ActiveMin {
			return cands[i].ActiveMin > cands[j].ActiveMin
		}
		return cands[i].ID < cands[j].ID
	})
	if b.bases != nil {
		// Рецепт основа не меняет, поэтому годится и закреплённому блюду.
		var all []*Cook
		for _, c := range b.sortedCooks() {
			if c.Slot != nil && c.Date == d.date && c.PersonID == d.person && !b.keep[c.ID] {
				all = append(all, c)
			}
		}
		slices.SortStableFunc(all, func(x, y *Cook) int { return y.ActiveMin - x.ActiveMin })
		for _, c := range all {
			if b.cookBase(c, over) {
				return true
			}
		}
	}
	for i, act := range []func(*Cook, int) bool{b.moveToPrep, b.makeTwice, b.faster} {
		for _, c := range cands {
			if i > 0 && b.holdsHardOnHand(c) {
				continue // рыба «дома» до завтра: рецепт не меняем и еду другой готовке не отдаём (F-P3)
			}
			if act(c, over) {
				return true
			}
		}
	}
	return false
}

// movable — готовка только на свою взрослую еду: её можно унести (детская часть «сразу» держит якорь на месте, H3).
func (b *builder) movable(c *Cook) (*slotState, bool) {
	if len(c.Parts) != 1 || c.ActiveMin == 0 {
		return nil, false
	}
	s := b.byKey[*c.Slot]
	if s == nil || s.ForKid || s.locked {
		return nil, false
	}
	if s.Meal == Dinner && b.keepsFresh() {
		return nil, false // шаг 6: свежих ужинов не меньше N
	}
	return s, true
}

func (b *builder) moveToPrep(c *Cook, over int) bool {
	s, ok := b.movable(c)
	r := b.recipes[c.RecipeID]
	if !ok || r.NoWare || c.Base != nil || !b.in.PrepLink && !r.MakeAhead {
		return false
	}
	var p *PrepDay
	for i := range b.preps {
		if q := &b.preps[i]; b.prepUsable(q) && q.end() <= moment(s.Key.Date, s.Key.Time) {
			p = q
		}
	}
	if p == nil || b.cooks[prepCookID(p, r.ID)] != nil || !b.prepFits(p, r, s.Servings) || !b.componentOK(p, r) {
		return false
	}
	place := b.placeFrom(p, s, r)
	if place == Freezer && (!r.FreezerOK || p.end() > takeOut(s.Key)) || !b.aheadOK(r, place) {
		return false
	}
	delete(b.cooks, c.ID)
	n := &Cook{ID: prepCookID(p, r.ID), RecipeID: r.ID, Mode: Ahead, Date: p.Date, Start: p.Start, ActiveMin: b.prepMin(r, s.Servings),
		PersonID: p.PersonID, Parts: []Part{{Slot: s.Key, Halves: s.Servings, Place: place}}}
	b.cooks[n.ID] = n
	s.out.Source = Source{Kind: SourcePart, CookID: n.ID, Place: place}
	s.out.Reasons = append(s.out.Reasons, Reason{Code: ReasonMovedToPrep, Params: map[string]any{"over_budget_min": over, "prep_date": p.Date.String()}})
	return true
}

func (b *builder) makeTwice(c *Cook, over int) bool {
	s, ok := b.movable(c)
	if !ok {
		return false
	}
	var best *Cook
	var bestPlace Place
	for _, e := range b.cooks {
		if e == c || e.Slot == nil || b.keep[e.ID] || b.pinned[e.ID] || e.ActiveMin == 0 {
			continue
		}
		r := b.recipes[e.RecipeID]
		if r.NoWare || r.Audience == Child || b.in.PrepLink && r.KeepsDays < 1 { // П-3: «к столу» не готовят на два раза
			continue
		}
		fridge := min(r.FridgeDays, b.r.FridgeDays)
		if b.in.PrepLink {
			fridge = portionWindow(r, s.ForKid) // окно П-1 вместо общего «только на завтра»; детской порции — 1 день
		}
		if !slices.Contains(s.DishTypes, r.DishTypeID) {
			if o := b.byKey[*e.Slot]; o == nil || !leftoverFits(s.Slot, o.Slot) {
				continue
			}
		}
		place := Now
		switch days := int(s.Key.Date - e.Date); {
		case days == 0 && moment(e.Slot.Date, e.Slot.Time) < moment(s.Key.Date, s.Key.Time):
		case days >= 1 && days <= fridge:
			place = Fridge
		default:
			continue
		}
		if mealsFed(e, s.Key) > 3 { // H7
			continue
		}
		if !b.keepsBase(e, Part{Slot: s.Key, Halves: s.Servings, Place: place}) {
			continue // заготовок на двоих не хватит: день стал бы длиннее, а не короче
		}
		if best == nil || moment(e.Slot.Date, e.Slot.Time) > moment(best.Slot.Date, best.Slot.Time) ||
			moment(e.Slot.Date, e.Slot.Time) == moment(best.Slot.Date, best.Slot.Time) && e.ID < best.ID {
			best, bestPlace = e, place
		}
	}
	if best == nil {
		return false
	}
	delete(b.cooks, c.ID)
	best.Parts = append(best.Parts, Part{Slot: s.Key, Halves: s.Servings, Place: bestPlace})
	s.out.Source = Source{Kind: SourcePart, CookID: best.ID, Place: bestPlace}
	s.out.RecipeID = best.RecipeID
	s.out.Reasons = append(dropOnHand(s.out.Reasons), Reason{Code: ReasonTwiceFrom, Params: map[string]any{"cook_id": best.ID, "over_budget_min": over}})
	return true
}

// mealsFed — сколько еды кормит готовка вместе с новой (H7 считает еды, а не блюда).
func mealsFed(c *Cook, add SlotKey) int {
	seen := map[SlotKey]bool{add.meal(): true}
	for _, p := range c.Parts {
		seen[p.Slot.meal()] = true
	}
	return len(seen)
}

func (b *builder) faster(c *Cook, over int) bool {
	own := b.byKey[*c.Slot]
	if own == nil || own.locked {
		return false
	}
	var slots, also []*slotState
	for _, p := range c.Parts {
		s := b.byKey[p.Slot]
		if s == nil || p.Place != Now || s.Key.Date != c.Date {
			return false
		}
		slots = append(slots, s)
		if s != own {
			also = append(also, s)
		}
	}
	mins := func(r Recipe) int { // из основы, если её хватит, — минуты сборки
		if got, _ := b.withBase(own, r, also, c.ID); got != nil {
			return r.BaseMin
		}
		return r.Minutes()
	}
	okFor := func(r Recipe) bool {
		if r.ID == c.RecipeID || mins(r) >= c.ActiveMin {
			return false
		}
		if b.in.PrepLink && mins(r) == 0 {
			return false // время неизвестно — это не «быстрее»
		}
		for _, s := range also {
			if !slices.Contains(s.DishTypes, r.DishTypeID) || s.ForKid && !r.KidOK {
				return false
			}
		}
		return true
	}
	cands := b.baseCands(own, b.candidates(own, okFor), c.ID, okFor, also...)
	if len(cands) == 0 {
		return false
	}
	// Лучше оценка (с бонусом «дома»: мягкий продукт не теряется), потом быстрее; неизвестное время не выигрывает у известного.
	type rank struct{ cost, unknown, min int }
	rk := func(r Recipe) rank {
		u := 0
		m := mins(r)
		if r.ActiveMin == nil && m == r.Minutes() {
			u = 1
		}
		score, _ := b.rate(c.Date, own, r, also, c.ID)
		return rank{score, u, m}
	}
	less := func(x, y rank) bool {
		if x.cost != y.cost {
			return x.cost < y.cost
		}
		if x.unknown != y.unknown {
			return x.unknown < y.unknown
		}
		return x.min < y.min
	}
	// Замена не хуже по оценке: повтор вчерашнего ради бюджета не ставим (лучше предупреждение).
	curCost, _ := b.rate(c.Date, own, b.recipes[c.RecipeID], also, c.ID)
	var best *rank
	for _, r := range cands {
		if k := rk(r); k.cost <= curCost && (best == nil || less(k, *best)) {
			best = &k
		}
	}
	if best == nil {
		return false
	}
	var top []Recipe
	for _, r := range cands {
		if rk(r) == *best {
			top = append(top, r)
		}
	}
	r, why := b.pick(own, top, also...)
	from := c.RecipeID
	c.RecipeID, c.ActiveMin, c.Base = r.ID, r.Minutes(), nil
	for _, s := range slots {
		s.out.RecipeID = r.ID
	}
	own.out.Reasons = append(repicked(own.out.Reasons, why), Reason{Code: ReasonReplacedFaster, Params: map[string]any{"from_recipe": from, "over_budget_min": over}})
	return true
}

// keepsFresh — свежих ужинов ровно по правилу «Кухни» или меньше: ни один нельзя отдать готовому (шаг 6).
func (b *builder) keepsFresh() bool {
	return !b.r.NoFreshRule && b.freshDinners() <= b.r.FreshDinners
}

// freshDinners — сколько взрослых ужинов недели готовятся в своей еде.
func (b *builder) freshDinners() int {
	seen := map[SlotKey]bool{}
	for _, s := range b.slots {
		if s.Meal == Dinner && !s.ForKid && s.out.Source.Kind == SourceCook {
			seen[s.Key.meal()] = true
		}
	}
	return len(seen)
}

// stepUnmet — спрос из запаса, который не закрыли ни пакет, ни день заготовки.
func (b *builder) stepUnmet() {
	for _, s := range b.free() {
		if s.FallbackNoCook {
			b.set(s, Source{Kind: SourceNoCook}, 0, Reason{Code: ReasonStockEmpty})
			continue
		}
		why := WhyNoStock
		if s.Feed == FeedCook {
			why = WhyNoRecipe
		}
		b.set(s, Source{Kind: SourceNone}, 0, append([]Reason{noSource(s, why)}, b.unmetWare(s)...)...)
	}
}

// --- выход ---

func (b *builder) plan() Plan {
	p := Plan{Week: b.in.Week, Seed: b.in.Seed, Slots: []SlotPlan{}, Cooks: []Cook{}, Minutes: []DayMinutes{}}
	b.labels() // CR-12
	for _, s := range b.slots {
		// Покупное без рецепта (NEW-06) на месте блюда дня — тоже смена блюда.
		if s.Prefer != 0 && (s.out.RecipeID != 0 || s.out.Source.Kind == SourcePack) && s.out.RecipeID != s.Prefer && !s.out.Fixed {
			s.out.Reasons = slices.DeleteFunc(s.out.Reasons, func(r Reason) bool { return r.Code == ReasonDishChanged })
			s.out.Reasons = append(s.out.Reasons, Reason{Code: ReasonDishChanged,
				Params: map[string]any{"from_recipe": s.Prefer, "to_recipe": s.out.RecipeID}})
		}
		p.Slots = append(p.Slots, s.out)
	}
	ids := make([]string, 0, len(b.cooks))
	for id := range b.cooks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		c := b.cooks[id]
		if !b.keep[id] {
			b.finishCook(c)
		}
		p.Cooks = append(p.Cooks, *c)
	}
	sort.SliceStable(p.Cooks, func(i, j int) bool {
		x, y := p.Cooks[i], p.Cooks[j]
		if x.Date != y.Date {
			return x.Date < y.Date
		}
		return x.ReadyBy < y.ReadyBy
	})
	p.Minutes = b.minutes()
	p.Warnings = b.warnings(p.Minutes)
	return p
}

func (b *builder) finishCook(c *Cook) {
	sort.SliceStable(c.Parts, func(i, j int) bool { return c.Parts[i].Slot.less(c.Parts[j].Slot) })
	c.Total = 0
	for _, x := range c.Parts {
		c.Total += x.Halves
	}
	for _, x := range c.Packs {
		c.Total += x.Halves
	}
	if c.Slot == nil {
		if r := b.recipes[c.RecipeID]; b.in.PrepLink && r.BatchMin > 0 && r.BatchHalves > 0 {
			c.ActiveMin = r.AheadMin(c.Total)
		}
		for _, p := range b.preps {
			if p.Date == c.Date && p.Start == c.Start {
				c.ReadyBy = p.Start + Clock(p.DurationMin)
			}
		}
		return
	}
	c.ReadyBy = c.Slot.Time
	others := false
	for _, x := range c.Parts {
		if x.Slot.Date == c.Date && x.Slot.Time < c.ReadyBy {
			c.ReadyBy = x.Slot.Time
		}
		if s := b.byKey[x.Slot]; x.Slot != *c.Slot && s != nil && !s.ForKid {
			others = true
		}
	}
	if c.Mode != Once {
		c.Mode = Regular
		if others {
			c.Mode = Twice
		}
	}
}

func (b *builder) minutes() []DayMinutes {
	m := map[dayPerson]*DayMinutes{}
	for _, c := range b.cooks {
		k := dayPerson{c.Date, c.PersonID}
		if m[k] == nil {
			m[k] = &DayMinutes{Date: c.Date, PersonID: c.PersonID, BudgetMin: b.r.budget(c.PersonID)}
		}
		if c.Slot != nil {
			m[k].CookMin += c.ActiveMin
		} else {
			m[k].PrepMin += c.ActiveMin
		}
	}
	out := make([]DayMinutes, 0, len(m))
	for _, v := range m {
		out = append(out, *v)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Date < out[j].Date || out[i].Date == out[j].Date && out[i].PersonID < out[j].PersonID
	})
	return out
}

// warnings — предупреждения плана выводятся из итогового состояния (поэтому Replan их не теряет).
func (b *builder) warnings(mins []DayMinutes) []Reason {
	var out []Reason
	for _, p := range b.preps {
		if !p.Working {
			out = append(out, Reason{Code: WarnPrepDayOff, Params: map[string]any{"date": p.Date.String()}})
		}
	}
	for _, s := range b.slots {
		for _, r := range s.out.Reasons {
			if r.Code == ReasonNoSource || r.Code == WarnKidNoKidOK {
				w := Reason{Code: r.Code, Params: map[string]any{"slot": s.Key.String()}}
				for k, v := range r.Params {
					w.Params[k] = v
				}
				out = append(out, w)
			}
		}
	}
	out = append(out, overBudget(mins)...)
	dinners := map[SlotKey]bool{}
	for _, s := range b.slots {
		if s.Meal == Dinner && !s.ForKid && moment(s.Key.Date, s.Key.Time) > b.now {
			dinners[s.Key.meal()] = true
		}
	}
	if want := min(b.r.FreshDinners, len(dinners)); !b.r.NoFreshRule && b.freshDinners() < want {
		out = append(out, Reason{Code: WarnFewFresh, Params: map[string]any{"have": b.freshDinners(), "want": want}})
	}
	out = append(out, b.approveWarnings()...)
	return append(out, b.repairs...)
}

func overBudget(mins []DayMinutes) []Reason {
	var out []Reason
	for _, m := range mins {
		if m.CookMin > m.BudgetMin {
			out = append(out, Reason{Code: WarnOverBudget, Params: map[string]any{"date": m.Date.String(), "person_id": m.PersonID, "min": m.CookMin, "budget_min": m.BudgetMin}})
		}
	}
	return out
}

func cloneCook(c Cook) Cook {
	c.Parts, c.Packs, c.Reasons = slices.Clone(c.Parts), slices.Clone(c.Packs), slices.Clone(c.Reasons)
	if c.Slot != nil {
		k := *c.Slot
		c.Slot = &k
	}
	if c.Base != nil {
		x := *c.Base
		c.Base = &x
	}
	return c
}

func cloneSlotPlan(s SlotPlan) SlotPlan {
	s.Reasons = slices.Clone(s.Reasons)
	return s
}
