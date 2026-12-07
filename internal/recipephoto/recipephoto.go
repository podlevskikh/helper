// Package recipephoto — запись фото готового блюда в рецепт с лимитами: общий путь для подтверждения загрузки
// в приложении (handlers.ConfirmPhoto) и для разовой загрузки фото из курса (cmd/photos-import).
package recipephoto

import (
	"errors"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
)

const (
	MaxPerRecipe = 3   // фото на рецепт
	MaxPerHome   = 300 // фото на дом
	// lockSpace — первая половина ключа pg_advisory_xact_lock для фото (вторая — дом).
	lockSpace = 7301
)

var (
	ErrRecipeFull = errors.New("recipe already has 3 photos")
	ErrHomeFull   = errors.New("home already has 300 photos")
)

// Counts — сколько фото у рецепта и во всём доме.
func Counts(db *gorm.DB, orgID, recipeID uint) (recipe, home int64, err error) {
	err = db.Raw(`SELECT count(*) FILTER (WHERE recipe_id = ?), count(*) FROM recipe_photos WHERE organization_id = ?`,
		recipeID, orgID).Row().Scan(&recipe, &home)
	return
}

// Add записывает фото p (OrganizationID, RecipeID, ключи, размеры) в одной транзакции под блокировкой дома:
// записи одного дома идут по очереди, и параллельные не обойдут лимиты. before(tx), если задана, выполняется первой
// (забрать загрузку, убрать старые фото); её ошибка откатывает всё. Затем лимиты (ErrRecipeFull, ErrHomeFull —
// с откатом), позиция — следующая после последней, строка. p.ID и p.Position заполняются.
func Add(db *gorm.DB, p *models.RecipePhoto, before func(tx *gorm.DB) error) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(?::int, ?::int)", lockSpace, int32(p.OrganizationID)).Error; err != nil {
			return err
		}
		if before != nil {
			if err := before(tx); err != nil {
				return err
			}
		}
		nRecipe, nHome, err := Counts(tx, p.OrganizationID, p.RecipeID)
		if err != nil {
			return err
		}
		switch {
		case nRecipe >= MaxPerRecipe:
			return ErrRecipeFull
		case nHome >= MaxPerHome:
			return ErrHomeFull
		}
		if err := tx.Raw("SELECT COALESCE(MAX(position), -1) + 1 FROM recipe_photos WHERE organization_id = ? AND recipe_id = ?",
			p.OrganizationID, p.RecipeID).Row().Scan(&p.Position); err != nil {
			return err
		}
		p.ID = 0
		return tx.Create(p).Error
	})
}
