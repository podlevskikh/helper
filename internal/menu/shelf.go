package menu

import "strings"

// Срок «использовать до» для купленного (PRD автоплана 6.8, F-P1; сроки — ответ Тани 10.12.2026, задача 15): по отделу
// и продукту, со скромным запасом. Грибы и зелень — 4 дня, рыба и фарш — 2, мясо и птица — 3, остальные овощи и
// фрукты — 7. Молочное: молоко, кефир, йогурт, сливки — 5; творог, сметана, мягкие сыры — 4; сыр — 14. Остальное без
// срока (0): базовое (яйца, масло, сгущёнка) остаётся в «Обычно есть дома».
const (
	shelfMushroomsHerbs = 4
	shelfFishMince      = 2
	shelfMeat           = 3
	shelfProduce        = 7
	shelfMilk           = 5
	shelfCurd           = 4
	shelfCheese         = 14
)

var (
	mushroomHerbWords = plainList(`гриб|шампиньон|вешенк|опят|лисичк|белые грибы|зелен|укроп|петруш|кинз|базилик|мят|руккол|щавел
		шпинат|салат|зелёный лук|зеленый лук|лук зелен|лук-перо|сельдерей стеб
		mushroom|champignon|portobello|shiitake|oyster mushroom|herb|parsley|dill|cilantro|coriander|basil|mint|rocket|arugula
		spinach|greens|chive|scallion|green onion|spring onion|lettuce|salad|romaine|baby gem|sorrel|watercress|kale|chard`)
	fishMinceWords = plainList(`рыб|лосос|семг|сёмг|форел|треск|тунец|скумбр|сельд|минтай|дорадо|сибас|хек|креветк|мидии|кальмар
		морепродукт|тиляпи|фарш
		fish|salmon|cod|tuna|trout|sea bass|seabass|mackerel|sardine|anchov|shrimp|prawn|squid|mussel|seafood|tilapia|hake
		mince|minced|ground beef|ground meat|ground pork|ground turkey|ground chicken|ground lamb`)
	// Молочное: проверяется по порядку — мягкое раньше сыра («творожный сыр», «cream cheese»), сыр раньше молока.
	longDairyWords = plainList(`сгущ|сгущён|сгущен|condensed|evaporated`)
	curdWords      = plainList(`творог|творож|сметан|рикотт|маскарпоне|моцарел|сливочный сыр|крем фреш|лабне
		cottage cheese|sour cream|cream cheese|ricotta|mascarpone|mozzarella|creme fraiche|crème fraîche|labneh|quark`)
	cheeseWords = plainList(`сыр|пармезан|фета|брынз|cheese|parmesan|feta|cheddar|halloumi|gruyere`)
	milkWords   = plainList(`молок|молоч|сливк|кефир|йогурт|ряженк|простокваш|айран
		milk|buttermilk|cream|kefir|yogurt|yoghurt`)
)

// ShelfDays — сколько дней со дня покупки продукт считается свежим; 0 — без срока. cat — отдел пункта в списке
// (дом мог поправить); пусто или «Другое» — по названию.
func ShelfDays(name, cat string) int {
	if !IsDepartment(cat) {
		cat = Category(name)
	}
	k := " " + plainKey(name)
	has := func(words []string) bool {
		for _, w := range words {
			if strings.Contains(k, " "+w) {
				return true
			}
		}
		return false
	}
	switch cat {
	case CatProduce:
		if has(mushroomHerbWords) {
			return shelfMushroomsHerbs
		}
		return shelfProduce
	case CatMeat:
		if has(fishMinceWords) {
			return shelfFishMince
		}
		return shelfMeat
	case CatDairy:
		switch {
		case has(longDairyWords):
			return 0
		case has(curdWords):
			return shelfCurd
		case has(cheeseWords):
			return shelfCheese
		case has(milkWords):
			return shelfMilk
		}
	}
	return 0
}
