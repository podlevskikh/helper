package recipelink

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/quantity"
	"podlevskikh/awesomeProject/internal/recipeimport"
)

const maxDrafts = 10

// Draft — заполненный черновик на 1 порцию: форма приложения показывает его и просит проверить отмеченное.
type Draft struct {
	Name         string `json:"name"`
	ShortName    string `json:"short_name"`
	Description  string `json:"description"`
	Ingredients  string `json:"ingredients"` // «Продукт — 170 г» по строке
	Instructions string `json:"instructions"`
	PrepTime     int    `json:"prep_time"`
	CookTime     int    `json:"cook_time"`
	Kcal         int    `json:"kcal"`
	Servings     int    `json:"servings"` // всегда 1
	SourceURL    string `json:"source_url"`
	VideoURL     string `json:"video_url"`

	Needs kitchen.Needs `json:"needs"` // nil — не проверен

	// Что показать человеку.
	SourceServings float64  `json:"source_servings"` // на сколько порций был источник
	ServingsKnown  bool     `json:"servings_known"`  // false — порции предположили
	TimeEstimated  bool     `json:"time_estimated"`
	KcalEstimated  bool     `json:"kcal_estimated"`
	Missing        []string `json:"missing"` // продукты без количества в источнике
	Check          []string `json:"check"`   // количество есть, но его стоит сверить

	DishType    string `json:"dish_type,omitempty"` // как назвала модель; приложению — dish_type_id
	DishTypeID  *uint  `json:"dish_type_id"`
	DuplicateOf *Ref   `json:"duplicate_of"`
}

// Ref — рецепт дома.
type Ref struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

var linkRe = regexp.MustCompile(`(?i)\S*(https?://|www\.)\S*`)

// clean — строка модели в одну строку: без управляющих и невидимых знаков, без ссылок, не длиннее n.
// Ответ собран по чужому тексту, поэтому ссылку из него в рецепт не пускаем: человек нажал бы её как свою.
func clean(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t' || r == '\r':
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r), r == '\ufeff', r == '\u200b':
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(linkRe.ReplaceAllString(s, " ")), " ")
	return strings.TrimSpace(cut(s, n))
}

var dashRe = regexp.MustCompile(`\s+[-–—]\s+`)

// product — название продукта: «;» и тире в нём сломали бы разбор строки состава.
func product(s string) string {
	s = dashRe.ReplaceAllString(clean(s, 80), ", ")
	return strings.Trim(strings.ReplaceAll(s, ";", ","), " ,:-–—•*")
}

// numberRe — числа источника: «1 1/2», «1/2», «½», «2,5», «1½», «200».
var (
	numberRe  = regexp.MustCompile(`\d+[.,]?\d*`)
	fractions = map[rune]float64{'½': .5, '⅓': 1. / 3, '⅔': 2. / 3, '¼': .25, '¾': .75, '⅕': .2, '⅖': .4, '⅗': .6, '⅘': .8, '⅙': 1. / 6, '⅛': .125, '⅜': .375, '⅝': .625, '⅞': .875}
	slashRe   = regexp.MustCompile(`(?:(\d+)\s+)?(\d+)\s*[/⁄]\s*(\d+)`)
	mixedRe   = regexp.MustCompile(`(\d+)?\s*([½⅓⅔¼¾⅕⅖⅗⅘⅙⅛⅜⅝⅞])`)
)

// numbers — все числа текста источника: по ним видно, взято ли количество из него или придумано.
func numbers(text string) map[string]bool {
	out := map[string]bool{}
	add := func(v float64) { out[numKey(v)] = true }
	for _, m := range numberRe.FindAllString(text, -1) {
		if v, err := strconv.ParseFloat(strings.Replace(strings.TrimRight(m, ".,"), ",", ".", 1), 64); err == nil {
			add(v)
		}
	}
	for _, m := range slashRe.FindAllStringSubmatch(text, -1) {
		whole, _ := strconv.ParseFloat("0"+m[1], 64)
		a, _ := strconv.ParseFloat(m[2], 64)
		if b, _ := strconv.ParseFloat(m[3], 64); b > 0 {
			add(a / b)
			add(whole + a/b)
		}
	}
	for _, m := range mixedRe.FindAllStringSubmatch(text, -1) {
		whole, _ := strconv.ParseFloat("0"+m[1], 64)
		add(whole + fractions[[]rune(m[2])[0]])
	}
	return out
}

func numKey(v float64) string { return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64) }

// draft — проверенный черновик из ответа модели; false — это не рецепт. known — числа источника, nil — источник
// картинка и сверить не с чем.
func draft(r rawRecipe, lang string, known map[string]bool) (Draft, bool) {
	d := Draft{Name: clean(r.Name, recipeimport.MaxName), Description: clean(r.Description, 600), Servings: 1,
		DishType: clean(r.DishType, 60), Missing: []string{}, Check: []string{}}
	if s, ok := recipeimport.ShortName(clean(r.ShortName, 200)); ok && s != d.Name {
		d.ShortName = s
	}
	servings := r.Servings
	d.ServingsKnown = r.ServingsKnown
	if math.IsNaN(servings) || servings < 0.5 || servings > 100 {
		servings, d.ServingsKnown = 1, false
	}
	d.SourceServings = math.Round(servings*10) / 10

	var lines []string
	section := ""
	for _, in := range r.Ingredients {
		name := product(in.Name)
		if name == "" || len(lines) >= 80 {
			continue
		}
		if s := product(in.Section); s != section {
			if section = s; s != "" {
				lines = append(lines, s+":")
			}
		}
		qty := ""
		if in.Stated && in.Amount > 0 && in.Amount <= 100000 {
			unit := clean(in.Unit, 20)
			if strings.ContainsAny(unit, "0123456789") {
				unit = ""
			}
			qty = strings.TrimSpace(amount(in.Amount/servings, unit, lang) + " " + unit)
			if !in.Exact || known != nil && !known[numKey(in.Amount)] {
				d.Check = append(d.Check, name)
			}
		} else {
			d.Missing = append(d.Missing, name)
		}
		note := strings.NewReplacer("(", "", ")", "", ";", ",").Replace(clean(in.Note, 120))
		if note != "" {
			qty = strings.TrimSpace(qty + " (" + note + ")")
		}
		if qty != "" {
			name += " — " + qty
		}
		lines = append(lines, name)
	}
	d.Ingredients = strings.Join(lines, "\n")

	var steps []string
	for _, s := range r.Steps {
		if s = clean(s, 1000); s != "" && len(steps) < 60 {
			steps = append(steps, fmt.Sprintf("%d. %s", len(steps)+1, stepNoRe.ReplaceAllString(s, "")))
		}
	}
	d.Instructions = strings.Join(steps, "\n")

	d.PrepTime, d.CookTime = min(max(r.PrepMin, 0), 600), min(max(r.CookMin, 0), 600)
	d.TimeEstimated = !r.TimeKnown && d.PrepTime+d.CookTime > 0
	if r.Kcal > 0 && r.Kcal <= recipeimport.MaxKcal {
		d.Kcal, d.KcalEstimated = r.Kcal, !r.KcalKnown
	}
	if r.NeedsKnown {
		if n, err := (kitchen.Needs)(r.Needs).Clean(); err == nil {
			if n == nil {
				n = kitchen.Needs{}
			}
			d.Needs = n
		}
	}
	return d, d.Name != "" && len(lines) > 0
}

var stepNoRe = regexp.MustCompile(`^\d{1,2}[.)]\s+`)

// amount — количество на порцию: граммы и миллилитры от 10 — целые, остальное — до сотых. Меньше сотой не бывает.
func amount(v float64, unit, lang string) string {
	u, _ := quantity.Unit(unit)
	places := 100.0
	switch {
	case (u == quantity.G || u == quantity.Ml) && v >= 10:
		places = 1
	case u == quantity.G || u == quantity.Ml:
		places = 10
	}
	v = math.Max(math.Round(v*places)/places, 1/places)
	s := strconv.FormatFloat(v, 'f', -1, 64)
	switch lang {
	case "ru", "uk", "es", "el", "id":
		s = strings.Replace(s, ".", ",", 1)
	}
	return s
}
