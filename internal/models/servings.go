package models

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
)

// Порции в половинках (решение 10.12.2026, PRD автоплана 6.3 во фронте: docs/work/meal-plan/PRD.md).
// Детская порция — половина взрослой, поэтому порции везде хранятся целым числом половинок: 1 = ½, 4 = 2.
// 0 — «по умолчанию», как раньше. Порции физические: ½ — половина взрослой порции рецепта.
//
// Выкатка (expand/contract, 8.3): в таблицах новые колонки servings_half; прежние servings остаются целыми
// порциями (вверх: 2½ → 3), их держит в согласии триггер servings_half_sync (database.servingsHalfStep), так что
// сервер прошлой версии после отката видит свои числа. В «других днях» (routines.day_groups) — оба поля в JSON.
// Прежние колонки и триггер убираются следующим релизом.
//
// API: servings — число порций (2.5), старое приложение видит 2.5; новое приложение и MCP шлют servings_half.

// Halves — порции в половинках.
type Halves int

const (
	// DefaultMealServings — порций в приёме пищи, пока у задачи не задано своё число (2).
	DefaultMealServings Halves = 4
	// MinMealServings — меньше порций у блюда не бывает (½).
	MinMealServings Halves = 1
	// MaxMealServings — больше порций на один приём пищи не ставим (20).
	MaxMealServings Halves = 40
)

// maxJSONServings — больше этого числа порций во входе — ошибка разбора, а не переполнение.
const maxJSONServings = 1e6

// HalvesOf — порции числом (2.5) в половинках; дробь — до ближайшей половинки.
func HalvesOf(servings float64) Halves { return Halves(math.Round(servings * 2)) }

// Servings — число порций: 2.5.
func (h Halves) Servings() float64 { return float64(h) / 2 }

// Legacy — целые порции для старого кода и колонки servings: вверх (½ → 1, 2½ → 3), как Math.round в приложении.
func (h Halves) Legacy() int {
	if h <= 0 {
		return 0
	}
	return (int(h) + 1) / 2
}

// HasHalf — в числе есть половинка.
func (h Halves) HasHalf() bool { return h%2 != 0 }

// String — для текстов: «2½», «½», «3».
func (h Halves) String() string {
	whole := strconv.Itoa(int(h) / 2)
	if !h.HasHalf() {
		return whole
	}
	if int(h)/2 == 0 {
		return "½"
	}
	return whole + "½"
}

func (h Halves) MarshalJSON() ([]byte, error) {
	return strconv.AppendFloat(nil, h.Servings(), 'f', -1, 64), nil
}

func (h *Halves) UnmarshalJSON(b []byte) error {
	var f *float64
	if err := json.Unmarshal(b, &f); err != nil {
		return fmt.Errorf("servings: a number: %w", err)
	}
	if f == nil {
		*h = 0
		return nil
	}
	if math.IsNaN(*f) || math.Abs(*f) > maxJSONServings {
		return errors.New("servings: out of range")
	}
	*h = HalvesOf(*f)
	return nil
}

// Scan и Value — колонки servings_half: NULL (строку вставил сервер прошлой версии, триггер ещё не дописал) — 0.
func (h *Halves) Scan(v any) error {
	switch x := v.(type) {
	case nil:
		*h = 0
	case int64:
		*h = Halves(x)
	case int32:
		*h = Halves(x)
	default:
		return fmt.Errorf("servings_half: unexpected %T", v)
	}
	return nil
}

func (h Halves) Value() (driver.Value, error) { return int64(h), nil }

// ServingsIn — порции во входе API. Новое приложение и MCP шлют servings_half; старое приложение — servings
// числом. Старое показывает 2.5 и умеет шагать только на целую порцию, но где-то могло округлить: целое,
// равное округлённому текущему (2½ → 3), — не правка, ½ остаётся (как «другие дни» в RT-65).
type ServingsIn struct {
	Servings *Halves `json:"servings"`
	Half     *int    `json:"servings_half"`
}

// Resolve — порции из входа; given = false — во входе их нет.
func (in ServingsIn) Resolve(current Halves) (h Halves, given bool) {
	switch {
	case in.Half != nil:
		return Halves(*in.Half), true
	case in.Servings == nil:
		return 0, false
	case current.HasHalf() && !in.Servings.HasHalf() && in.Servings.Legacy() == current.Legacy():
		return current, true
	}
	return *in.Servings, true
}

// ValidServings — порции блюда: от ½ до 20.
func ValidServings(h Halves) bool { return h >= MinMealServings && h <= MaxMealServings }

// DayGroups — «другие дни» в колонке routines.day_groups (JSON). В базе у группы два поля порций:
// servings — целые для сервера прошлой версии, servings_half — свои. Строку без servings_half (её записал
// сервер прошлой версии или она старше половинок) читаем как servings × 2.
type DayGroups []DayGroup

type storedDayGroup struct {
	Weekdays     []int    `json:"weekdays"`
	Times        []string `json:"times"`
	Servings     []int    `json:"servings,omitempty"`
	ServingsHalf []int    `json:"servings_half,omitempty"` // половинки числом, не Halves: тот в JSON пишет порции
}

func (g *DayGroups) Scan(v any) error {
	var b []byte
	switch x := v.(type) {
	case nil:
	case string:
		b = []byte(x)
	case []byte:
		b = x
	default:
		return fmt.Errorf("day_groups: unexpected %T", v)
	}
	*g = nil
	if len(b) == 0 {
		return nil
	}
	var stored []storedDayGroup
	if err := json.Unmarshal(b, &stored); err != nil {
		return fmt.Errorf("day_groups: %w", err)
	}
	for _, s := range stored {
		d := DayGroup{Weekdays: s.Weekdays, Times: s.Times}
		for _, n := range s.ServingsHalf {
			d.Servings = append(d.Servings, Halves(n))
		}
		if len(s.ServingsHalf) == 0 {
			for _, n := range s.Servings {
				d.Servings = append(d.Servings, Halves(n*2))
			}
		}
		*g = append(*g, d)
	}
	return nil
}

func (g DayGroups) Value() (driver.Value, error) {
	if g == nil {
		return "null", nil
	}
	out := make([]storedDayGroup, len(g))
	for i, d := range g {
		out[i] = storedDayGroup{Weekdays: d.Weekdays, Times: d.Times}
		for _, h := range d.Servings {
			out[i].Servings = append(out[i].Servings, h.Legacy())
			out[i].ServingsHalf = append(out[i].ServingsHalf, int(h))
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

// UnmarshalJSON — «другие дни» во входе API: servings_half главнее servings (числа, 2.5).
func (d *DayGroup) UnmarshalJSON(b []byte) error {
	var in struct {
		Weekdays []int    `json:"weekdays"`
		Times    []string `json:"times"`
		Servings []Halves `json:"servings"`
		Half     []int    `json:"servings_half"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	*d = DayGroup{Weekdays: in.Weekdays, Times: in.Times, Servings: in.Servings, legacyInput: in.Half == nil}
	if in.Half != nil {
		d.Servings = make([]Halves, len(in.Half))
		for i, n := range in.Half {
			d.Servings[i] = Halves(n)
		}
	}
	return nil
}
