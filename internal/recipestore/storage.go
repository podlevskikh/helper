package recipestore

import (
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipeimport"
	"podlevskikh/awesomeProject/internal/recipeterms"
)

// Откуда сроки хранения рецепта (PRD сроков хранения, 4.1): подробно — recipeterms.
const (
	StorageEstimated = recipeterms.Estimated
	StorageManual    = recipeterms.Manual
)

// SettleStorage — сроки хранения после создания (prev — nil) или правки рецепта: recipeterms.Settle.
func SettleStorage(r *models.Recipe, prev *models.Recipe, dishType string) {
	recipeterms.Settle(r, prev, dishType)
}

// SaidNoFreezer — в загрузке или через ИИ прямо сказали «не морозить»: это ответ человека, справочник его не перебивает.
// В форме приложения «нет» — значение по умолчанию, поэтому там так не считаем.
func SaidNoFreezer(r *models.Recipe, p recipeimport.Plan) {
	if p.FreezerOK != nil && !*p.FreezerOK {
		r.StorageSource = StorageManual
	}
}

// StorageEdited — правка поменяла сроки хранения или «можно заморозить» (для метки аналитики recipe_storage_edited).
func StorageEdited(prev, r *models.Recipe) bool { return recipeterms.Edited(prev, r) }

// DishTypeName — название типа блюда рецепта («Супы»): справочнику оно подсказывает класс. Нет типа — пусто.
func DishTypeName(db *gorm.DB, id *uint) string {
	if id == nil {
		return ""
	}
	var name string
	db.Model(&models.DishType{}).Where("id = ?", *id).Select("name").Scan(&name)
	return name
}
