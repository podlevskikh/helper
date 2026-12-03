package menu

import (
	"testing"

	"podlevskikh/awesomeProject/internal/quantity"
)

// SHOP-41: один продукт с жирностью и без, через дефис и пробел — одна строка списка.
func TestKeyIgnoresFatAndHyphen(t *testing.T) {
	for a, b := range map[string]string{
		"Sour cream 10%":                               "Sour cream",
		"Сметана 15–20%":                               "Сметана",
		"Kefir 3.2%":                                   "kefir",
		"Khmeli-suneli (Georgian spice mix)":           "Khmeli suneli",
		"Block-style cottage cheese (tvorog) 1–5% fat": "Block style cottage cheese",
		"Молоко 2,5 % жирности":                        "Молоко",
		"Ёжевика":                                      "ежевика",
	} {
		if Key(a) != Key(b) {
			t.Errorf("Key(%q)=%q, Key(%q)=%q — ждали одно", a, Key(a), b, Key(b))
		}
	}
	if Key("Sour cream") == Key("Cream") {
		t.Error("сметана и сливки — разные продукты")
	}
}

// SHOP-42: разные единицы одного продукта складываются в одну: штуки и граммы, зубчики и граммы,
// пучки и граммы, граммы и миллилитры.
func TestTotalMergesKitchenUnits(t *testing.T) {
	for name, c := range map[string]struct {
		in   []quantity.Part
		want string
	}{
		"Chicken breast fillet": {[]quantity.Part{{Amount: 1, Unit: "шт"}, {Amount: 700, Unit: "г"}}, "4 шт"},
		"Avocado":               {[]quantity.Part{{Amount: 1, Unit: "шт"}, {Amount: 20, Unit: "г"}}, "2 шт"},
		"Onion":                 {[]quantity.Part{{Amount: 1, Unit: "шт"}, {Amount: 200, Unit: "г"}}, "3 шт"},
		"Garlic":                {[]quantity.Part{{Amount: 2, Unit: "зубч."}, {Amount: 30, Unit: "г"}}, "8 зубч."},
		"Dill":                  {[]quantity.Part{{Amount: 1, Unit: "пучок"}, {Amount: 10, Unit: "г"}}, "2 пучок"},
		"Lactose-free milk":     {[]quantity.Part{{Amount: 50, Unit: "г"}, {Amount: 550, Unit: "мл"}}, "600 мл"},
		"Honey":                 {[]quantity.Part{{Amount: 100, Unit: "г"}, {Amount: 20, Unit: "мл"}}, "150 г"},
	} {
		if got := quantity.Format(Total(name, c.in)); got != c.want {
			t.Errorf("%s: %q, ждали %q", name, got, c.want)
		}
	}
}

// SHOP-43: кухонные слова на английском — те же единицы, что по-русски: складываются и переводятся.
func TestKitchenUnitsEnglish(t *testing.T) {
	for q, want := range map[string]string{
		"1 bunch": "пучок", "2 bunches": "пучок", "3 sprigs": "веточка", "2 веточки": "веточка", "1 cob": "початок",
		"2 cobs": "початок", "1 can": "банка", "2 банки": "банка", "10 sheets": "лист", "2 slices": "ломт.", "1 pinch": "щепотка",
	} {
		p := Parts(q)
		if len(p) != 1 || p[0].Unit != want {
			t.Errorf("Parts(%q) = %+v, ждали единицу %q", q, p, want)
		}
	}
}

// SHOP-44: специи и «соль и …» — в «Обычно есть дома, проверьте», а не в «Купить».
func TestPantrySpices(t *testing.T) {
	for _, n := range []string{"Turmeric", "Ground turmeric", "Ground coriander", "Cinnamon", "Cloves", "Italian herbs",
		"Herbes de Provence", "Khmeli-suneli", "Dried garlic", "Juniper berries", "Vanilla extract", "Salt and lemon pepper",
		"Smoked mushroom salt", "Куркума", "Корица молотая", "Хмели-сунели", "Итальянские травы", "Приправа для курицы", "Кориця"} {
		if !Pantry(n) {
			t.Errorf("%q — специя, обычно есть дома", n)
		}
	}
	for _, n := range []string{"Cinnamon rolls", "Garlic", "Fresh ginger", "Cloves of garlic", "Карривурст", "Корицевые булочки", "Coriander"} {
		if Pantry(n) {
			t.Errorf("%q — обычный продукт", n)
		}
	}
}
