package models

import "podlevskikh/awesomeProject/internal/kitchen"

// IsBase — рецепт готовят как основу для других блюд (данные о партии: kind = base).
func (r *Recipe) IsBase() bool { return r.Batch != nil && r.Batch.Kind == kitchen.KindBase }

// MadeOf — связь блюда с основой base (made_from) действует. Основу убрали из дома, удалили или она перестала быть
// основой — нет: блюдо снова обычное, а сама связь в рецепте лежит, пока основа не вернётся.
func (r *Recipe) MadeOf(base *Recipe) bool {
	return r.MadeFrom != nil && base != nil && base.ID == r.MadeFrom.BaseRecipeID && base.ID != r.ID &&
		base.OrganizationID == r.OrganizationID && base.IsActive && base.IsBase() && base.MadeFrom == nil
}
