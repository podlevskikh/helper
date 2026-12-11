package database

import (
	"os"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

// Задача 14: детские пакеты из запаса включены во всех домах (ответ специалиста 10.12.2026) — и у прежних домов,
// и по умолчанию у новых; флаг остаётся выключателем.
func TestKidStockOnStep(t *testing.T) {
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
	old := models.Organization{Name: "kid stock old"}
	DB.Create(&old)
	DB.Model(&old).Update("kid_stock_enabled", false)
	if err := DB.Transaction(kidStockOn); err != nil {
		t.Fatal(err)
	}
	on := func(id uint) bool {
		var o models.Organization // новая структура: заполненный id GORM добавил бы в условие
		DB.First(&o, id)
		return o.KidStockEnabled
	}
	if !on(old.ID) {
		t.Error("у прежнего дома детские пакеты не включились")
	}
	fresh := models.Organization{Name: "kid stock new"}
	DB.Create(&fresh)
	if !on(fresh.ID) {
		t.Error("у нового дома детские пакеты выключены")
	}
	// Выключатель на случай отката работает.
	DB.Model(&fresh).Update("kid_stock_enabled", false)
	if on(fresh.ID) {
		t.Error("флаг не выключается")
	}
	DB.Delete(&models.Organization{}, []uint{old.ID, fresh.ID})
}

// Пакеты до соли, положенные в морозилку по старому сроку рецепта (6 месяцев), — детские порции: «съесть до» не позже
// 3 месяцев со дня, когда положили. Солёные и уже съеденные не трогаем.
func TestKidStockOnClampsKidPacks(t *testing.T) {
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
	org := models.Organization{Name: "kid packs clamp"}
	DB.Create(&org)
	made := time.Date(2026, time.November, 1, 0, 0, 0, 0, time.UTC)
	late, short := made.AddDate(0, 6, 0), made.AddDate(0, 1, 0)
	rec := models.Recipe{OrganizationID: org.ID, Name: "Рагу"}
	if err := DB.Create(&rec).Error; err != nil {
		t.Fatal(err)
	}
	c := models.Cook{OrganizationID: org.ID, RecipeID: rec.ID, RecipeName: "Рагу", Date: made, Total: 8, State: models.CookCooked}
	if err := DB.Create(&c).Error; err != nil {
		t.Fatal(err)
	}
	pack := func(recipe uint, beforeSalt bool, state string, bb time.Time) uint {
		b := models.Batch{OrganizationID: org.ID, CookID: c.ID, RecipeID: recipe, Place: models.PlaceFreezer, State: state,
			BeforeSalt: beforeSalt, EatDate: made, BestBefore: &bb, Servings: 2}
		if err := DB.Create(&b).Error; err != nil {
			t.Fatal(err)
		}
		return b.ID
	}
	kid, kidShort := pack(rec.ID, true, models.BatchInStock, late), pack(rec.ID, true, models.BatchInStock, short)
	salted, eaten := pack(rec.ID, false, models.BatchInStock, late), pack(rec.ID, true, models.BatchEaten, late)
	// Покупной пакет «до соли» со сроком с упаковки (задача 15): миграция его не укорачивает.
	bought := pack(0, true, models.BatchInStock, late)
	if err := DB.Transaction(kidStockOn); err != nil {
		t.Fatal(err)
	}
	bb := func(id uint) string {
		var b models.Batch
		DB.First(&b, id)
		return b.BestBefore.Format("2006-01-02")
	}
	for id, want := range map[uint]string{kid: "2027-02-01", kidShort: "2026-12-01", salted: "2027-05-01", eaten: "2027-05-01", bought: "2027-05-01"} {
		if got := bb(id); got != want {
			t.Errorf("пакет %d: съесть до %s, ждём %s", id, got, want)
		}
	}
	DB.Unscoped().Where("organization_id = ?", org.ID).Delete(&models.Batch{})
	DB.Unscoped().Where("organization_id = ?", org.ID).Delete(&models.Cook{})
	DB.Delete(&org)
}
