package database

import (
	"os"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

// SVC-06 (PL-05): стандартные названия распорядка готовки впрок и его задач → «Готовка впрок» на том же языке; своё
// название и распорядки других видов не трогаем; повторный запуск ничего не меняет.
func TestPrepTitlesMigration(t *testing.T) {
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
	org := models.Organization{Name: "prep title test"}
	DB.Create(&org)
	uk := "uk"
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	mk := func(kind, title string, lang *string) models.Routine {
		r := models.Routine{OrganizationID: org.ID, Kind: kind, Title: title, Lang: lang, RepeatKind: models.RepeatWeekdays,
			Weekdays: "7", StartDate: day, AnchorDate: day, AssignedToUserID: 1, CreatedBy: 1}
		if err := DB.Create(&r).Error; err != nil {
			t.Fatal(err)
		}
		return r
	}
	ru := mk(models.RoutinePrep, "День заготовки", nil)
	ukr := mk(models.RoutinePrep, "День заготовки", &uk)
	own := mk(models.RoutinePrep, "Варим супы на неделю", nil)
	food := mk(models.RoutineFood, "Заготовка", nil)
	sched := models.DailySchedule{OrganizationID: org.ID, Date: day}
	if err := DB.Create(&sched).Error; err != nil {
		t.Fatal(err)
	}
	task := models.ScheduleTask{OrganizationID: org.ID, ScheduleID: sched.ID, TaskType: models.TaskPrep, Title: "День заготовки", RoutineID: &ru.ID}
	oneOff := models.ScheduleTask{OrganizationID: org.ID, ScheduleID: sched.ID, TaskType: models.TaskPrep, Title: "Prep day"}
	for _, x := range []*models.ScheduleTask{&task, &oneOff} {
		if err := DB.Create(x).Error; err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := prepTitles(DB); err != nil {
			t.Fatal(err)
		}
	}
	want := map[uint]string{ru.ID: "Готовка впрок", ukr.ID: "Готування наперед", own.ID: "Варим супы на неделю", food.ID: "Заготовка"}
	for id, title := range want {
		var r models.Routine
		DB.First(&r, id)
		if r.Title != title {
			t.Errorf("распорядок %d: %q, ждали %q", id, r.Title, title)
		}
	}
	for id, title := range map[uint]string{task.ID: "Готовка впрок", oneOff.ID: "Cooking ahead"} {
		var x models.ScheduleTask
		DB.First(&x, id)
		if x.Title != title {
			t.Errorf("задача %d: %q, ждали %q", id, x.Title, title)
		}
	}
}
