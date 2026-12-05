package server

import (
	"fmt"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

func (e *env) category(o acct, name string) float64 {
	w := e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/task-categories", o.Org), token: o.Token, org: o.Org, body: map[string]any{"name": name}})
	e.expect("категория "+name, w, 201)
	return e.json(w)["id"].(float64)
}

func categoryName(task map[string]any) string {
	c, _ := task["task_category"].(map[string]any)
	s, _ := c["name"].(string)
	return s
}

// RT-31: свою категорию удалили — её регулярная задача остаётся в днях (собранных и новых), правится и ставится
// в системную категорию вида. Раньше новые дни собирались без неё: база не принимала ссылку на удалённую категорию.
func TestRoutineSurvivesCategoryDeletion(t *testing.T) {
	e := newEnv(t, 1000)
	hm := rtSetup(e, "rtcat")
	other := rtSetup(e, "rtcat-other")
	withNow(t, "2026-11-16T06:00:00Z") // понедельник
	car, garden := e.category(hm.o, "Машина"), e.category(hm.o, "Сад")
	body := map[string]any{"kind": "other", "title": "Помыть машину", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6},
		"time_mode": "any", "assigned_to_user_id": hm.h.UserID, "task_category_id": car}
	id := e.routine(hm.o, body)
	e.routine(hm.o, map[string]any{"kind": "other", "title": "Полить сад", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6},
		"time_mode": "any", "assigned_to_user_id": hm.h.UserID, "task_category_id": garden})
	if got := categoryName(findTask(e.dayTasks(hm.h, "2026-11-17"), "Помыть машину")); got != "Машина" {
		t.Fatalf("категория во вторник: %q", got)
	}
	// Старое повторение с той же категорией (после миграции такие строки остаются) удалению не мешает.
	carID := uint(car)
	old := models.RecurringTask{OrganizationID: hm.o.Org, Title: "Старое", Weekdays: "1", StartDate: time.Now(), TaskCategoryID: &carID}
	if err := e.db.Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/orgs/%d/task-categories/%.0f", hm.o.Org, car)
	e.expect("чужой дом", e.do(req{method: "DELETE", path: fmt.Sprintf("/orgs/%d/task-categories/%.0f", other.o.Org, car), token: other.o.Token, org: other.o.Org}), 404)
	e.expect("удалить категорию", e.do(req{method: "DELETE", path: path, token: hm.o.Token, org: hm.o.Org}), 204)

	if findTask(e.dayTasks(hm.h, "2026-11-17"), "Помыть машину") == nil {
		t.Errorf("собранный день: задача пропала")
	}
	// Пауза и возврат собирают дни заново.
	for _, on := range []bool{false, true} {
		e.expect("пауза", e.do(req{method: "PATCH", path: fmt.Sprintf("/admin/api/routines/%.0f/active", id), token: hm.o.Token, org: hm.o.Org,
			body: map[string]any{"active": on}}), 200)
	}
	if got := categoryName(findTask(e.dayTasks(hm.h, "2026-11-18"), "Помыть машину")); got != "Другое" {
		t.Errorf("новый день: категория %q, ждали «Другое»", got)
	}
	if got := categoryName(findTask(e.dayTasks(hm.h, "2026-11-18"), "Полить сад")); got != "Сад" {
		t.Errorf("задача другой категории: %q", got)
	}
	var r models.Routine
	e.db.First(&r, uint(id))
	if r.TaskCategoryID != nil {
		t.Errorf("у регулярной задачи осталась удалённая категория %d", *r.TaskCategoryID)
	}
	delete(body, "task_category_id")
	e.expect("правка", e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/routines/%.0f", id), token: hm.o.Token, org: hm.o.Org, body: body}), 200)
}

// RT-31: ссылка на удалённую или чужую категорию уже в базе (или категорию удалил прежний сервер во время выкатки) —
// день всё равно собирается.
func TestRoutineWithOrphanCategoryIsPlaced(t *testing.T) {
	e := newEnv(t, 1000)
	hm, other := rtSetup(e, "rtorph"), rtSetup(e, "rtorph-other")
	withNow(t, "2026-11-16T06:00:00Z")
	foreign := uint(e.category(other.o, "Чужая"))
	for i, cat := range []uint{2000000000, foreign} {
		title := fmt.Sprintf("Дело %d", i)
		id := e.routine(hm.o, map[string]any{"kind": "clean", "title": title, "active": false, "repeat_kind": "weekdays",
			"weekdays": []int{1, 2, 3, 4, 5, 6}, "time_mode": "any", "assigned_to_user_id": hm.h.UserID})
		if err := e.db.Model(&models.Routine{}).Where("id = ?", uint(id)).Update("task_category_id", cat).Error; err != nil {
			t.Fatal(err)
		}
		e.expect("вернуть с паузы", e.do(req{method: "PATCH", path: fmt.Sprintf("/admin/api/routines/%.0f/active", id), token: hm.o.Token, org: hm.o.Org,
			body: map[string]any{"active": true}}), 200)
		if got := categoryName(findTask(e.dayTasks(hm.h, "2026-11-17"), title)); got != "Уборка" {
			t.Errorf("%s: категория %q, ждали «Уборка»", title, got)
		}
	}
}

// RT-70: регулярная задача про питомцев — в категории «Питомцы» с лапой, а не в «Другом» (была похожа на разовую).
// Категория заводится в доме один раз, при первой такой задаче; другие виды — как раньше.
func TestRoutinePetCategory(t *testing.T) {
	e := newEnv(t, 1000)
	hm := rtSetup(e, "rtpet")
	withNow(t, "2026-11-16T06:00:00Z") // понедельник
	var n int64
	e.db.Model(&models.TaskCategory{}).Where("organization_id = ? AND system_key = ?", hm.o.Org, models.PetCategoryKey).Count(&n)
	if n != 0 {
		t.Fatalf("дом без питомцев уже с категорией «Питомцы»")
	}
	for _, title := range []string{"Убрать лоток", "Сменить воду"} {
		e.routine(hm.o, map[string]any{"kind": "pet", "title": title, "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6},
			"time_mode": "any", "assigned_to_user_id": hm.h.UserID})
	}
	e.routine(hm.o, map[string]any{"kind": "other", "title": "Полить цветы", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6},
		"time_mode": "any", "assigned_to_user_id": hm.h.UserID})
	tasks := e.dayTasks(hm.h, "2026-11-17")
	for _, title := range []string{"Убрать лоток", "Сменить воду"} {
		task := findTask(tasks, title)
		c, _ := task["task_category"].(map[string]any)
		if categoryName(task) != "Питомцы" || c["icon"] != "paw" || c["system_key"] != models.PetCategoryKey {
			t.Errorf("%s: категория %v", title, c)
		}
	}
	if got := categoryName(findTask(tasks, "Полить цветы")); got != "Другое" {
		t.Errorf("«Полить цветы»: %q, ждали «Другое»", got)
	}
	e.db.Model(&models.TaskCategory{}).Where("organization_id = ? AND system_key = ?", hm.o.Org, models.PetCategoryKey).Count(&n)
	if n != 1 {
		t.Errorf("категорий «Питомцы»: %d", n)
	}
	path := fmt.Sprintf("/orgs/%d/task-categories/%d", hm.o.Org, *models.EnsurePetCategory(e.db, hm.o.Org))
	e.expect("системную не удалить", e.do(req{method: "DELETE", path: path, token: hm.o.Token, org: hm.o.Org}), 403)
}
