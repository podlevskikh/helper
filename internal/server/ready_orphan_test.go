package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// typed — тип блюда рецептам (П-2: готовое встаёт на место блюда того же типа).
func (s *twice) typed(name string, ids ...uint) {
	s.t.Helper()
	dt := models.DishType{OrganizationID: s.o.Org, Name: name}
	if err := s.db.Create(&dt).Error; err != nil {
		s.t.Fatal(err)
	}
	s.db.Model(&models.Recipe{}).Where("id IN ?", ids).Update("dish_type_id", dt.ID)
}

// swapAs — замена блюда; orphan — клиент умеет 409 orphan_ready.
func (s *twice) swapAs(orphan bool, id, from, to uint, extra map[string]any) map[string]any {
	s.t.Helper()
	body := map[string]any{"from_recipe_id": from, "to_recipe_id": to}
	for k, v := range extra {
		body[k] = v
	}
	h := map[string]string{}
	if orphan {
		h["X-App-Features"] = "confirm_orphan"
	}
	w := s.do(req{method: "POST", path: fmt.Sprintf("/admin/api/tasks/%d/swap", id), token: s.o.Token, org: s.o.Org, body: body, headers: h})
	m := s.json(w)
	if m == nil {
		m = map[string]any{}
	}
	m["_code"] = w.Code
	return m
}

// PL-B30, B31 (CR-05): замена приготовленной части — порция встаёт на место того же типа; «Вернуть» — всё назад.
func TestReadyReplaceFits(t *testing.T) {
	s := newTwice(t, "rorph1")
	s.prepLink()
	soup := s.keeps(s.recipe("Суп", "Овощи — 100 г"), 3, 3, true)
	borsch := s.recipe("Борщ", "Свёкла — 100 г")
	chicken := s.recipe("Курица", "Курица — 150 г")
	fish := s.recipe("Рыба", "Рыба — 100 г")
	s.typed("Суп", soup, borsch)
	mon := s.meal(0, "Обед", soup, 2)
	wed := s.meal(2, "Ужин", borsch, 2)
	thu := s.meal(3, "Ужин", borsch, 2)
	s.db.Model(&models.Recipe{}).Where("id = ?", chicken).Update("name", "Курица")
	s.set(mon.ID, soup, wed.ID)
	// Часть встала вместо борща (так её ставит план недели): борща в ужине нет, он — прежнее блюдо части.
	s.db.Exec("DELETE FROM meal_recipes WHERE schedule_task_id = ? AND recipe_id = ?", wed.ID, borsch)
	s.db.Model(&models.Batch{}).Where("eat_task_id = ? AND recipe_id = ?", wed.ID, soup).Updates(map[string]any{"prev_recipe_id": borsch, "eat_added": false})
	s.wantDishes("ужин ср с супом", wed.ID, "Суп")
	withNow(t, "2026-11-16T12:00:00Z") // суп сварили (П-4)
	if r := s.swapAs(true, wed.ID, soup, fish, nil); r["_code"] != 200 {
		t.Fatalf("замена: %v", r)
	}
	s.wantDishes("ужин ср", wed.ID, "Рыба")
	s.wantDishes("ужин чт — суп вместо борща", thu.ID, "Суп")
	if n := s.notes(); n != "ready_moved;" {
		t.Errorf("строки: %q", n)
	}
	note := objs(s.must("GET", "/stock", nil)["notes"])[0]
	if p, _ := note["params"].(map[string]any); p["to_meal"] != "Ужин" || p["from_date"] != "2026-11-18" || p["instead_of"] != "Борщ" {
		t.Errorf("строка: %v", note)
	}
	// «Вернуть»: суп снова в ужине ср, в чт — борщ, строки нет.
	s.must("POST", fmt.Sprintf("/tasks/%d/swap/undo", wed.ID), map[string]any{"recipe_id": fish})
	s.wantDishes("ужин ср снова суп", wed.ID, "Суп")
	s.wantDishes("ужин чт снова", thu.ID, "Борщ")
	if n := s.notes(); n != "" {
		t.Errorf("строки после «Вернуть»: %q", n)
	}
}

// PL-B32..B34 (CR-05): места нет — новый клиент получает 409 с вариантами, старый — порцию в холодильнике.
func TestReadyReplaceNoPlace(t *testing.T) {
	s := newTwice(t, "rorph2")
	s.prepLink()
	soup := s.keeps(s.recipe("Суп", "Овощи — 100 г"), 3, 3, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	fish := s.recipe("Рыба", "Рыба — 100 г")
	s.typed("Суп", soup)
	mon := s.meal(0, "Обед", soup, 2)
	tue := s.meal(1, "Обед", fish, 2)
	s.meal(2, "Обед", fish, 2)
	wed := s.meal(2, "Ужин", chicken, 2)
	s.set(mon.ID, soup, wed.ID)
	withNow(t, "2026-11-16T12:00:00Z")
	r := s.swapAs(true, wed.ID, soup, chicken, nil)
	o, _ := r["orphan"].(map[string]any)
	if r["_code"] != 409 || r["code"] != "orphan_ready" || o == nil {
		t.Fatalf("409: %v", r)
	}
	kinds := ""
	for _, x := range objs(o["options"]) {
		kinds += fmt.Sprint(x["kind"], " ")
	}
	if kinds != "tomorrow day_after freezer discard " || objs(o["options"])[0]["task_id"] != float64(tue.ID) {
		t.Errorf("варианты: %s %v", kinds, o)
	}
	s.wantDishes("ничего не поменяли", wed.ID, "Суп")
	if r := s.swapAs(true, wed.ID, soup, chicken, map[string]any{"orphan_choice": "freezer"}); r["_code"] != 200 {
		t.Fatalf("в морозилку: %v", r)
	}
	if st := s.stock(); len(st) != 1 || st[0]["place"] != "freezer" || st[0]["servings"] != 2.0 {
		t.Errorf("запас: %v", st)
	}
	var n int64
	s.db.Model(&models.AppEvent{}).Where("organization_id = ? AND name = ? AND props LIKE ?", s.o.Org, "ready_orphan_choice", "%freezer%").Count(&n)
	if n != 1 {
		t.Errorf("ready_orphan_choice: %d", n)
	}
}

// PL-B35 (CR-05): старый клиент — без 409: порция в холодильнике без еды, админу строка.
func TestReadyReplaceOldClient(t *testing.T) {
	s := newTwice(t, "rorph3")
	s.prepLink()
	soup := s.keeps(s.recipe("Суп", "Овощи — 100 г"), 3, 3, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	s.typed("Суп", soup)
	mon := s.meal(0, "Обед", soup, 2)
	wed := s.meal(2, "Ужин", chicken, 2)
	s.set(mon.ID, soup, wed.ID)
	withNow(t, "2026-11-16T12:00:00Z")
	if r := s.swapAs(false, wed.ID, soup, chicken, nil); r["_code"] != 200 {
		t.Fatalf("старый клиент: %v", r)
	}
	if st := s.stock(); len(st) != 1 || st[0]["place"] != "fridge" {
		t.Errorf("запас: %v", st)
	}
	if n := s.notes(); n != "ready_orphan;" {
		t.Errorf("строки: %q", n)
	}
}
