package weekplan

import "sort"

// Quality — метрики качества плана недели для стенда сравнения подборов (cmd/pickstand, разбор 16.12.2026).
// Считаются по входу и плану, без БД: один и тот же вход можно прогнать старым и новым подбором.
// Только числа: ни названий, ни имён.
type Quality struct {
	Slots  int `json:"slots"`   // блюд в неделе
	NoDish int `json:"no_dish"` // блюд без источника

	// Повторы взрослых блюд: готовки одного рецепта сверх первой (остаток той же готовки — не повтор).
	AdultRepeats int `json:"adult_repeats"`
	// CloseRepeats — пары готовок одного рецепта в пределах 2 дней.
	CloseRepeats int `json:"close_repeats"`
	// LastWeekOverlap — рецепты недели, которые ели в последние 7 дней до неё.
	LastWeekOverlap int `json:"last_week_overlap"`

	// Время: дни человека выше бюджета, сумма и максимум перебора в минутах.
	DaysOverBudget int `json:"days_over_budget"`
	OverMinSum     int `json:"over_min_sum"`
	OverMinMax     int `json:"over_min_max"`

	// Обеды взрослых: приготовленные в эту еду с нуля и взятые из другой готовки (остаток, заготовка, запас).
	LunchFromScratch int `json:"lunch_from_scratch"`
	LunchFromOther   int `json:"lunch_from_other"`

	// Малыш: блюдо, которое он не ел за RefusalWeeks; одно блюдо два дня подряд (любая его еда).
	KidRefusedServed int `json:"kid_refused_served"`
	KidConsecutive   int `json:"kid_consecutive"`

	// Продукты «дома» со сроком: сколько их и сколько план тратит до срока.
	OnHandWithDate    int `json:"on_hand_with_date"`
	OnHandSpentInTime int `json:"on_hand_spent_in_time"`
	// Продукты, которые нужны ровно одной готовке недели («покупка на раз»), и всего разных продуктов.
	SingleUseProducts int `json:"single_use_products"`
	Products          int `json:"products"`

	// Оценки готовок недели (новых готовок, не зафиксированных): средняя по оценённым, 4–5★, ≤2★, без оценки и
	// не евшиеся 4 недели («новые»).
	Cooks      int     `json:"cooks"`
	AvgRating  float64 `json:"avg_rating"`
	Loved      int     `json:"loved"`
	Disliked   int     `json:"disliked"`
	NewRecipes int     `json:"new_recipes"`

	// Белки: разных за неделю и самая длинная серия ужинов с одним белком (по меткам рецепта, когда они есть).
	Proteins      int `json:"proteins"`
	ProteinStreak int `json:"protein_streak"`
}

// Measure считает метрики плана p, собранного по входу in.
func Measure(in Input, p Plan) Quality {
	q := Quality{Slots: len(p.Slots)}
	rec := map[uint]Recipe{}
	for _, r := range in.Recipes {
		rec[r.ID] = r
	}
	slotIn := map[SlotKey]Slot{}
	for _, s := range in.Slots {
		slotIn[s.Key] = s
	}
	cooks := map[string]Cook{}
	for _, c := range p.Cooks {
		cooks[c.ID] = c
	}
	r := withDefaults(in.Rules)

	for _, s := range p.Slots {
		if s.Source.Kind == SourceNone {
			q.NoDish++
		}
	}

	// Готовки взрослых: у готовки есть часть для не детской еды.
	adultCooks := map[uint][]Cook{}
	for _, c := range p.Cooks {
		if c.Fixed {
			continue
		}
		for _, part := range c.Parts {
			if s, ok := slotIn[part.Slot]; ok && !s.ForKid {
				adultCooks[c.RecipeID] = append(adultCooks[c.RecipeID], c)
				break
			}
		}
	}
	for _, cs := range adultCooks {
		q.AdultRepeats += len(cs) - 1
		for i := range cs {
			for j := i + 1; j < len(cs); j++ {
				d := cs[i].Date - cs[j].Date
				if d < 0 {
					d = -d
				}
				if d <= 2 {
					q.CloseRepeats++
				}
			}
		}
	}
	recent := map[uint]bool{}
	for _, h := range in.History {
		if !h.ForKid && h.Date >= in.Week-7 && h.Date < in.Week {
			recent[h.RecipeID] = true
		}
	}
	for id := range adultCooks {
		if recent[id] {
			q.LastWeekOverlap++
		}
	}

	for _, m := range p.Minutes {
		if over := m.CookMin - m.BudgetMin; m.BudgetMin > 0 && over > 0 {
			q.DaysOverBudget++
			q.OverMinSum += over
			q.OverMinMax = max(q.OverMinMax, over)
		}
	}

	for _, s := range p.Slots {
		si := slotIn[s.Key]
		if si.ForKid || si.Meal != Lunch || s.Source.Kind == SourceNone || s.Source.Kind == SourceNoCook {
			continue
		}
		c, ok := cooks[s.Source.CookID]
		if s.Source.Kind == SourceCook && ok && c.Slot != nil && c.Slot.meal() == s.Key.meal() {
			q.LunchFromScratch++
		} else {
			q.LunchFromOther++
		}
	}

	from := in.Week - Date(7*r.RefusalWeeks)
	refused := map[uint]bool{}
	for _, f := range in.Refusals {
		if f.Date >= from {
			refused[f.RecipeID] = true
		}
	}
	kidDays := map[uint]map[Date]bool{}
	for _, s := range p.Slots {
		if !s.ForKid || s.RecipeID == 0 {
			continue
		}
		if refused[s.RecipeID] {
			q.KidRefusedServed++
		}
		if kidDays[s.RecipeID] == nil {
			kidDays[s.RecipeID] = map[Date]bool{}
		}
		kidDays[s.RecipeID][s.Key.Date] = true
	}
	for _, days := range kidDays {
		for d := range days {
			if days[d+1] {
				q.KidConsecutive++
			}
		}
	}

	today := Date(0)
	if !in.Now.IsZero() {
		today = Date(momentOf(in.Now, in.Location) / 1440)
	}
	for _, it := range onHandItems(in.OnHand, today) {
		if it.UseBy == 0 {
			continue
		}
		q.OnHandWithDate++
		for _, c := range p.Cooks {
			if !c.Fixed && c.Date <= it.UseBy && usesProduct(rec[c.RecipeID], it.key) {
				q.OnHandSpentInTime++
				break
			}
		}
	}

	uses := map[string]int{}
	ratings, rated := 0.0, 0
	for _, c := range p.Cooks {
		if c.Fixed {
			continue
		}
		q.Cooks++
		rc := rec[c.RecipeID]
		for _, k := range uniq(rc.Products) {
			uses[k]++
		}
		switch {
		case rc.Rating > 0:
			ratings += rc.Rating
			rated++
			if rc.Rating >= 4 {
				q.Loved++
			}
			if rc.Rating <= 2 {
				q.Disliked++
			}
		case !servedBefore(in.History, c.RecipeID):
			q.NewRecipes++
		}
	}
	if rated > 0 {
		q.AvgRating = float64(int(ratings/float64(rated)*100+0.5)) / 100
	}
	q.Products = len(uses)
	for _, n := range uses {
		if n == 1 {
			q.SingleUseProducts++
		}
	}

	// Белки ужинов по дням: метка рецепта Protein (пусто — неизвестно, не считаем).
	type dp struct {
		d Date
		p string
	}
	var dinners []dp
	proteins := map[string]bool{}
	for _, s := range p.Slots {
		si := slotIn[s.Key]
		pr := rec[s.RecipeID].Protein
		if pr == "" || si.ForKid {
			continue
		}
		proteins[pr] = true
		if si.Meal == Dinner {
			dinners = append(dinners, dp{s.Key.Date, pr})
		}
	}
	q.Proteins = len(proteins)
	sort.Slice(dinners, func(i, j int) bool { return dinners[i].d < dinners[j].d })
	streak := 0
	for i, x := range dinners {
		if i > 0 && dinners[i-1].p == x.p && x.d-dinners[i-1].d == 1 {
			streak++
		} else {
			streak = 1
		}
		q.ProteinStreak = max(q.ProteinStreak, streak)
	}
	return q
}

func uniq(xs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		if k := productKey(x); k != "" && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

func servedBefore(h []Served, recipe uint) bool {
	for _, s := range h {
		if s.RecipeID == recipe {
			return true
		}
	}
	return false
}
