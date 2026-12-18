package plans

import (
	"slices"
	"testing"

	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// CR-16: соус, маринад и фарш — заготовки к блюдам, которым они нужны; сырая рыба и курица видны по названию.
func TestPrepTraits(t *testing.T) {
	list := []models.Recipe{
		{ID: 1, Name: "Томатный соус", Ingredients: "Томаты 400 г\nЧеснок 2 зуб."},
		{ID: 2, Name: "Паста с томатным соусом", Ingredients: "Паста 300 г\nТоматный соус 200 мл"},
		{ID: 3, Name: "Домашний фарш", Ingredients: "Beef shoulder 500 g\nЛук 1 шт"},
		{ID: 4, Name: "Котлеты", Ingredients: "Beef shoulder 500 g\nЯйцо 1 шт", Instructions: "Пропустите мясо через мясорубку."},
		{ID: 5, Name: "Гуляш", Ingredients: "Beef shoulder 600 g\nПаприка", Instructions: "Нарежьте кубиками."},
		{ID: 6, Name: "Маринад для курицы", Ingredients: "Соевый соус 50 мл\nМёд 1 ст. л."},
		{ID: 7, Name: "Курица терияки", Ingredients: "Куриное филе 500 г\nСоевый соус 50 мл", Instructions: "Замаринуйте курицу на час."},
		{ID: 8, Name: "Запечённый лосось", Ingredients: "Лосось 400 г"},
		{ID: 9, Name: "Куриный суп", Ingredients: "Курица 500 г", Protein: "chicken"},
	}
	out := make([]weekplan.Recipe, len(list))
	for i, r := range list {
		out[i].ID = r.ID
		for _, n := range menu.DishNeeds(r) {
			out[i].Products = append(out[i].Products, menu.Key(n.Name))
		}
	}
	prepTraits(list, nil, out)
	want := []struct {
		comp  string
		needs []uint
		raw   bool
	}{
		{weekplan.ComponentSauce, nil, false},
		{"", []uint{1}, false},
		{weekplan.ComponentMince, nil, false},
		{"", []uint{3}, false},
		{"", nil, false}, // гуляш из того же мяса, но без мясорубки: фарш ему не нужен
		{weekplan.ComponentMarinade, nil, false},
		{"", []uint{6}, true},
		{"", nil, true},
		{"", nil, false},
	}
	for i, w := range want {
		got := out[i]
		if got.Component != w.comp || !slices.Equal(got.Needs, w.needs) || got.RawProtein != w.raw {
			t.Errorf("%s: component %q needs %v raw %v, want %q %v %v", list[i].Name, got.Component, got.Needs, got.RawProtein, w.comp, w.needs, w.raw)
		}
	}
}

// NEW-06: гарнир — по типу блюда, отварной крупе или основе без белка; заготовке из рецепта нужен гарнир, когда в ней
// белок без основы (котлеты), а не суп и не боул. Меток нет — целое блюдо.
func TestSideRoles(t *testing.T) {
	cases := []struct {
		r          models.Recipe
		typ        string
		side, need bool
	}{
		{models.Recipe{Name: "Гречка"}, "Гарнир", true, false},
		{models.Recipe{Name: "Отварной рис"}, "Ужин", true, false},
		{models.Recipe{Name: "Пюре", Protein: "none", Base: "potato"}, "Ужин", true, false},
		{models.Recipe{Name: "Котлеты", Protein: "beef", Base: "none", Format: "pan"}, "Ужин", false, true},
		{models.Recipe{Name: "Суп с фрикадельками", Protein: "beef", Base: "none", Format: "soup"}, "Ужин", false, false},
		{models.Recipe{Name: "Плов", Protein: "beef", Base: "rice"}, "Ужин", false, false},
		{models.Recipe{Name: "Тефтели"}, "Ужин", false, false},
	}
	for _, c := range cases {
		if got := isSide(c.r, c.typ); got != c.side {
			t.Errorf("isSide(%s) = %v", c.r.Name, got)
		}
		if got := needsSide(c.r); got != c.need {
			t.Errorf("needsSide(%s) = %v", c.r.Name, got)
		}
	}
}
