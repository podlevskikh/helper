package menu

import "testing"

// SHOP-21: «обычно есть дома» и вода на 10 языках; похожие продукты не путаем.
func TestPantryTenLanguages(t *testing.T) {
	for _, n := range []string{"Salt", "Flour", "Olive oil", "Extra virgin olive oil", "Salt, to taste", "Black pepper", "All-purpose flour (sifted)",
		"Соль", "Соль морская", "Мука пшеничная", "Мёд", "Сіль", "Борошно", "Олія соняшникова", "Sal", "Harina de trigo", "Aceite de oliva",
		"Αλάτι", "Αλεύρι", "Ελαιόλαδο", "ملح", "دقيق أبيض", "زيت زيتون", "Asin", "Asukal", "Mantika", "Garam", "Tepung terigu", "Minyak zaitun",
		"नुन", "चिनी", "तेल", "ලුණු", "සීනි", "පිටි"} {
		if !Pantry(n) {
			t.Errorf("%q — обычно есть дома", n)
		}
	}
	for _, n := range []string{"Flour tortillas", "Sugar snap peas", "Salted butter", "Bell pepper", "Pepperoni", "Saltine crackers", "Olives",
		"Перец сладкий", "Масло сливочное", "Медовик", "Салат", "Перець солодкий", "Salmón", "Salsa", "Αλάτιστα", "Gula-gula", "Harissa"} {
		if Pantry(n) {
			t.Errorf("%q — обычный продукт", n)
		}
	}
	for _, n := range []string{"Water", "Boiling water", "Вода", "Вода (горячая)", "Гаряча вода", "Agua tibia", "Νερό", "ماء", "Tubig", "Air panas", "पानी", "වතුර"} {
		if !Skip(n) {
			t.Errorf("%q — не покупаем", n)
		}
	}
	for _, n := range []string{"Coconut water", "Water chestnuts", "Watermelon", "Agua de coco", "Air kelapa", "Водоросли", "Rose water"} {
		if Skip(n) {
			t.Errorf("%q — покупаем", n)
		}
	}
}
