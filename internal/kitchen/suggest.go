package kitchen

import (
	"slices"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Suggest — что, похоже, нужно рецепту, по названию и шагам: только подсказка в форме, пока человек пишет,
// решает он сам. Подбор меню, импорт и покупки сюда не ходят. Ничего не нашли — пустой список (не «ничего особенного»).
//
// Предлагаем то, что есть чипом в форме, и в тех же группах, что в разметке рецептов:
//   - просто «блендер» — блендер, погружной или комбайн; назвали точно («погружной блендер») — только его;
//   - сырое мясо мелют мясорубка или комбайн, блендер для этого не предлагаем;
//   - духовка, аэрогриль и мультиварка в одном рецепте — «или»: обычно это варианты, а не три вещи сразу;
//   - форма для запекания — глубокая или круглая.
//
// Слова — suggest_words.go, 10 языков приложения; язык рецепта не важен, ищем во всех.
func Suggest(name, instructions string) Needs {
	found := map[string]bool{} // метка словаря → встретилась
	raw := false               // мелют сырое мясо
	for i, text := range []string{name, instructions} {
		for _, clause := range clauses(text) {
			hits := map[string]bool{}
			for _, lex := range lexicons() {
				lex.scan(clause, i == 0, hits)
			}
			if hits[MeatGrinder] || grindsMeat(clause, hits[Blender] || hits[HandBlender] || hits[FoodProcessor]) {
				raw = true
				delete(hits, Blender)
				delete(hits, HandBlender)
				delete(hits, FoodProcessor)
			}
			for label := range hits {
				found[label] = true
			}
		}
	}

	out := Needs{}
	pick := func(codes ...string) {
		var group []string
		for _, c := range codes {
			if found[c] {
				group = append(group, c)
			}
		}
		if group != nil {
			out = append(out, group)
		}
	}
	// «Запечь» — духовка, если другого прибора для этого в рецепте нет.
	if found[wordBake] && !found[AirFryer] && !found[SlowCooker] && !found[WaffleMaker] && !found[wordMicrowave] {
		found[Oven] = true
	}
	pick(Oven, AirFryer, SlowCooker)
	// «Выложить в форму» — про посуду, только если блюдо идёт в духовку: в форме и застывают, и подают.
	if found[DeepDish] || found[wordForm] && found[Oven] && !found[RoundDish] && !found[LoafDish] && !found[MuffinPan] {
		out = append(out, []string{DeepDish, RoundDish})
	} else {
		pick(RoundDish)
	}
	pick(LoafDish)
	pick(MuffinPan)
	if raw {
		out = append(out, []string{MeatGrinder, FoodProcessor})
	}
	// Чип «Блендер» один на все три (доска 8): обычный, погружной или комбайн.
	if found[Blender] || found[HandBlender] {
		out = append(out, []string{Blender, HandBlender, FoodProcessor})
	} else {
		pick(FoodProcessor)
	}
	pick(Mixer)
	pick(WaffleMaker)
	pick(Steamer)
	return out
}

// Служебные метки словаря: сами по себе это не вещи из списка, а намёк на них.
const (
	wordBake      = "~bake"
	wordForm      = "~form"
	wordMicrowave = "~microwave"
	wordIgnore    = "~ignore" // «dutch oven», «baking soda»: слово есть, вещи нет
)

// meatDistance — как далеко друг от друга «измельчить» и «филе», чтобы речь шла о мясе, а не о соусе к нему.
const meatDistance = 3

// grindsMeat — в куске фразы мелют сырое мясо: глагол рядом с мясом. Без названного прибора верим только «перемолоть»,
// «grind»: просто измельчают и ножом.
func grindsMeat(clause []string, tool bool) bool {
	w := meatWords()
	var meat, verbs []int
	for i := range clause {
		switch {
		case w.cooked.at(clause, i):
			return false
		case w.meat.at(clause, i):
			meat = append(meat, i)
		case w.grind.at(clause, i), tool && w.chop.at(clause, i):
			verbs = append(verbs, i)
		}
	}
	return slices.ContainsFunc(verbs, func(v int) bool {
		return slices.ContainsFunc(meat, func(m int) bool { return max(v-m, m-v) <= meatDistance })
	})
}

// phrase — слова подряд; звёздочка в словаре — начало слова («духовк*»).
type phrase struct {
	label    string
	words    []string
	prefix   []bool
	size     int // букв: при равном числе слов берём длинную
	nameOnly bool
}

func (p *phrase) at(clause []string, i int) bool {
	if i+len(p.words) > len(clause) {
		return false
	}
	for j, w := range p.words {
		if got := clause[i+j]; got != w && !(p.prefix[j] && strings.HasPrefix(got, w)) {
			return false
		}
	}
	return true
}

type lexicon []phrase

func (l lexicon) at(clause []string, i int) bool {
	return slices.ContainsFunc(l, func(p phrase) bool { return p.at(clause, i) })
}

// scan — метки словаря в куске фразы. На каждом месте берём самую длинную фразу и идём дальше после неё: «погружной
// блендер» — не «блендер», «форма для маффинов» — не «форма».
func (l lexicon) scan(clause []string, inName bool, hits map[string]bool) {
	for i := 0; i < len(clause); {
		k := slices.IndexFunc(l, func(p phrase) bool { return (inName || !p.nameOnly) && p.at(clause, i) })
		if k < 0 {
			i++
			continue
		}
		hits[l[k].label] = true
		i += len(l[k].words)
	}
}

// add — фразы метки через «|».
func (l *lexicon) add(label, list string, nameOnly bool) {
	for _, s := range strings.Split(list, "|") {
		p := phrase{label: label, nameOnly: nameOnly}
		for _, w := range strings.Fields(s) {
			stem, isPrefix := strings.CutSuffix(w, "*")
			stem = strings.Join(slices.Concat(clauses(stem)...), "")
			p.words, p.prefix = append(p.words, stem), append(p.prefix, isPrefix)
			p.size += len(stem)
		}
		if len(p.words) > 0 {
			*l = append(*l, p)
		}
	}
}

func (l lexicon) sorted() lexicon {
	slices.SortStableFunc(l, func(a, b phrase) int {
		if d := len(b.words) - len(a.words); d != 0 {
			return d
		}
		return b.size - a.size
	})
	return l
}

// lexicons — словари по видам вещей. Ищем каждым отдельно: «форма для запекания» — и форма, и «запечь».
var lexicons = sync.OnceValue(func() []lexicon {
	out := make([]lexicon, 0, len(suggestWords))
	for _, family := range suggestWords {
		var l lexicon
		for _, w := range family {
			l.add(w.label, w.anywhere, false)
			l.add(w.label, w.inName, true)
		}
		out = append(out, l.sorted())
	}
	return out
})

type meatLexicon struct{ meat, cooked, grind, chop lexicon }

var meatWords = sync.OnceValue(func() meatLexicon {
	var m meatLexicon
	m.meat.add("", suggestMeat, false)
	m.cooked.add("", suggestCooked, false)
	m.grind.add("", suggestGrind, false)
	m.chop.add("", suggestChop, false)
	return m
})

// clauses — текст кусками между знаками препинания, каждый — словами: без регистра, ударений и огласовок («ё» = «е»,
// «É» = «e»), апострофов и арабского артикля.
func clauses(text string) [][]string {
	var out [][]string
	var words []string
	var word strings.Builder
	endWord := func() {
		if word.Len() > 0 {
			words = append(words, bareArabic(word.String()))
			word.Reset()
		}
	}
	endClause := func() {
		endWord()
		if words != nil {
			out, words = append(out, words), nil
		}
	}
	for _, r := range norm.NFD.String(strings.ToLower(text)) {
		switch {
		case r >= 0x0300 && r <= 0x036F, r >= 0x064B && r <= 0x0655, // ударения; арабские огласовки и хамза
			r == 0x200C, r == 0x200D, // невидимые соединители в сингальском и непальском
			strings.ContainsRune("'’ʼ`", r):
		case r == 'ς': // греческая конечная сигма
			word.WriteRune('σ')
		case r == 'ى':
			word.WriteRune('ي')
		case r == 'ة':
			word.WriteRune('ه')
		case unicode.IsLetter(r), unicode.IsMark(r), unicode.IsDigit(r):
			word.WriteRune(r)
		case unicode.IsSpace(r) && r != '\n', strings.ContainsRune("-‐‑/_*\"«»“”", r):
			endWord()
		default:
			endClause()
		}
	}
	endClause()
	return out
}

// bareArabic — слово без артикля и слитных предлогов перед ним: «بالفرن», «والفرن», «للفرن» → «فرن». Без артикля
// первую букву не трогаем: «فرن» сам начинается с «ف».
func bareArabic(w string) string {
	s := w
	for _, p := range []string{"و", "ف"} {
		if r, ok := strings.CutPrefix(s, p); ok && (strings.HasPrefix(r, "ال") || strings.HasPrefix(r, "بال") || strings.HasPrefix(r, "لل")) {
			s = r
			break
		}
	}
	for _, p := range []string{"بال", "كال", "لل", "ال"} {
		if r, ok := strings.CutPrefix(s, p); ok && len([]rune(r)) > 1 {
			return r
		}
	}
	return s
}
