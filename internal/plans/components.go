package plans

import (
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/storage"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// Рецепты-заготовки и сырое (CR-16, только дома пачки): соус, маринад и фарш готовят впрок только к блюду меню, сырую
// рыбу и курицу впрок только маринуют или морозят. Признаков в базе нет — выводим из названия, состава и способа.

// componentMain — сколько первых продуктов заготовки считаются главными: по ним видно, что фарш из той же говядины.
const componentMain = 3

// prepTraits — у рецептов ядра (по id из list) поля CR-16: Component, Needs, RawProtein. types — имена типов блюд.
func prepTraits(list []models.Recipe, types map[uint]string, out []weekplan.Recipe) {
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
		return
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
