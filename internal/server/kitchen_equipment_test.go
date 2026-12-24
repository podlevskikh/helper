package server

import (
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"

	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/models"
)

// «Посуда и техника» (docs/заготовки/разработка-24-12, кейсы KIT-01, KIT-03, KIT-05, KIT-11, PB-29).

const kitchenPath = "/kitchen-equipment"

func (s *twice) putKitchen(eq map[string]any) map[string]any {
	s.t.Helper()
	return s.must("PUT", kitchenPath, map[string]any{"equipment": eq})
}

// kitchenIs — GET посуды: поля состояния и вещей («oven=true»), остальное не смотрим.
func (s *twice) kitchenIs(name string, a acct, want map[string]any) {
	s.t.Helper()
	m := s.api(a, "GET", kitchenPath, nil)
	eq, _ := m["equipment"].(map[string]any)
	for k, v := range want {
		got, ok := m[k]
		if !ok {
			got, ok = eq[k]
		}
		if !ok || asJSON(got) != asJSON(v) {
			s.t.Errorf("%s: %s = %s, ждали %s", name, k, asJSON(got), asJSON(v))
		}
	}
}

func asJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestKitchenEquipment(t *testing.T) {
	s := newTwice(t, "kiteq")
	s.kitchenIs("пустой дом", s.o, map[string]any{"filled": false, "asked_later": false, "ask": false, "can_edit": true,
		"burners": nil, "pots": nil, "max_pot_l": nil, "oven": nil, "vacuum_sealer": nil, "items": nil,
		"pans": map[string]any{"24": nil, "28": nil, "32": nil}})

	r := s.putKitchen(map[string]any{"pots": 1, "max_pot_l": 4.5, "oven": true, "pans": map[string]any{"28": 1}, "items": []string{"scale"}})
	if r["filled"] != true || asJSON(r["recheck"]) != "[]" || asJSON(r["hidden"]) != `{"after":0,"before":0}` {
		t.Errorf("ответ PUT: %v", r)
	}
	// Второй человек правит другое: первое цело, null снимает ответ, сковороды — по размерам.
	s.putKitchen(map[string]any{"oven": nil, "pans": map[string]any{"24": 2}, "trays": 0})
	s.kitchenIs("после двух правок", s.h, map[string]any{"filled": true, "can_edit": false, "pots": 1, "max_pot_l": 4.5,
		"oven": nil, "trays": 0, "deep_dishes": nil, "pans": map[string]any{"24": 2, "28": 1, "32": nil}, "items": []string{"scale"}})

	for _, tc := range []struct {
		eq    any
		field string
	}{
		{map[string]any{"pots": 10}, "pots"}, {map[string]any{"pans": map[string]any{"28": -1}}, "pans.28"},
		{map[string]any{"max_pot_l": 5.3}, "max_pot_l"}, {map[string]any{"items": []string{"pot"}}, "items"},
		{map[string]any{"oven": "yes"}, "oven"}, {map[string]any{"samovar": 1}, "samovar"}, {nil, "equipment"}, {[]int{1}, "equipment"},
		// Верное поле рядом с неверным не записывается.
		{map[string]any{"burners": 2, "trays": 99}, "trays"},
	} {
		r := s.api(s.o, "PUT", kitchenPath, map[string]any{"equipment": tc.eq})
		if r["_code"] != 400 || r["code"] != "bad_equipment" || r["field"] != tc.field {
			t.Errorf("%v: %v, ждали 400 bad_equipment, поле %s", tc.eq, r, tc.field)
		}
	}
	s.kitchenIs("после ошибок", s.o, map[string]any{"burners": nil, "pots": 1, "trays": 0})
}

// P6-AC3: сохранили, ничего не тронув, — лист заполнен. Неверный первый запрос его не заполняет.
func TestKitchenFirstSave(t *testing.T) {
	s := newTwice(t, "kitfirst")
	if r := s.api(s.o, "PUT", kitchenPath, map[string]any{"equipment": map[string]any{"pots": 99}}); r["_code"] != 400 {
		t.Fatalf("вне пределов: %v", r)
	}
	s.kitchenIs("после отказа", s.o, map[string]any{"filled": false})
	s.putKitchen(map[string]any{})
	s.kitchenIs("без правок", s.o, map[string]any{"filled": true, "pots": nil})
	s.must("PUT", kitchenPath, map[string]any{"equipment": map[string]any{"pots": 2}, "from": "prep"})
	s.must("PUT", kitchenPath, map[string]any{"equipment": map[string]any{"pots": 2}, "from": "мой секрет"})

	var got []string
	s.db.Model(&models.AppEvent{}).Where("organization_id = ? AND name = 'kitchen_ware_saved'", s.o.Org).Order("id").
		Pluck("(props::json->>'first') || ' ' || (props::json->>'from')", &got)
	if want := []string{"yes kitchen", "no prep", "no kitchen"}; !slices.Equal(got, want) {
		t.Errorf("события %v, ждали %v", got, want)
	}
}

func TestKitchenEquipmentRights(t *testing.T) {
	s := newTwice(t, "kitrights")
	admin, other := s.member(s.o, "admin", "kitrights"), s.owner("kitother")
	s.prepRoutine(1, 4)
	s.kitchenIs("карточка владельцу", s.o, map[string]any{"ask": true, "can_edit": true})
	for _, a := range []acct{s.m, s.h} {
		s.kitchenIs("без права", a, map[string]any{"ask": false, "can_edit": false})
		for _, r := range []struct{ method, path string }{{"PUT", ""}, {"POST", "/later"}, {"POST", "/recalculate"}} {
			if got := s.api(a, r.method, kitchenPath+r.path, map[string]any{"equipment": map[string]any{"pots": 3}}); got["_code"] != 403 {
				t.Errorf("%s %s без права: %v", r.method, r.path, got)
			}
		}
	}
	s.kitchenIs("после отказов", s.o, map[string]any{"filled": false, "asked_later": false, "pots": nil})
	if r := s.api(admin, "PUT", kitchenPath, map[string]any{"equipment": map[string]any{"pots": 2}}); r["_code"] != 200 {
		t.Errorf("админ: %v", r)
	}
	if r := s.api(other, "PUT", kitchenPath, map[string]any{"equipment": map[string]any{"pots": 7}}); r["_code"] != 200 {
		t.Errorf("другой дом: %v", r)
	}
	s.kitchenIs("свой дом", s.o, map[string]any{"pots": 2})
	s.kitchenIs("другой дом", other, map[string]any{"pots": 7})
	// Человек другого дома с номером этого — 403.
	outsider := acct{Token: other.Token, Org: s.o.Org}
	for _, method := range []string{"GET", "PUT"} {
		if r := s.api(outsider, method, kitchenPath, map[string]any{"equipment": map[string]any{"pots": 9}}); r["_code"] != 403 {
			t.Errorf("%s чужого дома: %v", method, r)
		}
	}
	s.kitchenIs("после чужого", s.o, map[string]any{"pots": 2})
}

// KIT-11: «Какая у вас посуда?» — один раз на дом, пока есть несделанная готовка впрок.
func TestKitchenAsk(t *testing.T) {
	s := newTwice(t, "kitask")
	admin := s.member(s.o, "admin", "kitask")
	s.kitchenIs("готовки нет", s.o, map[string]any{"ask": false})
	s.prepRoutine(1)
	s.kitchenIs("готовка есть", s.o, map[string]any{"ask": true})
	tasks := s.db.Model(&models.ScheduleTask{}).Where("organization_id = ? AND task_type = ?", s.o.Org, models.TaskPrep)
	if err := tasks.Update("completed", true).Error; err != nil {
		t.Fatal(err)
	}
	s.kitchenIs("всё отмечено", s.o, map[string]any{"ask": false})
	s.db.Model(&models.ScheduleTask{}).Where("organization_id = ? AND task_type = ?", s.o.Org, models.TaskPrep).Update("completed", false)

	var first, second models.KitchenEquipment
	for i, row := range []*models.KitchenEquipment{&first, &second} {
		if r := s.must("POST", kitchenPath+"/later", nil); r["asked_later"] != true || r["ask"] != false || r["filled"] != false {
			t.Errorf("«Позже» %d: %v", i, r)
		}
		if err := s.db.Take(row, "organization_id = ?", s.o.Org).Error; err != nil {
			t.Fatal(err)
		}
	}
	if !first.AskedLaterAt.Equal(*second.AskedLaterAt) {
		t.Error("повтор «Позже» переписал время")
	}
	s.kitchenIs("другой админ", admin, map[string]any{"asked_later": true, "ask": false})
	s.putKitchen(map[string]any{"pots": 1})
	s.kitchenIs("сохранили", admin, map[string]any{"filled": true, "ask": false})
}

// KIT-05: вакууматор — одно место правды, в обе стороны.
func TestKitchenVacuumBothWays(t *testing.T) {
	s := newTwice(t, "kitvac")
	check := func(name string, sealer any, rules bool) {
		t.Helper()
		s.kitchenIs(name, s.o, map[string]any{"vacuum_sealer": sealer})
		if r := s.must("GET", "/kitchen-rules", nil); r["vacuum"] != rules {
			t.Errorf("%s: в правилах %v, ждали %v", name, r["vacuum"], rules)
		}
		if r := s.must("GET", "/week-plans", nil); r["rules"].(map[string]any)["vacuum"] != rules {
			t.Errorf("%s: в плане недели %v, ждали %v", name, r["rules"], rules)
		}
		var row models.KitchenRules // копия на случай отката
		s.db.Limit(1).Find(&row, "organization_id = ?", s.o.Org)
		var saved struct{ Vacuum bool }
		_ = json.Unmarshal([]byte(row.Rules), &saved)
		if saved.Vacuum != rules {
			t.Errorf("%s: копия %v, ждали %v", name, saved.Vacuum, rules)
		}
	}
	// Старая форма шлёт все поля: «нет» при «не знаем» ничего не значит.
	form := s.must("GET", "/kitchen-rules", nil)
	delete(form, "_code")
	form["budget_min"] = 45
	s.must("PUT", "/kitchen-rules", form)
	check("старая форма", nil, false)
	s.must("PUT", "/kitchen-rules", map[string]any{"vacuum": true})
	check("включили в правилах", true, true)
	s.kitchenIs("лист не сохраняли", s.o, map[string]any{"filled": false})
	s.must("PUT", "/kitchen-rules", map[string]any{"budget_min": 50})
	check("правила без вакууматора", true, true)
	s.must("PUT", "/kitchen-rules", map[string]any{"vacuum": false})
	check("выключили в правилах", false, false)

	s.putKitchen(map[string]any{"vacuum_sealer": true})
	check("включили в листе", true, true)
	s.putKitchen(map[string]any{"pots": 2})
	check("лист без вакууматора", true, true)
	s.putKitchen(map[string]any{"vacuum_sealer": nil})
	check("сняли ответ", nil, false)
	s.must("PUT", "/kitchen-rules", map[string]any{"vacuum": false})
	check("старая форма после снятия", nil, false)
	if r := s.must("GET", "/kitchen-rules", nil); r["budget_min"] != 50.0 {
		t.Errorf("остальные правила: %v", r)
	}

	// Отметили до появления листа: строки посуды нет, «да» — только в правилах. Первое сохранение его не теряет.
	s.db.Delete(&models.KitchenEquipment{}, "organization_id = ?", s.o.Org)
	s.db.Model(&models.KitchenRules{}).Where("organization_id = ?", s.o.Org).Update("rules", `{"vacuum":true}`)
	check("до листа", true, true)
	s.putKitchen(map[string]any{"pots": 1})
	check("первое сохранение", true, true)
}

// 8.8: сколько рецептов не под кухню; вещь появилась — пустые места дозаполняются.
func TestKitchenHiddenAndFill(t *testing.T) {
	s := newTwice(t, "kithidden")
	lunch := s.dishType(s.o, "Обед")
	waffles := s.env.recipe(s.o, "Вафли", lunch)
	removed := s.env.recipe(s.o, "Убранные вафли", lunch)
	s.env.recipe(s.o, "Суп", 0)
	needs := kitchen.Needs{{kitchen.WaffleMaker}}
	s.db.Model(&models.Recipe{}).Where("id IN ?", []float64{waffles, removed}).Update("needs", needs)
	s.db.Model(&models.Recipe{}).Where("id = ?", removed).Update("is_active", false)
	s.routine(s.o, map[string]any{"kind": "food", "title": "Обед", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5},
		"start_date": "2026-11-16", "time_mode": "exact", "times": []string{"13:00"}, "assigned_to_user_id": s.h.UserID,
		"dishes": []map[string]any{{"dish_type_id": lunch, "servings": 2}}})
	if findTask(s.dayTasks(s.o, "2026-11-17"), "Обед") == nil {
		t.Fatal("нет обеда")
	}
	empty := func() (n int64) { // завтра и дальше: сегодня снятое человеком блюдо само не возвращается
		s.db.Raw(`SELECT count(*) FROM task_dishes td JOIN schedule_tasks st ON st.id = td.task_id
			JOIN daily_schedules ds ON ds.id = st.schedule_id
			WHERE st.organization_id = ? AND td.recipe_id IS NULL AND ds.date >= '2026-11-17'`, s.o.Org).Scan(&n)
		return n
	}
	hidden := func(name string, eq map[string]any, before, after int) {
		t.Helper()
		if got, want := asJSON(s.putKitchen(eq)["hidden"]), fmt.Sprintf(`{"after":%d,"before":%d}`, after, before); got != want {
			t.Errorf("%s: %s, ждали %s", name, got, want)
		}
	}
	hidden("весы: вафельницы точно нет", map[string]any{"items": []string{"scale"}}, 0, 1)
	hidden("то же ещё раз", map[string]any{"items": []string{"scale"}}, 1, 1)

	s.db.Exec(`DELETE FROM meal_recipes WHERE recipe_id = ?`, waffles)
	s.db.Exec(`UPDATE task_dishes SET recipe_id = NULL WHERE recipe_id = ?`, waffles)
	s.db.Exec(`UPDATE schedule_tasks SET recipe_id = NULL WHERE recipe_id = ?`, waffles)
	if empty() == 0 {
		t.Fatal("нет пустых мест")
	}
	hidden("кастрюля ни при чём", map[string]any{"pots": 2}, 1, 1)
	if empty() == 0 {
		t.Error("дозаполнили, хотя вафельницы нет")
	}
	hidden("вафельница есть", map[string]any{"items": []string{"scale", "waffle_maker"}}, 1, 0)
	if n := empty(); n != 0 {
		t.Errorf("пустых мест осталось %d", n)
	}
}

// PB-29: правки разных полей не теряются, никто никого не ждёт по кругу — и при самом первом сохранении.
func TestKitchenConcurrent(t *testing.T) {
	s := newTwice(t, "kitrace")
	sets := []struct {
		method, path string
		body         any
	}{
		{"PUT", kitchenPath, map[string]any{"equipment": map[string]any{"pans": map[string]any{"32": 1}}}},
		{"PUT", kitchenPath, map[string]any{"equipment": map[string]any{"pans": map[string]any{"24": 2}}}},
		{"PUT", kitchenPath, map[string]any{"equipment": map[string]any{"max_pot_l": 8}}},
		{"PUT", kitchenPath, map[string]any{"equipment": map[string]any{"vacuum_sealer": true}}},
		{"POST", kitchenPath + "/later", nil},
		{"PUT", "/kitchen-rules", map[string]any{"budget_min": 70}},
	}
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := sets[i%len(sets)]
			if w := s.do(req{method: r.method, path: "/admin/api" + r.path, token: s.o.Token, org: s.o.Org, body: r.body}); w.Code != 200 {
				t.Errorf("%s %s: %d %s", r.method, r.path, w.Code, w.Body)
			}
		}()
	}
	wg.Wait()
	s.kitchenIs("все правки", s.o, map[string]any{"filled": true, "asked_later": true, "max_pot_l": 8, "vacuum_sealer": true,
		"pans": map[string]any{"24": 2, "28": nil, "32": 1}})
	if r := s.must("GET", "/kitchen-rules", nil); r["budget_min"] != 70.0 || r["vacuum"] != true {
		t.Errorf("правила: %v", r)
	}
}
