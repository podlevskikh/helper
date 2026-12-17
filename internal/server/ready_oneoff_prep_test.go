package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

// PL-B51..B53 (NEW-07): разовая готовка впрок — задача типа prep; без флага нельзя; вторую в тот же день нельзя.
func TestReadyOneOffPrep(t *testing.T) {
	s := newTwice(t, "roneprep")
	body := map[string]any{"date": "2026-11-20", "time": "10:00", "task_type": "prep", "duration_min": 90}
	if r := s.api(s.o, "POST", "/custom-tasks", body); r["_code"] != 400 || r["code"] != "bad_task_type" {
		t.Errorf("без флага: %v", r)
	}
	s.prepLink()
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true})
	week := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	plan := models.WeekPlan{OrganizationID: s.o.Org, Week: week, State: models.PlanApproved, BuiltAt: time.Now()}
	if err := s.db.Create(&plan).Error; err != nil {
		t.Fatal(err)
	}
	r := s.api(s.o, "POST", "/custom-tasks", body)
	if r["_code"] != 201 || r["task_type"] != "prep" || r["duration"] != 90.0 || r["title"] != "Готовка впрок" {
		t.Fatalf("разовая: %v", r)
	}
	if r := s.api(s.o, "POST", "/custom-tasks", body); r["_code"] != 409 || r["code"] != "prep_exists" {
		t.Errorf("вторая в тот же день: %v", r)
	}
	var n int64
	s.db.Model(&models.ScheduleTask{}).Where("organization_id = ? AND task_type = ? AND routine_id IS NULL", s.o.Org, "prep").Count(&n)
	if n != 1 {
		t.Errorf("задач: %d", n)
	}
	// Утверждённый план недели: «нужно пересобрать» с кодом prep_changed (PL-B53).
	var got models.WeekPlan
	s.db.First(&got, plan.ID)
	if !got.NeedsRebuild || !strings.Contains(got.Rebuild, `"prep_changed"`) || !strings.Contains(got.Rebuild, "2026-11-20") {
		t.Errorf("пересборка: %v %s", got.NeedsRebuild, got.Rebuild)
	}
	// День готовки впрок виден задачей дня (её карточка — как у постоянной).
	id := uint(r["id"].(float64))
	if v := s.must("GET", fmt.Sprintf("/tasks/%d/prep", id), nil); v["_code"] != 200 {
		t.Errorf("prep view: %v", v)
	}
	// Разовую можно удалить, как свою задачу (PL-B54).
	if v := s.api(s.o, "DELETE", fmt.Sprintf("/custom-tasks/%d", id), nil); v["_code"] != 200 {
		t.Errorf("удаление: %v", v)
	}
}
