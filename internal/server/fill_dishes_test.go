package server

import "testing"

// RT-63 (03.12.2026): дни по «Распорядку» собрали, пока рецептов этого типа не было, — блюда пустые.
// Рецепты добавили: открыли день — блюда получили рецепты, подпись приёма пищи — их названия. Сделанное не трогаем.
func TestRoutineFillsEmptyDishesLater(t *testing.T) {
	e := newEnv(t, 1000)
	hm := rtSetup(e, "rtfill")
	withNow(t, "2026-11-16T06:00:00Z") // понедельник
	lunch := e.dishType(hm.o, "Обед")
	e.routine(hm.o, map[string]any{"kind": "food", "title": "Обед", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5},
		"time_mode": "exact", "times": []string{"13:00"}, "assigned_to_user_id": hm.h.UserID,
		"dishes": []map[string]any{{"dish_type_id": lunch, "servings": 2}}})
	recipeOf := func(d string) (float64, map[string]any) {
		task := findTask(e.dayTasks(hm.h, d), "Обед")
		if task == nil {
			t.Fatalf("%s: нет обеда", d)
		}
		dishes, _ := task["dishes"].([]any)
		if len(dishes) != 1 {
			t.Fatalf("%s: блюда %v", d, task["dishes"])
		}
		id, _ := dishes[0].(map[string]any)["recipe_id"].(float64)
		return id, task
	}
	if id, _ := recipeOf("2026-11-17"); id != 0 {
		t.Fatalf("рецептов ещё нет, а блюдо с рецептом %v", id)
	}
	plov := e.recipe(hm.o, "Плов", lunch)
	id, task := recipeOf("2026-11-17")
	if id != plov {
		t.Fatalf("рецепт появился, а блюдо пустое: %v", task["dishes"])
	}
	if task["description"] != "Плов" {
		t.Errorf("подпись приёма пищи: %q", task["description"])
	}
	// Второй рецепт не заменяет уже подобранный.
	e.recipe(hm.o, "Паста", lunch)
	if again, _ := recipeOf("2026-11-17"); again != plov {
		t.Errorf("подобранное блюдо поменялось: %v", again)
	}
}
