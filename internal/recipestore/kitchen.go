package recipestore

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"

	"gorm.io/gorm"
)

// KitchenFields — «Что нужно», партия и основа из запроса, как пришли в JSON: поля нет (nil) — не трогаем (так шлёт
// старое приложение), null — убрать.
type KitchenFields struct {
	Needs    json.RawMessage
	Batch    json.RawMessage
	MadeFrom json.RawMessage
}

// SetKitchen — проверить присланное и перенести в рецепт (без сохранения). Состав и прочее в r — уже новые: по ним
// сверяем основу. Ошибка — 400 bad_needs, bad_batch или bad_made_from с именем поля; r тогда не сохранять.
func SetKitchen(db *gorm.DB, r *models.Recipe, f KitchenFields) *Error {
	var err error
	if f.Needs != nil {
		if r.Needs, err = kitchen.ParseNeeds(f.Needs); err != nil {
			return kitchenFail(err)
		}
	}
	if f.Batch != nil {
		if r.Batch, err = kitchen.ParseBatch(f.Batch); err != nil {
			return kitchenFail(err)
		}
	}
	if f.MadeFrom != nil {
		if r.MadeFrom, err = kitchen.ParseMadeFrom(f.MadeFrom); err != nil {
			return kitchenFail(err)
		}
	}
	if r.MadeFrom == nil || f.Batch == nil && f.MadeFrom == nil {
		return nil
	}
	if r.IsBase() {
		if f.MadeFrom == nil {
			return badField(kitchen.BadBatch, "kind", "this recipe is made from a base, so it can't be a base itself")
		}
		return badField(kitchen.BadMadeFrom, "base_recipe_id", "a base can't be made from another base")
	}
	if f.MadeFrom == nil {
		return nil
	}
	return checkMadeFrom(db, r)
}

// checkMadeFrom — то, чего не видно из самого поля: основа — рецепт этого дома с партией base, не само блюдо и сама не
// из основы; все заменяемые продукты есть в составе блюда.
func checkMadeFrom(db *gorm.DB, r *models.Recipe) *Error {
	id := r.MadeFrom.BaseRecipeID
	if id == r.ID {
		return badField(kitchen.BadMadeFrom, "base_recipe_id", "a recipe can't be made from itself")
	}
	var base models.Recipe
	err := db.Where("organization_id = ?", r.OrganizationID).Select("id", "batch", "made_from").First(&base, id).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound), err == nil && !base.IsBase():
		return badField(kitchen.BadMadeFrom, "base_recipe_id", "must be a recipe of this home whose batch kind is base")
	case err != nil:
		return dbFail(err)
	case base.MadeFrom != nil:
		return badField(kitchen.BadMadeFrom, "base_recipe_id", "the base is itself made from another base")
	}
	have := map[string]bool{}
	for _, in := range menu.Parse(r.Ingredients) {
		have[menu.Key(in.Name)] = true
	}
	for i, name := range r.MadeFrom.Replaces {
		if !have[menu.Key(name)] {
			return badField(kitchen.BadMadeFrom, fmt.Sprintf("replaces[%d]", i), fmt.Sprintf("%q is not in the recipe's ingredients", name))
		}
	}
	return nil
}

func badField(code, field, msg string) *Error {
	return kitchenFail(&kitchen.FieldError{Code: code, Field: field, Msg: msg})
}

// kitchenFail — ошибка проверки из пакета kitchen для ответа: её код и поле.
func kitchenFail(err error) *Error {
	var f *kitchen.FieldError
	if !errors.As(err, &f) {
		return dbFail(err)
	}
	e := fail(http.StatusBadRequest, f.Code, f.Error())
	e.Extra = map[string]any{"field": f.Field}
	return e
}

// Links — чем рецепт связан с другими: из какой основы блюдо (nil — не из основы или связь не действует) и какие блюда
// собирают из этой основы.
type Links struct {
	Base   *IDName
	UsedIn []IDName
}

// LinksIn — связи рецептов списка между собой, по номеру рецепта. Нет в ответе — рецепт ни с чем не связан.
func LinksIn(list []models.Recipe) map[uint]Links {
	byID := make(map[uint]*models.Recipe, len(list))
	for i := range list {
		byID[list[i].ID] = &list[i]
	}
	out := map[uint]Links{}
	for i := range list {
		r := &list[i]
		if r.MadeFrom == nil {
			continue
		}
		base := byID[r.MadeFrom.BaseRecipeID]
		if !r.MadeOf(base) {
			continue
		}
		own := out[r.ID]
		own.Base = &IDName{base.ID, base.Name}
		out[r.ID] = own
		if r.IsActive { // убранное блюдо из основы никто не готовит
			l := out[base.ID]
			l.UsedIn = append(l.UsedIn, IDName{r.ID, r.Name})
			out[base.ID] = l
		}
	}
	return out
}

// LinksOf — связи одного рецепта. Обычный рецепт запроса к базе не делает.
func LinksOf(db *gorm.DB, r models.Recipe) (Links, error) {
	if r.MadeFrom == nil && !r.IsBase() {
		return Links{}, nil
	}
	q := db.Where("organization_id = ? AND id <> ?", r.OrganizationID, r.ID).
		Select("id", "organization_id", "name", "is_active", "batch", "made_from").Order("created_at DESC, id DESC")
	if r.MadeFrom != nil {
		q = q.Where("id = ?", r.MadeFrom.BaseRecipeID)
	} else {
		q = q.Where("made_from IS NOT NULL")
	}
	var others []models.Recipe
	if err := q.Find(&others).Error; err != nil {
		return Links{}, err
	}
	return LinksIn(append(others, r))[r.ID], nil
}

// NeedsSet — скольким рецептам записали «Что нужно»: Some — вещи, None — «ничего особенного».
type NeedsSet struct{ Some, None int }

func (s *NeedsSet) count(n *kitchen.Needs) {
	switch {
	case n == nil || *n == nil:
	case len(*n) == 0:
		s.None++
	default:
		s.Some++
	}
}
