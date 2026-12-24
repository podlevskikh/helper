package weekplan

import "slices"

// Replan пересобирает только компоненту графа «готовка → части → слоты», в которой лежит changed (PRD 6.5).
// Всё вне компоненты переходит из prev как есть: те же готовки, источники и причины.
// Слоты, которых не было в prev или которых больше нет во входе, тоже пересобираются вместе со своими компонентами.
// Обычно вход уже содержит правку: у changed стоит Pin (Заменить, Оставить).
func Replan(prev Plan, in Input, changed ...SlotKey) Plan {
	inKeys := map[SlotKey]bool{}
	for _, s := range in.Slots {
		inKeys[s.Key] = true
	}
	seeds := slices.Clone(changed)
	for _, sp := range prev.Slots {
		if !inKeys[sp.Key] {
			seeds = append(seeds, sp.Key)
		}
	}
	comp := Component(prev, seeds...)
	for k := range inKeys {
		if !slices.ContainsFunc(prev.Slots, func(sp SlotPlan) bool { return sp.Key == k }) {
			comp[k] = true
		}
	}
	// Приготовленное берётся из входа, а не из prev: оно могло измениться («Вышло меньше»).
	fixed := map[string]bool{}
	for _, c := range in.Cooks {
		fixed[c.ID] = true
	}
	frozen := Plan{}
	for _, sp := range prev.Slots {
		if !comp[sp.Key] && inKeys[sp.Key] && !fixed[sp.Source.CookID] {
			frozen.Slots = append(frozen.Slots, sp)
		}
	}
	for _, c := range prev.Cooks {
		if !fixed[c.ID] && !c.Fixed && !touches(c, comp) {
			frozen.Cooks = append(frozen.Cooks, c)
		}
	}
	if d := newDealer(in); d != nil {
		frozen.Cooks = d.liveBases(frozen.Cooks)
	} else {
		frozen.Cooks = withoutBases(in, frozen.Cooks)
	}
	b := newBuilder(in, &frozen)
	b.run()
	return b.plan()
}

func touches(c Cook, comp map[SlotKey]bool) bool {
	for _, p := range c.Parts {
		if comp[p.Slot] {
			return true
		}
	}
	return false
}

// Component — слоты, связанные с данными через готовки: готовка связывает свою еду и все свои части.
// Приготовленные (Fixed) готовки не связывают: они не меняются.
func Component(p Plan, keys ...SlotKey) map[SlotKey]bool {
	out := map[SlotKey]bool{}
	queue := slices.Clone(keys)
	for len(queue) > 0 {
		k := queue[0]
		queue = queue[1:]
		if out[k] {
			continue
		}
		out[k] = true
		for _, c := range p.Cooks {
			if c.Fixed {
				continue
			}
			if _, ok := partOf(c, k); !ok {
				continue
			}
			for _, x := range c.Parts {
				if !out[x.Slot] {
					queue = append(queue, x.Slot)
				}
			}
		}
	}
	return out
}
