package menu

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Чистое название продукта для покупок (docs/work/ingredient-names/PRD.md во фронте). Строки рецептов пишут как
// удобно готовить: «scallions, thinly sliced», «aged Swiss or Gruyere», «1 can (400 g) chickpeas, drained». В покупки
// идёт то, что берут с полки («Scallions», «Aged Swiss», «Chickpeas»), остальное — в заметку. Правила без ИИ:
// опечатки так не исправить, их показывает проверка при загрузке (recipeimport).

// Name — название продукта, разобранное для покупок.
type Name struct {
	Shop     string // «Scallions»; "" — не продукт («(optional)»)
	Note     string // «thinly sliced; or Gruyere»
	Optional bool   // «(optional)», «по желанию»
}

// ShopName — название для списка покупок и заметка: скобки, способ нарезки после запятой, «optional», «по вкусу»,
// размер («large», «крупный») — в заметку; «A or B» — A, «or B» — в заметку.
func ShopName(name string) Name {
	var notes []string
	opt := false
	s, inParens := cutParens(name)
	for _, p := range inParens {
		if optionalRe.MatchString(p) {
			opt = true
		}
		notes = append(notes, p)
	}
	s = strings.TrimSpace(s)

	// После запятой: способ нарезки или список вариантов «callaloo, collards, or kale». «2,5 %» — не запятая списка.
	if segs := commaRe.Split(s, -1); len(segs) > 1 {
		for i := 1; i < len(segs); i++ {
			seg := strings.TrimSpace(segs[i])
			alt := orStartRe.MatchString(seg)
			if !alt && !prepRe.MatchString(seg) && !traitRe.MatchString(seg) {
				continue
			}
			head, tail := segs[:i], strings.Join(segs[i:], ", ")
			if alt { // варианты: в покупки — первый
				head, tail = segs[:1], strings.Join(segs[1:], ", ")
			}
			notes = append(notes, tail)
			s = strings.TrimSpace(strings.Join(head, ", "))
			break
		}
	}

	// «A or B»: в покупки A. «fresh or frozen blueberries» — A только признак, берём «fresh blueberries».
	if loc := altSep(s); loc != nil {
		a, b := strings.TrimSpace(s[:loc[0]]), strings.TrimSpace(s[loc[1]:])
		if a != "" && b != "" {
			if bw := strings.Fields(leadNumRe.ReplaceAllString(b, "")); len(strings.Fields(a)) == 1 && len(bw) > 1 && modifier(a) {
				a = a + " " + strings.Join(bw[1:], " ")
			}
			notes = append(notes, strings.TrimSpace(s[loc[0]:loc[1]])+" "+b)
			s = a
		}
	}

	// Зачем: «butter for brushing», «мука для обвалки» — в заметку.
	// «oil for frying and parmesan» — тут два продукта, не трогаем.
	if m := purposeRe.FindStringSubmatchIndex(s); m != nil && strings.TrimSpace(s[:m[0]]) != "" && !andRe.MatchString(s[m[0]:]) {
		notes = append(notes, strings.TrimSpace(s[m[2]:m[3]]))
		s = strings.TrimSpace(s[:m[0]])
	}

	// Хвосты: «chili flakes optional», «соль по вкусу».
	for {
		m := tailRe.FindStringSubmatchIndex(s)
		if m == nil {
			break
		}
		t := strings.TrimSpace(s[m[2]:m[3]])
		if optionalRe.MatchString(t) {
			opt = true
		}
		notes = append(notes, t)
		s = strings.TrimSpace(s[:m[0]])
	}

	// Впереди: размер и «горсть» — «large eggs», «handful fresh basil», «крупный лук».
	for {
		m := sizeRe.FindStringSubmatch(s)
		if m == nil || strings.TrimSpace(s[len(m[0]):]) == "" {
			break
		}
		if w := strings.TrimSpace(m[1]); strings.EqualFold(w, "optional:") {
			opt = true
			notes = append(notes, "optional")
		} else {
			notes = append(notes, w)
		}
		s = strings.TrimSpace(s[len(m[0]):])
	}

	s = strings.Trim(strings.TrimSpace(s), ",;:.-–— ")
	return Name{Shop: upperFirst(s), Note: joinNotes(notes), Optional: opt}
}

// Display — название пункта покупок из названий одного продукта в разных рецептах: самое частое, при равенстве —
// длинное («Scallions», а не «Scallion»).
func Display(names []string) string {
	count := map[string]int{}
	best := ""
	for _, n := range names {
		count[strings.ToLower(n)]++
	}
	for _, n := range names {
		c, b := count[strings.ToLower(n)], count[strings.ToLower(best)]
		if best == "" || c > b || (c == b && len(n) > len(best)) {
			best = n
		}
	}
	return best
}

// IsHeader — строка списка продуктов, которая не продукт: подзаголовок «Marinade:», «To serve:», «Для соуса:»
// или пояснение целиком в скобках «(optional)», «(or 150 g beef + 150 g pork)».
func IsHeader(line string) bool {
	l := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-•·*"))
	if l == "" {
		return false
	}
	if strings.HasSuffix(l, ":") && !strings.ContainsAny(l, "0123456789") {
		return true
	}
	if (strings.HasPrefix(l, "(") && strings.HasSuffix(l, ")")) || (strings.HasPrefix(l, "[") && strings.HasSuffix(l, "]")) {
		return true
	}
	return labelRe.MatchString(l)
}

// SplitLine делит строку с несколькими продуктами через «;» вне скобок: «2 carrots; 4 cups milk; 2 eggs».
func SplitLine(line string) []string {
	var parts []string
	for _, p := range topSplit(line, ';') {
		if p != "" {
			parts = append(parts, numberedList(p)...)
		}
	}
	return parts
}

// numberedList — «1 carrot, 1 celery stalk, 6 radishes, cut into sticks»: через запятую несколько продуктов, у двух и
// больше количество впереди — каждый отдельно; «cut into sticks» остаётся у предыдущего.
func numberedList(line string) []string {
	segs := topSplit(line, ',')
	numbered := 0
	for _, s := range segs[1:] {
		if leadDigitRe.MatchString(s) {
			numbered++
		}
	}
	if numbered == 0 || !leadDigitRe.MatchString(strings.TrimSpace(strings.TrimLeft(segs[0], "-•·*"))) {
		return []string{line}
	}
	var out []string
	for _, s := range segs {
		if len(out) > 0 && !leadDigitRe.MatchString(s) && prepRe.MatchString(s) {
			out[len(out)-1] += ", " + s
			continue
		}
		out = append(out, s)
	}
	return out
}

// topSplit — части строки по sep вне скобок, без пустых.
func topSplit(line string, sep rune) []string {
	var out []string
	depth, start := 0, 0
	for i, r := range line {
		switch r {
		case '(', '[':
			depth++
		case ')', ']':
			if depth > 0 {
				depth--
			}
		case sep:
			if depth == 0 {
				out = append(out, line[start:i])
				start = i + utf8.RuneLen(r)
			}
		}
	}
	out = append(out, line[start:])
	parts := out[:0]
	for _, p := range out {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return []string{""}
	}
	return parts
}

// eachNames — «1 tsp each coriander, cumin and turmeric»: у каждого продукта то же количество.
func eachNames(name string) []string {
	m := eachRe.FindStringSubmatch(name)
	if m == nil {
		return nil
	}
	var out []string
	for _, p := range listSepRe.Split(m[1], -1) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	if len(out) < 2 {
		return nil
	}
	return out
}

// altSep — где «or», «или» или «/» между словами («Pecans/peanuts»); «1/2 lemon» — не варианты.
func altSep(s string) []int {
	for _, loc := range orRe.FindAllStringIndex(s, -1) {
		if strings.TrimSpace(s[loc[0]:loc[1]]) != "/" {
			return loc
		}
		before, after := strings.TrimSpace(s[:loc[0]]), strings.TrimSpace(s[loc[1]:])
		if before == "" || after == "" {
			continue
		}
		last, _ := utf8.DecodeLastRuneInString(before)
		first, _ := utf8.DecodeRuneInString(after)
		if unicode.IsLetter(last) && unicode.IsLetter(first) {
			return loc
		}
	}
	return nil
}

// cutParens — текст без скобок и что было в скобках.
func cutParens(s string) (string, []string) {
	var b strings.Builder
	var in []string
	depth, start := 0, 0
	for i, r := range s {
		switch {
		case r == '(' || r == '[':
			if depth == 0 {
				start = i + 1
			}
			depth++
		case (r == ')' || r == ']') && depth > 0:
			depth--
			if depth == 0 {
				if t := strings.TrimSpace(s[start:i]); t != "" {
					in = append(in, t)
				}
			}
		case depth == 0:
			b.WriteRune(r)
		}
	}
	if depth > 0 { // незакрытая скобка — хвост тоже уточнение
		if t := strings.TrimSpace(s[start:]); t != "" {
			in = append(in, t)
		}
	}
	return strings.Join(strings.Fields(b.String()), " "), in
}

func joinNotes(n []string) string {
	out := n[:0]
	for _, s := range n {
		if s = strings.Trim(strings.TrimSpace(s), ",; "); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, "; ")
}

func upperFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

// modifier — слово-признак перед «or»: «fresh or frozen blueberries», «chicken or beef stock», «свежий или …».
func modifier(w string) bool {
	l := strings.ToLower(w)
	if modifiers[l] {
		return true
	}
	return ruAdjRe.MatchString(l)
}

var modifiers = plainSet(`fresh|frozen|dried|dry|canned|tinned|jarred|raw|cooked|black|green|red|white|yellow|brown|golden
	smoked|sweet|hot|mild|spicy|chicken|beef|vegetable|veggie|fish|pork|lamb|turkey|whole|plain|greek|light|dark|crushed|diced
	ground|sunflower|neutral|cremini|shiitake|button|kalamata|baby|regular|unsalted|salted|wholemeal|wholegrain|almond|oat|soy
	coconut|rice|low-fat|full-fat|skim|skimmed|sparkling|still|flat-leaf|curly|large|small|medium|cherry|plum|roma`)

// plainSet — слова как есть, без Key (Key сам пользуется ShopName).
func plainSet(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(s, func(r rune) bool { return r == '|' || unicode.IsSpace(r) }) {
		out[w] = true
	}
	return out
}

var (
	// «optional», «по желанию», «за бажанням», «opcional».
	optionalRe = regexp.MustCompile(`(?i)^(optional|опционально|по желанию|за бажанням|opcional)$`)
	// «, or kale», «, или …».
	commaRe     = regexp.MustCompile(`\s*,(?:\s+|$)`)
	orStartRe   = regexp.MustCompile(`(?i)^(or|или|або|o)\s`)
	orRe        = regexp.MustCompile(`(?i)\s(or|или|або)\s|\s*/\s*`)
	leadDigitRe = regexp.MustCompile(`^[\d½¼¾⅓⅔]`)
	leadNumRe   = regexp.MustCompile(`^[\d½¼¾⅓⅔.,/\s-]+`)
	ruAdjRe     = regexp.MustCompile(`^[а-яёіїє-]+(ый|ий|ой|ая|яя|ое|ее|ые|ие)$`)
	// После запятой — как подготовить: «thinly sliced», «drained», «по вкусу», «нарезанный кубиками».
	prepRe = regexp.MustCompile(`(?i)^(thinly|finely|roughly|coarsely|freshly|lightly|well|very|sliced|chopped|diced|minced|grated|shredded|crushed|` +
		`peeled|pitted|halved|quartered|drained|rinsed|torn|cubed|cut|trimmed|softened|melted|beaten|divided|at room|room temp|to taste|to serve|` +
		`for|optional|plus|deseeded|seeded|cored|juiced|zested|toasted|sifted|warmed|chilled|patted|washed|smashed|crumbled|mashed|julienned|` +
		`squeezed|separated|whisked|cooked|soaked|boiled|soft-boiled|hard-boiled|fried|poached|leaves|stems|about|approx|ideally|preferably|` +
		`if |such as|in |into|to |woody|ends|cold|warm|hot|at |from|picked|removed|spiralized|crumbled|broken|snipped|segmented|stoned|skin|bone|` +
		`нарез|мелко|крупно|тонко|кубик|соломк|кольц|полукольц|натерт|натёрт|терт|тёрт|очищен|без |измельч|порублен|рублен|раздавл|` +
		`по вкусу|для |по желанию|размягч|растоплен|комнатн|отварн|варен|варён)`)
	// В конце названия без запятой: «chili flakes optional», «соль по вкусу».
	// Признак целиком после запятой: «beef shin, lean», «avocado, medium», «minced beef, 5% fat».
	traitRe = regexp.MustCompile(`(?i)^(?:(?:extra[- ]lean|lean|medium|large|small|ripe|boneless|skinless|unsalted|unsweetened|\d+(?:[.,]\d+)?\s*%(?: fat)?|` +
		`постн[а-я]*|нежирн[а-я]*|средн[а-я]*|крупн[а-я]*|мелк[а-я]*|спел[а-я]*|без кости|без кожи|\d+(?:[.,]\d+)?\s*% жирности)(?:\s*,\s*|\s+and\s+|\s+и\s+|$))+$`)
	// Назначение в конце названия.
	purposeRe = regexp.MustCompile(`(?i)\s+((?:for (?:the )?(?:[a-z]+ing|decoration|stock|topping|garnish|sauce|dough|filling|marinade|dressing|glaze|crust|cheesecake|cake|crepes|pancakes)|` +
		`для (?:смазки|обвалки|посыпки|украшения|бульона|маринада|соуса|начинки|заправки|глазури|подачи|жарки))(?:\s.*)?)$`)
	andRe  = regexp.MustCompile(`(?i)\s(and|и|та)\s|&|,`)
	tailRe = regexp.MustCompile(`(?i)\s+(optional|to taste|to serve|for serving|for garnish|for frying|per person|per serving|each|по вкусу|для подачи|для жарки|по желанию|опционально)$`)
	// Впереди: размер, спелость, «горсть».
	sizeRe = regexp.MustCompile(`(?i)^((?:extra[- ])?large|medium|small|big|jumbo|ripe|regular|any|packed|loosely packed|heaped|heaping|level|warm|` +
		`optional:|or more|to \d+(?:[.,/]\d+)?(?: (?:strips?|slices?|pieces?|cups?|tbsp|tsp|g|oz))?|\d+(?:[.,]\d+)?[- ]?(?:inch|inches|cm)(?: (?:knob|piece|chunk)s?)?(?: of)?|handful(?: of)?|a handful of|a few|few|some|a pinch of|pinch of|` +
		`splash of|a splash of|dash of|a dash of|drizzle of|knob of|a knob of|of|крупн[а-я]*|средн[а-я]*|мелк[а-я]*|спел[а-я]*|горсть)\s+`)
	// Подписи без двоеточия.
	labelRe   = regexp.MustCompile(`(?i)^(to serve|for serving|to garnish|for garnish|optional|garnish|для подачи|по желанию|на подачу)$`)
	eachRe    = regexp.MustCompile(`(?i)^each\s+(.+)$`)
	listSepRe = regexp.MustCompile(`(?i)\s*,\s*(?:and\s+)?|\s+and\s+|\s*&\s*`)
)

// stem — одно слово ключа в единственном числе, по возможности: tomatoes → tomato, berries → berry, scallions → scallion;
// по-русски и по-украински — без конечных гласных: «помидоры» и «помидор», «яйца» и «яйцо», «куриное бедро» и
// «куриные бедра». Ключ, а не слово для людей: «tomato» и «помидор» не совпадут, совпадут формы одного слова.
func stem(w string) string {
	rs := []rune(w)
	n := len(rs)
	switch script(rs) {
	case unicode.Latin:
		if k, ok := stemExceptions[w]; ok {
			return k
		}
		switch {
		case n > 4 && strings.HasSuffix(w, "ies"):
			return string(rs[:n-3]) + "y"
		case n > 4 && (strings.HasSuffix(w, "oes") || strings.HasSuffix(w, "ches") || strings.HasSuffix(w, "shes") ||
			strings.HasSuffix(w, "xes") || strings.HasSuffix(w, "sses")):
			return string(rs[:n-2])
		case n >= 4 && strings.HasSuffix(w, "s") && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") && !strings.HasSuffix(w, "is"):
			return string(rs[:n-1])
		}
	case unicode.Cyrillic:
		for n > 3 && strings.ContainsRune("аяоеыиьйуюіїє", rs[n-1]) {
			n--
		}
		return string(rs[:n])
	}
	return w
}

// script — письменность слова, если все буквы одной (латиница или кириллица); иначе nil.
func script(rs []rune) *unicode.RangeTable {
	var t *unicode.RangeTable
	for _, r := range rs {
		var cur *unicode.RangeTable
		switch {
		case unicode.Is(unicode.Latin, r):
			cur = unicode.Latin
		case unicode.Is(unicode.Cyrillic, r):
			cur = unicode.Cyrillic
		case r == '\'' || r == '’':
			continue
		default:
			return nil
		}
		if t != nil && t != cur {
			return nil
		}
		t = cur
	}
	return t
}

// stemExceptions — где правила «-ies → y», «-sses → ss» ошибаются.
var stemExceptions = map[string]string{
	"cookies": "cookie", "brownies": "brownie", "smoothies": "smoothie", "veggies": "veggie", "zombies": "zombie",
	"molasses": "molasses",
}
