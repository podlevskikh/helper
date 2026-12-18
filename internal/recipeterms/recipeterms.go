// Package recipeterms — сроки хранения рецепта: дополнить по справочнику (storage) и отметить, откуда они.
// Отдельный пакет, чтобы шаг миграции (database) не тянул recipestore и через него plans.
package recipeterms

import (
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/storage"
)

// Откуда сроки хранения рецепта (PRD сроков хранения, 4.1).
const (
	Estimated = "estimated" // подобрали по справочнику: в карточке «примерно, можно поправить»
	Manual    = "manual"    // человек поправил сам: справочник их больше не трогает
)

func terms(r *models.Recipe) storage.Terms {
	return storage.Terms{FridgeDays: r.FridgeDays, FreezerOK: r.FreezerOK, FreezerMonths: r.FreezerMonths, VacuumMonths: r.FreezerMonthsVacuum}
}

func sameInt(a, b *int) bool { return (a == nil && b == nil) || (a != nil && b != nil && *a == *b) }

func sameTerms(a, b storage.Terms) bool {
	return a.FreezerOK == b.FreezerOK && sameInt(a.FridgeDays, b.FridgeDays) && sameInt(a.FreezerMonths, b.FreezerMonths) &&
		sameInt(a.VacuumMonths, b.VacuumMonths)
}

// Settle — сроки хранения после создания (prev — nil) или правки рецепта. Поменяли срок или «можно заморозить» —
// сроки становятся ручными, и справочник их больше не трогает. Иначе пустые сроки дополняем по классу блюда; дополнили
// что-то — сроки «примерные». Сроки, заданные человеком до справочника, остаются без пометки (source пустой).
//
// Заодно keeps_days (NEW-01): см. SettleKeeps.
func Settle(r *models.Recipe, prev *models.Recipe, dishType string) {
	SettleKeeps(r, dishType)
	if prev != nil && !sameTerms(terms(prev), terms(r)) {
		r.StorageSource = Manual
		return
	}
	if r.StorageSource == Manual {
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
	r.StorageSource = Estimated
}

// Edited — правка поменяла сроки хранения или «можно заморозить» (для метки аналитики recipe_storage_edited).
func Edited(prev, r *models.Recipe) bool { return !sameTerms(terms(prev), terms(r)) }

// FreezerToggleSince — с этого дня человек мог сам снять «Можно заморозить» у рецепта (b5d08f32 фронта, 96ae04db бэкенда).
var FreezerToggleSince = time.Date(2026, time.December, 10, 0, 0, 0, 0, time.UTC)

// Fill — разовый шаг миграции (PRD 4.1, п. 4): рецепты всех домов без отметки об источнике сроков получают
// пустые сроки по справочнику. Ручные и уже подобранные не трогаем; повторный запуск ничего не меняет.
func Fill(tx *gorm.DB) error {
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
		// «Можно заморозить» в форме и MCP — с 10.12.2026 (FreezerToggleSince). Рецепт, который с тех пор заводили
		// или правили, мог получить «не морозить» от человека: журнал это поле не пишет, и отличить его от значения
		// по умолчанию нельзя. Такому рецепту морозилку не включаем, а сроки помечаем ручными — иначе следующее
		// сохранение (Settle) включит её само. Срок холодильника подбираем как всем.
		keepNo := !r.FreezerOK && !r.UpdatedAt.Before(FreezerToggleSince)
		Settle(&r, nil, rows[i].TypeName)
		if keepNo && r.FreezerOK { // справочник включил бы морозилку — оставляем «не морозить» человека
			was := rows[i].Recipe
			r.FreezerOK, r.FreezerMonths, r.FreezerMonthsVacuum, r.StorageSource = false, was.FreezerMonths, was.FreezerMonthsVacuum, Manual
		}
		if r.StorageSource == "" {
			continue // справочник блюда не знает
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

// SettleKeeps — сколько дней блюдо держит вкус (NEW-01), пока человек не поставил это сам: по классу блюда
// (storage.Keeps), «примерно». Оценка пересчитывается при каждой правке (сменили название или тип — другой класс);
// ручное (KeepsSource = Manual, ставит recipestore при правке keeps_days) не трогаем никогда.
func SettleKeeps(r *models.Recipe, dishType string) {
	if r.KeepsSource == Manual {
		return
	}
	d, _ := storage.Keeps(r.Name, dishType, r.Ingredients)
	r.KeepsDays, r.KeepsSource = &d, Estimated
}

// FillKeeps — разовый шаг миграции 2026-12-recipe-keeps: рецепты всех домов без keeps_days получают его по классу
// блюда («примерно»). Ручное не трогаем; повторный запуск ничего не меняет.
func FillKeeps(tx *gorm.DB) error {
	type row struct {
		models.Recipe
		TypeName string
	}
	var rows []row
	if err := tx.Table("recipes").Select("recipes.*, dish_types.name AS type_name").
		Joins("LEFT JOIN dish_types ON dish_types.id = recipes.dish_type_id").
		Where("recipes.keeps_days IS NULL AND recipes.keeps_source <> ?", Manual).Scan(&rows).Error; err != nil {
		return err
	}
	for i := range rows {
		r := rows[i].Recipe
		SettleKeeps(&r, rows[i].TypeName)
		// UpdatedAt не трогаем: в карточке «Изменено» — люди, а не справочник.
		if err := tx.Model(&models.Recipe{}).Where("id = ?", r.ID).UpdateColumns(map[string]any{
			"keeps_days": r.KeepsDays, "keeps_source": r.KeepsSource,
		}).Error; err != nil {
			return err
		}
	}
	return nil
}
