package database

import (
	"os"
	"testing"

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
