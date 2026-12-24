package kitchen

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// MadeFrom — блюдо собирают из готовой основы (recipes.made_from): сколько её на порцию, какие продукты она заменяет,
// сколько минут и какие шаги в день еды.
type MadeFrom struct {
	BaseRecipeID uint     `json:"base_recipe_id"`
	Servings     Halves   `json:"servings"` // порций основы на порцию блюда
	Replaces     []string `json:"replaces"` // названия продуктов из состава блюда
	ActiveMin    int      `json:"active_min"`
	TotalMin     *int     `json:"total_min,omitempty"`
	Steps        string   `json:"steps"`
	Reheat       string   `json:"reheat,omitempty"` // нет — из партии основы
	// Needs — что нужно только для сборки; nil — не проверено, [] — ничего особенного. Основы нет — действуют метки
	// самого рецепта.
	Needs Needs `json:"needs"`
}

// Need — сколько порций основы нужно на servings порций блюда; неровное — вверх до половинки.
func (m *MadeFrom) Need(servings Halves) Halves {
	if m == nil || servings <= 0 {
		return 0
	}
	return (servings*m.Servings + 1) / 2
}

func (m *MadeFrom) Scan(v any) error {
	*m = MadeFrom{}
	_, err := scanJSON("made_from", v, m)
	return err
}

func (m MadeFrom) Value() (driver.Value, error) { return jsonValue(m) }

// ParseMadeFrom — связь из запроса; null — nil. Ошибка — *FieldError с bad_made_from и именем поля. Проверяет только
// сами поля: что основа — рецепт этого дома с партией base, не само блюдо и сама не из основы, а продукты есть в
// составе, проверяет вызывающий (нужна база).
func ParseMadeFrom(raw []byte) (*MadeFrom, error) {
	if isNull(raw) {
		return nil, nil
	}
	var m MadeFrom
	var needs json.RawMessage
	present, err := decodeObject(BadMadeFrom, "", raw, map[string]any{
		"base_recipe_id": &m.BaseRecipeID, "servings": &m.Servings, "replaces": &m.Replaces, "active_min": &m.ActiveMin,
		"total_min": &m.TotalMin, "steps": &m.Steps, "reheat": &m.Reheat, "needs": &needs,
	})
	if err != nil {
		return nil, err
	}
	fail := func(field, format string, args ...any) error { return bad(BadMadeFrom, field, format, args...) }
	for _, f := range []string{"base_recipe_id", "servings", "replaces", "active_min", "steps"} {
		if v, ok := present[f]; !ok || isNull(v) {
			return nil, fail(f, "is required")
		}
	}
	if needs != nil {
		if m.Needs, err = parseNeeds(BadMadeFrom, "needs", needs); err != nil {
			return nil, err
		}
	}
	switch {
	case m.BaseRecipeID == 0:
		return nil, fail("base_recipe_id", "is required")
	case m.Servings < 1 || m.Servings > 8:
		return nil, fail("servings", "must be 0.5–4")
	case len(m.Replaces) < 1 || len(m.Replaces) > 40:
		return nil, fail("replaces", "must have 1–40 names")
	case m.ActiveMin < 0 || m.ActiveMin > 600:
		return nil, fail("active_min", "must be 0–600")
	case m.TotalMin != nil && (*m.TotalMin < 0 || *m.TotalMin > 600):
		return nil, fail("total_min", "must be 0–600")
	case strings.TrimSpace(m.Steps) == "":
		return nil, fail("steps", "is required")
	case utf8.RuneCountInString(m.Steps) > 4000:
		return nil, fail("steps", "at most 4000 characters")
	case utf8.RuneCountInString(m.Reheat) > 500:
		return nil, fail("reheat", "at most 500 characters")
	}
	if i := slices.IndexFunc(m.Replaces, func(s string) bool {
		return strings.TrimSpace(s) == "" || utf8.RuneCountInString(s) > 200
	}); i >= 0 {
		return nil, fail(fmt.Sprintf("replaces[%d]", i), "must be a name up to 200 characters")
	}
	return &m, nil
}
