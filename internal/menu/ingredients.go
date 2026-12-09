// Package menu собирает список покупок из меню на дни вперёд: разбирает ингредиенты
// рецептов («Творог — 100 г»), умножает на порции, складывает одинаковые продукты.
package menu

import (
	"math"
	"regexp"
	"strings"

	"podlevskikh/awesomeProject/internal/quantity"
)

// Ingredient — одна строка рецепта на 1 порцию.
type Ingredient struct {
	Name   string  // «Творог»
	Amount float64 // 100; 0 — количество не указано («Соль»)
	Unit   string  // г, мл, шт, ч. л., ст. л., зубч., ломт., пучок, стакан…; "" — без единицы
	Raw    string  // как написано в рецепте: «100 г»
}

var sepRe = regexp.MustCompile(`\s+[-–—]\s+`)

// Parse разбирает текст ингредиентов: по продукту на строку («Творог — 100 г»); несколько продуктов через «;»
// в одной строке — каждый отдельно; подзаголовки («Marinade:», «(optional)») — не продукты (IsHeader);
// старые рецепты — через запятую («Молоко - 2 стакана, Банан - 1 шт»).
func Parse(text string) []Ingredient {
	s := strings.TrimSpace(text)
	if s == "" {
		return nil
	}
	var lines []string
	if !strings.ContainsAny(s, "\n;") {
		if p := legacyParts(s); len(p) > 1 {
			lines = p
		}
	}
	if lines == nil {
		for _, l := range strings.Split(s, "\n") {
			lines = append(lines, SplitLine(l)...)
		}
	}
	out := []Ingredient{}
	for _, line := range lines {
		if IsHeader(line) {
			continue
		}
		if in, ok := ParseLine(line); ok {
			out = append(out, Each(in)...)
		}
	}
	return out
}

// legacyParts — одна строка без переносов: старый формат через запятую делим, только если у каждой части своё
// количество («Молоко - 2 стакана, Банан - 1 шт»); иначе это один продукт («1 large onion, diced»).
func legacyParts(s string) []string {
	parts := regexp.MustCompile(`,\s+`).Split(s, -1)
	if len(parts) < 2 {
		return parts
	}
	for _, p := range parts {
		if in, ok := ParseLine(p); !ok || in.Raw == "" {
			return []string{s}
		}
	}
	return parts
}

// Each — «1 tsp each coriander, cumin and turmeric» → три продукта по 1 tsp; остальное — как есть.
func Each(in Ingredient) []Ingredient {
	names := eachNames(in.Name)
	if names == nil {
		return []Ingredient{in}
	}
	out := make([]Ingredient, 0, len(names))
	for _, n := range names {
		c := in
		c.Name = n
		out = append(out, c)
	}
	return out
}

// ParseLine разбирает одну строку как один продукт, запятые не делят: «Говядина (лопатка, шея) — 500 г».
func ParseLine(line string) (Ingredient, bool) {
	line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-•·*"))
	if line == "" {
		return Ingredient{}, false
	}
	name, qty := line, ""
	if loc := sepOutside(line); loc != nil {
		name, qty = strings.TrimSpace(line[:loc[0]]), strings.TrimSpace(line[loc[1]:])
	} else if q, n := quantity.Lead(line, isKitchenUnit); q != "" && n != "" {
		// Количество впереди, как в рецептах на английском: «1/4 cup buckwheat groats», «100 g cottage cheese».
		qty, name = q, n
	}
	amt, unit := parseQty(qty)
	return Ingredient{Name: name, Amount: amt, Unit: unit, Raw: qty}, true
}

// parseQty — количество рецепта в единицах, в которых складываем: «1,5 кг» → 1500, г; «1 tbsp» → 1, «ст. л.».
// Разбор общий с покупками (пакет quantity). Несколько частей («1 л + 2 уп.») — первая; все — Parts.
func parseQty(q string) (float64, string) {
	if p := Parts(q); len(p) > 0 {
		return p[0].Amount, p[0].Unit
	}
	return 0, ""
}

// Parts — части количества продукта рецепта: кг и л — в граммах и миллилитрах, кухонные слова — сокращениями,
// число без единицы — штуки.
// Слова без числа («щепотка», «по вкусу») количества не дают.
func Parts(q string) []quantity.Part {
	out := []quantity.Part{}
	for _, p := range quantity.Parse(q) {
		if p.Amount <= 0 {
			continue
		}
		p = quantity.Base(p)
		if k := kitchenUnit(p.Unit); k != "" {
			p.Unit = k
		}
		if p.Unit == "" { // «2 scallions» и «Scallion — 1 шт» складываются
			p.Unit = quantity.Pcs
		}
		out = append(out, p)
	}
	return out
}

// isKitchenUnit — единица перед названием («1 tbsp …»). Два слова — только если первое само не единица или второе —
// «ложка»: «1 tablespoon lemon juice» — это tablespoon и lemon juice, а «1 чайная ложка сахара» — «чайная ложка».
func isKitchenUnit(u string) bool {
	if first, second, two := strings.Cut(u, " "); two && kitchenUnit(first) != "" && !spoonRe.MatchString(second) {
		return false
	}
	return kitchenUnit(u) != ""
}

var spoonRe = regexp.MustCompile(`^(л\.?|ложк[а-я]*|ложек|ложечк[а-я]*)$`)

// sepOutside — разделитель «название — количество» вне скобок: «Thyme sprig (optional — honey + thyme) — 1».
func sepOutside(line string) []int {
	for _, loc := range sepRe.FindAllStringIndex(line, -1) {
		if depth := strings.Count(line[:loc[0]], "(") - strings.Count(line[:loc[0]], ")"); depth <= 0 {
			return loc
		}
	}
	return nil
}

// kitchenUnit — единая короткая форма кухонных слов: «2 ломтика» и «1 ломтик» из разных рецептов складываются.
// Вес, объём и штуки узнаёт quantity; остальное — как написано.
func kitchenUnit(u string) string {
	l := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(u), " ", ""))
	switch {
	case strings.HasPrefix(l, "ч.л") || strings.HasPrefix(l, "чл") || strings.HasPrefix(l, "чайн") || l == "tsp" || l == "tsp." || strings.HasPrefix(l, "teaspoon"):
		return "ч. л."
	case strings.HasPrefix(l, "ст.л") || strings.HasPrefix(l, "стл") || strings.HasPrefix(l, "столов") || l == "tbsp" || l == "tbsp." || strings.HasPrefix(l, "tablespoon"):
		return "ст. л."
	case strings.HasPrefix(l, "зуб") || l == "clove" || l == "cloves":
		return "зубч."
	case strings.HasPrefix(l, "ломт") || l == "slice" || l == "slices":
		return "ломт."
	case strings.HasPrefix(l, "пуч") || l == "bunch" || l == "bunches":
		return "пучок"
	case strings.HasPrefix(l, "веточ") || l == "sprig" || l == "sprigs":
		return "веточка"
	case strings.HasPrefix(l, "почат") || l == "cob" || l == "cobs":
		return "початок"
	case strings.HasPrefix(l, "банк") || l == "банок" || l == "can" || l == "cans" || l == "tin" || l == "tins":
		return "банка"
	case l == "лист" || l == "листа" || l == "листов" || l == "sheet" || l == "sheets":
		return "лист"
	case strings.HasPrefix(l, "стакан") || l == "cup" || l == "cups":
		return "стакан"
	case strings.HasPrefix(l, "щепот") || l == "pinch" || l == "pinches":
		return "щепотка"
	case strings.HasPrefix(l, "голов") || l == "гол" || l == "гол." || l == "head" || l == "heads":
		return "гол."
	}
	return ""
}

// Round округляет вверх до удобного для покупки: граммы — до 50 (меньше 100 г — до 10),
// миллилитры — до 50, остальное — до целого.
func Round(amt float64, unit string) float64 {
	if amt <= 0 {
		return 0
	}
	switch unit {
	case "lb": // фунт — крупная единица, до целого было бы много лишнего
		return math.Ceil(amt*4-1e-9) / 4
	case "г", "мл":
		step := 50.0
		if amt < 100 {
			step = 10
		}
		return math.Ceil(amt/step-1e-9) * step
	}
	return math.Ceil(amt - 1e-9)
}

// Format: 1500 г → «1,5 кг», 1000 мл → «1 л», 3 шт → «3 шт».
func Format(amt float64, unit string) string {
	if amt <= 0 {
		return ""
	}
	return quantity.Format([]quantity.Part{quantity.Large(quantity.Part{Amount: amt, Unit: unit})})
}

// Key — по нему складываем одинаковые продукты: чистое название для покупок (ShopName: без скобок, нарезки,
// «or B»), без регистра и жирности («Сметана 10%» и «Sour cream» из разных рецептов — одна строка), дефис как
// пробел («хмели-сунели»), слова в единственном числе («scallions, thinly sliced» и «Scallion» — одна строка).
func Key(name string) string {
	f := strings.Fields(plainKey(name))
	for i, w := range f {
		f[i] = stem(w)
	}
	return strings.Join(f, " ")
}

// plainKey — Key без единственного числа: для словарей по началу слова («кури» — курица). Стемминг словарных
// слов их перекорачивает: «кури» → «кур» поймал бы «куркуму» и «курагу».
func plainKey(name string) string {
	n := strings.ToLower(ShopName(name).Shop)
	n = pctRe.ReplaceAllString(n, " ")
	n = keyReplacer.Replace(n)
	return strings.Join(strings.Fields(n), " ")
}

var (
	// «10%», «1–5% fat», «2,5 % жирности».
	pctRe       = regexp.MustCompile(`\d+(?:[.,]\d+)?\s*(?:[–—-]\s*\d+(?:[.,]\d+)?\s*)?%(?:\s*(?:fat|жирн\S*))?`)
	keyReplacer = strings.NewReplacer("ё", "е", "-", " ", "‐", " ", "‑", " ")
)

// Отделы магазина — значения поля ShoppingListItem.Category.
const (
	CatProduce = "produce" // овощи и фрукты
	CatMeat    = "meat"    // мясо и рыба
	CatDairy   = "dairy"   // молочное и яйца
	CatGrocery = "grocery" // хлеб и крупы, макароны
	CatOther   = "other"
)

var cats = []struct {
	cat   string
	words []string
}{
	{CatDairy, []string{"молок", "сливк", "сметан", "творог", "сыр", "пармезан", "моцарел", "йогурт", "кефир", "масло сливоч", "сливочное масло", "яйц", "яйко"}},
	{CatMeat, []string{"мяс", "говяд", "свин", "баран", "кури", "индей", "фарш", "рыб", "лосос", "семг", "треск", "тунец", "бекон", "ветчин", "колбас", "сосиск", "креветк", "филе"}},
	{CatGrocery, []string{"хлеб", "батон", "лаваш", "булк", "тост", "спагетти", "макарон", "паста", "лапш", "рис", "греч", "овсян", "хлопь", "круп", "булгур", "киноа", "кускус"}},
	{CatProduce, []string{"картоф", "морков", "лук", "чеснок", "свекл", "капуст", "брокколи", "кабач", "цукин", "баклаж", "перец", "помидор", "томат", "огур", "зелен", "укроп", "петруш", "кинз", "базилик", "салат", "шпинат", "лимон", "лайм", "банан", "ягод", "яблок", "груш", "апельсин", "фрукт", "овощ", "гриб", "шампиньон", "тыкв", "авокадо"}},
}

// Category — отдел магазина по названию продукта.
func Category(name string) string {
	k := plainKey(name)
	for _, c := range cats {
		for _, w := range c.words {
			if strings.Contains(k, w) {
				return c.cat
			}
		}
	}
	return CatOther
}

// Примерный вес одной штуки — чтобы «Картофель — 200 г» и «Картофель — 1 шт» из разных рецептов
// складывались в одну строку (в штуках).
var pieceGrams = []struct {
	prefix string
	grams  float64
}{
	{"картоф", 100}, {"лук", 100}, {"морков", 80}, {"помидор", 120}, {"томат", 120}, {"перец слад", 150},
	{"кабач", 300}, {"баклаж", 250}, {"лимон", 100}, {"банан", 120}, {"яблок", 150}, {"огур", 120}, {"свекл", 200},
	{"авокадо", 150}, {"апельсин", 200}, {"куриное филе", 250}, {"филе куриной груд", 250},
	{"potato", 100}, {"red onion", 100}, {"onion", 100}, {"carrot", 80}, {"tomato", 120}, {"bell pepper", 150},
	{"zucchini", 300}, {"eggplant", 250}, {"lemon", 100}, {"lime", 60}, {"banana", 120}, {"apple", 150},
	{"green apple", 150}, {"cucumber", 120}, {"beetroot", 200}, {"avocado", 150}, {"orange", 200},
	{"chicken breast", 250}, {"chicken fillet", 250},
}

// PieceGrams — вес штуки в граммах; 0 — не знаем.
func PieceGrams(name string) float64 {
	k := plainKey(name)
	for _, p := range pieceGrams {
		if strings.HasPrefix(k, p.prefix) {
			return p.grams
		}
	}
	return 0
}

// Main — главный продукт рецепта: без него блюдо не приготовить, остальное можно заменить или пропустить.
// По порядку: мясо или рыба (если их несколько — самое тяжёлое по весу); продукт из названия блюда
// («Блинчики с творогом» → творог); первый продукт списка. Вода и «обычно есть дома» (мука, соль, масло…)
// главными не бывают. -1 — главного нет.
func Main(recipe string, ings []Ingredient) int {
	best, bestG := -1, -1.0
	for i, in := range ings {
		if Category(in.Name) != CatMeat {
			continue
		}
		g := in.Amount
		if in.Unit == "шт" {
			g = in.Amount * PieceGrams(in.Name)
		} else if in.Unit != "г" {
			g = 0
		}
		if g > bestG {
			best, bestG = i, g
		}
	}
	if best >= 0 {
		return best
	}
	title := Key(recipe)
	for i, in := range ings {
		if Skip(in.Name) || Pantry(in.Name) {
			continue
		}
		if stem := []rune(strings.Fields(Key(in.Name) + " ")[0]); len(stem) >= 4 {
			if len(stem) > 5 {
				stem = stem[:5]
			}
			if strings.Contains(title, string(stem)) {
				return i
			}
		}
	}
	for i, in := range ings {
		if !Skip(in.Name) && !Pantry(in.Name) {
			return i
		}
	}
	return -1
}
