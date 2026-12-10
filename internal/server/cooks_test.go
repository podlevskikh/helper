package server

import (
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

// Задача 03 автоплана: «на два раза» — готовка (models.Cook) и её часть (models.Batch). Поведение то же (TWICE-*),
// здесь — что готовка помнит: где и когда, сколько всего, отметку «приготовили»; прежние колонки batches для сервера
// прошлой версии следуют за ней.
func TestTwiceCooks(t *testing.T) {
	s := newTwice(t, "cooks")
	beef := s.recipe("Говядина", "Говядина — 200 г")
	chicken := s.recipe("Курица", "Курица — 150 г")
	mon := s.meal(0, "Ужин", beef, 2)
	wed := s.meal(2, "Ужин", chicken, 2)
	thu := s.meal(3, "Ужин", chicken, 2)
	s.set(mon.ID, beef, wed.ID)

	part := func(eat uint) (models.Batch, models.Cook) {
		t.Helper()
		var b models.Batch
		if err := s.db.Where("eat_task_id = ? AND state <> ?", eat, models.BatchCancelled).Order("id DESC").First(&b).Error; err != nil {
			t.Fatalf("часть для %d: %v", eat, err)
		}
		var c models.Cook
		if err := s.db.First(&c, b.CookID).Error; err != nil {
			t.Fatalf("готовка части %d: %v", b.ID, err)
		}
		return b, c
	}
	legacy := func(id uint) (task uint, day time.Time, cookedAt *time.Time) {
		t.Helper()
		row := s.db.Raw("SELECT cook_task_id, cook_date, cooked_at FROM batches WHERE id = ?", id).Row()
		if err := row.Scan(&task, &day, &cookedAt); err != nil {
			t.Fatal(err)
		}
		return
	}

	b, c := part(wed.ID)
	if c.TaskID != mon.ID || c.Date.Format("2006-01-02") != "2026-11-16" || c.RecipeID != beef || c.RecipeName != "Говядина" ||
		c.State != models.CookPlanned || c.Total != 8 || c.CookedAt != nil || c.CreatedByUserID == nil || *c.CreatedByUserID != s.o.UserID {
		t.Errorf("готовка: %+v", c)
	}
	if b.Label != "Говядина" || b.Servings != 4 || b.RecipeID != beef || b.State != models.BatchPlanned {
		t.Errorf("часть: %+v", b)
	}
	if task, day, _ := legacy(b.ID); task != mon.ID || day.Format("2006-01-02") != "2026-11-16" {
		t.Errorf("прежние колонки: %d %s", task, day)
	}

	// До готовки «всего» следует за порциями второй еды и своей.
	s.servings(wed.ID, 3)
	if b, c = part(wed.ID); b.Servings != 6 || c.Total != 10 {
		t.Errorf("порции среды: часть %d, всего %d", b.Servings, c.Total)
	}
	s.servings(mon.ID, 3)
	if _, c = part(wed.ID); c.Total != 12 {
		t.Errorf("порции понедельника: всего %d", c.Total)
	}

	// Отметили готовку — у готовки; сняли — снова задумана.
	s.complete(mon.ID, true)
	b, c = part(wed.ID)
	if c.State != models.CookCooked || c.CookedAt == nil || b.State != models.BatchCooked {
		t.Errorf("приготовили: готовка %+v, часть %s", c, b.State)
	}
	if _, _, at := legacy(b.ID); at == nil {
		t.Error("прежняя cooked_at не заполнена")
	}
	// После готовки «всего» не меняется.
	s.servings(wed.ID, 5)
	if _, c = part(wed.ID); c.Total != 12 {
		t.Errorf("всего после готовки: %d", c.Total)
	}
	s.complete(mon.ID, false)
	if b, c = part(wed.ID); c.State != models.CookPlanned || c.CookedAt != nil || b.State != models.BatchPlanned {
		t.Errorf("сняли отметку: готовка %+v, часть %s", c, b.State)
	}
	if _, _, at := legacy(b.ID); at != nil {
		t.Error("прежняя cooked_at осталась")
	}

	// Сменили день: прежняя готовка отменена, новая — на четверг.
	first := c.ID
	s.set(mon.ID, beef, thu.ID)
	var old models.Cook
	s.db.First(&old, first)
	if old.State != models.CookCancelled {
		t.Errorf("прежняя готовка: %s", old.State)
	}
	b, c = part(thu.ID)
	if c.ID == first || c.TaskID != mon.ID || c.State != models.CookPlanned {
		t.Errorf("новая готовка: %+v", c)
	}

	// Отменили часть — отменена и готовка.
	s.cancel(float64(b.ID))
	s.db.First(&c, c.ID)
	if c.State != models.CookCancelled {
		t.Errorf("отменили: готовка %s", c.State)
	}
}

// Задача 03: номер блюда части — номер блюда «Распорядка» во второй еде.
func TestTwiceCookPosition(t *testing.T) {
	e := newTwice(t, "cookpos")
	main := e.dishType(e.o, "Второе")
	side := e.dishType(e.o, "Гарнир")
	e.recipe2("Мясо", main)
	e.recipe2("Гарнир", side)
	dinner := map[string]any{"kind": "food", "title": "Ужин", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7},
		"start_date": "2026-11-16", "time_mode": "exact", "times": []string{"19:00"}, "assigned_to_user_id": e.h.UserID,
		"dishes": []map[string]any{{"dish_type_id": main, "servings": 2}, {"dish_type_id": side, "servings": 3}}}
	e.routine(e.o, dinner)
	task := func(date string) uint {
		t.Helper()
		e.dayTasks(e.o, date)
		var id uint
		e.db.Raw(`SELECT st.id FROM schedule_tasks st JOIN daily_schedules ds ON ds.id = st.schedule_id
			WHERE st.organization_id = ? AND ds.date = ? AND st.title = 'Ужин'`, e.o.Org, mustDay(date)).Scan(&id)
		return id
	}
	mon, wed := task("2026-11-16"), task("2026-11-18")
	var garnish uint
	e.db.Raw("SELECT recipe_id FROM task_dishes WHERE task_id = ? AND position = 2", mon).Scan(&garnish)
	e.set(mon, garnish, wed)
	var b models.Batch
	e.db.Where("eat_task_id = ? AND state = ?", wed, models.BatchPlanned).First(&b)
	if b.Position == nil || *b.Position != 2 {
		t.Errorf("номер блюда: %v", b.Position)
	}
}
