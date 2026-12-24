package database

import (
	"os"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/models"
)

// B1 «Кухни»: миграция повторяется без ошибок, у старых строк новые поля пустые, null и [] в базе различаются,
// LoadKitchen берёт вакууматор из правил, только пока в посуде ответа нет.
func TestKitchenColumns(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("REQUIRE_DB") == "1" {
			t.Fatal("TEST_DATABASE_URL не задан, а REQUIRE_DB=1")
		}
		t.Skip("TEST_DATABASE_URL не задан")
	}
	for range 2 {
		if err := Initialize(url); err != nil {
			t.Fatal(err)
		}
	}
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var index string
	ok(DB.Raw("SELECT indexdef FROM pg_indexes WHERE indexname = 'idx_batches_base_task'").Scan(&index).Error)
	if !strings.Contains(index, "(base_task_id)") || !strings.Contains(index, "WHERE (base_task_id IS NOT NULL)") {
		t.Errorf("index: %q", index)
	}

	org := models.Organization{Name: "kitchen"}
	ok(DB.Create(&org).Error)
	defer func() {
		DB.Where("organization_id = ?", org.ID).Delete(&models.Recipe{})
		DB.Where("organization_id = ?", org.ID).Delete(&models.KitchenRules{})
		DB.Where("organization_id = ?", org.ID).Delete(&models.KitchenEquipment{})
		DB.Delete(&org)
	}()

	batch, err := kitchen.ParseBatch([]byte(`{"kind":"base","default":12,"vessels":[{"code":"pot","l_per_serving":0.45}]}`))
	ok(err)
	from := &kitchen.MadeFrom{BaseRecipeID: 1, Servings: 2, Replaces: []string{"Beef"}, Steps: "s", Needs: kitchen.Needs{}}
	read := func(id uint) (r models.Recipe) {
		t.Helper()
		ok(DB.First(&r, id).Error)
		return r
	}
	old := models.Recipe{OrganizationID: org.ID, Name: "old"}
	plain := models.Recipe{OrganizationID: org.ID, Name: "plain", Needs: kitchen.Needs{}}
	full := models.Recipe{OrganizationID: org.ID, Name: "full", Needs: kitchen.Needs{{"oven"}}, Batch: batch, MadeFrom: from}
	for _, r := range []*models.Recipe{&old, &plain, &full} {
		ok(DB.Create(r).Error)
	}
	var nulls int64
	ok(DB.Model(&models.Recipe{}).Where("id = ? AND needs IS NULL AND batch IS NULL AND made_from IS NULL", old.ID).Count(&nulls).Error)
	if r := read(old.ID); nulls != 1 || r.Needs != nil || r.Batch != nil || r.MadeFrom != nil {
		t.Errorf("not checked must stay NULL: %+v", r)
	}
	if r := read(plain.ID); r.Needs == nil || len(r.Needs) != 0 {
		t.Errorf("nothing special must stay an empty list: %#v", r.Needs)
	}
	r := read(full.ID)
	if len(r.Needs) != 1 || r.Batch == nil || *r.Batch.Vessels[0].LPerServing != 450 || r.MadeFrom == nil || r.MadeFrom.Needs == nil {
		t.Errorf("full recipe: %+v", r)
	}
	r.Needs, r.Batch, r.MadeFrom = nil, nil, nil // Save всех колонок снимает значения
	ok(DB.Save(&r).Error)
	if r = read(full.ID); r.Needs != nil || r.Batch != nil || r.MadeFrom != nil {
		t.Errorf("cleared recipe: %+v", r)
	}

	if k := models.LoadKitchen(DB, org.ID); k.Filled || k.HasVacuum() || k.Has(kitchen.Pot) != kitchen.Unknown {
		t.Errorf("no row: %+v", k)
	}
	ok(DB.Create(&models.KitchenRules{OrganizationID: org.ID, Rules: `{"vacuum":true}`}).Error)
	if k := models.LoadKitchen(DB, org.ID); k.Filled || !k.HasVacuum() {
		t.Errorf("vacuum from the rules: %+v", k)
	}
	data, err := kitchen.Equipment{}.Apply([]byte(`{"pots":0,"items":["scale"]}`))
	ok(err)
	now := time.Now()
	row := models.KitchenEquipment{OrganizationID: org.ID, Data: data, FilledAt: &now}
	ok(DB.Create(&row).Error)
	k := models.LoadKitchen(DB, org.ID)
	if !k.Filled || !k.HasVacuum() || k.Has(kitchen.Pot) != kitchen.No || k.Has(kitchen.WaffleMaker) != kitchen.No ||
		k.Has(kitchen.Oven) != kitchen.Unknown || k.Has(kitchen.Whisk) != kitchen.Unknown {
		t.Errorf("saved: %+v", k)
	}
	row.Data, err = data.Apply([]byte(`{"vacuum_sealer":false}`))
	ok(err)
	ok(DB.Save(&row).Error)
	if models.LoadKitchen(DB, org.ID).HasVacuum() {
		t.Error("the answer in the equipment outranks the rules")
	}
	ok(DB.Model(&models.KitchenRules{}).Where("organization_id = ?", org.ID).Update("rules", `{"vacuum":false}`).Error)
	row.Data.VacuumSealer = nil
	ok(DB.Save(&row).Error)
	if k := models.LoadKitchen(DB, org.ID); k.Has(kitchen.VacuumSealer) != kitchen.Unknown {
		t.Error("«no» in the rules means unknown")
	}
}
