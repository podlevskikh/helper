package plans

import (
	"slices"
	"strings"

	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/storage"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// Рецепты-заготовки и сырое (CR-16, только дома пачки): соус, маринад и фарш готовят впрок только к блюду меню, сырую
// рыбу и курицу впрок только маринуют или морозят. Признаков в базе нет — выводим из названия, состава и способа.

// componentMain — сколько первых продуктов заготовки считаются главными: по ним видно, что фарш из той же говядины.
const componentMain = 3

// prepTraits — у рецептов ядра (по id из list) поля CR-16 (Component, Needs, RawProtein) и NEW-06 (Side). types — имена
// типов блюд. Ответ — рецепты, заготовкам которых нужен гарнир (needsSide).
func prepTraits(list []models.Recipe, types map[uint]string, out []weekplan.Recipe) map[uint]bool {
	sides := map[uint]bool{}
	at := map[uint]int{}
	for i, w := range out {
		at[w.ID] = i
	}
	type comp struct {
		id         uint
		kind, name string
		main       []string
	}
	var comps []comp
	for _, r := range list {
		i, ok := at[r.ID]
		if !ok {
			continue
		}
		typ := ""
		if r.DishTypeID != nil {
			typ = types[*r.DishTypeID]
		}
		out[i].Side = isSide(r, typ)
		if needsSide(r) {
			sides[r.ID] = true
		}
		k := storage.Component(r.Name)
		out[i].RawProtein = k == "" && storage.RawProtein(r.Name, typ, r.Ingredients, r.Protein) // маринад — не блюдо из сырого
		if k != "" {
			out[i].Component = k
			c := comp{id: r.ID, kind: k, name: r.Name}
			for _, n := range menu.DishNeeds(r) {
				if key := menu.Key(n.Name); key != "" && len(c.main) < componentMain {
					c.main = append(c.main, key)
				}
			}
			comps = append(comps, c)
		}
	}
	if len(comps) == 0 {
		return sides
	}
	for _, r := range list {
		i, ok := at[r.ID]
		if !ok || out[i].Component != "" {
			continue
		}
		text := r.Ingredients + "\n" + r.Instructions
		for _, c := range comps {
			if storage.Mentions(r.Ingredients, c.name) || storage.UsesComponent(c.kind, text) && shares(out[i].Products, c.main) {
				out[i].Needs = append(out[i].Needs, c.id)
			}
		}
	}
	return sides
}

// sideTypeWords — тип блюда «Гарнир».
var sideTypeWords = []string{"гарнир", "side", "garnish"}

// sideBases — основа гарнира (метка рецепта Base).
var sideBases = []string{"rice", "potato", "grain", "pasta", "noodles"}

// isSide — рецепт — гарнир (NEW-06): тип блюда «Гарнир», отварная крупа по названию или основа без белка (метки
// разнообразия: protein = none, base — крупа, картофель, паста), но не суп и не салат.
func isSide(r models.Recipe, typ string) bool {
	t := strings.ToLower(typ)
	for _, w := range sideTypeWords {
		if strings.Contains(t, w) {
			return true
		}
	}
	if c, ok := storage.Guess(r.Name, "", ""); ok && c.Key == storage.CookedGrain.Key {
		return true
	}
	return r.Protein == "none" && slices.Contains(sideBases, r.Base) && r.Format != "soup" && r.Format != "salad"
}

// needsSide — заготовке из рецепта нужен гарнир (роль «Нужен гарнир» берём из рецепта, NEW-06): белок без основы
// (котлеты, тефтели, рыба), не суп, не салат и не боул. Меток нет — целое блюдо.
func needsSide(r models.Recipe) bool {
	return r.Base == "none" && r.Protein != "" && r.Protein != "none" && r.Format != "soup" && r.Format != "salad" && r.Format != "bowl"
}

func shares(a, b []string) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}
