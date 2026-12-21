// Package quantity — количества покупок и рецептов: один разбор того, что пишут люди («1,5 кг», «2 x 400 g», «½ шт»,
// «٥٠٠ جم»), сложение и запись обратно. Текст человека не переписываем: храним, как ввёл, и разбираем на части.
package quantity

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Part — часть количества. Unit — код единицы (units.go), слово как написано («пучка», «уп.») или "" — без единицы.
// Amount 0 — числа нет («пучок», «по вкусу»).
type Part struct {
	Amount float64 `json:"amount"`
	Unit   string  `json:"unit"`
}

const num = `(?:\d+\s+\d+/\d+|\d+/\d+|\d*\s?[½⅓¼¾⅔⅛⅜⅝⅞⅕]|\d{1,3}(?:[ ]\d{3})+(?:[.,]\d+)?|\d+(?:[.,]\d+)*|[.,]\d+)`

var (
	numRe   = regexp.MustCompile(`^` + num)
	rangeRe = regexp.MustCompile(`^(` + num + `)\s*(?:[–—-]|\.\.\.?|…)\s*(` + num + `)`)
	// «2 x 400 g»: после знака — число.
	multRe = regexp.MustCompile(`^(` + num + `)\s*[x×хХX*]\s*(` + num + `)`)
	approx = regexp.MustCompile(`^[~≈±]\s*`)
	// «١٫٥٠٠» — полтора, а не полторы тысячи: знак дроби здесь однозначный.
	arabicThousandths = regexp.MustCompile(`٫(\p{Nd}{3})(\P{Nd}|$)`)
	groupRe           = regexp.MustCompile(`^\d{1,3}(?:[.,]\d{3})+$`)
)

var fracs = map[rune]float64{'½': 1. / 2, '⅓': 1. / 3, '¼': 1. / 4, '¾': 3. / 4, '⅔': 2. / 3, '⅛': 1. / 8, '⅜': 3. / 8,
	'⅝': 5. / 8, '⅞': 7. / 8, '⅕': 1. / 5}

// clean: цифры любых письменностей → 0–9, арабский знак дроби → «.», неразрывные пробелы → обычные, метки направления — прочь.
func clean(s string) string {
	s = arabicThousandths.ReplaceAllString(s, "٫${1}0${2}")
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '٫':
			b.WriteByte('.')
		case r == '٬' || r == '‎' || r == '‏' || r == '؜' || r == '⁦' || r == '⁧' || r == '⁨' || r == '⁩':
		case r == '⁄':
			b.WriteByte('/')
		case r == ' ' || r == ' ' || r == ' ' || r == '\n' || r == '\t' || r == '\r':
			b.WriteByte(' ')
		case unicode.IsDigit(r) && r > unicode.MaxASCII:
			b.WriteRune('0' + digitValue(r))
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

// digitValue — значение цифры: десятки цифр в Юникоде идут подряд, начало десятка — там, где слева уже не цифра.
func digitValue(r rune) rune {
	for _, zero := range []rune{0x0660, 0x06F0, 0x0966, 0x0DE6} { // арабские, персидские, деванагари, сингальские
		if r >= zero && r <= zero+9 {
			return r - zero
		}
	}
	return 0
}

// number — число из найденного куска. Тысячи: «1.000» и «1,000» — ровно три цифры после каждого знака и перед ним не 0.
func number(s string) (float64, bool) {
	v, ok := rawNumber(s)
	return v, ok && sane(v)
}

// sane — таких количеств не бывает: дальше — текст как есть.
func sane(v float64) bool { return !math.IsNaN(v) && v >= 0 && v <= 1e9 }

func rawNumber(s string) (float64, bool) {
	s = strings.TrimSpace(s)
	if a, b, ok := strings.Cut(s, "/"); ok {
		whole := 0.0
		if i := strings.LastIndex(a, " "); i >= 0 {
			whole, _ = strconv.ParseFloat(strings.TrimSpace(a[:i]), 64)
			a = a[i+1:]
		}
		x, err1 := strconv.ParseFloat(strings.TrimSpace(a), 64)
		y, err2 := strconv.ParseFloat(strings.TrimSpace(b), 64)
		if err1 != nil || err2 != nil || y == 0 {
			return 0, false
		}
		return whole + x/y, true
	}
	if r, size := utf8.DecodeLastRuneInString(s); fracs[r] > 0 {
		whole := strings.TrimSpace(s[:len(s)-size])
		if whole == "" {
			return fracs[r], true
		}
		w, err := strconv.ParseFloat(whole, 64)
		return w + fracs[r], err == nil
	}
	if s != "" && s[0] != '0' && groupRe.MatchString(s) {
		s = strings.NewReplacer(".", "", ",", "").Replace(s)
	}
	s = strings.ReplaceAll(s, " ", "")
	if n := strings.Count(s, ".") + strings.Count(s, ","); n > 1 { // «1.250,50»: последний знак — дробь
		i := strings.LastIndexAny(s, ".,")
		s = strings.NewReplacer(".", "", ",", "").Replace(s[:i]) + "." + s[i+1:]
	}
	v, err := strconv.ParseFloat(strings.Replace(s, ",", ".", 1), 64)
	return v, err == nil
}

// lead — число в начале строки (уже clean): значение и остаток. Диапазон → верхняя граница, «2 x 400» → 800.
func lead(s string) (float64, string, bool) {
	s = approx.ReplaceAllString(s, "")
	if m := multRe.FindStringSubmatch(s); m != nil {
		a, ok1 := number(m[1])
		b, ok2 := number(m[2])
		if ok1 && ok2 && sane(a*b) {
			return a * b, s[len(m[0]):], true
		}
	}
	if m := rangeRe.FindStringSubmatch(s); m != nil {
		if v, ok := number(m[2]); ok {
			return v, s[len(m[0]):], true
		}
	}
	if m := numRe.FindString(s); m != "" {
		if v, ok := number(m); ok {
			return v, s[len(m):], true
		}
	}
	return 0, s, false
}

func cutParen(s string) string {
	if i := strings.IndexAny(s, "(（"); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// Parse разбирает количество: «1 л + 2 уп.» → две части. Пусто → nil.
func Parse(s string) []Part {
	s = clean(s)
	if s == "" {
		return nil
	}
	out := []Part{}
	for _, piece := range strings.Split(s, " + ") {
		if piece = strings.TrimSpace(piece); piece != "" {
			out = append(out, parseOne(piece))
		}
	}
	return out
}

func parseOne(s string) Part {
	v, rest, ok := lead(s)
	if !ok {
		return Part{Unit: s}
	}
	word := cutParen(rest)
	if u, ok := Unit(word); ok {
		return Part{Amount: tidy(v), Unit: u}
	}
	return Part{Amount: tidy(v), Unit: word}
}

// Lead отделяет количество в начале строки от названия: «100 g cottage cheese» → «100 g», «cottage cheese».
// word — узнаёт кухонное слово («стакан», «tbsp») помимо обычных единиц. Не получилось — "", line.
func Lead(line string, word func(string) bool) (qty, name string) {
	s := clean(line)
	_, rest, ok := lead(s)
	if !ok {
		return "", line
	}
	head := strings.TrimSpace(s[:len(s)-len(rest)])
	if rest != "" && !strings.HasPrefix(rest, " ") { // «100г творога» — единица слитно; «7up» — не количество
		first, tail, _ := strings.Cut(rest, " ")
		if _, known := Unit(first); !known && !word(first) {
			return "", line
		}
		return head + " " + first, trimName(tail)
	}
	f := strings.Fields(rest)
	for n := 2; n >= 1; n-- { // «ст. л.» — два слова
		if len(f) <= n {
			continue
		}
		u := strings.Join(f[:n], " ")
		if _, known := Unit(u); (known && n == 1) || word(u) {
			return head + " " + u, trimName(strings.Join(f[n:], " "))
		}
	}
	if len(f) == 0 {
		return "", line
	}
	return head, trimName(strings.Join(f, " "))
}

func trimName(s string) string { return strings.TrimSpace(strings.TrimLeft(s, ", ")) }

// tidy убирает хвосты двоичных дробей.
func tidy(v float64) float64 { return math.Round(v*1e4) / 1e4 }

// base — единица, в которой складываем: кг → г ×1000, л → мл ×1000.
func base(u string) (string, float64) {
	switch u {
	case Kg:
		return G, 1000
	case L:
		return Ml, 1000
	}
	return u, 1
}

// Base приводит часть к граммам и миллилитрам: «1,5 кг» → 1500 г.
func Base(p Part) Part {
	u, k := base(p.Unit)
	return Part{Amount: tidy(p.Amount * k), Unit: u}
}

// Sum складывает части: кг+г и л+мл — вместе (от 1000 — крупная единица), остальное — только одинаковые единицы.
// Одиночную часть не пересчитывает: «0,5 л» остаётся «0,5 л».
func Sum(lists ...[]Part) []Part {
	type acc struct {
		part  Part
		count int
	}
	order := []string{}
	m := map[string]*acc{}
	for _, l := range lists {
		for _, p := range l {
			if p.Amount == 0 && p.Unit == "" {
				continue
			}
			u, _ := base(p.Unit)
			key := foldUnit(u)
			if p.Amount == 0 {
				key = "слово:" + key // «пучок» без числа с «2 пучок» не складывается
			}
			a, ok := m[key]
			if !ok {
				m[key] = &acc{part: p, count: 1}
				order = append(order, key)
				continue
			}
			if p.Amount == 0 {
				continue
			}
			x, y := Base(a.part), Base(p)
			a.part = Part{Amount: tidy(x.Amount + y.Amount), Unit: x.Unit}
			a.count++
		}
	}
	out := make([]Part, 0, len(order))
	for _, k := range order {
		p := m[k].part
		if m[k].count > 1 {
			p = Large(p)
		}
		out = append(out, p)
	}
	return out
}

// Large — от 1000 г и 1000 мл показываем килограммы и литры.
func Large(p Part) Part {
	if p.Amount >= 1000 {
		switch p.Unit {
		case G:
			return Part{Amount: tidy(p.Amount / 1000), Unit: Kg}
		case Ml:
			return Part{Amount: tidy(p.Amount / 1000), Unit: L}
		}
	}
	return p
}

// Number — число до двух знаков после запятой. Знак — запятая: на языке читающего показывает приложение (по частям).
func Number(v float64) string {
	s := strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
	return strings.Replace(s, ".", ",", 1)
}

// Format — запись частей одной строкой: «1 л + 2 уп.». Разбирается Parse обратно в те же части.
func Format(parts []Part) string {
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		switch {
		case p.Amount == 0:
			if p.Unit != "" {
				out = append(out, p.Unit)
			}
		case p.Unit == "":
			out = append(out, Number(p.Amount))
		default:
			out = append(out, Number(p.Amount)+" "+p.Unit)
		}
	}
	return strings.Join(out, " + ")
}

// Equal — одно и то же количество (в тех же единицах).
func Equal(a, b []Part) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Unit != b[i].Unit || math.Abs(a[i].Amount-b[i].Amount) > 1e-6 {
			return false
		}
	}
	return true
}

// coverKey — единица, в которой ручное количество сравнивают с меню: г и кг, мл и л — вместе; число без единицы — штуки
// («Kiwi 8» и «4 шт»). Слово без числа («пучок») не сравнивается.
func coverKey(p Part) (string, bool) {
	if p.Amount <= 0 {
		return "", false
	}
	u, _ := base(p.Unit)
	if u == None {
		u = Pcs
	}
	return foldUnit(u), true
}

// Cover — вписанное руками покрывает нужное меню (решение владелицы 21.12.2026): в сравнимых единицах берётся
// большее, а не сумма; несравнимое («500 г» и «9 шт») складывается, как Sum. hit — было что сравнить.
func Cover(manual, need []Part) (out []Part, hit bool) {
	out = Sum(manual)
	at := map[string]int{}
	for i, p := range out {
		if k, ok := coverKey(p); ok {
			if _, dup := at[k]; !dup {
				at[k] = i
			}
		}
	}
	// Меню своё сначала складываем по ключу сравнения: «2» и «3 шт» — это 5 штук.
	folded := []Part{}
	byKey := map[string]int{}
	for _, p := range need {
		k, ok := coverKey(p)
		if j, seen := byKey[k]; ok && seen {
			folded[j] = Part{Amount: tidy(Base(folded[j]).Amount + Base(p).Amount), Unit: Base(folded[j]).Unit}
			if folded[j].Unit == None {
				folded[j].Unit = Pcs
			}
			continue
		}
		if ok {
			byKey[k] = len(folded)
		}
		folded = append(folded, p)
	}
	var rest []Part
	for _, p := range folded {
		k, ok := coverKey(p)
		i, found := at[k]
		if !ok || !found {
			rest = append(rest, p)
			continue
		}
		hit = true
		if Base(p).Amount > Base(out[i]).Amount+1e-9 {
			out[i] = p
			if u, _ := base(p.Unit); u == G || u == Ml { // «1500 г» → «1,5 кг», как у Sum
				out[i] = Large(Base(p))
			}
		}
	}
	if len(rest) > 0 {
		out = Sum(out, rest)
	}
	return out, hit
}
