package database

import (
	"os"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

// Перенос «Сейчас готовим» в «убранные» (recipe-cleanup): выключенные — убраны руками, в доме с оценкой 1–2 —
// убраны оценкой, у оценённых — время оценки; повторный запуск ничего не меняет.
func TestRemovedRecipesMigration(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("REQUIRE_DB") == "1" {
			t.Fatal("TEST_DATABASE_URL не задан, а REQUIRE_DB=1")
		}
		t.Skip("TEST_DATABASE_URL не задан")
	}
	if err := Initialize(url); err != nil {
		t.Fatal(err)
	}
	org := models.Organization{Name: "removed recipes test"}
	DB.Create(&org)
	mk := func(name string, active bool, rating float64) uint {
		r := models.Recipe{OrganizationID: org.ID, Name: name, Rating: rating}
		if err := DB.Create(&r).Error; err != nil {
			t.Fatal(err)
		}
		DB.Model(&r).UpdateColumns(map[string]any{"is_active": active, "removed_at": nil, "removed_reason": "", "rated_at": nil})
		return r.ID
	}
	off, low, mid, top, plain := mk("Выключенный", false, 4), mk("Плохо", true, 2), mk("Средне", true, 3), mk("Отлично", true, 5), mk("Без оценки", true, 0)
	for i := 0; i < 2; i++ {
		if err := removedRecipes(DB); err != nil {
			t.Fatal(err)
		}
	}
	get := func(id uint) models.Recipe {
		var r models.Recipe
		DB.First(&r, id)
		return r
	}
	if r := get(off); r.IsActive || r.RemovedReason != "manual" || r.RemovedAt == nil || r.Rating != 4 || r.RatedAt == nil {
		t.Errorf("выключенный: %+v", r)
	}
	if r := get(low); r.IsActive || r.RemovedReason != "rating" || r.RemovedAt == nil || r.RatedAt == nil {
		t.Errorf("оценка 2: %+v", r)
	}
	for _, id := range []uint{mid, top} {
		if r := get(id); !r.IsActive || r.RemovedAt != nil || r.RatedAt == nil || r.RatedAt.Sub(r.UpdatedAt).Abs() > time.Second {
			t.Errorf("оценённый в доме: %+v", r)
		}
	}
	if r := get(plain); !r.IsActive || r.RemovedAt != nil || r.RatedAt != nil {
		t.Errorf("без оценки: %+v", r)
	}
	var n int64
	DB.Model(&models.RecipeChange{}).Where("organization_id = ? AND reason = ? AND old_recipe_id = ?", org.ID, "recipe_removed", low).Count(&n)
	if n == 0 {
		t.Error("перенос не подписан в журнале рецептов")
	}
}
