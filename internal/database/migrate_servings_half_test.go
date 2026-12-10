package database

import (
	"os"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

// WP-01, WP-03: миграция ×2 без потерь (0 остаётся «по умолчанию»), «другие дни» получают servings_half;
// триггер держит прежнюю колонку servings для сервера прошлой версии, и его записи не затирают ½.
func TestServingsHalfStep(t *testing.T) {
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
	exec := func(q string, args ...any) {
		t.Helper()
		if err := DB.Exec(q, args...).Error; err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	scan := func(q string, args ...any) (servings, half *int) {
		t.Helper()
		row := DB.Raw(q, args...).Row()
		if err := row.Scan(&servings, &half); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return
	}
	org := models.Organization{Name: "servings half"}
	DB.Create(&org)
	sched := models.DailySchedule{OrganizationID: org.ID, Date: time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)}
	DB.Create(&sched)
	lunch := models.ScheduleTask{OrganizationID: org.ID, ScheduleID: sched.ID, TaskType: "meal", Title: "Обед"}
	usual := models.ScheduleTask{OrganizationID: org.ID, ScheduleID: sched.ID, TaskType: "meal", Title: "Ужин"}
	DB.Create(&lunch)
	DB.Create(&usual)
	r := models.Routine{OrganizationID: org.ID, Kind: models.RoutineFood, Title: "Завтрак", RepeatKind: models.RepeatWeekdays,
		StartDate: sched.Date, AnchorDate: sched.Date, AssignedToUserID: 1, CreatedBy: 1}
	DB.Create(&r)
	dish := models.RoutineDish{RoutineID: r.ID, Position: 1, DishTypeID: 1, Servings: 4}
	DB.Create(&dish)

	// База до обновления: прежних колонок servings хватает, servings_half пусты, «другие дни» без servings_half.
	exec("DROP TRIGGER IF EXISTS servings_half_sync ON schedule_tasks")
	exec("DROP TRIGGER IF EXISTS servings_half_sync ON routine_dishes")
	exec("UPDATE schedule_tasks SET servings = 3, servings_half = NULL WHERE id = ?", lunch.ID)
	exec("UPDATE schedule_tasks SET servings = 0, servings_half = NULL WHERE id = ?", usual.ID)
	exec("UPDATE routine_dishes SET servings = 2, servings_half = NULL WHERE id = ?", dish.ID)
	exec(`UPDATE routines SET day_groups = '[{"weekdays":[6,7],"times":[],"servings":[1]}]' WHERE id = ?`, r.ID)

	if err := DB.Transaction(servingsHalfStep); err != nil {
		t.Fatal(err)
	}
	if s, h := scan("SELECT servings, servings_half FROM schedule_tasks WHERE id = ?", lunch.ID); *s != 3 || *h != 6 {
		t.Errorf("обед: servings %d, servings_half %d; want 3, 6", *s, *h)
	}
	if _, h := scan("SELECT servings, servings_half FROM schedule_tasks WHERE id = ?", usual.ID); *h != 0 {
		t.Errorf("«по умолчанию» осталось 0: %d", *h)
	}
	if _, h := scan("SELECT servings, servings_half FROM routine_dishes WHERE id = ?", dish.ID); *h != 4 {
		t.Errorf("блюдо распорядка: servings_half %d, want 4", *h)
	}
	var got models.Routine
	DB.First(&got, r.ID)
	if len(got.DayGroups) != 1 || len(got.DayGroups[0].Servings) != 1 || got.DayGroups[0].Servings[0] != 2 {
		t.Errorf("«другие дни»: %+v", got.DayGroups)
	}
	var raw string
	DB.Raw("SELECT day_groups FROM routines WHERE id = ?", r.ID).Scan(&raw)
	if raw != `[{"weekdays":[6,7],"times":[],"servings":[1],"servings_half":[2]}]` {
		t.Errorf("«другие дни» в базе: %s", raw)
	}
	// Повтор шага ничего не удваивает.
	if err := DB.Transaction(servingsHalfStep); err != nil {
		t.Fatal(err)
	}
	if _, h := scan("SELECT servings, servings_half FROM schedule_tasks WHERE id = ?", lunch.ID); *h != 6 {
		t.Errorf("повтор шага: servings_half %d", *h)
	}

	// Новый сервер пишет половинки — прежняя колонка вверх до целого.
	DB.Model(&models.ScheduleTask{}).Where("id = ?", lunch.ID).Update("servings_half", 5)
	if s, _ := scan("SELECT servings, servings_half FROM schedule_tasks WHERE id = ?", lunch.ID); *s != 3 {
		t.Errorf("2½ для старого сервера: %d, want 3", *s)
	}
	// Сервер прошлой версии сохраняет то, что прочитал (3), — ½ остаётся; меняет число — половинки следом.
	exec("UPDATE schedule_tasks SET servings = 3, title = 'Обед!' WHERE id = ?", lunch.ID)
	if _, h := scan("SELECT servings, servings_half FROM schedule_tasks WHERE id = ?", lunch.ID); *h != 5 {
		t.Errorf("старый сервер затёр ½: %d", *h)
	}
	exec("UPDATE schedule_tasks SET servings = 4 WHERE id = ?", lunch.ID)
	if _, h := scan("SELECT servings, servings_half FROM schedule_tasks WHERE id = ?", lunch.ID); *h != 8 {
		t.Errorf("старый сервер поставил 4: servings_half %d", *h)
	}
	// Вставка сервера прошлой версии (без servings_half) и нового (без servings, у которой NOT NULL).
	var oldID, newID uint
	DB.Raw("INSERT INTO task_dishes (task_id, position, servings) VALUES (?, 1, 2) RETURNING id", lunch.ID).Scan(&oldID)
	if _, h := scan("SELECT servings, servings_half FROM task_dishes WHERE id = ?", oldID); *h != 4 {
		t.Errorf("вставка старого сервера: servings_half %d", *h)
	}
	td := models.TaskDish{TaskID: lunch.ID, Position: 2, Servings: 1}
	if err := DB.Create(&td).Error; err != nil {
		t.Fatal(err)
	}
	newID = td.ID
	if s, _ := scan("SELECT servings, servings_half FROM task_dishes WHERE id = ?", newID); *s != 1 {
		t.Errorf("½ для старого сервера: %d, want 1", *s)
	}
	smd := models.ShoppingMenuDish{OrganizationID: org.ID, Date: "2026-03-02", Meal: "Обед", RecipeID: 1, Recipe: "Суп", Servings: 5}
	if err := DB.Create(&smd).Error; err != nil {
		t.Fatalf("покупки: новая строка с NOT NULL servings: %v", err)
	}
}
