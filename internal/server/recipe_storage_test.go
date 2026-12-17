package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipestore"
	"podlevskikh/awesomeProject/internal/recipeterms"
)

// TestRecipeStorageTerms — ST-01…ST-04 (PRD сроков хранения, 4.1): пустые сроки рецепта подбираются по справочнику
// («примерно»), правка человека делает их ручными, и справочник их больше не трогает; разовый шаг дополняет старые.
func TestRecipeStorageTerms(t *testing.T) {
	e := newEnv(t, 1510)
	o := e.owner("storage")
	recipe := func(id float64) models.Recipe {
		var r models.Recipe
		e.db.First(&r, uint(id))
		return r
	}
	create := func(body map[string]any) float64 {
		w := e.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org, body: body})
		e.expect("создать "+fmt.Sprint(body["name"]), w, 201)
		return e.json(w)["id"].(float64)
	}

	// ST-01: новый рецепт без сроков — по справочнику, с вакуумом; источник клиент не задаёт.
	id := create(map[string]any{"name": "Котлеты куриные", "servings": 2, "storage_source": "manual"})
	r := recipe(id)
	if r.StorageSource != recipestore.StorageEstimated || r.FridgeDays == nil || *r.FridgeDays != 4 || !r.FreezerOK ||
		*r.FreezerMonths != 2 || r.FreezerMonthsVacuum == nil || *r.FreezerMonthsVacuum != 4 {
		t.Fatalf("котлеты по справочнику: %+v", r)
	}
	// Суп — без вакуумного срока; десерт справочник не знает — сроки пустые, без пометки.
	if s := recipe(create(map[string]any{"name": "Борщ", "servings": 4})); s.FreezerMonthsVacuum != nil || *s.FreezerMonths != 3 ||
		s.StorageSource != recipestore.StorageEstimated {
		t.Fatalf("борщ: %+v", s)
	}
	if d := recipe(create(map[string]any{"name": "Тирамису", "servings": 4})); d.FridgeDays != nil || d.FreezerOK || d.StorageSource != "" {
		t.Fatalf("тирамису: %+v", d)
	}

	// ST-02: правка без сроков их не трогает; поправили срок — ручные.
	path := fmt.Sprintf("/admin/api/recipes/%.0f", id)
	e.expect("переименовать", e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org,
		body: map[string]any{"name": "Котлеты", "servings": 2, "is_active": true, "fridge_days": 4, "freezer_ok": true,
			"freezer_months": 2, "freezer_months_vacuum": 4}}), 200)
	if r := recipe(id); r.StorageSource != recipestore.StorageEstimated {
		t.Fatalf("правка без сроков сделала их ручными: %+v", r)
	}
	e.expect("поправить срок", e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org,
		body: map[string]any{"name": "Котлеты", "servings": 2, "is_active": true, "fridge_days": 3, "freezer_months_vacuum": 5}}), 200)
	r = recipe(id)
	if r.StorageSource != recipestore.StorageManual || *r.FridgeDays != 3 || *r.FreezerMonthsVacuum != 5 || *r.FreezerMonths != 2 {
		t.Fatalf("поправленный срок: %+v", r)
	}
	// ANL-30: правка сроков пишет recipe_storage_edited с прежним источником; правка без сроков — ничего.
	var marks []models.AppEvent
	e.db.Where("name = 'recipe_storage_edited' AND organization_id = ?", o.Org).Find(&marks)
	if len(marks) != 1 || !strings.Contains(marks[0].Props, `"was":"estimated"`) || marks[0].Role != "owner" {
		t.Fatalf("recipe_storage_edited: %+v", marks)
	}
	// ST-03: ручное справочник не дополняет, даже стёртое.
	e.expect("стереть холодильник", e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org,
		body: map[string]any{"name": "Котлеты", "servings": 2, "is_active": true, "fridge_days": 0}}), 200)
	e.expect("ещё правка", e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org,
		body: map[string]any{"name": "Котлеты на пару", "servings": 2, "is_active": true}}), 200)
	if r := recipe(id); r.FridgeDays != nil || r.StorageSource != recipestore.StorageManual {
		t.Fatalf("справочник вернул стёртый срок: %+v", r)
	}
	// Вакуум без морозилки нельзя; «нельзя морозить» убирает оба срока.
	e.expect("вакуум без морозилки", e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org,
		body: map[string]any{"name": "Котлеты", "freezer_ok": false, "freezer_months_vacuum": 3}}), 400)
	e.expect("не морозить", e.do(req{method: "PUT", path: path, token: o.Token, org: o.Org,
		body: map[string]any{"name": "Котлеты", "servings": 2, "is_active": true, "freezer_ok": false}}), 200)
	if r := recipe(id); r.FreezerOK || r.FreezerMonths != nil || r.FreezerMonthsVacuum != nil {
		t.Fatalf("«не морозить» оставило сроки: %+v", r)
	}

	// ST-04: разовый шаг — старые рецепты без источника получают пустые сроки; заданные людьми остаются.
	three := 3
	old := []models.Recipe{
		{OrganizationID: o.Org, Name: "Гречка отварная", Servings: 2},
		{OrganizationID: o.Org, Name: "Тефтели", Servings: 2, FridgeDays: &three},
		{OrganizationID: o.Org, Name: "Блины", Servings: 2},
	}
	// До 10.12 «Можно заморозить» снять было нельзя: false у старых — значение по умолчанию, справочник его дополняет.
	// Рецепт, правленный позже, мог получить «не морозить» от человека: морозилку не включаем, сроки — ручные.
	before := recipeterms.FreezerToggleSince.Add(-24 * time.Hour)
	old = append(old, models.Recipe{OrganizationID: o.Org, Name: "Гречка с грибами", Servings: 2})
	for i := range old {
		if err := e.db.Create(&old[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	e.db.Model(&models.Recipe{}).Where("id IN ?", []uint{old[0].ID, old[1].ID, old[2].ID}).UpdateColumn("updated_at", before)
	if err := recipeterms.Fill(e.db); err != nil {
		t.Fatal(err)
	}
	if g := recipe(float64(old[0].ID)); *g.FridgeDays != 3 || *g.FreezerMonths != 2 || g.StorageSource != recipestore.StorageEstimated {
		t.Fatalf("гречка: %+v", g)
	}
	if m := recipe(float64(old[1].ID)); *m.FridgeDays != 3 || *m.FreezerMonths != 2 || *m.FreezerMonthsVacuum != 4 {
		t.Fatalf("тефтели: человеческий срок холодильника должен остаться, морозилка — дополниться: %+v", m)
	}
	if b := recipe(float64(old[2].ID)); b.FridgeDays != nil || b.StorageSource != "" {
		t.Fatalf("блины справочник не знает: %+v", b)
	}
	if r := recipe(id); r.StorageSource != recipestore.StorageManual || r.FridgeDays != nil {
		t.Fatalf("разовый шаг тронул ручные сроки: %+v", r)
	}
	// Находка сессии релиза 18.12: «не морозить», которое мог поставить человек, шаг не превращает в «можно».
	if k := recipe(float64(old[3].ID)); k.FreezerOK || k.FreezerMonths != nil || k.StorageSource != recipestore.StorageManual || k.FridgeDays == nil {
		t.Fatalf("правленный после 10.12 рецепт: морозилка выключена, срок холодильника подобран, сроки ручные: %+v", k)
	}
}
