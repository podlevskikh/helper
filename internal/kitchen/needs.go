package kitchen

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"slices"
)

// Пределы меток рецепта.
const (
	maxNeedGroups = 12
	maxNeedItems  = 6
)

// Needs — «Что нужно» рецепту (recipes.needs): нужны все группы, в группе — любая вещь. nil — рецепт не проверен
// (NULL, null), пустой список — проверен, ничего особенного ([]).
type Needs [][]string

// GormDataType — тип колонки: без него gorm при чтении в свою структуру (не модель) пишет в лог «failed to parse field».
func (Needs) GormDataType() string { return "text" }

func (n *Needs) Scan(v any) error {
	*n = nil
	_, err := scanJSON("needs", v, n)
	return err
}

func (n Needs) Value() (driver.Value, error) {
	if n == nil {
		return nil, nil
	}
	return jsonValue(n)
}

// ParseNeeds — метки из запроса с проверкой; null — nil. Ошибка — *FieldError с bad_needs.
func ParseNeeds(raw []byte) (Needs, error) { return parseNeeds(BadNeeds, "needs", raw) }

// Clean — проверенные метки: только известные коды, до 12 групп по 6 вещей, без повторов, порядок прежний.
func (n Needs) Clean() (Needs, error) { return n.clean(BadNeeds, "needs") }

func parseNeeds(code, field string, raw []byte) (Needs, error) {
	var n Needs
	if err := json.Unmarshal(raw, &n); err != nil {
		return nil, bad(code, field, "must be a list of groups of codes")
	}
	return n.clean(code, field)
}

func (n Needs) clean(code, field string) (Needs, error) {
	if n == nil {
		return nil, nil
	}
	if len(n) > maxNeedGroups {
		return nil, bad(code, field, "at most %d groups", maxNeedGroups)
	}
	out := Needs{}
	for i, group := range n {
		at := fmt.Sprintf("%s[%d]", field, i)
		if len(group) == 0 {
			return nil, bad(code, at, "a group must not be empty")
		}
		if len(group) > maxNeedItems {
			return nil, bad(code, at, "at most %d items in a group", maxNeedItems)
		}
		for _, item := range group {
			if !Known(item) {
				return nil, bad(code, at, "unknown item %q", item)
			}
		}
		if g := dedupe(group); !slices.ContainsFunc(out, func(o []string) bool { return sameItems(o, g) }) {
			out = append(out, g)
		}
	}
	return out, nil
}

// sameItems — те же вещи в любом порядке (в обеих группах нет повторов).
func sameItems(a, b []string) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(s string) bool { return !slices.Contains(b, s) })
}
