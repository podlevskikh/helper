package menu

import (
	"strings"
	"unicode/utf8"
)

// Отделы магазина — значения поля ShoppingListItem.Category. Порядок Departments — обычный путь по магазину,
// в нём же разделы списка покупок. CatOther — «не узнали»: выбрать его руками нельзя, раздел всегда последний.
const (
	CatProduce   = "produce"   // овощи и фрукты
	CatBakery    = "bakery"    // хлеб
	CatMeat      = "meat"      // мясо и рыба
	CatDairy     = "dairy"     // молочное и яйца
	CatGrocery   = "grocery"   // бакалея
	CatFrozen    = "frozen"    // заморозка
	CatHousehold = "household" // дом и прочее (не еда)
	CatOther     = "other"
)

var Departments = []string{CatProduce, CatBakery, CatMeat, CatDairy, CatGrocery, CatFrozen, CatHousehold}

// DeptRank — место отдела в списке; «Другое» и неизвестное — после всех.
func DeptRank(cat string) int {
	for i, c := range Departments {
		if c == cat {
			return i
		}
	}
	return len(Departments)
}

// IsDepartment — отдел, который можно выбрать руками.
func IsDepartment(cat string) bool { return DeptRank(cat) < len(Departments) }

// Слова совпадают с началом слова в названии («томат» — «томаты», «tomato» — «tomatoes»). Если подошло несколько,
// побеждает самое длинное: «tomato paste» (бакалея) главнее «tomato» (овощи), «coconut milk» — главнее «milk»;
// при равной длине — отдел дальше по пути магазина.
// «Замороженное» главнее всего: «Frozen chicken breast» — заморозка.
var frozenWords = plainList(`frozen|ice cream|замороженн|заморож|морожен`)

var deptWords = map[string]string{
	CatProduce: `картоф|картошк|морков|лук|лук порей|чеснок|свекл|капуст|брокколи|кабач|цукин|баклаж|перец|помидор|томат|черри|огур
		зелен|укроп|петруш|кинз|базилик|мят|руккол|щавел|розмарин|тимьян|салат|шпинат|сельдере|спарж|редис|редьк|репа|пастернак
		батат|тыкв|гриб|шампиньон|вешенк|кукуруз|горошек|стручков|фасоль стручк|имбир|авокадо
		лимон|лайм|апельсин|мандарин|грейпфрут|банан|яблок|груш|слива|сливы|персик|нектарин|абрикос|виноград|киви|манго|ананас
		дын|арбуз|гранат|хурм|инжир|ягод|клубник|малин|черник|голубик|вишн|черешн|смородин|фрукт|овощ
		tomato|cherry tomato|potato|sweet potato|onion|red onion|spring onion|green onion|shallot|leek|garlic|carrot|beet|beetroot
		cabbage|broccoli|cauliflower|zucchini|courgette|eggplant|aubergine|pepper|bell pepper|chili|chilli|cucumber|lettuce
		salad|spinach|kale|arugula|rocket|celery|asparagus|green bean|pea|sugar snap|corn|mushroom|pumpkin|squash|butternut
		radish|fennel|ginger|herb|parsley|dill|cilantro|coriander|basil|mint|rosemary|thyme|greens|vegetable|veggie
		avocado|lemon|lime|orange|banana|apple|pear|peach|nectarine|plum|apricot|grape|berry|berries|strawberr|blueberr
		raspberr|cherry|cherries|mango|pineapple|kiwi|melon|watermelon|pomegranate|fig|fruit
		chard|swiss chard|blackberr|cranberr|cantaloupe|plantain|zest|bok choy|chive|scallion|sage|romaine|baby gem|turnip|edamame|artichoke|portobello
		клюкв|ежевик|бок чой|пак чой|шалфе|артишок|эдамаме`,
	CatBakery: `хлеб|батон|лаваш|булк|булочк|багет|тост|лепешк|тортиль|пита|чиабат|круассан
		bread|bread roll|baguette|bun|burger bun|hamburger bun|tortilla|wrap|pita|naan|bagel|croissant|sourdough|ciabatta
		brioche|flatbread|toast`,
	CatMeat: `мяс|говяд|телят|свин|баран|ягнят|кури|куриц|цыпл|индей|утк|кролик|фарш|печень|стейк|вырезк|грудинк|окорок
		бекон|ветчин|колбас|сосиск|сардельк|филе|голень|бедр|крыл
		рыб|лосос|семг|форел|треск|тунец|скумбр|сельд|минтай|дорадо|сибас|хек|креветк|мидии|кальмар|морепродукт
		meat|beef|veal|pork|lamb|mutton|chicken|turkey|duck|rabbit|mince|minced|ground beef|ground meat|steak|fillet|filet
		drumstick|thigh|liver|sausage|bacon|ham|salami|chorizo|prosciutto
		fish|salmon|cod|tuna|trout|sea bass|seabass|mackerel|sardine|anchov|shrimp|prawn|squid|mussel|seafood
		tilapia|тиляпи`,
	CatDairy: `молок|молоч|сливк|сметан|творог|творож|сыр|пармезан|моцарел|рикотт|фета|брынз|маскарпоне|йогурт|кефир|ряженк
		простокваш|айран|масло сливоч|сливочное масло|яйц|яйко|куриные яйца|куриное яйцо|яйца кур|яйцо кур|перепелиные яйца
		milk|whole milk|buttermilk|cream|heavy cream|sour cream|cream cheese|cottage cheese|cheese|parmesan|mozzarella
		ricotta|feta|cheddar|halloumi|mascarpone|labneh|yogurt|yoghurt|kefir|butter|ghee|egg|eggs
		gruyere|swiss|creme fraiche|crème fraîche|сыр грюйер|крем фреш`,
	CatGrocery: `рис|греч|овсян|хлопь|круп|булгур|киноа|кускус|пшен|перлов|макарон|спагетти|паста|лапш|вермиш
		мук|сахар|соль|крахмал|сод|разрыхл|дрожж|ванил|специ|паприк|корица|куркум|перец черн|перец молот|лавров
		уксус|соус|томатная паста|кетчуп|майонез|горчиц|масло|маслин|оливк|мед|варень|джем|сироп
		орех|миндал|кешью|фундук|фисташ|арахис|семечк|семена|кунжут|чиа|изюм|курага|чернослив|сухофрукт
		фасол|чечевиц|нут|горох|консерв|бульон|кофе|чай|какао|шоколад|печенье|хлопья|мюсли|гранол|протеин|рисовая бумага
		rice|basmati|pasta|spaghetti|penne|fusilli|macaroni|noodle|egg noodle|flour|sugar|salt|oat|oats|oatmeal|rolled oats
		quinoa|couscous|bulgur|buckwheat|barley|pearl barley|lentil|chickpea|bean|kidney bean|black bean|canned|tinned
		tomato paste|tomato sauce|passata|sauce|soy sauce|fish sauce|ketchup|mayonnaise|mustard|vinegar|dressing|pickle
		oil|olive|olive oil|honey|jam|syrup|maple syrup|peanut butter|nut|almond|walnut|cashew|hazelnut|pistachio|pecan
		peanut|seed|chia|sesame|flax|raisin|dried|coffee|tea|cocoa|chocolate|biscuit|cookie|cracker|cereal|granola|muesli
		corn flakes|cornflakes|cornstarch|corn starch|cornflour|baking powder|baking soda|yeast|vanilla|spice|cinnamon
		paprika|cumin|turmeric|oregano|black pepper|ground pepper|peppercorn|pepper flakes|chili flakes|chilli flakes
		bay leaf|stock|broth|bouillon|chicken stock|coconut|coconut milk|coconut cream|protein|whey|powder|breadcrumb
		panko|juice|vegetable oil|vegetable stock|vegetable broth|chicken broth|beef stock|beef broth
		canned tomato|tinned tomato|crushed tomato|diced tomato|green tea|herbal tea
		кокосовое молоко|кукурузные хлопья|зеленый чай|мятный чай|травяной чай|черный перец|молотый перец|сок|томатный сок|апельсиновый сок|яблочный сок|гранатовый сок|виноградный сок|вишневый сок
		allspice|cardamom|clove|fenugreek|caraway|garam masala|dukkah|za'atar|harissa|tahini|miso|mirin|dashi|nori|seaweed
		polenta|semolina|farina|amaranth|orzo|linguine|wine|balsamic|extract|dijon|caper|bay lea|soda|hummus|kimchi|tofu|tempeh
		avocado oil|sunflower oil|coconut oil|sesame oil|almond butter|cashew butter|nut butter|apple butter|applesauce
		garlic powder|onion powder|fennel seed|garlic granules|dried herb|dried thyme|dried rosemary|dried oregano|dried basil|dried dill
		кардамон|гвоздик|тахини|мисо|нори|полент|манк|вино|бальзамик|каперс|хумус|тофу|кимчи`,
	CatHousehold: `пакет|мешк|мешок|губк|салфет|бумаг|туалетн|мыл|шампун|стиральн|гель для|средство|чистящ|моющ|отбелив
		фольг|пленк|пергамент|перчатк|подгузн|зубн|щетк|батарейк|лампочк|свеч|корм для|наполнител|зеркал
		bag|bags|trash bag|foil|cling film|plastic wrap|baking paper|paper towel|toilet paper|tissue|napkin|sponge|soap
		dish soap|detergent|bleach|cleaner|shampoo|toothpaste|toothbrush|wipes|diaper|nappies|battery|batteries
		light bulb|candle|gloves|mirror|зубная паста`,
}

type deptWord struct {
	word string
	cat  string
	n    int // длина в буквах
}

var deptIndex = func() []deptWord {
	var out []deptWord
	for _, cat := range Departments {
		for _, w := range plainList(deptWords[cat]) {
			out = append(out, deptWord{" " + w, cat, utf8.RuneCountInString(w)})
		}
	}
	return out
}()

// plainList — слова словаря без стемминга: сравниваются с началом слов plainKey (Key укоротил бы «кури» до «кур»).
func plainList(s string) []string {
	out := []string{}
	for _, line := range strings.Split(s, "\n") {
		for _, w := range strings.Split(line, "|") {
			if w = plainKey(w); w != "" {
				out = append(out, w)
			}
		}
	}
	return out
}

// Category — отдел магазина по названию продукта (без памяти дома; её учитывает пакет shopping).
// Сравнивается название для покупок без заметок («, sliced», «(optional)», «или …») и без стемминга.
func Category(name string) string {
	k := " " + plainKey(name)
	if strings.Contains(k, " fresh or frozen") || strings.Contains(k, "свежие или заморож") {
		k = strings.Replace(strings.Replace(k, " or frozen", "", 1), " или заморож", " ", 1)
	}
	for _, w := range frozenWords {
		if strings.Contains(k, " "+w) {
			return CatFrozen
		}
	}
	// При равной длине побеждает отдел дальше по пути магазина: «canned tomatoes», «apple juice», «паста томатная» —
	// бакалея, а не овощи; уточнение обработки весит больше сырого продукта.
	best, bestN := CatOther, 0
	for _, d := range deptIndex {
		if d.n >= bestN && strings.Contains(k, d.word) {
			best, bestN = d.cat, d.n
		}
	}
	return best
}
