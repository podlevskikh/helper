package weekplan

import (
	"slices"
	"sort"
	"strings"
)

// Продукты «дома» (PRD 6.8, F-P3 и F-P7): рецепт, который тратит скоропортящееся «дома», получает бонус — чем ближе
// «использовать до», тем больше; продукт со сроком ≤ HardShelfDays (рыба, фарш, мясо) ставится строго до этой даты. Купленного хватает
// на 2 готовки: вторая получает половину бонуса, третья — ничего (разбор 16.12.2026: одна пачка на 2–3 блюда). Всё приблизительно —
// это подсказка, а не складской учёт.

// Веса бонуса против мягких штрафов (cost): обычный штраф весит 1, «Не ела» — 10.
const (
	onHandSoftMax = 4 // срок сегодня: 1 + 3; дальше на день — на 1 меньше, но не меньше 1
	onHandHard    = 8 // жёсткий срок: сильнее повторов и бюджета, слабее «Не ела» (малышу не ставим отвергнутое)
	onHandSoon    = 1 // «Использовать на этой неделе»
)

type onHandItem struct {
	OnHand
	key  string
	hard bool
}

func productKey(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// onHandItems — продукты «дома» по ключу: записи одного продукта сливаются (самый ранний срок, количество в одной
// единице складывается), порядок входа не важен.
func onHandItems(list []OnHand, today Date) []onHandItem {
	in := slices.Clone(list)
	sort.Slice(in, func(i, j int) bool {
		x, y := in[i], in[j]
		kx, ky := productKey(x.Product), productKey(y.Product)
		if kx != ky {
			return kx < ky
		}
		if (x.UseBy == 0) != (y.UseBy == 0) {
			return y.UseBy == 0
		}
		if x.UseBy != y.UseBy {
			return x.UseBy < y.UseBy
		}
		if x.Bought != y.Bought {
			return x.Bought < y.Bought
		}
		if x.Unit != y.Unit {
			return x.Unit < y.Unit
		}
		if x.Amount != y.Amount {
			return x.Amount < y.Amount
		}
		if x.UseSoon != y.UseSoon {
			return !x.UseSoon
		}
		return x.Product < y.Product
	})
	var out []onHandItem
	for _, h := range in {
		k := productKey(h.Product)
		if k == "" {
			continue
		}
		hard := h.UseBy != 0 && h.UseBy-shelfStart(h, today) <= HardShelfDays
		if n := len(out); n > 0 && out[n-1].key == k {
			first := &out[n-1]
			if first.Unit == h.Unit {
				first.Amount += h.Amount
			}
			first.UseSoon = first.UseSoon || h.UseSoon
			first.hard = first.hard || hard
			continue
		}
		out = append(out, onHandItem{OnHand: h, key: k, hard: hard})
	}
	return out
}

// shelfStart — откуда считать срок: день покупки, а для внесённого без даты — сегодня.
func shelfStart(h OnHand, today Date) Date {
	if h.Bought != 0 {
		return h.Bought
	}
	return today
}

func usesProduct(r Recipe, key string) bool {
	for _, p := range r.Products {
		if productKey(p) == key {
			return true
		}
	}
	return false
}

// onHandBonus — бонус рецепта, который готовится в день day, и причины uses_on_hand. own — готовка, которую этот
// выбор заменяет: её продукты снова свободны.
func (b *builder) onHandBonus(day Date, r Recipe, own string) (int, []Reason) {
	total := 0
	var why []Reason
	for _, it := range b.onHand {
		if !usesProduct(r, it.key) {
			continue
		}
		w := 0
		switch {
		case it.UseBy != 0 && day > it.UseBy:
			continue // испортилось к этому дню
		case it.hard:
			w = onHandHard
		case it.UseBy != 0:
			w = max(1, onHandSoftMax-int(it.UseBy-day))
		case !it.UseSoon:
			continue // без срока бонуса нет: базовое остаётся в «Обычно есть дома»
		}
		if it.UseSoon {
			w += onHandSoon
		}
		switch b.onHandCovered(it, own, r.ID) {
		case 0:
		case 1:
			w = max(1, w/2) // пачки хватает на 2–3 блюда: второе получает половину
		default:
			continue
		}
		total += w
		why = append(why, onHandReason(it))
	}
	return total, why
}

func onHandReason(it onHandItem) Reason {
	p := map[string]any{"product": it.Product}
	if it.Amount > 0 {
		p["amount"] = it.Amount
	}
	if it.Unit != "" {
		p["unit"] = it.Unit
	}
	if it.UseBy != 0 {
		p["use_by"] = it.UseBy.String()
	}
	if it.hard {
		p["hard"] = true
	}
	if it.UseSoon {
		p["use_soon"] = true
	}
	return Reason{Code: ReasonUsesOnHand, Params: p}
}

// onHandCovered — сколько других готовок плана уже тратят продукт до срока (приготовленное уже списано из «дома»).
// То же блюдо, которое уже тратит продукт, бонуса не получает: повторять его ради продукта незачем.
func (b *builder) onHandCovered(it onHandItem, own string, recipe uint) int {
	n := 0
	for id, c := range b.cooks {
		if id == own || c.Fixed {
			continue
		}
		if usesProduct(b.recipes[c.RecipeID], it.key) && (it.UseBy == 0 || c.Date <= it.UseBy) {
			if c.RecipeID == recipe {
				return 2
			}
			n++
		}
	}
	return n
}

// holdsHardOnHand — готовка тратит продукт с жёстким сроком: шаг 4 не меняет её рецепт и не отдаёт её еду другой
// готовке (перенос в более ранний день заготовки можно).
func (b *builder) holdsHardOnHand(c *Cook) bool {
	if hasHard(c.Reasons) {
		return true
	}
	for _, p := range c.Parts {
		if s := b.byKey[p.Slot]; s != nil && s.out.Source.CookID == c.ID && hasHard(s.out.Reasons) {
			return true
		}
	}
	return false
}

func hasHard(rs []Reason) bool {
	for _, r := range rs {
		if r.Code == ReasonUsesOnHand && r.Params["hard"] == true {
			return true
		}
	}
	return false
}

func dropOnHand(rs []Reason) []Reason {
	return slices.DeleteFunc(slices.Clone(rs), func(r Reason) bool { return r.Code == ReasonUsesOnHand })
}
