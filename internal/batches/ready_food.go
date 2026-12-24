package batches

import (
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
)

// «Добавить готовую еду» (NEW-06 PRD «еда без лишнего», дома пачки): своя или купленная еда в холодильнике сама
// встаёт в ближайшую подходящую еду в окне (П-2: тот же тип блюда, та же аудитория); места нет — говорим сразу.
// Морозилку и рецептную еду дальше ставит план недели.

// typeOf — тип блюда пакета: свой (покупное) или рецепта.
func typeOf(tx *gorm.DB, b *models.Batch) (models.Recipe, *uint) {
	var rec models.Recipe
	if b.RecipeID != 0 {
		tx.Select("id", "name", "dish_type_id", "fridge_days", "keeps_days", "freezer_ok", "batch").Limit(1).Find(&rec, b.RecipeID)
		return rec, rec.DishTypeID
	}
	rec.DishTypeID = b.DishTypeID
	return rec, b.DishTypeID
}

// PlaceNew — пакет id только что положили в холодильник: поставить в ближайшую подходящую еду. nil — места нет
// (или не холодильник, или без типа, или дом без пачки).
func PlaceNew(tx *gorm.DB, org, id uint) (*Fit, error) {
	if !link(org) {
		return nil, nil
	}
	b, err := lockPack(tx, org, id)
	if err != nil || b.State != models.BatchInStock || b.Place != models.PlaceFridge || b.BestBefore == nil {
		return nil, err
	}
	rec, typ := typeOf(tx, b)
	if typ == nil {
		return nil, nil
	}
	fits, err := fitMeals(tx, org, fitQuery{rec: rec, kid: b.BeforeSalt, last: *b.BestBefore, pack: b})
	if err != nil || len(fits) == 0 {
		return nil, err
	}
	f := fits[0]
	eat, err := loadMeal(tx, org, f.TaskID)
	if err != nil || eat == nil {
		return nil, err
	}
	if err := PutPack(tx, org, b.ID, f.TaskID, sameTypeDish(tx, eat, *typ)); err != nil {
		return nil, err
	}
	return &f, nil
}

// sameTypeDish — блюдо еды того же типа (его заменит готовое); 0 — такого нет, готовое добавится.
func sameTypeDish(tx *gorm.DB, t *models.ScheduleTask, typ uint) uint {
	list, err := slots(tx, t)
	if err != nil {
		return 0
	}
	for _, s := range list {
		if s.recipe == 0 {
			continue
		}
		var r models.Recipe
		if tx.Select("id", "dish_type_id").First(&r, s.recipe).Error == nil && r.DishTypeID != nil && *r.DishTypeID == typ {
			return s.recipe
		}
	}
	return 0
}

// SetPackType — у покупного указали тип и роль («Пельмени без типа — указать?»): сохранить и попробовать поставить.
// place=false (нет manage_schedule): тип и роль сохраняются, в еду не ставим — это правка меню (план или админ).
func SetPackType(tx *gorm.DB, org, id uint, typ *uint, role string, place bool) (*Fit, error) {
	if !link(org) {
		return nil, ErrLinkOff
	}
	b, err := lockPack(tx, org, id)
	if err != nil {
		return nil, err
	}
	if role != "" && role != RoleWhole && role != RoleNeedsSide {
		return nil, ErrBadRole
	}
	upd := map[string]any{}
	if typ != nil {
		var n int64
		if err := tx.Model(&models.DishType{}).Where("id = ? AND organization_id = ?", *typ, org).Count(&n).Error; err != nil || n == 0 {
			return nil, errOr(err, gorm.ErrRecordNotFound)
		}
		if b.RecipeID != 0 {
			return nil, ErrBadRole // у рецептной еды тип — у рецепта
		}
		upd["dish_type_id"] = *typ
	}
	if role != "" {
		upd["meal_role"] = role
	}
	if len(upd) > 0 {
		if err := tx.Model(&models.Batch{}).Where("id = ?", b.ID).Updates(upd).Error; err != nil {
			return nil, err
		}
	}
	if !place {
		return nil, nil
	}
	return PlaceNew(tx, org, id)
}

func errOr(err, def error) error {
	if err != nil {
		return err
	}
	return def
}
