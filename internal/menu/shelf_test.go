package menu

import "testing"

// F-P1 (PRD автоплана 6.8): «использовать до» по отделу и продукту со скромным запасом.
func TestShelfDays(t *testing.T) {
	for _, c := range []struct {
		name, cat string
		want      int
	}{
		{"Шампиньоны", "", 4},
		{"Champignon mushrooms", "", 4},
		{"Укроп", "", 4},
		{"Fresh parsley", "", 4},
		{"Шпинат", "", 4},
		{"Треска", "", 1},
		{"Salmon fillet", "", 1},
		{"Фарш говяжий", "", 1},
		{"Ground beef", "", 1},
		{"Куриное филе", "", 2},
		{"Говядина", "", 2},
		{"Морковь", "", 7},
		{"Apples", "", 7},
		{"Рис", "", 0},
		{"Молоко", "", 0},
		{"Сушёные грибы", CatGrocery, 0}, // отдел дома важнее слов: сушёное — бакалея
		{"Frozen peas", "", 0},
		{"Тунец консервированный", CatGrocery, 0},
		{"Кинза", CatProduce, 4},
		{"Shrimp", CatFrozen, 0},
	} {
		if got := ShelfDays(c.name, c.cat); got != c.want {
			t.Errorf("%s (%s): %d, want %d", c.name, c.cat, got, c.want)
		}
	}
}
