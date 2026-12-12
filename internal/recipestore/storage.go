package recipestore

import (
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipeimport"
	"podlevskikh/awesomeProject/internal/storage"
)

// Откуда сроки хранения рецепта (PRD сроков хранения, 4.1).
const (
	StorageEstimated = "estimated" // подобрали по справочнику: в карточке «примерно, можно поправить»
	StorageManual    = "manual"    // человек поправил сам: справочник их больше не трогает
)

func terms(r *models.Recipe) storage.Terms {
	return storage.Terms{FridgeDays: r.FridgeDays, FreezerOK: r.FreezerOK, FreezerMonths: r.FreezerMonths, VacuumMonths: r.FreezerMonthsVacuum}
}

func sameInt(a, b *int) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }

func sameTerms(a, b storage.Terms) bool {
	return a.FreezerOK == b.FreezerOK && sameInt(a.FridgeDays, b.FridgeDays) && sameInt(a.FreezerMonths, b.FreezerMonths) &&
		sameInt(a.VacuumMonths, b.VacuumMonths)
}

// SettleStorage — сроки хранения после создания (prev — nil) или правки рецепта. Поменяли срок или «можно заморозить» —
// сроки становятся ручными, и справочник их больше не трогает. Иначе пустые сроки дополняем по классу блюда; дополнили
// что-то — сроки «примерные». Сроки, заданные человеком до справочника, остаются без пометки (source пустой).
func SettleStorage(r *models.Recipe, prev *models.Recipe, dishType string) {
	if prev != nil && !sameTerms(terms(prev), terms(r)) {
		r.StorageSource = StorageManual
		return
	}
	if r.StorageSource == StorageManual {
		return
	}
	c, ok := storage.Guess(r.Name, dishType, r.Ingredients)
	if !ok {
		return
	}
	before := terms(r)
	t := c.Fill(before)
	if sameTerms(before, t) {
		return
	}
	r.FridgeDays, r.FreezerOK, r.FreezerMonths, r.FreezerMonthsVacuum = t.FridgeDays, t.FreezerOK, t.FreezerMonths, t.VacuumMonths
	r.StorageSource = StorageEstimated
}

// SaidNoFreezer — в загрузке или через ИИ прямо сказали «не морозить»: это ответ человека, справочник его не перебивает.
// В форме приложения «нет» — значение по умолчанию, поэтому там так не считаем.
func SaidNoFreezer(r *models.Recipe, p recipeimport.Plan) {
	if p.FreezerOK != nil && !*p.FreezerOK {
		r.StorageSource = StorageManual
	}
}

// StorageEdited — правка поменяла сроки хранения или «можно заморозить» (для метки аналитики recipe_storage_edited).
func StorageEdited(prev, r *models.Recipe) bool { return !sameTerms(terms(prev), terms(r)) }

// DishTypeName — название типа блюда рецепта («Супы»): справочнику оно подсказывает класс. Нет типа — пусто.
func DishTypeName(db *gorm.DB, id *uint) string {
	if id == nil {
		return ""
	}
	var name string
	db.Model(&models.DishType{}).Where("id = ?", *id).Select("name").Scan(&name)
	return name
}

// FillStorage — разовый шаг миграции (PRD 4.1, п. 4): рецепты всех домов без отметки об источнике сроков получают
// пустые сроки по справочнику. Ручные и уже подобранные не трогаем; повторный запуск ничего не меняет.
func FillStorage(tx *gorm.DB) error {
	type row struct {
		models.Recipe
		TypeName string
	}
	var rows []row
	if err := tx.Table("recipes").Select("recipes.*, dish_types.name AS type_name").
		Joins("LEFT JOIN dish_types ON dish_types.id = recipes.dish_type_id").
		Where("recipes.storage_source = ''").Scan(&rows).Error; err != nil {
		return err
	}
	for i := range rows {
		r := rows[i].Recipe
		SettleStorage(&r, nil, rows[i].TypeName)
		if r.StorageSource != StorageEstimated {
			continue
		}
		// UpdatedAt не трогаем: в карточке «Изменено» — люди, а не справочник.
		if err := tx.Model(&models.Recipe{}).Where("id = ?", r.ID).UpdateColumns(map[string]any{
			"fridge_days": r.FridgeDays, "freezer_ok": r.FreezerOK, "freezer_months": r.FreezerMonths,
			"freezer_months_vacuum": r.FreezerMonthsVacuum, "storage_source": r.StorageSource,
		}).Error; err != nil {
			return err
		}
	}
	return nil
}
