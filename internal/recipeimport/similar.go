package recipeimport

import (
	"regexp"
	"sort"
	"strings"
	"unicode"

	"podlevskikh/awesomeProject/internal/menu"
)

// Предупреждения по продуктам дома (docs/покупки-доработки/решение-21-12.md, п. 4): новые варианты названий
// дают две строки на один продукт в списке покупок. Словаря синонимов нет: сравниваем с тем, что уже есть в рецептах дома.
const (
	// В доме нет продукта с таким ключом, но есть похожий. Value — как написано, Product — самое частое название
	// дома, Recipes — в скольких рецептах дома оно есть.
	WarnSimilar = "similar_product"
	// Названия не латиницей, а рецепты дома в основном латиницей (рецепт 1171 с «Лимон»). Names — какие строки.
	WarnNotEnglish = "not_english"
)

var (
	// Лишние слова: «Fresh ginger» и «Ginger», «Mint leaves» и «Mint» покупают как одно.
	extraWords = keySet("fresh", "ground", "dried", "baby", "leaves", "groats", "canned", "chopped")
	// Слова после общего начала, с которыми это другой продукт: «Lemon» и «Lemon juice», «Tomato» и «Tomato paste».
	formWords = keySet("juice", "zest", "paste", "powder", "stock", "broth", "sauce", "oil", "milk", "cream", "flour",
		"syrup", "vinegar", "extract", "puree", "jam", "butter", "seeds", "starch", "flakes", "noodles", "paper", "water")
	// Слова диеты: «Lactose-free Greek yogurt» и «Greek yogurt» в доме — разные покупки, их не сводим никогда.
	dietRe = regexp.MustCompile(`\b(lactose|gluten|sugar|dairy|egg|nut)\s?free\b|без\s?(лактоз|глютен|сахар)\S*|безлактоз\S*|безглютен\S*`)
)

func keySet(words ...string) map[string]bool {
	out := map[string]bool{}
	for _, w := range words {
		out[menu.Key(w)] = true
	}
	return out
}

// HomeProducts — продукты из рецептов дома: по ключу (menu.Key) — в скольких рецептах и как написан.
type HomeProducts struct {
	keys         map[string]*homeKey
	latin, other int // рецепты, где все продукты латиницей / есть не латиница
}

type homeKey struct {
	words   []string // ключ без лишних слов и слов диеты
	diet    string   // слова диеты через пробел, по порядку
	pantry  bool     // «обычно есть дома» (Ground ginger): свежему продукту его не предлагаем
	recipes int
	names   map[string]int // написание → в скольких рецептах
}

// NewHomeProducts — пусто: в доме ещё нет рецептов, сравнивать не с чем.
func NewHomeProducts() *HomeProducts { return &HomeProducts{keys: map[string]*homeKey{}} }

// AddRecipe — продукты одного рецепта дома (поле ingredients, «Продукт — количество» по строке).
func (h *HomeProducts) AddRecipe(ingredients string) {
	seenKey, seenName := map[string]bool{}, map[string]bool{}
	has, nonLatin := false, false
	for _, in := range menu.Parse(ingredients) {
		if menu.Skip(in.Name) {
			continue
		}
		k := menu.Key(in.Name)
		if k == "" {
			continue
		}
		has = true
		if !Latin(in.Name) {
			nonLatin = true
		}
		hk := h.keys[k]
		if hk == nil {
			words, diet := splitKey(k)
			hk = &homeKey{words: words, diet: diet, pantry: menu.Pantry(in.Name), names: map[string]int{}}
			h.keys[k] = hk
		}
		if !seenKey[k] {
			seenKey[k] = true
			hk.recipes++
		}
		if n := menu.ShopName(in.Name).Shop; n != "" && !seenName[n] {
			seenName[n] = true
			hk.names[n]++
		}
	}
	switch {
	case !has:
	case nonLatin:
		h.other++
	default:
		h.latin++
	}
}

// English — больше половины рецептов дома с продуктами — латиницей.
func (h *HomeProducts) English() bool { return h.latin > h.other }

// Check — предупреждения similar_product и not_english к рецепту из загрузки.
func (h *HomeProducts) Check(it *Item) {
	if h == nil || it.Ingredients == "" {
		return
	}
	var foreign []string
	seen := map[string]bool{}
	for _, in := range menu.Parse(it.Ingredients) {
		k := menu.Key(in.Name)
		if k == "" || seen[k] || menu.Skip(in.Name) {
			continue
		}
		seen[k] = true
		if !Latin(in.Name) {
			if h.English() {
				foreign = append(foreign, in.Name)
			}
			continue
		}
		// «Обычно есть дома» (соль, корица) в список не попадают — дублей там нет.
		if _, ok := h.keys[k]; ok || menu.Pantry(in.Name) {
			continue
		}
		if name, n, ok := h.similar(k); ok {
			it.Warnings = append(it.Warnings, Issue{Code: WarnSimilar, Value: menu.ShopName(in.Name).Shop, Product: name, Recipes: n})
		}
	}
	if len(foreign) > 0 {
		it.Warnings = append(it.Warnings, Issue{Code: WarnNotEnglish, Names: foreign})
	}
}

// similar — самый частый в доме похожий продукт: его написание и число рецептов.
func (h *HomeProducts) similar(k string) (string, int, bool) {
	words, diet := splitKey(k)
	var best *homeKey
	var bestKey string
	for hk, p := range h.keys {
		if p.pantry || p.diet != diet || !alike(words, p.words) {
			continue
		}
		if best == nil || p.recipes > best.recipes || p.recipes == best.recipes && hk < bestKey {
			best, bestKey = p, hk
		}
	}
	if best == nil {
		return "", 0, false
	}
	return best.name(), best.recipes, true
}

// name — самое частое написание; поровну — по алфавиту, чтобы ответ не прыгал.
func (p *homeKey) name() string {
	names := make([]string, 0, len(p.names))
	for n := range p.names {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		if p.names[names[i]] != p.names[names[j]] {
			return p.names[names[i]] > p.names[names[j]]
		}
		return names[i] < names[j]
	})
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// splitKey — слова ключа без лишних слов и слов диеты, и сами слова диеты.
func splitKey(k string) (words []string, diet string) {
	diets := dietRe.FindAllString(k, -1)
	for i, d := range diets {
		diets[i] = strings.ReplaceAll(d, " ", "")
	}
	sort.Strings(diets)
	for _, w := range strings.Fields(dietRe.ReplaceAllString(k, " ")) {
		if !extraWords[w] {
			words = append(words, w)
		}
	}
	return words, strings.Join(diets, " ")
}

// alike — похожие названия (слова диеты уже совпали):
//   - одинаковы без пробелов и дефисов: «Whole-grain bread» и «Wholegrain bread»;
//   - одинаковы без лишних слов: «Fresh ginger» и «Ginger»;
//   - одно — начало другого, а дальше не форма продукта: «Salmon» и «Salmon fillet», но не «Lemon» и «Lemon juice».
//     Слова перед общим («Coconut milk» и «Milk», «Sweet potato» и «Potato») делают другой продукт — их не берём.
func alike(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	if strings.Join(a, "") == strings.Join(b, "") {
		return true
	}
	short, long := a, b
	if len(short) > len(long) {
		short, long = long, short
	}
	if len(short) == len(long) {
		return false
	}
	for i, w := range short {
		if long[i] != w {
			return false
		}
	}
	for _, w := range long[len(short):] {
		if formWords[w] {
			return false
		}
	}
	return true
}

// Latin — в названии нет букв не латиницей («Лимон», «Λεμόνι» — не латиница).
func Latin(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) && !unicode.Is(unicode.Latin, r) {
			return false
		}
	}
	return true
}
