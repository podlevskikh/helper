package database

import (
	"os"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

// RT-70: задачи регулярных про питомцев, собранные до выкатки в «Другом», переходят в «Питомцы»; выбранная руками
// категория и задачи других видов остаются; повторный запуск ничего не меняет.
func TestPetCategoryMigration(t *testing.T) {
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
	org := models.Organization{Name: "pet category test"}
	DB.Create(&org)
	EnsureDefaultCategories(DB, org.ID)
	var other models.TaskCategory
	DB.Where("organization_id = ? AND system_key = 'custom'", org.ID).First(&other)
	garden := models.TaskCategory{OrganizationID: org.ID, Name: "Сад"}
	DB.Create(&garden)

	day := time.Date(2030, 2, 4, 0, 0, 0, 0, time.UTC)
	s := models.DailySchedule{OrganizationID: org.ID, Date: day}
	if err := DB.Create(&s).Error; err != nil {
		t.Fatal(err)
	}
	routine := func(kind string, cat *uint) uint {
		r := models.Routine{OrganizationID: org.ID, Kind: kind, Title: kind, Active: true, RepeatKind: models.RepeatWeekdays,
			Weekdays: "1", StartDate: day, AnchorDate: day, TaskCategoryID: cat, CreatedBy: 1}
		if err := DB.Create(&r).Error; err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	task := func(rid uint, cat *uint) uint {
		x := models.ScheduleTask{OrganizationID: org.ID, ScheduleID: s.ID, TaskType: "custom", Title: "t", RoutineID: &rid, TaskCategoryID: cat}
		if err := DB.Create(&x).Error; err != nil {
			t.Fatal(err)
		}
		return x.ID
	}
	pet := routine(models.RoutinePet, nil)
	moved, bare := task(pet, &other.ID), task(pet, nil)
	byHand := task(pet, &garden.ID)                                // этой задаче категорию выбрали руками
	own := task(routine(models.RoutinePet, &garden.ID), &other.ID) // у регулярной своя категория — не наша забота
	plain := task(routine(models.RoutineOther, nil), &other.ID)

	for range 2 {
		if err := DB.Transaction(petCategory); err != nil {
			t.Fatal(err)
		}
	}
	// Дом, где «Другое» переименовали в «Питомцы»: чужую системную категорию не забираем, задачи на месте.
	renamed := models.Organization{Name: "pet category renamed"}
	DB.Create(&renamed)
	EnsureDefaultCategories(DB, renamed.ID)
	DB.Model(&models.TaskCategory{}).Where("organization_id = ? AND system_key = 'custom'", renamed.ID).Update("name", "Питомцы")
	if models.EnsurePetCategory(DB, renamed.ID) != nil {
		t.Errorf("переименованное «Другое» стало «Питомцами»")
	}
	var keys int64
	DB.Model(&models.TaskCategory{}).Where("organization_id = ? AND system_key = 'custom'", renamed.ID).Count(&keys)
	if keys != 1 {
		t.Errorf("у дома пропало «Другое»")
	}

	var cats []models.TaskCategory
	DB.Where("organization_id = ? AND system_key = ?", org.ID, models.PetCategoryKey).Find(&cats)
	if len(cats) != 1 || cats[0].Icon != "paw" || !cats[0].IsDefault {
		t.Fatalf("категория «Питомцы»: %+v", cats)
	}
	want := map[uint]uint{moved: cats[0].ID, bare: cats[0].ID, byHand: garden.ID, own: other.ID, plain: other.ID}
	for id, cat := range want {
		var x models.ScheduleTask
		DB.First(&x, id)
		if x.TaskCategoryID == nil || *x.TaskCategoryID != cat {
			t.Errorf("задача %d: категория %v, ждали %d", id, x.TaskCategoryID, cat)
		}
	}
}
