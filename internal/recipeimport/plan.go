package recipeimport

import (
	"regexp"
	"strconv"
	"strings"

	"podlevskikh/awesomeProject/internal/kitchen"
)

// Для кого рецепт (поле recipes.audience, PRD 8.4): детский рецепт идёт в детские еды.
const (
	AudienceFamily = "family"
	AudienceChild  = "child"
)

// Пределы полей автоплана: в холодильнике дольше месяца и в морозилке дольше двух лет не держат — это опечатка.
const (
	MaxActiveMin     = 600 // как подготовка и готовка в форме приложения
	MaxFridgeDays    = 30
	MaxFreezerMonths = 24
	MaxPieces        = 50 // штук на порцию
)

// Plan — поля рецепта для автоплана недели (docs/work/meal-plan/PRD.md, 8.4 и 9.1).
// nil — строки не было (замена дубля поле не трогает); 0 у чисел — «неизвестно», значение стирается.
type Plan struct {
	ActiveMin     *int    `json:"active_min,omitempty"`            // минуты у плиты и стола; пусто — неизвестно
	MakeAhead     *bool   `json:"make_ahead,omitempty"`            // можно в день заготовки
	FridgeDays    *int    `json:"fridge_days,omitempty"`           // сколько дней хранится в холодильнике
	FreezerOK     *bool   `json:"freezer_ok,omitempty"`            // можно заморозить
	FreezerMonths *int    `json:"freezer_months,omitempty"`        // сколько месяцев в морозилке
	VacuumMonths  *int    `json:"freezer_months_vacuum,omitempty"` // сколько месяцев в морозилке в вакууме
	KidOK         *bool   `json:"kid_ok,omitempty"`                // детскую часть можно отложить до соли
	Audience      *string `json:"audience,omitempty"`              // family | child
	// KeepsDays — сколько дней держит вкус (NEW-01): 0 — к столу, 1 — на завтра, 3 — 2–3 дня. 0 — значение, а не
	// «неизвестно»; присланное и отличное от прежнего делает его ручным (keeps_source = manual).
	KeepsDays *int `json:"keeps_days,omitempty"`
	// PiecesPerServing — штук на порцию (котлеты, сырники); 0 — не штучное.
	PiecesPerServing *int `json:"pieces_per_serving,omitempty"`
	// Needs — «Что нужно» (P17): nil — строки не было, указатель на nil — рецепт снова не проверен, на пустой список —
	// ничего особенного.
	Needs *kitchen.Needs `json:"needs,omitempty"`
}

var (
	audiences = map[string]string{
		"family": AudienceFamily, "all": AudienceFamily, "everyone": AudienceFamily, "adults": AudienceFamily, "adult": AudienceFamily,
		"whole family": AudienceFamily, "the whole family": AudienceFamily,
		"семья": AudienceFamily, "семейный": AudienceFamily, "семейное": AudienceFamily, "все": AudienceFamily,
		"для всех": AudienceFamily, "всем": AudienceFamily, "взрослые": AudienceFamily, "вся семья": AudienceFamily,
		"для всей семьи": AudienceFamily, "всей семье": AudienceFamily, "всей семьей": AudienceFamily,
		"child": AudienceChild, "kid": AudienceChild, "kids": AudienceChild, "toddler": AudienceChild, "baby": AudienceChild,
		"ребенок": AudienceChild, "малыш": AudienceChild, "малышу": AudienceChild, "детский": AudienceChild,
		"детское": AudienceChild, "детям": AudienceChild, "для малыша": AudienceChild, "для ребенка": AudienceChild,
		"только малышу": AudienceChild, "baby only": AudienceChild, "child only": AudienceChild,
	}
	// Срок: «3 days», «до 3 дней», «3-4 days» (берём меньшее), «2 weeks», «1 year»; без единицы — по полю.
	termRe = regexp.MustCompile(`(?i)^\s*(?:up to|about|~|до|около)?\s*(\d+)(?:\s*[-–—]\s*\d+)?\s*` +
		`(d|day|days|дн|дня|дней|день|сут|суток|w|wk|wks|week|weeks|нед|неделя|недели|недель|` +
		`m|mo|mos|month|months|мес|месяц|месяца|месяцев|y|yr|yrs|year|years|год|года|лет)?\.?\s*$`)
)

// term — срок в днях из «3 days», «2-3 months», «1 year»; unit — во что число без единицы.
func term(v string, unit int) (days int, ok bool) {
	m := termRe.FindStringSubmatch(v)
	if m == nil {
		return 0, false
	}
	n, _ := strconv.Atoi(m[1])
	u := strings.ToLower(m[2])
	switch {
	case u == "":
		return n * unit, true
	case strings.HasPrefix(u, "d") || strings.HasPrefix(u, "дн") || strings.HasPrefix(u, "де") || strings.HasPrefix(u, "сут"):
		return n, true
	case strings.HasPrefix(u, "w") || strings.HasPrefix(u, "нед"):
		return n * 7, true
	case strings.HasPrefix(u, "y") || u == "год" || u == "года" || u == "лет":
		return n * 365, true
	}
	return n * 30, true // месяцы
}

// Audience — «child», «Малыш», «для всех» → family | child; ok = false, если не узнали.
func Audience(v string) (string, bool) {
	v = strings.ToLower(strings.Join(strings.Fields(strings.Trim(strings.TrimSpace(v), ".!*_")), " "))
	a, ok := audiences[strings.ReplaceAll(v, "ё", "е")]
	return a, ok
}

// plan — поля автоплана из подписей блока; ошибки — в it.Errors.
func (b *block) plan(it *Item) {
	// Непонятное значение — не ошибка: строка остаётся в описании (так было до этих меток), поле пустое.
	unread := func(k key, field, v string) {
		it.Warnings = append(it.Warnings, Issue{Code: WarnPlanValue, Field: field, Value: v})
		line := b.raw[k]
		if line == "" {
			line = v
		}
		it.Description = strings.TrimSpace(it.Description + "\n" + line)
	}
	get := func(k key) (string, bool) {
		v, ok := b.meta[k]
		v = strings.TrimSpace(v)
		return v, ok && v != ""
	}
	yesNo := func(k key, field string) *bool {
		v, ok := get(k)
		if !ok {
			return nil
		}
		on, ok := YesNo(v)
		if !ok {
			unread(k, field, v)
			return nil
		}
		return &on
	}
	if v, ok := get(kActive); ok {
		if m, ok := Minutes(v); ok && m <= MaxActiveMin {
			it.ActiveMin = &m
		} else {
			unread(kActive, "active", v)
		}
	}
	it.MakeAhead = yesNo(kMakeAhead, "make_ahead")
	it.KidOK = yesNo(kKidOK, "kid_ok")
	if v, ok := get(kFridge); ok {
		if d, ok := fridgeDays(v); ok {
			it.FridgeDays = &d
		} else {
			unread(kFridge, "fridge", v)
		}
	}
	if v, ok := get(kFreezer); ok {
		if on, months, ok := freezer(v); ok {
			it.FreezerOK, it.FreezerMonths = &on, months
		} else {
			unread(kFreezer, "freezer", v)
		}
	}
	if v, ok := get(kAudience); ok {
		if a, ok := Audience(v); ok {
			it.Audience = &a
		} else {
			unread(kAudience, "audience", v)
		}
	}
	if v, ok := get(kNeeds); ok {
		if n, word := Needs(v); n != nil {
			it.Needs = &n
		} else {
			unread(kNeeds, "needs", v)
			it.Warnings[len(it.Warnings)-1].Value = word // что именно не поняли, а не вся строка
		}
	}
}

// fridgeDays — «3 days», «3-4 дня», «1 week», «4» → дни (1–MaxFridgeDays). «no» не понимаем: «не хранится» и
// «неизвестно» в поле не различить, пусть строка останется в описании.
func fridgeDays(v string) (int, bool) {
	d, ok := term(v, 1)
	return d, ok && d >= 1 && d <= MaxFridgeDays
}

// freezer — «no», «yes», «2 months», «6 weeks», «1 year» → можно ли и сколько месяцев (nil — не сказано).
// Округляем вниз («съесть до» не должно выйти позже, чем написано); меньше месяца — не понимаем.
func freezer(v string) (on bool, months *int, ok bool) {
	if on, ok := YesNo(v); ok {
		return on, nil, true
	}
	d, ok := term(v, 30)
	n := d / 30
	if d%365 == 0 && d > 0 {
		n = d / 365 * 12
	}
	if !ok || n < 1 || n > MaxFreezerMonths {
		return false, nil, false
	}
	return true, &n, true
}
