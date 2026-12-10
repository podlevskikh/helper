package menu

import "strings"

// Срок «использовать до» для купленного (PRD автоплана 6.8, F-P1): по отделу и продукту, со скромным запасом.
// Грибы и зелень — 4 дня, рыба и фарш — 1 день, мясо и птица — 2 дня, остальные овощи и фрукты — 7 дней,
// остальное без срока (0): базовое остаётся в «Обычно есть дома».
const (
	shelfMushroomsHerbs = 4
	shelfFishMince      = 1
	shelfMeat           = 2
	shelfProduce        = 7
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
	}
	return 0
}
