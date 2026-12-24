package weekplan

import (
	"slices"
	"sort"
	"time"
)

// Оценка рецепта для еды (разбор подбора 16.12.2026, docs/меню-без-отходов/разбор-подбора-16-12.md): меньше — лучше.
// Штрафы (разнообразие, новые сверх двух, долгое в будни, метки) минус бонусы (продукты «дома», любимое, общий
// скоропорт). Жёсткое — фильтр кандидатов: 1–2★ не ставим, малышу — не то, что «Не ела».
const (
	closeYesterday = 3 // то же блюдо в соседний день (или в тот же)
	closeTwoDays   = 2 // через день
	closeWeek      = 1 // в пределах недели
	lovedTooSoon   = 2 // любимое чаще раза в 7 дней — сверх обычного штрафа
	lovedGap       = 7 // любимое — не чаще раза в 7–10 дней

	newPerWeek  = 2  // новых рецептов на пробу в неделю
	newOverCap  = 2  // слабее повтора вчерашнего (3): лучше новое, чем вчерашнее
	slowMin     = 35 // в будни дольше — штраф 1
	verySlowMin = 60 // дольше бюджета — штраф 2

	tagClose   = 2 // тот же белок / та же основа в соседний день
	baseMax    = 2 // основа (паста…) — не больше 2 раз в неделю
	heavyClose = 1

	onHandCap   = 6 // бонус «дома» не больше: разнообразие и «Не ела» важнее
	freshShare  = 1 // за общий скоропорт с блюдом в ±3 дня
	freshMax    = 2
	freshWindow = 3
	lateFresh   = 1 // скоропорт позже срока после закупки в начале недели

	loadStep  = 10 // дом с флагом пачки: каждые начатые 10 минут дня сверх бюджета — штраф loadCost
	loadCost  = 1
	feedBonus = 1 // блюдо накормит ещё раз: ужин — завтрашний обед, обед — 2–3 дня
)

// weight — вес причины-штрафа.
func weight(r Reason) int {
	switch r.Code {
	case ReasonKidRefused:
		return 10
	case ReasonRepeatClose:
		d, _ := r.Params["days"].(int)
		w := closeWeek
		switch {
		case d <= 1:
			w = closeYesterday
		case d == 2:
			w = closeTwoDays
		}
		if r.Params["loved"] == true {
			w += lovedTooSoon
		}
		return w
	case ReasonNewOverCap:
		return newOverCap
	case ReasonSlowWeekday:
		if m, _ := r.Params["min"].(int); m > verySlowMin {
			return 2
		}
		return 1
	case ReasonProteinClose, ReasonBaseRepeat:
		return tagClose
	case ReasonHeavyClose:
		return heavyClose
	case ReasonLateFresh:
		return lateFresh
	}
	return 1
}

func cost(rs []Reason) int {
	n := 0
	for _, r := range rs {
		n += weight(r)
	}
	return n
}

// rated — рецепт можно ставить: 1–2★ не ставим (оценка 0 — не оценён).
func rated(r Recipe) bool { return r.Rating == 0 || r.Rating > 2 }

func loved(r Recipe) bool { return r.Rating >= 4 }

// refused — малыш «Не ела» этот рецепт за последние RefusalWeeks недель до даты.
func (b *builder) refused(recipe uint, d Date) bool {
	from := d - Date(7*b.r.RefusalWeeks)
	for _, f := range b.in.Refusals {
		if f.RecipeID == recipe && f.Date >= from && f.Date <= d {
			return true
		}
	}
	return false
}

// gap — ближайшее другое использование рецепта (история и план той же аудитории, кроме самого слота и слотов той же
// готовки): дни до него и было ли оно раньше даты слота.
func (b *builder) gap(s *slotState, recipe uint, skip []*slotState) (days int, past bool) {
	return b.gapOf(s, recipe, skip, false)
}

// lovedGapOf — gap для «любимое не чаще раза в 7–10 дней»: с флагом пачки дни подряд — одна серия (NEW-09: блюдо на
// несколько дней — это один раз), считается её первый день — день, когда его сварили.
func (b *builder) lovedGapOf(s *slotState, recipe uint, skip []*slotState) int {
	d, _ := b.gapOf(s, recipe, skip, b.in.PrepLink)
	return d
}

func (b *builder) gapOf(s *slotState, recipe uint, skip []*slotState, series bool) (days int, past bool) {
	dates := map[Date]bool{}
	for _, h := range b.history {
		if h.RecipeID == recipe && h.ForKid == s.ForKid {
			dates[h.Date] = true
		}
	}
	for _, o := range b.slots {
		if o != s && o.ForKid == s.ForKid && o.out.RecipeID == recipe && !slices.Contains(skip, o) {
			dates[o.Key.Date] = true
		}
	}
	days = never
	for d := range dates {
		if series && dates[d-1] {
			continue // не первый день серии
		}
		x := int(d - s.Key.Date)
		ax := x
		if ax < 0 {
			ax = -ax
		}
		if ax < days || ax == days && x < 0 {
			days, past = ax, x < 0
		}
	}
	return days, past
}

// isNew — рецепт на пробу: без оценки и за 4 недели истории не ели. У дома без истории новое всё — не считаем.
func (b *builder) isNew(r Recipe) bool {
	if r.Rating != 0 || len(b.history) == 0 {
		return false
	}
	for _, h := range b.history {
		if h.RecipeID == r.ID {
			return false
		}
	}
	return true
}

// newInWeek — новые рецепты, уже стоящие в неделе (кроме слотов skip).
func (b *builder) newInWeek(skip []*slotState) map[uint]bool {
	out := map[uint]bool{}
	for _, o := range b.slots {
		if o.out.RecipeID == 0 || slices.Contains(skip, o) || o.Key.Date < b.in.Week || o.Key.Date >= b.in.Week+7 {
			continue
		}
		if r, ok := b.recipes[o.out.RecipeID]; ok && b.isNew(r) {
			out[r.ID] = true
		}
	}
	return out
}

// penalties — штрафы рецепта для одной еды: разнообразие, «Не ела» (для пакетов; рецепты отсеивает фильтр), новые сверх
// двух, метки. Не зависят от дня готовки.
func (b *builder) penalties(s *slotState, recipe uint, skip ...*slotState) []Reason {
	if recipe == 0 && b.in.PrepLink {
		return nil // покупное без рецепта (NEW-06): повтор и метки не считаются
	}
	var out []Reason
	r := b.recipes[recipe]
	if d, _ := b.gap(s, recipe, skip); d < lovedGap {
		p := map[string]any{"recipe_id": recipe, "days": d}
		if loved(r) && b.lovedGapOf(s, recipe, skip) < lovedGap {
			p["loved"] = true
		}
		out = append(out, Reason{Code: ReasonRepeatClose, Params: p})
	}
	if s.ForKid && b.refused(recipe, s.Key.Date) {
		out = append(out, Reason{Code: ReasonKidRefused, Params: map[string]any{"recipe_id": recipe}})
	}
	if b.isNew(r) {
		if in := b.newInWeek(append(skip, s)); !in[recipe] && len(in) >= newPerWeek {
			out = append(out, Reason{Code: ReasonNewOverCap, Params: map[string]any{"recipe_id": recipe}})
		}
	}
	return append(out, b.tagPenalties(s, r, skip)...)
}

// tagPenalties — по меткам: один белок не две основные еды подряд, основа не чаще 2 раз в неделю и не подряд,
// тяжёлое после тяжёлого. Только взрослым обеду и ужину; без меток штрафов нет.
func (b *builder) tagPenalties(s *slotState, r Recipe, skip []*slotState) []Reason {
	if s.ForKid || s.Meal != Lunch && s.Meal != Dinner || r.Protein == "" && r.Base == "" && !r.Heavy {
		return nil
	}
	var out []Reason
	protein, base, heavy := false, false, false
	bases := map[string]bool{} // готовки с той же основой: остаток ужина — та же готовка
	for _, o := range b.slots {
		if o == s || o.ForKid || o.out.RecipeID == 0 || slices.Contains(skip, o) || o.Meal != Lunch && o.Meal != Dinner {
			continue
		}
		x := b.recipes[o.out.RecipeID]
		if x.ID == r.ID {
			continue // повтор блюда считает gap
		}
		d := int(o.Key.Date - s.Key.Date)
		near := d >= -1 && d <= 1 && o.Meal == s.Meal
		if r.Protein != "" && near && x.Protein == r.Protein {
			protein = true
		}
		if r.Base != "" && x.Base == r.Base {
			if near {
				base = true
			}
			if o.Key.Date >= b.in.Week && o.Key.Date < b.in.Week+7 {
				id := o.out.Source.CookID
				if id == "" {
					id = o.Key.String()
				}
				bases[id] = true
			}
		}
		if r.Heavy && near && x.Heavy {
			heavy = true
		}
	}
	if protein {
		out = append(out, Reason{Code: ReasonProteinClose, Params: map[string]any{"protein": r.Protein}})
	}
	if base || len(bases) >= baseMax {
		out = append(out, Reason{Code: ReasonBaseRepeat, Params: map[string]any{"base": r.Base}})
	}
	if heavy {
		out = append(out, Reason{Code: ReasonHeavyClose})
	}
	return out
}

func weekday(d Date) bool {
	w := d.Weekday()
	return w != time.Saturday && w != time.Sunday
}

// rate — оценка рецепта r для готовки в день day на еду s (и слоты also той же готовки): меньше — лучше. own — готовка,
// которую выбор заменяет (её продукты снова свободны). why — причины для показа: плюсы, потом штрафы.
func (b *builder) rate(day Date, s *slotState, r Recipe, also []*slotState, own string) (int, []Reason) {
	pen := b.penalties(s, r.ID, also...)
	fromStock := 0
	if day == s.Key.Date { // впрок блюдо из основы готовят целиком
		if got, _ := b.withBase(s, r, also, own); got != nil {
			fromStock = b.baseBonus(day, r)
			r = r.assembled()
		}
	}
	for _, o := range also {
		// Слоты той же готовки — та же новинка: лимит новых считает только своя еда.
		pen = append(pen, slices.DeleteFunc(b.penalties(o, r.ID, append(slices.Clone(also), s)...),
			func(x Reason) bool { return x.Code == ReasonNewOverCap })...)
	}
	// Долгое в будни: только готовка в день еды (день заготовки — для этого и есть).
	if day == s.Key.Date && weekday(day) && s.Feed == FeedCook && r.ActiveMin != nil && *r.ActiveMin > slowMin {
		pen = append(pen, Reason{Code: ReasonSlowWeekday, Params: map[string]any{"min": *r.ActiveMin}})
	}
	pen = append(pen, b.lateFresh(day, r)...)
	score := cost(pen) + b.dayLoad(day, s, r, own) - b.feedsNext(day, s, r)
	var plus []Reason
	bonus, home := b.onHandBonus(day, r, own)
	score -= min(bonus+fromStock, onHandCap)
	plus = append(plus, home...)
	if fresh, why := b.sharedFresh(day, r, own); fresh > 0 {
		score -= fresh
		plus = append(plus, why...)
	}
	d, past := b.gap(s, r.ID, also)
	if loved(r) && b.lovedGapOf(s, r.ID, also) >= lovedGap {
		score -= 1
		if r.Rating >= 4.5 {
			score--
		}
	}
	plus = append(plus, b.goodReasons(day, s, r, d, past)...)
	return score, append(plus, pen...)
}

// dayLoad — штраф за день дольше бюджета, если приготовить в нём ещё и r (решение 24.12.2026, docs/заготовки/
// время-у-плиты.md): блюдо выбирают сразу с учётом минут, а не только чинят день потом (stepBudget). Не запрет.
func (b *builder) dayLoad(day Date, s *slotState, r Recipe, own string) int {
	if !b.in.PrepLink || s.Feed != FeedCook || day != s.Key.Date || r.Minutes() == 0 {
		return 0
	}
	sum := r.Minutes()
	for _, c := range b.cooks {
		if c.Slot != nil && c.ID != own && c.Date == day && c.PersonID == s.CookID {
			sum += c.ActiveMin
		}
	}
	over := sum - b.r.budget(s.CookID)
	if over <= 0 {
		return 0
	}
	return loadCost * (1 + (over-1)/loadStep)
}

// feedsNext — плюс блюду, которое накормит ещё раз: ужин держит вкус до завтра, а завтрашний обед взрослых ещё готовят
// отдельно; обед держит вкус 2–3 дня (extendRun).
func (b *builder) feedsNext(day Date, s *slotState, r Recipe) int {
	if !b.in.PrepLink || s.ForKid || day != s.Key.Date || r.Audience == Child {
		return 0
	}
	if s.Meal == Lunch && r.KeepsDays >= runDays {
		return feedBonus
	}
	if s.Meal != Dinner || portionWindow(r, false) < 1 {
		return 0
	}
	for _, o := range b.slots {
		if o.Key.Date == day+1 && o.Meal == Lunch && !o.ForKid && !o.locked && o.Feed == FeedCook &&
			(o.out.Source.Kind == "" || o.out.Source.Kind == SourceCook) {
			return feedBonus
		}
	}
	return 0
}

// goodReasons — почему блюдо хорошее: любимое, на пробу, быстрое; иначе — «давно не было».
func (b *builder) goodReasons(day Date, s *slotState, r Recipe, d int, past bool) []Reason {
	var out []Reason
	switch {
	case loved(r):
		p := map[string]any{"rating": r.Rating}
		if d < never && past {
			p["last_used_days"] = d
		}
		out = append(out, Reason{Code: ReasonLoved, Params: p})
	case b.isNew(r):
		out = append(out, Reason{Code: ReasonNewRecipe})
	}
	if day == s.Key.Date && weekday(day) && s.Feed == FeedCook && r.ActiveMin != nil && *r.ActiveMin <= 30 {
		out = append(out, Reason{Code: ReasonQuick, Params: map[string]any{"min": *r.ActiveMin}})
	}
	if len(out) == 0 {
		p := map[string]any{"never": true}
		if d < never {
			if past {
				p = map[string]any{"last_used_days": d}
			} else {
				p["next_in_days"] = d // раньше не стояло; never остаётся для старых клиентов («давно не готовили»)
			}
		}
		out = append(out, Reason{Code: ReasonPicked, Params: p})
	}
	return out
}

// sharedFresh — скоропорт рецепта, который тратят и другие готовки плана в ±3 дня: одна пачка на 2–3 блюда.
func (b *builder) sharedFresh(day Date, r Recipe, own string) (int, []Reason) {
	if len(r.Fresh) == 0 {
		return 0, nil
	}
	var keys []string
	for k := range r.Fresh {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	n := 0
	var why []Reason
	for _, k := range keys {
		for _, c := range b.sortedCooks() {
			if c.ID == own || c.RecipeID == r.ID || c.Date < day-freshWindow || c.Date > day+freshWindow {
				continue
			}
			if _, ok := b.cooked(c).Fresh[k]; ok {
				n += freshShare
				why = append(why, Reason{Code: ReasonSharesFresh, Params: map[string]any{"product": k}})
				break
			}
		}
		if n >= freshMax {
			break
		}
	}
	return min(n, freshMax), why
}

// lateFresh — скоропорт, который к дню готовки после закупки в начале недели уже не свежий (и не лежит «дома»):
// конец недели — для того, что хранится дольше, и морозилки (закупка раз в неделю, решение 16.12.2026).
func (b *builder) lateFresh(day Date, r Recipe) []Reason {
	if day < b.in.Week || len(r.Fresh) == 0 {
		return nil
	}
	var keys []string
	for k, d := range r.Fresh {
		if d > 0 && int(day-b.in.Week) >= d && !b.atHome(k) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var out []Reason
	for _, k := range keys {
		if len(out) == freshMax {
			break
		}
		out = append(out, Reason{Code: ReasonLateFresh, Params: map[string]any{"product": k, "days": r.Fresh[k]}})
	}
	return out
}

func (b *builder) atHome(key string) bool {
	for _, it := range b.onHand {
		if it.key == key {
			return true
		}
	}
	return false
}

func (b *builder) sortedCooks() []*Cook {
	out := make([]*Cook, 0, len(b.cooks))
	for _, c := range b.cooks {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
