package database

import (
	"fmt"
	"os"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

// Задача 03: каждая партия «на два раза» становится готовкой и частью без потерь; триггеры держат прежние колонки
// batches для сервера прошлой версии, а его записи доходят до готовок.
func TestCooksStep(t *testing.T) {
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
	org := models.Organization{Name: "cooks step"}
	DB.Create(&org)
	mon := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	wed := mon.AddDate(0, 0, 2)
	day := func(d time.Time) uint {
		s := models.DailySchedule{OrganizationID: org.ID, Date: d}
		DB.Create(&s)
		return s.ID
	}
	monID, wedID := day(mon), day(wed)
	meal := func(sched uint, title string, servings models.Halves) uint {
		m := models.ScheduleTask{OrganizationID: org.ID, ScheduleID: sched, TaskType: "meal", Title: title, Servings: servings}
		DB.Create(&m)
		return m.ID
	}
	cookMeal, eatMeal, plainMeal := meal(monID, "Обед", 6), meal(wedID, "Ужин", 0), meal(monID, "Ужин", 0)
	recipe := models.Recipe{OrganizationID: org.ID, Name: "Плов"}
	DB.Create(&recipe)
	// Свои порции блюда в еде готовки: 3 (половинки), а не 6 у еды.
	DB.Create(&models.TaskDish{TaskID: cookMeal, Position: 1, RecipeID: &recipe.ID, Servings: 3})
	user := models.User{Email: fmt.Sprintf("cooks-step-%d@example.com", time.Now().UnixNano()), Name: "Таня"}
	DB.Create(&user)

	// База до обновления: триггеров нет, партии старого вида без готовок.
	exec("DROP TRIGGER IF EXISTS batches_cooks_sync ON batches")
	exec("DROP TRIGGER IF EXISTS batches_cooks_gone ON batches")
	exec("DELETE FROM schema_migrations WHERE id = '2026-12-cooks'")
	cookedAt := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	legacy := func(cookTask uint, state string, at *time.Time, answered bool) uint {
		t.Helper()
		var id uint
		if err := DB.Raw(`INSERT INTO batches (organization_id, recipe_id, cook_task_id, cook_date, eat_task_id, eat_date, servings_half,
			place, state, cooked_at, answered, created_by_user_id, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, 4, 'freezer', ?, ?, ?, ?, now(), now()) RETURNING id`,
			org.ID, recipe.ID, cookTask, mon, eatMeal, wed, state, at, answered, user.ID).Scan(&id).Error; err != nil {
			t.Fatal(err)
		}
		return id
	}
	planned := legacy(cookMeal, models.BatchPlanned, nil, false)
	cooked := legacy(cookMeal, models.BatchCooked, &cookedAt, true)
	eaten := legacy(plainMeal, models.BatchDone, nil, false)
	cancelled := legacy(999999, models.BatchCancelled, nil, false) // еду готовки давно удалили
	// Сверка старого сервера вернула съеденную в «лежит» без отметки готовки (еда готовки отмечена).
	lying := legacy(cookMeal, models.BatchCooked, nil, false)
	// Вторую часть поставили на место блюда «Распорядка» номер 2.
	DB.Create(&models.TaskDish{TaskID: eatMeal, Position: 2, RecipeID: &recipe.ID, BatchID: &planned})

	if err := DB.Transaction(cooksStep); err != nil {
		t.Fatal(err)
	}

	part := func(id uint) (models.Batch, models.Cook) {
		t.Helper()
		var b models.Batch
		if err := DB.First(&b, id).Error; err != nil {
			t.Fatal(err)
		}
		var c models.Cook
		if err := DB.First(&c, b.CookID).Error; err != nil {
			t.Fatalf("партия %d без готовки: %v", id, err)
		}
		return b, c
	}
	b, c := part(planned)
	if c.OrganizationID != org.ID || c.RecipeID != recipe.ID || c.RecipeName != "Плов" || c.TaskID != cookMeal || !c.Date.Equal(mon) ||
		c.State != models.CookPlanned || c.CookedAt != nil || c.Answered || c.CreatedByUserID == nil || *c.CreatedByUserID != user.ID {
		t.Errorf("задуманная: готовка %+v", c)
	}
	if c.Total != 3+4 {
		t.Errorf("всего: %d, want 7 (свои 3 + отложено 4)", c.Total)
	}
	if b.Label != "Плов" || b.Position == nil || *b.Position != 2 || b.EatTaskID != eatMeal || b.Servings != 4 || b.State != models.BatchPlanned {
		t.Errorf("задуманная: часть %+v", b)
	}
	if _, c := part(cooked); c.State != models.CookCooked || c.CookedAt == nil || !c.CookedAt.Equal(cookedAt) || !c.Answered {
		t.Errorf("приготовленная: готовка %+v", c)
	}
	if b, c := part(eaten); c.State != models.CookPlanned || c.Total != models.DefaultMealServings+4 || b.State != models.BatchDone || b.Position != nil {
		t.Errorf("съеденная без отметки: готовка %+v, часть %+v", c, b)
	}
	if _, c := part(cancelled); c.State != models.CookCancelled || c.TaskID != 999999 {
		t.Errorf("отменённая: готовка %+v", c)
	}
	if _, c := part(lying); c.State != models.CookCooked || c.CookedAt != nil {
		t.Errorf("лежит без отметки: готовка %+v", c)
	}
	exec("UPDATE batches SET state = 'planned' WHERE id = ?", lying) // старый сервер: готовку отметили по ошибке
	if _, c := part(lying); c.State != models.CookPlanned {
		t.Errorf("снова задумана старым сервером: готовка %s", c.State)
	}
	exec("UPDATE batches SET state = 'cooked' WHERE id = ?", lying)
	if _, c := part(lying); c.State != models.CookCooked {
		t.Errorf("снова лежит старым сервером: готовка %s", c.State)
	}

	// Сервер прошлой версии после обновления: его вставка заводит готовку, отметка «приготовили» и отмена доходят до неё.
	old := legacy(cookMeal, models.BatchPlanned, nil, false)
	b, c = part(old)
	oldCook := c.ID
	if c.State != models.CookPlanned || c.TaskID != cookMeal || c.Total != 7 || b.Label != "Плов" {
		t.Errorf("вставка старого сервера: готовка %+v, часть %+v", c, b)
	}
	exec("UPDATE batches SET state = 'cooked', cooked_at = ?, answered = true WHERE id = ?", cookedAt, old)
	if _, c = part(old); c.State != models.CookCooked || c.CookedAt == nil || !c.Answered {
		t.Errorf("отметка старого сервера: готовка %+v", c)
	}
	exec("UPDATE batches SET state = 'planned', cooked_at = NULL, answered = false WHERE id = ?", old)
	if _, c = part(old); c.State != models.CookPlanned || c.CookedAt != nil || c.Answered {
		t.Errorf("снятая отметка старого сервера: готовка %+v", c)
	}
	exec("UPDATE batches SET created_by_user_id = NULL WHERE id = ?", old) // forgetAuthor старого сервера
	if _, c = part(old); c.CreatedByUserID != nil {
		t.Errorf("автор после удаления аккаунта старым сервером: %v", *c.CreatedByUserID)
	}
	exec("UPDATE batches SET state = 'cancelled' WHERE id = ?", old)
	if _, c = part(old); c.State != models.CookCancelled {
		t.Errorf("отмена старого сервера: готовка %+v", c)
	}

	// Сервер этой версии: часть с готовкой — прежние колонки из готовки; правка готовки переписывает их.
	nc := models.Cook{OrganizationID: org.ID, RecipeID: recipe.ID, RecipeName: "Плов", TaskID: plainMeal, Date: mon, Total: 8,
		State: models.CookPlanned}
	DB.Create(&nc)
	np := models.Batch{OrganizationID: org.ID, CookID: nc.ID, RecipeID: recipe.ID, Label: "Плов", EatTaskID: eatMeal, EatDate: wed,
		Servings: 4, Place: models.PlaceFreezer, State: models.BatchPlanned}
	if err := DB.Create(&np).Error; err != nil {
		t.Fatal(err)
	}
	other := models.Organization{Name: "cooks step other"}
	DB.Create(&other)
	if err := DB.Create(&models.Batch{OrganizationID: other.ID, CookID: nc.ID, RecipeID: recipe.ID, EatTaskID: eatMeal, EatDate: wed,
		Place: models.PlaceFreezer, State: models.BatchPlanned}).Error; err == nil {
		t.Error("часть чужого дома прицепилась к готовке")
	}
	type legacyCols struct {
		CookTaskID uint
		CookDate   time.Time
		CookedAt   *time.Time
		Answered   bool
	}
	cols := func(id uint) (l legacyCols) {
		t.Helper()
		if err := DB.Raw("SELECT cook_task_id, cook_date, cooked_at, answered FROM batches WHERE id = ?", id).Scan(&l).Error; err != nil {
			t.Fatal(err)
		}
		return
	}
	if l := cols(np.ID); l.CookTaskID != plainMeal || !l.CookDate.Equal(mon) || l.CookedAt != nil || l.Answered {
		t.Errorf("прежние колонки новой части: %+v", l)
	}
	DB.Model(&models.Cook{}).Where("id = ?", nc.ID).Updates(map[string]any{"state": models.CookCooked, "cooked_at": cookedAt, "answered": true})
	if l := cols(np.ID); l.CookedAt == nil || !l.CookedAt.Equal(cookedAt) || !l.Answered {
		t.Errorf("прежние колонки после готовки: %+v", l)
	}
	// Правка части сервером этой версии готовку не трогает.
	DB.Model(&models.Batch{}).Where("id = ?", np.ID).Updates(map[string]any{"state": models.BatchCooked})
	if _, c = part(np.ID); c.State != models.CookCooked || c.CookedAt == nil {
		t.Errorf("готовка после правки части: %+v", c)
	}

	// Старый сервер удаляет партии (рецепт, дом): готовки без частей уходят.
	exec("DELETE FROM batches WHERE id IN ?", []uint{old, np.ID})
	var n int64
	DB.Model(&models.Cook{}).Where("id IN ?", []uint{oldCook, nc.ID}).Count(&n)
	if n != 0 {
		t.Errorf("после удаления партий осталось готовок: %d", n)
	}
	DB.Model(&models.Batch{}).Where("organization_id = ? AND cook_id IS NULL", org.ID).Count(&n)
	if n != 0 {
		t.Errorf("частей без готовки: %d", n)
	}
}
