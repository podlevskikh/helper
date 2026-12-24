package kitchen

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
)

// Коды ошибок проверки (FieldError.Code) — они же code ответа 400.
const (
	BadEquipment = "bad_equipment"
	BadNeeds     = "bad_needs"
	BadBatch     = "bad_batch"
	BadMadeFrom  = "bad_made_from"
)

// FieldError — вход не прошёл проверку: код ответа, поле («vessels[0].l_per_serving»; пусто — весь объект) и причина.
type FieldError struct {
	Code  string
	Field string
	Msg   string
}

func (e *FieldError) Error() string {
	if e.Field == "" {
		return e.Code + ": " + e.Msg
	}
	return e.Code + ": " + e.Field + ": " + e.Msg
}

func bad(code, field, format string, args ...any) error {
	return &FieldError{Code: code, Field: field, Msg: fmt.Sprintf(format, args...)}
}

// Halves — порции (или штуки) в половинках, как models.Halves: 1 = ½. В JSON — число с шагом 0,5; другое — ошибка.
type Halves int

func (h Halves) MarshalJSON() ([]byte, error) {
	return strconv.AppendFloat(nil, float64(h)/2, 'f', -1, 64), nil
}

func (h *Halves) UnmarshalJSON(b []byte) error {
	n, null, err := scaled(b, 2)
	if err != nil || null {
		return err
	}
	*h = Halves(n)
	return nil
}

// Litres — литры в миллилитрах: 450 = 0,45 л. В JSON — литры числом.
type Litres int

func (l Litres) MarshalJSON() ([]byte, error) {
	return strconv.AppendFloat(nil, float64(l)/1000, 'f', -1, 64), nil
}

func (l *Litres) UnmarshalJSON(b []byte) error {
	n, null, err := scaled(b, 1000)
	if err != nil || null {
		return err
	}
	*l = Litres(n)
	return nil
}

// scaled — число JSON, умноженное на by, целым; дробный остаток — ошибка, а не молчаливое округление.
func scaled(b []byte, by float64) (n int, null bool, err error) {
	var f *float64
	if err := json.Unmarshal(b, &f); err != nil {
		return 0, false, err
	}
	if f == nil {
		return 0, true, nil
	}
	x := *f * by
	r := math.Round(x)
	if math.Abs(x) > 1e9 || math.Abs(x-r) > 1e-6 {
		return 0, false, fmt.Errorf("must be a multiple of %g", 1/by)
	}
	return int(r), false, nil
}

// Range — «от и до» в граммах, в JSON — [от, до].
type Range [2]int

func (r *Range) UnmarshalJSON(b []byte) error {
	var v []int
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	if v == nil {
		return nil
	}
	if len(v) != 2 {
		return errors.New("must be [from, to]")
	}
	*r = Range{v[0], v[1]}
	return nil
}

// decodeObject разбирает объект по полям: каждое известное поле — в свой адрес, незнакомое или не того типа — ошибка с
// именем поля. Поля нет — адрес не тронут; null обнуляет указатели и срезы. present — какие поля пришли.
func decodeObject(code, path string, raw []byte, fields map[string]any) (present map[string]json.RawMessage, err error) {
	if err := json.Unmarshal(raw, &present); err != nil || present == nil {
		return nil, bad(code, path, "must be an object")
	}
	for _, key := range slices.Sorted(maps.Keys(present)) { // по порядку: ошибка всегда об одном и том же поле
		dst, ok := fields[key]
		if !ok {
			return nil, bad(code, join(path, key), "unknown field")
		}
		if err := json.Unmarshal(present[key], dst); err != nil {
			return nil, bad(code, join(path, key), "%v", err)
		}
	}
	return present, nil
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func isNull(raw json.RawMessage) bool { return string(raw) == "null" }

// scanJSON и jsonValue — текстовая колонка с JSON. Пустое значение (NULL, "") решает вызывающий: ok = false.
func scanJSON(what string, v, dst any) (ok bool, err error) {
	var b []byte
	switch x := v.(type) {
	case nil:
	case string:
		b = []byte(x)
	case []byte:
		b = x
	default:
		return false, fmt.Errorf("%s: unexpected %T", what, v)
	}
	if len(b) == 0 {
		return false, nil
	}
	if err := json.Unmarshal(b, dst); err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}
	return true, nil
}

func jsonValue(v any) (driver.Value, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}
