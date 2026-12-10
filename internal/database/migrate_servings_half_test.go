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
	// (Initialize уже прошёл и contract — колонки servings возвращаем, в конце снова снимаем.)
	for _, tb := range servingsHalfTables {
		exec("ALTER TABLE " + tb + " ADD COLUMN IF NOT EXISTS servings bigint")
	}
	defer func() {
		if err := DB.Transaction(servingsContractStep); err != nil {
			t.Fatal(err)
		}
	}()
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
	if raw != `[{"weekdays":[6,7],"times":[],"servings_half":[2]}]` {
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

// Contract задачи 01: после шага нет триггера servings_half_sync, его функции и колонок servings; «другие дни» — только
// servings_half (и записанные сервером до половинок); вставка партии сервером прошлой версии (cooks_from_batch) работает.
func TestServingsContractStep(t *testing.T) {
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
	count := func(q string, args ...any) int64 {
		t.Helper()
		var n int64
		if err := DB.Raw(q, args...).Scan(&n).Error; err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	// Как на проде до шага: колонки servings и триггер есть (expand выкатки 16).
	for _, tb := range servingsHalfTables {
		exec("ALTER TABLE " + tb + " ADD COLUMN IF NOT EXISTS servings bigint")
	}
	if err := DB.Transaction(servingsHalfStep); err != nil {
		t.Fatal(err)
	}
	org := models.Organization{Name: "servings contract"}
	DB.Create(&org)
	day := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	old := models.Routine{OrganizationID: org.ID, Kind: models.RoutineFood, Title: "Завтрак", RepeatKind: models.RepeatWeekdays,
		StartDate: day, AnchorDate: day, AssignedToUserID: 1, CreatedBy: 1}
	both := old
	DB.Create(&old)
	DB.Create(&both)
	exec(`UPDATE routines SET day_groups = '[{"weekdays":[6,7],"times":["10:00"],"servings":[1]}]' WHERE id = ?`, old.ID)
	exec(`UPDATE routines SET day_groups = '[{"weekdays":[6],"times":[],"servings":[3],"servings_half":[5]}]' WHERE id = ?`, both.ID)

	if err := DB.Transaction(servingsContractStep); err != nil {
		t.Fatal(err)
	}
	if n := count(`SELECT count(*) FROM information_schema.columns WHERE table_name IN ? AND column_name = 'servings'`, servingsHalfTables); n != 0 {
		t.Errorf("колонки servings остались: %d", n)
	}
	if n := count(`SELECT count(*) FROM pg_trigger WHERE tgname = 'servings_half_sync'`); n != 0 {
		t.Errorf("триггеры остались: %d", n)
	}
	if n := count(`SELECT count(*) FROM pg_proc WHERE proname = 'servings_half_sync'`); n != 0 {
		t.Error("функция осталась")
	}
	raw := func(id uint) string {
		var s string
		DB.Raw("SELECT day_groups FROM routines WHERE id = ?", id).Scan(&s)
		return s
	}
	if got := raw(old.ID); got != `[{"weekdays":[6,7],"times":["10:00"],"servings_half":[2]}]` {
		t.Errorf("«другие дни» сервера до половинок: %s", got)
	}
	if got := raw(both.ID); got != `[{"weekdays":[6],"times":[],"servings_half":[5]}]` {
		t.Errorf("«другие дни» с обоими полями: %s", got)
	}
	// Повтор шага безвреден.
	if err := DB.Transaction(servingsContractStep); err != nil {
		t.Fatal(err)
	}

	// Сервер прошлой версии вставляет партию без готовки: триггер заводит готовку без колонки servings.
	sched := models.DailySchedule{OrganizationID: org.ID, Date: day}
	DB.Create(&sched)
	cook := models.ScheduleTask{OrganizationID: org.ID, ScheduleID: sched.ID, TaskType: "meal", Title: "Обед", Servings: 4}
	eat := models.ScheduleTask{OrganizationID: org.ID, ScheduleID: sched.ID, TaskType: "meal", Title: "Ужин"}
	DB.Create(&cook)
	DB.Create(&eat)
	rec := models.Recipe{OrganizationID: org.ID, Name: "Суп", FamilyMember: "all", Servings: 1}
	DB.Create(&rec)
	var id uint
	if err := DB.Raw(`INSERT INTO batches (organization_id, recipe_id, cook_task_id, cook_date, eat_task_id, eat_date, servings_half, place, state,
		created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, 2, 'fridge', 'planned', now(), now()) RETURNING id`,
		org.ID, rec.ID, cook.ID, day, eat.ID, day.AddDate(0, 0, 1)).Scan(&id).Error; err != nil {
		t.Fatalf("вставка сервера прошлой версии: %v", err)
	}
	var c models.Cook
	if err := DB.Raw("SELECT c.* FROM cooks c JOIN batches b ON b.cook_id = c.id WHERE b.id = ?", id).Scan(&c).Error; err != nil || c.ID == 0 {
		t.Fatalf("готовка: %v", err)
	}
	if c.Total != 6 || c.TaskID != cook.ID {
		t.Errorf("готовка сервера прошлой версии: %+v", c)
	}
}
