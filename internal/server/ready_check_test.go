package server

import (
	"encoding/json"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/scheduler"
)

// NEW-02, PL-W03: ночная проверка готового в доме с флагом — раз в день, по причине: холодильник без еды с окном,
// кончившимся вчера; заготовки без еды дольше 4 недель. Дом без флага не проверяется.
func TestReadyCheckNightly(t *testing.T) {
	s := newTwice(t, "readycheck")
	other := s.owner("readycheck-off")
	defer features.SetPrepLinkHomes(s.o.Org)()
	withNow(t, "2026-11-17T03:30:00Z") // вт 05:30 в Никосии: проверяем пн 16.11
	day := func(d string) *time.Time { t, _ := time.Parse(time.DateOnly, d); return &t }
	rec := s.recipe("Суп", "Картофель — 2 шт")
	add := func(org uint, place string, halves models.Halves, bb *time.Time, created string) {
		at, _ := time.Parse(time.DateOnly, created)
		c := models.Cook{OrganizationID: org, RecipeID: rec, Date: at, Total: halves, State: models.CookCooked}
		if err := s.db.Create(&c).Error; err != nil {
			t.Fatal(err)
		}
		b := models.Batch{OrganizationID: org, CookID: c.ID, RecipeID: rec, EatDate: at, Servings: halves, Place: place,
			State: models.BatchInStock, BestBefore: bb, CreatedAt: at}
		if err := s.db.Create(&b).Error; err != nil {
			t.Fatal(err)
		}
	}
	add(s.o.Org, models.PlaceFridge, 4, day("2026-11-16"), "2026-11-14")   // окно кончилось вчера: 2 порции
	add(s.o.Org, models.PlaceFridge, 2, day("2026-11-17"), "2026-11-15")   // ещё сегодня можно
	add(s.o.Org, models.PlaceFreezer, 2, day("2027-02-01"), "2026-10-01")  // 6 недель: залежалось
	add(s.o.Org, models.PlaceFreezer, 2, day("2027-02-01"), "2026-11-01")  // 2 недели: нет
	add(other.Org, models.PlaceFridge, 4, day("2026-11-16"), "2026-11-14") // дом без флага
	sched := scheduler.NewScheduler(s.db)
	sched.RunReadyCheck()
	sched.RunReadyCheck() // второй обход в тот же день — ничего
	var rows []models.AppEvent
	s.db.Where("name = ? AND organization_id IN ?", "ready_discarded", []uint{s.o.Org, other.Org}).Order("id").Find(&rows)
	got := map[string]map[string]any{}
	for _, r := range rows {
		if r.OrganizationID == nil || *r.OrganizationID != s.o.Org {
			t.Fatalf("event of a home without the flag: %+v", r)
		}
		var p map[string]any
		_ = json.Unmarshal([]byte(r.Props), &p)
		if got[p["reason"].(string)] != nil {
			t.Fatalf("reason %v twice", p["reason"])
		}
		got[p["reason"].(string)] = p
	}
	if p := got["fridge_window"]; p == nil || p["servings"] != 2.0 || p["packs"] != 1.0 {
		t.Errorf("fridge_window: %v", p)
	}
	if p := got["freezer_stale"]; p == nil || p["servings"] != 1.0 || p["packs"] != 1.0 {
		t.Errorf("freezer_stale: %v", p)
	}
}
