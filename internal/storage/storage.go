// Package storage — справочник сроков хранения блюд (docs/сроки-хранения/PRD.md, раздел 3).
//
// Цифры внутри приложения — из курса (решение владелицы 12.12.2026), курс нигде не называем. Каждая строка — класс
// блюда: дни в холодильнике и месяцы в морозилке, в контейнере и в вакууме. Вакуум продлевает только морозилку:
// вакуумные сроки холодильника из курса не используем (решение 12.12).
//
// Рецепт получает класс по названию, типу блюда и главному продукту в составе (Guess). Не узнали — сроки остаются
// пустыми: подсказку ИИ подключим отдельным шагом.
package storage

import "strings"

// Class — класс блюда в справочнике.
type Class struct {
	Key        string // латиницей, для тестов и логов
	FridgeDays int    // дней в холодильнике; 0 — курс не даёт срока
	FreezerOK  bool   // можно морозить
	// FreezerMonths — месяцев в морозилке в контейнере; VacuumMonths — в вакууме (0 — вакуум срок не меняет).
	FreezerMonths int
	VacuumMonths  int
}

// Классы по порядку проверки: первое совпадение побеждает («суп с фрикадельками» — суп, а не мясо).
var (
	Soup        = Class{Key: "soup", FridgeDays: 3, FreezerOK: true, FreezerMonths: 3}
	Lasagna     = Class{Key: "lasagna", FridgeDays: 3, FreezerOK: true, FreezerMonths: 3, VacuumMonths: 6}
	Stuffed     = Class{Key: "stuffed_veg", FridgeDays: 5, FreezerOK: true, FreezerMonths: 3, VacuumMonths: 6}
	Curd        = Class{Key: "curd", FridgeDays: 3, FreezerOK: true, FreezerMonths: 2, VacuumMonths: 3}
	Pate        = Class{Key: "pate", FridgeDays: 3, FreezerOK: true, FreezerMonths: 2, VacuumMonths: 3}
	Sauce       = Class{Key: "sauce", FridgeDays: 7, FreezerOK: true, FreezerMonths: 3, VacuumMonths: 9}
	SoupBase    = Class{Key: "soup_base", FridgeDays: 5, FreezerOK: true, FreezerMonths: 3, VacuumMonths: 6}
	Dough       = Class{Key: "dough", FridgeDays: 5, FreezerOK: true, FreezerMonths: 3, VacuumMonths: 6}
	Dumplings   = Class{Key: "dumplings", FreezerOK: true, FreezerMonths: 3}
	Salad       = Class{Key: "salad", FridgeDays: 5}
	CookedFish  = Class{Key: "cooked_fish", FridgeDays: 3, FreezerOK: true, FreezerMonths: 2, VacuumMonths: 4}
	CookedMeat  = Class{Key: "cooked_meat", FridgeDays: 4, FreezerOK: true, FreezerMonths: 2, VacuumMonths: 4}
	CookedGrain = Class{Key: "cooked_grain", FridgeDays: 3, FreezerOK: true, FreezerMonths: 2, VacuumMonths: 4}
)

type rule struct {
	class Class
	words []string // основы слов; ищем как подстроку в названии без регистра, ё → е
}

var (
	fishRule = rule{CookedFish, []string{"рыб", "лосос", "семг", "форел", "треск", "минтай", "хек", "судак", "тунец", "тунц", "сибас",
		"дорад", "скумбри", "палтус", "кревет", "кальмар", "мидии", "морепродукт",
		"fish", "salmon", "trout", "cod", "tuna", "haddock", "pollock", "hake", "sea bass", "seabass", "mackerel",
		"halibut", "shrimp", "prawn", "squid", "seafood"}}
	meatRule = rule{CookedMeat, []string{"котлет", "тефтел", "фрикадел", "биточк", "гуляш", "рагу", "плов", "жарко", "бефстроган",
		"мяс", "говяд", "свин", "телят", "баран", "куриц", "курин", "цыпл", "индейк", "утк", "кролик", "фарш",
		"шницел", "отбивн", "стейк", "чахохбил", "азу", "люля", "кебаб",
		"meatball", "cutlet", "patty", "patties", "goulash", "stew", "pilaf", "plov", "beef", "pork", "veal",
		"lamb", "chicken", "turkey", "duck", "rabbit", "steak", "schnitzel", "kebab", "bolognese", "ragu"}}
)

// byName — узнаём по названию блюда (и по названию типа блюда дома: «Супы», «Салаты»). Порядок — порядок проверки.
var byName = []rule{
	{Soup, []string{"суп", "борщ", "щи ", "солянк", "бульон", "рассольник", "уха ", "харчо", "шурпа", "окрошк", "гаспачо",
		"soup", "broth", "chowder", "bisque", "minestrone", "ramen", "pho ", "gazpacho", "borscht", "zuppa", "sopa", "suppe"}},
	{Lasagna, []string{"лазань", "запеканк", "гратен", "мусак", "lasagn", "casserole", "gratin", "moussaka", "bake "}},
	{Stuffed, []string{"фарширован", "голубц", "долма", "перцы с", "stuffed", "cabbage roll", "dolma"}},
	{Curd, []string{"сырник", "творожн", "syrniki", "cottage cheese", "cheesecake"}},
	{Pate, []string{"паштет", "pate", "pâté", "terrine"}},
	{SoupBase, []string{"зажарк", "заправка для супа", "sofrito", "soffritto", "mirepoix"}},
	{Dough, []string{"тесто", "dough"}},
	{Dumplings, []string{"пельмен", "вареник", "манты", "хинкал", "dumpling", "pelmeni", "ravioli", "gyoza", "wonton"}},
	{Salad, []string{"салат", "salad", "slaw"}},
	fishRule,
	meatRule,
	{CookedGrain, []string{"гречк", "булгур", "киноа", "перловк", "кускус", "рис отварн", "отварной рис",
		"buckwheat", "bulgur", "quinoa", "couscous", "boiled rice", "steamed rice", "barley"}},
	// Соус — после мяса и рыбы: «тефтели в соусе» — готовое из мяса, «томатный соус» — соус.
	{Sauce, []string{"соус", "подлив", "песто", "sauce", "gravy", "pesto"}},
}

// mainFood — главный продукт в составе, когда название ничего не сказало: «Ужин по-домашнему» из курицы — готовое из мяса.
var mainFood = []rule{fishRule, meatRule}

// noMain — в таких блюдах продукт из состава не решает: омлет с ветчиной и десерт с творогом — не «готовое из мяса».
var noMain = []string{"завтрак", "омлет", "яичниц", "каша", "десерт", "торт", "пирог", "печень", "маффин", "кекс",
	"блин", "оладь", "смузи", "напит", "перекус", "бутерброд", "сэндвич", "тост",
	"breakfast", "omelet", "omelette", "porridge", "oatmeal", "dessert", "cake", "pie", "cookie", "muffin", "pancake",
	"smoothie", "drink", "snack", "sandwich", "toast"}

func norm(s string) string {
	return " " + strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), "ё", "е") + " "
}

func match(rules []rule, s string) (Class, bool) {
	for _, r := range rules {
		for _, w := range r.words {
			if strings.Contains(s, w) {
				return r.class, true
			}
		}
	}
	return Class{}, false
}

// Guess — класс блюда по названию рецепта, названию его типа блюда и составу. ok=false — не узнали.
func Guess(name, dishType, ingredients string) (Class, bool) {
	n := norm(name)
	if c, ok := match(byName, n); ok {
		return c, true
	}
	t := norm(dishType)
	if c, ok := match(byName[:9], t); ok { // тип «Супы», «Салаты»; «Обед» и «Ужин» сами ничего не говорят
		return c, true
	}
	for _, w := range noMain {
		if strings.Contains(n, w) || strings.Contains(t, w) {
			return Class{}, false
		}
	}
	return match(mainFood, norm(firstLines(ingredients, 3)))
}

// firstLines — первые n продуктов: главный продукт обычно сверху, а «куриный бульон» в конце не делает блюдо мясным.
func firstLines(s string, n int) string {
	lines := strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == ';' })
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, " ")
}

// Terms — сроки рецепта; nil у числа — неизвестно.
type Terms struct {
	FridgeDays    *int
	FreezerOK     bool
	FreezerMonths *int
	VacuumMonths  *int
}

// Fill — дополнить пустые сроки по классу: заданное человеком не трогаем. Морозилку включаем, только если класс
// разрешает и рецепт её не запретил вместе со сроком. Вакуум — не короче контейнера; класс без вакуумного срока
// (суп) оставляет его пустым: вакуум срок не меняет.
func (c Class) Fill(t Terms) Terms {
	pos := func(v int) *int {
		if v <= 0 {
			return nil
		}
		return &v
	}
	if t.FridgeDays == nil {
		t.FridgeDays = pos(c.FridgeDays)
	}
	if !c.FreezerOK {
		return t
	}
	if t.FreezerMonths == nil {
		t.FreezerOK = true
		t.FreezerMonths = pos(c.FreezerMonths)
	}
	if t.VacuumMonths == nil && c.VacuumMonths > 0 && t.FreezerMonths != nil {
		t.VacuumMonths = pos(max(c.VacuumMonths, *t.FreezerMonths))
	}
	return t
}
