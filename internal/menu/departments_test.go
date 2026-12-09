package menu

import "testing"

func TestCategory(t *testing.T) {
	cases := map[string]string{
		// Овощи и фрукты
		"Свёкла": CatProduce, "Перец сладкий": CatProduce, "Зелёный лук": CatProduce, "Шампиньоны": CatProduce,
		"Tomatoes": CatProduce, "Red onion": CatProduce, "Eggplant": CatProduce, "Butternut squash": CatProduce,
		"Cherry tomatoes": CatProduce, "Peaches": CatProduce, "Fresh parsley": CatProduce, "Cauliflower": CatProduce,
		// Хлеб
		"Хлеб бородинский": CatBakery, "Лаваш": CatBakery, "Tortillas": CatBakery, "Sourdough bread": CatBakery, "Pita": CatBakery,
		// Мясо и рыба
		"Говядина на кости": CatMeat, "Курица на суп": CatMeat, "Филе индейки": CatMeat, "Креветки": CatMeat,
		"Turkey drumsticks": CatMeat, "Turkey fillet": CatMeat, "Chicken breast": CatMeat, "Salmon fillet": CatMeat,
		"Minced beef": CatMeat, "Ham": CatMeat,
		// Молочное и яйца
		"Сметана": CatDairy, "Яйца": CatDairy, "Масло сливочное": CatDairy, "Сыр твёрдый": CatDairy,
		"Eggs": CatDairy, "Greek yogurt": CatDairy, "Ricotta": CatDairy, "Butter": CatDairy, "Cream cheese": CatDairy,
		"Milk 2.5%": CatDairy,
		// Бакалея
		"Спагетти": CatGrocery, "Гречка": CatGrocery, "Томатная паста": CatGrocery, "Масло оливковое": CatGrocery,
		"Whey protein": CatGrocery, "Quinoa": CatGrocery, "Tomato paste": CatGrocery, "Coconut milk": CatGrocery,
		"Peanut butter": CatGrocery, "Chicken stock": CatGrocery, "Breadcrumbs": CatGrocery, "Pearl barley": CatGrocery,
		"Rice": CatGrocery, "Canned chickpeas": CatGrocery, "Fish sauce": CatGrocery, "Протеин": CatGrocery,
		// Заморозка — «замороженное» главнее продукта
		"Замороженный горошек": CatFrozen, "Frozen peas": CatFrozen, "Frozen chicken breast": CatFrozen,
		"Мороженое": CatFrozen, "Ice cream": CatFrozen,
		// Дом и прочее
		"Пакеты для хранения детских вещей": CatHousehold, "Мешки": CatHousehold, "Губки для посуды": CatHousehold,
		"Туалетная бумага": CatHousehold, "Dish soap": CatHousehold, "Paper towels": CatHousehold, "Подгузники": CatHousehold,
		"Зеркало в розовую": CatHousehold, "Батарейки": CatHousehold,
		"Fresh or frozen raspberries": CatProduce, "Avocado oil": CatGrocery, "Cashew butter": CatGrocery,
		"Garlic powder": CatGrocery, "Fennel seeds": CatGrocery, "Dried thyme": CatGrocery, "Scallions, sliced": CatProduce,
		"Cardamom": CatGrocery, "Firm tofu": CatGrocery, "Baby bok choy": CatProduce,
		// Из ревью 09.12: несколько слов, равная длина.
		"Куриные яйца": CatDairy, "Яйца куриные": CatDairy, "Яйцо куриное": CatDairy, "Vegetable oil": CatGrocery,
		"Vegetable stock": CatGrocery, "Chicken broth": CatGrocery, "Canned tomatoes": CatGrocery, "Corned beef": CatMeat,
		"Паста томатная": CatGrocery, "Apple juice": CatGrocery, "Lemon juice": CatGrocery, "Кокосовое молоко": CatGrocery,
		"Кукурузные хлопья": CatGrocery, "Зелёный чай": CatGrocery, "Чёрный перец": CatGrocery, "Молотый перец": CatGrocery,
		"Зубная паста": CatHousehold, "Апельсиновый сок": CatGrocery, "Swiss chard": CatProduce,
		// Не узнали
		"Сюрприз для Алисы": CatOther, "": CatOther,
	}
	for name, want := range cases {
		if got := Category(name); got != want {
			t.Errorf("%q → %s, ждали %s", name, got, want)
		}
	}
}

func TestDepartmentsOrder(t *testing.T) {
	want := []string{CatProduce, CatBakery, CatMeat, CatDairy, CatGrocery, CatFrozen, CatHousehold}
	if len(Departments) != len(want) {
		t.Fatalf("отделы: %v", Departments)
	}
	for i, c := range want {
		if Departments[i] != c || DeptRank(c) != i {
			t.Errorf("отдел %d: %s (ранг %d), ждали %s", i, Departments[i], DeptRank(c), c)
		}
	}
	if DeptRank(CatOther) != len(want) || DeptRank("nonsense") != len(want) {
		t.Error("«Другое» и неизвестное — последними")
	}
	if !IsDepartment(CatMeat) || IsDepartment(CatOther) || IsDepartment("") {
		t.Error("выбрать можно только один из семи отделов")
	}
}
