// Package storage — справочник сроков хранения блюд (docs/сроки-хранения/PRD.md, раздел 3).
//
// Цифры внутри приложения — из курса (решение владелицы 12.12.2026), курс нигде не называем. Каждая строка — класс
// блюда: дни в холодильнике и месяцы в морозилке, в контейнере и в вакууме. Вакуум продлевает только морозилку:
// вакуумные сроки холодильника из курса не используем (решение 12.12).
//
// Рецепт получает класс по названию, типу блюда и главному продукту в составе (Guess). Не узнали — сроки остаются
// пустыми: подсказку ИИ подключим отдельным шагом.
package storage

import (
	"strings"
	"unicode"
)

// Class — класс блюда в справочнике.
type Class struct {
	Key        string // латиницей, для тестов и логов
	FridgeDays int    // дней в холодильнике; 0 — курс не даёт срока
	FreezerOK  bool   // можно морозить
	// FreezerMonths — месяцев в морозилке в контейнере; VacuumMonths — в вакууме (0 — вакуум срок не меняет).
	FreezerMonths int
	VacuumMonths  int
	// KeepsDays — сколько дней держит вкус (NEW-01, recipes.keeps_days): 0 — к столу, 1 — на завтра, 3 — 2–3 дня.
	// Это не срок безопасности: рыба и крупа лежат 3 дня, но на завтра уже не те.
	KeepsDays int
}

// Классы по порядку проверки: первое совпадение побеждает («суп с фрикадельками» — суп, а не мясо).
var (
	Soup        = Class{Key: "soup", FridgeDays: 3, FreezerOK: true, FreezerMonths: 3, KeepsDays: 3}
	Lasagna     = Class{Key: "lasagna", FridgeDays: 3, FreezerOK: true, FreezerMonths: 3, VacuumMonths: 6, KeepsDays: 3}
	Stuffed     = Class{Key: "stuffed_veg", FridgeDays: 5, FreezerOK: true, FreezerMonths: 3, VacuumMonths: 6, KeepsDays: 3}
	Curd        = Class{Key: "curd", FridgeDays: 3, FreezerOK: true, FreezerMonths: 2, VacuumMonths: 3, KeepsDays: 1}
	Pate        = Class{Key: "pate", FridgeDays: 3, FreezerOK: true, FreezerMonths: 2, VacuumMonths: 3, KeepsDays: 3}
	Sauce       = Class{Key: "sauce", FridgeDays: 7, FreezerOK: true, FreezerMonths: 3, VacuumMonths: 9, KeepsDays: 3}
	SoupBase    = Class{Key: "soup_base", FridgeDays: 5, FreezerOK: true, FreezerMonths: 3, VacuumMonths: 6, KeepsDays: 3}
	Dough       = Class{Key: "dough", FridgeDays: 5, FreezerOK: true, FreezerMonths: 3, VacuumMonths: 6}
	Dumplings   = Class{Key: "dumplings", FreezerOK: true, FreezerMonths: 3}
	Salad       = Class{Key: "salad", FridgeDays: 5}
	CookedFish  = Class{Key: "cooked_fish", FridgeDays: 3, FreezerOK: true, FreezerMonths: 2, VacuumMonths: 4}
	CookedMeat  = Class{Key: "cooked_meat", FridgeDays: 4, FreezerOK: true, FreezerMonths: 2, VacuumMonths: 4, KeepsDays: 3}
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

// noKeep — «к столу» по названию (NEW-01): паста, рис, каша, омлет и яйца назавтра уже не те, даже с мясом в
// названии («паста с курицей»). Суп и запеканку проверяем раньше: «суп с лапшой» и «запеканка из макарон» держат вкус.
var noKeep = []string{"паста", "пасту", "пасты", "пастой", "макарон", "спагет", "лапш", "феттучин", "пенне", "ризотто",
	" рис", "рисом", "рисов", "каша", "кашк", "омлет", "яичниц", "яйц", "фриттат", "шакшук",
	"pasta", "spaghetti", "noodle", "penne", "fettuccine", "macaroni", "linguine", "tagliatelle", "risotto", " rice",
	"porridge", "oatmeal", "omelet", "frittata", "shakshuka", "eggs", " egg ", "scrambled"}

// Keeps — сколько дней блюдо держит вкус (NEW-01, recipes.keeps_days) по названию, типу и составу: суп, мясо,
// котлеты, рагу, запеканка, соус — 3; крупа, паста, рыба, салат, омлет — 0. ok=false — класс не узнали (тогда 0).
func Keeps(name, dishType, ingredients string) (days int, ok bool) {
	n := norm(name)
	if c, ok := match(byName[:2], n); ok { // суп, запеканка
		return c.KeepsDays, true
	}
	for _, w := range noKeep {
		if strings.Contains(n, w) {
			return 0, true
		}
	}
	c, ok := Guess(name, dishType, ingredients)
	return c.KeepsDays, ok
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

// Рецепты-заготовки (CR-16, PRD «еда без лишнего»): соус, маринад и фарш готовят впрок только к блюду меню.
const (
	ComponentSauce    = "sauce"
	ComponentMarinade = "marinade"
	ComponentMince    = "mince"
)

// componentWords — слово рецепта-заготовки; заготовка — когда оно первое или последнее слово названия.
var componentWords = map[string]string{
	"соус": ComponentSauce, "песто": ComponentSauce, "подлива": ComponentSauce, "sauce": ComponentSauce,
	"pesto": ComponentSauce, "gravy": ComponentSauce,
	"маринад": ComponentMarinade, "marinade": ComponentMarinade,
	"фарш": ComponentMince, "mince": ComponentMince, "minced": ComponentMince,
}

// dishLinks — связки «блюдо с соусом»: «Паста с томатным соусом», «Chicken in teriyaki sauce» — блюдо, а не заготовка.
var dishLinks = []string{" с ", " со ", " в ", " во ", " под ", " with ", " in ", " on ", " and ", " и "}

// Component — рецепт не блюдо, а заготовка для других: «Томатный соус», «Песто», «Маринад для курицы», «Домашний фарш»,
// «Turkey mince». Блюдо со связкой («Тефтели в соусе», «Котлеты из фарша» — фарш не первое и не последнее слово) —
// не заготовка. Первым словом заготовка — только по-русски («Соус болоньезе»: главное слово впереди); в английском
// главное слово последнее («Pesto Shrimp Pasta» — паста), первым — лишь одно слово или «Marinade for …». "" — блюдо.
func Component(name string) string {
	n := norm(name)
	f := strings.Fields(strings.NewReplacer(",", " ", ".", " ", "(", " ", ")", " ", "«", " ", "»", " ", "\"", " ").Replace(n))
	if len(f) == 0 {
		return ""
	}
	if k, ok := componentWords[f[0]]; ok && (cyrillic(f[0]) || len(f) == 1 || f[1] == "for") {
		return k
	}
	for _, w := range dishLinks {
		if strings.Contains(n, w) {
			return ""
		}
	}
	return componentWords[f[len(f)-1]]
}

// cyrillic — в слове есть русская буква.
func cyrillic(w string) bool {
	for _, r := range w {
		if unicode.Is(unicode.Cyrillic, r) {
			return true
		}
	}
	return false
}

// componentUse — слова в составе или способе блюда, по которым видно, что ему нужна заготовка этого вида. Фарш — шаг
// «через мясорубку»: дома мясо крутят сами, в составе — кусок мяса, а не готовый фарш.
var componentUse = map[string][]string{
	ComponentSauce:    {"соус", "песто", "подлив", "sauce", "pesto", "gravy"},
	ComponentMarinade: {"маринад", "маринов", "маринуй", "замарин", "marinade", "marinate"},
	ComponentMince:    {"фарш", "мясорубк", "mince", "minced", "grinder", "ground meat", "ground beef", "ground turkey", "ground chicken"},
}

// UsesComponent — в тексте блюда (состав и способ) есть заготовка вида kind.
func UsesComponent(kind, text string) bool {
	t := norm(text)
	for _, w := range componentUse[kind] {
		if strings.Contains(t, w) {
			return true
		}
	}
	return false
}

// Mentions — в тексте блюда есть название рецепта-заготовки целиком («томатный соус» в составе пасты).
func Mentions(text, name string) bool {
	n := strings.TrimSpace(norm(name))
	return n != "" && strings.Contains(norm(text), n)
}

// chickenWords — курица в названии или главном продукте.
var chickenWords = []string{"куриц", "курин", "цыпл", "окорочк", "chicken"}

// RawProtein — главное в блюде — рыба или курица, которые готовят из сырого (CR-16: впрок их только маринуют или
// морозят, в холодильник впрок не готовят). Суп, запеканка, фаршированное, паштет, соус — уже готовое блюдо: нет.
// protein — метка рецепта (fish, seafood, chicken), если её поставили.
func RawProtein(name, dishType, ingredients, protein string) bool {
	c, ok := Guess(name, dishType, ingredients)
	if ok && c.Key != CookedFish.Key && c.Key != CookedMeat.Key {
		return false
	}
	switch protein {
	case "fish", "seafood", "chicken":
		return true
	}
	if !ok {
		return false
	}
	if c.Key == CookedFish.Key {
		return true
	}
	n := norm(name) + norm(firstLines(ingredients, 3))
	for _, w := range chickenWords {
		if strings.Contains(n, w) {
			return true
		}
	}
	return false
}
