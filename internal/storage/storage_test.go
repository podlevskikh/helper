package storage

import "testing"

func TestGuess(t *testing.T) {
	cases := []struct {
		name, dishType, ingredients string
		want                        string // "" — не узнали
	}{
		{"Тефтели в томатном соусе", "Обед", "", "cooked_meat"},
		{"Суп с фрикадельками", "Обед", "", "soup"},
		{"Борщ", "", "", "soup"},
		{"Лазанья болоньезе", "", "", "lasagna"},
		{"Голубцы", "", "", "stuffed_veg"},
		{"Сырники", "Завтрак", "", "curd"},
		{"Куриный паштет", "", "", "pate"},
		{"Томатный соус", "", "", "sauce"},
		{"Пельмени домашние", "", "", "dumplings"},
		{"Салат с курицей", "", "", "salad"},
		{"Запечённый лосось", "", "", "cooked_fish"},
		{"Гречка отварная", "", "", "cooked_grain"},
		{"Meatballs in tomato sauce", "", "", "cooked_meat"},
		{"Chicken noodle soup", "", "", "soup"},
		{"Гороховое пюре", "Супы", "", "soup"},
		// Название ничего не сказало: главный продукт из первых строк состава.
		{"Ужин по-домашнему", "Ужин", "Курица 500 г\nКартофель 4 шт", "cooked_meat"},
		{"Ужин по-домашнему", "Ужин", "Картофель 4 шт\nМорковь 1 шт\nЛук 1 шт\nКуриный бульон 200 мл", ""},
		// Завтраки и десерты состав не решает.
		{"Омлет", "Завтрак", "Ветчина 50 г\nЯйца 3 шт", ""},
		{"Тирамису", "Десерт", "", ""},
		{"Овсяная каша", "Завтрак", "", ""},
	}
	for _, c := range cases {
		got, ok := Guess(c.name, c.dishType, c.ingredients)
		if !ok {
			got.Key = ""
		}
		if got.Key != c.want {
			t.Errorf("Guess(%q, %q) = %q, хотели %q", c.name, c.dishType, got.Key, c.want)
		}
	}
}

func TestFill(t *testing.T) {
	n := func(v int) *int { return &v }
	// Пустые сроки — целиком из класса, вакуум отдельно.
	got := CookedMeat.Fill(Terms{})
	if *got.FridgeDays != 4 || !got.FreezerOK || *got.FreezerMonths != 2 || *got.VacuumMonths != 4 {
		t.Fatalf("пустые: %+v", got)
	}
	// Заданное человеком не трогаем; вакуум не короче контейнера.
	got = CookedMeat.Fill(Terms{FridgeDays: n(2), FreezerOK: true, FreezerMonths: n(6)})
	if *got.FridgeDays != 2 || *got.FreezerMonths != 6 || *got.VacuumMonths != 6 {
		t.Fatalf("заданные: %+v", got)
	}
	// Суп: вакуум срок не меняет — поле пустое.
	if got = Soup.Fill(Terms{}); got.VacuumMonths != nil || *got.FreezerMonths != 3 || *got.FridgeDays != 3 {
		t.Fatalf("суп: %+v", got)
	}
	// Салат не морозят: морозилку не включаем.
	if got = Salad.Fill(Terms{}); got.FreezerOK || got.FreezerMonths != nil || *got.FridgeDays != 5 {
		t.Fatalf("салат: %+v", got)
	}
	// Пельмени: срока холодильника у курса нет.
	if got = Dumplings.Fill(Terms{}); got.FridgeDays != nil || *got.FreezerMonths != 3 {
		t.Fatalf("пельмени: %+v", got)
	}
}

// NEW-01 (PL-02): сколько дней блюдо держит вкус — по классу, «к столу» по названию сильнее мяса в названии.
func TestKeeps(t *testing.T) {
	cases := []struct {
		name, dishType, ingredients string
		want                        int
	}{
		{"Борщ", "", "", 3},
		{"Суп с лапшой", "", "", 3},
		{"Тефтели в томатном соусе", "Ужин", "", 3},
		{"Котлеты куриные", "", "", 3},
		{"Рагу из индейки", "", "", 3},
		{"Запеканка из макарон", "", "", 3},
		{"Томатный соус", "", "", 3},
		{"Ужин по-домашнему", "Ужин", "Курица 500 г\nКартофель 4 шт", 3},
		{"Гречка отварная", "", "", 0},
		{"Паста с курицей", "Ужин", "", 0},
		{"Курица с рисом", "Ужин", "", 0},
		{"Chicken fried rice", "", "", 0},
		{"Spaghetti bolognese", "", "", 0},
		{"Запечённый лосось", "", "", 0},
		{"Салат с курицей", "", "", 0},
		{"Омлет с ветчиной", "Завтрак", "", 0},
		{"Овсяная каша", "Завтрак", "", 0},
		{"Тирамису", "Десерт", "", 0},
	}
	for _, c := range cases {
		if got, _ := Keeps(c.name, c.dishType, c.ingredients); got != c.want {
			t.Errorf("Keeps(%q) = %d, хотели %d", c.name, got, c.want)
		}
	}
}
