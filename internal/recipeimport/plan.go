package recipeimport

import (
	"regexp"
	"strconv"
	"strings"
)

// Для кого рецепт (поле recipes.audience, PRD 8.4): детский рецепт идёт в детские еды.
const (
	AudienceFamily = "family"
	AudienceChild  = "child"
)

// Пределы полей автоплана: в холодильнике дольше месяца и в морозилке дольше двух лет не держат — это опечатка.
const (
	MaxFridgeDays    = 30
	MaxFreezerMonths = 24
)

// Plan — поля рецепта для автоплана недели (docs/work/meal-plan/PRD.md, 8.4 и 9.1).
// nil — строки не было (замена дубля поле не трогает); 0 у чисел — «неизвестно», значение стирается.
type Plan struct {
	ActiveMin     *int    `json:"active_min,omitempty"`     // минуты у плиты и стола; пусто — неизвестно
	MakeAhead     *bool   `json:"make_ahead,omitempty"`     // можно в день заготовки
	FridgeDays    *int    `json:"fridge_days,omitempty"`    // сколько дней хранится в холодильнике
	FreezerOK     *bool   `json:"freezer_ok,omitempty"`     // можно заморозить
	FreezerMonths *int    `json:"freezer_months,omitempty"` // сколько месяцев в морозилке
	KidOK         *bool   `json:"kid_ok,omitempty"`         // детскую часть можно отложить до соли
	Audience      *string `json:"audience,omitempty"`       // family | child
}

var (
	audiences = map[string]string{
		"family": AudienceFamily, "all": AudienceFamily, "everyone": AudienceFamily, "adults": AudienceFamily, "adult": AudienceFamily,
		"семья": AudienceFamily, "семейный": AudienceFamily, "семейное": AudienceFamily, "все": AudienceFamily,
		"для всех": AudienceFamily, "всем": AudienceFamily, "взрослые": AudienceFamily,
		"child": AudienceChild, "kid": AudienceChild, "kids": AudienceChild, "toddler": AudienceChild, "baby": AudienceChild,
		"ребенок": AudienceChild, "малыш": AudienceChild, "малышу": AudienceChild, "детский": AudienceChild,
		"детское": AudienceChild, "детям": AudienceChild, "для малыша": AudienceChild, "для ребенка": AudienceChild,
	}
	weeksRe = regexp.MustCompile(`(?i)\d+\s*(?:w|wk|wks|week|weeks|нед|недел)`)
	daysRe  = regexp.MustCompile(`(?i)^\s*(?:up to|до)?\s*(\d+)\s*(?:d|day|days|дн|дня|дней|день|сут|суток)?\.?\s*$`)
)

// Audience — «child», «Малыш», «для всех» → family | child; ok = false, если не узнали.
func Audience(v string) (string, bool) {
	v = strings.ToLower(strings.Join(strings.Fields(strings.Trim(strings.TrimSpace(v), ".!*_")), " "))
	a, ok := audiences[strings.ReplaceAll(v, "ё", "е")]
	return a, ok
}

// plan — поля автоплана из подписей блока; ошибки — в it.Errors.
func (b *block) plan(it *Item) {
	bad := func(field, v string) { it.Errors = append(it.Errors, Issue{Code: ErrBadValue, Field: field, Value: v}) }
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
			bad(field, v)
			return nil
		}
		return &on
	}
	if v, ok := get(kActive); ok {
		if m, ok := Minutes(v); ok {
			it.ActiveMin = &m
		} else {
			bad("active", v)
		}
	}
	it.MakeAhead = yesNo(kMakeAhead, "make_ahead")
	it.KidOK = yesNo(kKidOK, "kid_ok")
	if v, ok := get(kFridge); ok {
		if d, ok := fridgeDays(v); ok {
			it.FridgeDays = &d
		} else {
			bad("fridge", v)
		}
	}
	if v, ok := get(kFreezer); ok {
		if on, months, ok := freezer(v); ok {
			it.FreezerOK, it.FreezerMonths = &on, months
		} else {
			bad("freezer", v)
		}
	}
	if v, ok := get(kAudience); ok {
		if a, ok := Audience(v); ok {
			it.Audience = &a
		} else {
			bad("audience", v)
		}
	}
}

// fridgeDays — «3 days», «до 3 дней», «4», «no» (0 — не хранится) → дни.
func fridgeDays(v string) (int, bool) {
	if on, ok := YesNo(v); ok && !on {
		return 0, true
	}
	m := daysRe.FindStringSubmatch(v)
	if m == nil {
		return 0, false
	}
	d, _ := strconv.Atoi(m[1])
	return d, d <= MaxFridgeDays
}

// freezer — «no», «yes», «2 months», «3 мес», «6 weeks» → можно ли и сколько месяцев (nil — не сказано).
// Недели округляем вверх до месяцев: «съесть до» не должно выйти позже, чем написано.
func freezer(v string) (on bool, months *int, ok bool) {
	if on, ok := YesNo(v); ok {
		return on, nil, true
	}
	s := numRe.FindString(v)
	if s == "" {
		return false, nil, false
	}
	n, _ := strconv.Atoi(s)
	if weeksRe.MatchString(v) {
		n = (n + 3) / 4
	}
	if n < 1 || n > MaxFreezerMonths {
		return false, nil, false
	}
	return true, &n, true
}
