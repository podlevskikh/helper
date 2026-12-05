package server

import (
	"fmt"
	"testing"
)

// RT-65 (05.12.2026): «другие дни» задачи — в эти дни недели своё время и свои порции.
// Завтрак в будни в 8:00 на 3, в субботу и воскресенье в 10:00 на 2. Меню и покупки берут порции из задачи дня.
func TestRoutineDayGroups(t *testing.T) {
	e := newEnv(t, 1000)
	hm := rtSetup(e, "rtgroups")
	withNow(t, "2026-11-16T06:00:00Z") // понедельник
	porridge := e.dishType(hm.o, "Каша")
	e.recipe(hm.o, "Овсянка", porridge)
	body := func(days []int, groups any) map[string]any {
		b := map[string]any{"kind": "food", "title": "Завтрак", "repeat_kind": "weekdays", "weekdays": days,
			"time_mode": "exact", "times": []string{"08:00"}, "assigned_to_user_id": hm.o.UserID,
			"dishes": []map[string]any{{"dish_type_id": porridge, "servings": 3}}}
		if groups != nil {
			b["day_groups"] = groups
		}
		return b
	}
	weekend := []map[string]any{{"weekdays": []int{6, 7}, "times": []string{"10:00"}, "servings": []int{2}}}
	id := e.routine(hm.o, body([]int{1, 2, 3, 4, 5, 6, 7}, weekend))

	check := func(date, at string, servings float64) {
		t.Helper()
		task := findTask(e.dayTasks(hm.o, date), "Завтрак")
		if task == nil {
			t.Fatalf("%s: нет завтрака", date)
		}
		if task["time"] != at || task["servings"] != servings || task["usual_servings"] != servings {
			t.Errorf("%s: время %v, порции %v, обычно %v; ждали %s и %v", date, task["time"], task["servings"], task["usual_servings"], at, servings)
		}
		dishes, _ := task["dishes"].([]any)
		if len(dishes) != 1 || dishes[0].(map[string]any)["servings"] != servings {
			t.Errorf("%s: блюда %v", date, task["dishes"])
		}
	}
	check("2026-11-20", "08:00", 3) // пятница
	check("2026-11-21", "10:00", 2) // суббота
	check("2026-11-22", "10:00", 2) // воскресенье

	// Ответ отдаёт группы — приложение их показывает.
	got := e.json(e.do(req{method: "GET", path: fmt.Sprintf("/admin/api/routines/%v", id), token: hm.o.Token, org: hm.o.Org}))
	if g, _ := got["day_groups"].([]any); len(g) != 1 {
		t.Fatalf("day_groups в ответе: %v", got["day_groups"])
	}

	// Ошибки: день не из задачи, день в двух группах, порции не по числу блюд.
	put := func(b map[string]any) int {
		return e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/routines/%v", id), token: hm.o.Token, org: hm.o.Org, body: b}).Code
	}
	for name, b := range map[string]map[string]any{
		"день не из задачи": body([]int{1, 2, 3, 4, 5}, weekend),
		"день дважды": body([]int{1, 2, 3, 4, 5, 6, 7}, []map[string]any{{"weekdays": []int{6}, "times": []string{"10:00"}, "servings": []int{2}},
			{"weekdays": []int{6, 7}, "times": []string{"11:00"}, "servings": []int{2}}}),
		"порции не по блюдам": body([]int{1, 2, 3, 4, 5, 6, 7}, []map[string]any{{"weekdays": []int{6}, "times": []string{"10:00"}, "servings": []int{2, 2}}}),
		"нет времени":         body([]int{1, 2, 3, 4, 5, 6, 7}, []map[string]any{{"weekdays": []int{6}, "times": []string{}, "servings": []int{2}}}),
	} {
		if code := put(b); code != 400 {
			t.Errorf("%s: код %d, ждали 400", name, code)
		}
	}

	// Старое приложение не знает о группах: убрало воскресенье — суббота остаётся своей, воскресенья нет.
	if code := put(body([]int{1, 2, 3, 4, 5, 6}, nil)); code != 200 {
		t.Fatalf("правка без day_groups: %d", code)
	}
	check("2026-11-21", "10:00", 2)
	if findTask(e.dayTasks(hm.o, "2026-11-22"), "Завтрак") != nil {
		t.Errorf("в воскресенье завтрака быть не должно")
	}

	// «Каждые N дней» — групп нет.
	b := body(nil, weekend)
	b["repeat_kind"], b["every_n"] = "every_n", 1
	delete(b, "weekdays")
	if code := put(b); code != 200 {
		t.Fatalf("каждый день: %d", code)
	}
	check("2026-11-21", "08:00", 3)
}

// RT-66: «другие дни» у задачи без еды — только своё время (промежуток), порций нет.
func TestRoutineDayGroupsSpan(t *testing.T) {
	e := newEnv(t, 1000)
	hm := rtSetup(e, "rtgrspan")
	withNow(t, "2026-11-16T06:00:00Z")
	e.routine(hm.o, map[string]any{"kind": "clean", "title": "Уборка кухни", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6},
		"time_mode": "span", "times": []string{"09:00", "11:00"}, "assigned_to_user_id": hm.o.UserID,
		"day_groups": []map[string]any{{"weekdays": []int{6}, "times": []string{"12:00", "14:00"}, "servings": []int{4}}}})
	for date, want := range map[string][2]string{"2026-11-20": {"09:00", "11:00"}, "2026-11-21": {"12:00", "14:00"}} {
		task := findTask(e.dayTasks(hm.o, date), "Уборка кухни")
		if task == nil || task["time"] != want[0] || task["end_time"] != want[1] {
			t.Errorf("%s: %v–%v, ждали %v", date, task["time"], task["end_time"], want)
		}
	}
}
