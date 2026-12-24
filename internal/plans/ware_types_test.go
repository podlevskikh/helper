package plans

import (
	"bytes"
	"context"
	"log"
	"os"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"podlevskikh/awesomeProject/internal/database"
	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/models"
)

// «Появился новый рецепт» (03-тесты 4.5, строка 8): сверка читает из базы и посуду рецепта, и данные о партии. Вафли без
// вафельницы и соус-основа на пустое место не зовут. Без тега gorm поле Needs не разбирал: ошибка
// в логе на каждую сверку, а вафли считались блюдом, которое можно приготовить.
func TestActiveRecipeTypesReadsWareAndBatch(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("REQUIRE_DB") == "1" {
			t.Fatal("TEST_DATABASE_URL не задан, а REQUIRE_DB=1")
		}
		t.Skip("TEST_DATABASE_URL не задан")
	}
	if err := database.Initialize(url); err != nil {
		t.Fatal(err)
	}
	db := database.DB
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	org := models.Organization{Name: "ware types"}
	ok(db.Create(&org).Error)
	data, err := kitchen.Equipment{}.Apply([]byte(`{"items": ["meat_grinder"]}`))
	ok(err)
	now := time.Now()
	ok(db.Create(&models.KitchenEquipment{OrganizationID: org.ID, Data: data, FilledAt: &now}).Error)
	batch, err := kitchen.ParseBatch([]byte(`{"kind":"base","default":12}`))
	ok(err)
	dish := models.DishType{OrganizationID: org.ID, Name: "Обед"}
	ok(db.Create(&dish).Error)
	recs := []models.Recipe{
		{Name: "Вафли", Needs: kitchen.Needs{{kitchen.WaffleMaker}}},
		{Name: "Соус", Batch: batch},
		{Name: "Котлеты", Needs: kitchen.Needs{{kitchen.MeatGrinder}}},
		{Name: "Суп"},
	}
	for i := range recs {
		recs[i].OrganizationID, recs[i].DishTypeID, recs[i].IsActive = org.ID, &dish.ID, true
		ok(db.Create(&recs[i]).Error)
	}
	var out bytes.Buffer
	quiet := db.Session(&gorm.Session{Context: context.Background(),
		Logger: logger.New(log.New(&out, "", 0), logger.Config{LogLevel: logger.Error})})
	got := activeRecipeTypes(quiet, org.ID)
	if out.Len() > 0 {
		t.Errorf("gorm: %s", out.String())
	}
	for i, noWare := range []bool{true, true, false, false} {
		if r, has := got[recs[i].ID]; !has || r.noWare != noWare || r.dishType != dish.ID {
			t.Errorf("%s: %+v, есть %v; ждали noWare=%v", recs[i].Name, r, has, noWare)
		}
	}
	if anyOfTypes(map[uint]activeRecipe{recs[0].ID: got[recs[0].ID], recs[1].ID: got[recs[1].ID]}, []uint{dish.ID}, false) {
		t.Error("вафли и соус зовут на пустое место")
	}
}
