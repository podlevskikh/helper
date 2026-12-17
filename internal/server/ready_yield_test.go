package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// cookOfTask — готовка рецепта в еде.
func (s *twice) cookOfTask(task, recipe uint) uint {
	s.t.Helper()
	var c models.Cook
	if err := s.db.Where("task_id = ? AND recipe_id = ? AND state <> ?", task, recipe, models.CookCancelled).Order("id DESC").First(&c).Error; err != nil {
		s.t.Fatalf("нет готовки: %v", err)
	}
	return c.ID
}

// PL-B15..B20 (CR-08): «Вышло меньше / больше» у любой готовки.
func TestReadyYield(t *testing.T) {
	s := newTwice(t, "ryield")
	soup := s.keeps(s.recipe("Суп", "Овощи — 100 г"), 3, 3, true)
	rice := s.keeps(s.recipe("Рис", "Рис — 80 г"), 3, 0, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	mon := s.meal(0, "Ужин", soup, 2)
	tue := s.meal(1, "Обед", chicken, 2)
	wed := s.meal(2, "Ужин", chicken, 2)
	s.db.Model(&models.ScheduleTask{}).Where("id IN ?", []uint{mon.ID, tue.ID, wed.ID}).Update("assigned_to_user_id", s.h.UserID)
	s.set(mon.ID, soup, wed.ID)
	cook := s.cookOfTask(mon.ID, soup)
	path := fmt.Sprintf("/cooks/%d/yield", cook)
	if r := s.api(s.o, "GET", path, nil); r["_code"] != 404 || r["code"] != "prep_link_off" {
		t.Errorf("без пачки: %v", r)
	}
	s.prepLink()
	v := s.must("GET", path, nil)
	opts := objs(v["options"])
	if v["planned"] != 4.0 || v["more"] != true || v["preselected"] != "tomorrow" || len(opts) != 3 ||
		opts[0]["task_id"] != float64(tue.ID) || opts[1]["kind"] != "freezer" || opts[2]["kind"] != "discard" {
		t.Fatalf("шторка: %v", v)
	}
	// Больше на 2: «Съесть завтра» — обед вт (так решает ведущая; помощница — PL-B82).
	r := s.api(s.o, "POST", path, map[string]any{"servings": 6})
	if r["_code"] != 200 || r["extra"] != 2.0 || r["extra_to"] != "tomorrow" || r["yield"] != 6.0 || r["total"] != 6.0 {
		t.Fatalf("вышло больше: %v", r)
	}
	if m, _ := r["extra_meal"].(map[string]any); m["task_id"] != float64(tue.ID) || m["replaces"] != nil {
		t.Errorf("куда: %v", r["extra_meal"])
	}
	s.wantDishes("обед вт: типа блюда нет — суп добавился", tue.ID, "Курица, Суп")
	if b := s.batch(tue.ID); b == nil || b["eat_servings"] != 2.0 || b["state"] != "cooked" {
		t.Errorf("лишние в обед вт: %v", b)
	}
	if n := s.notes(); n != "ready_more;" {
		t.Errorf("строка: %q", n)
	}
	if r := s.api(s.o, "POST", path, map[string]any{"servings": 7}); r["code"] != "answered" {
		t.Errorf("второй раз другое число: %v", r)
	}
	if r := s.api(s.o, "POST", path, map[string]any{"servings": 6}); r["_code"] != 200 {
		t.Errorf("повтор: %v", r)
	}

	// Меньше: снимаем с последней еды, без замены.
	thu := s.meal(3, "Ужин", chicken, 2)
	tue2 := s.meal(1, "Ужин", soup, 2)
	s.set(tue2.ID, soup, thu.ID)
	less := s.cookOfTask(tue2.ID, soup)
	withNow(t, "2026-11-17T07:00:00Z")
	if r := s.must("POST", fmt.Sprintf("/cooks/%d/yield", less), map[string]any{"servings": 3}); r["state"] != "partial" {
		t.Errorf("вышло меньше: %v", r)
	}
	if b := s.batch(thu.ID); b == nil || b["eat_servings"] != 1.0 {
		t.Errorf("ужин чт получил меньше: %v", b)
	}
	s.wantDishes("ужин чт — суп остался", thu.ID, "Суп")

	// «К столу»: больше нет, лишнее — в метрику выброшенного.
	ricy := s.meal(0, "Обед", rice, 2) // сегодня (вт)
	rc := s.cookOfTask2(ricy.ID, rice)
	if v := s.must("GET", fmt.Sprintf("/cooks/%d/yield", rc), nil); v["more"] != false || len(objs(v["options"])) != 0 {
		t.Errorf("рис — без «больше»: %v", v)
	}
	if r := s.must("POST", fmt.Sprintf("/cooks/%d/yield", rc), map[string]any{"servings": 3}); r["extra_to"] != "none" {
		t.Errorf("рис больше: %v", r)
	}
	var n int64
	s.db.Model(&models.AppEvent{}).Where("organization_id = ? AND name = ? AND props LIKE ?", s.o.Org, "ready_discarded", "%more_discard%").Count(&n)
	if n != 1 {
		t.Errorf("ready_discarded more_discard: %d", n)
	}
}

// cookOfTask2 — готовка «на один раз» (её заводит только отметка): заводим как приложение — без частей.
func (s *twice) cookOfTask2(task, recipe uint) uint {
	s.t.Helper()
	var day models.DailySchedule
	var tk models.ScheduleTask
	s.db.First(&tk, task)
	s.db.First(&day, tk.ScheduleID)
	c := models.Cook{OrganizationID: s.o.Org, RecipeID: recipe, RecipeName: "x", TaskID: task, Date: day.Date, Total: 4, State: models.CookPlanned}
	s.db.Create(&c)
	return c.ID
}

// PL-B21 (CR-08): «Поправить рецепт» — включён по умолчанию, когда то же расхождение второй раз подряд.
func TestReadyYieldFixRecipe(t *testing.T) {
	s := newTwice(t, "rfix")
	s.prepLink()
	soup := s.keeps(s.recipe("Суп", "Овощи — 100 г"), 3, 3, true)
	s.db.Model(&models.Recipe{}).Where("id = ?", soup).Update("servings", 4)
	a, b := s.meal(0, "Ужин", soup, 4), s.meal(1, "Ужин", soup, 4)
	ca, cb := s.cookOfTask2(a.ID, soup), s.cookOfTask2(b.ID, soup)
	s.db.Model(&models.Cook{}).Where("id IN ?", []uint{ca, cb}).Update("total_half", 8)
	if r := s.must("POST", fmt.Sprintf("/cooks/%d/yield", ca), map[string]any{"servings": 3, "extra_to": "discard"}); r["recipe_fixed"] != false {
		t.Errorf("первый раз — без правки: %v", r)
	}
	withNow(t, "2026-11-17T07:00:00Z")
	v := s.must("GET", fmt.Sprintf("/cooks/%d/yield", cb), nil)
	if last, _ := v["last"].(map[string]any); last["planned"] != 4.0 || last["actual"] != 3.0 {
		t.Fatalf("прошлое расхождение: %v", v)
	}
	r := s.must("POST", fmt.Sprintf("/cooks/%d/yield", cb), map[string]any{"servings": 3})
	if r["recipe_fixed"] != true || r["recipe_servings"] != 3.0 {
		t.Errorf("второй раз подряд — правка: %v", r)
	}
}
