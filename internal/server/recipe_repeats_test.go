package server

import "testing"

// RT-64 (05.12.2026): рецепт подбирается по всему дому, а не по одной повторяющейся задаче.
// Обед в будни и обед в выходные — две задачи с одним типом блюда: на стыке пт/сб и вс/пн рецепт не повторяется.
// Обед и ужин с одним типом блюда в один день — разные рецепты. Раньше каждая задача помнила только свои дни.
func TestRecipeNoRepeatAcrossRoutines(t *testing.T) {
	e := newEnv(t, 1000)
	hm := rtSetup(e, "rtrep")
	withNow(t, "2026-11-16T06:00:00Z") // понедельник
	soup := e.dishType(hm.o, "Суп")
	main := e.dishType(hm.o, "Второе")
	for _, n := range []string{"Борщ", "Щи"} {
		e.recipe(hm.o, n, soup)
	}
	for _, n := range []string{"Плов", "Паста"} {
		e.recipe(hm.o, n, main)
	}
	meal := func(title string, days []int, at string, typ float64) {
		e.routine(hm.o, map[string]any{"kind": "food", "title": title, "repeat_kind": "weekdays", "weekdays": days,
			"time_mode": "exact", "times": []string{at}, "assigned_to_user_id": hm.o.UserID,
			"dishes": []map[string]any{{"dish_type_id": typ, "servings": 1}}})
	}
	meal("Обед в будни", []int{1, 2, 3, 4, 5}, "13:00", soup)
	meal("Обед в выходные", []int{6, 7}, "14:00", soup)
	meal("Обед", []int{1, 2, 3, 4, 5, 6, 7}, "13:30", main)
	meal("Ужин", []int{1, 2, 3, 4, 5, 6, 7}, "19:00", main)

	recipeOf := func(tasks []map[string]any, title, date string) float64 {
		task := findTask(tasks, title)
		if task == nil {
			t.Fatalf("%s: нет задачи «%s»", date, title)
		}
		dishes, _ := task["dishes"].([]any)
		if len(dishes) != 1 {
			t.Fatalf("%s, %s: блюда %v", date, title, task["dishes"])
		}
		id, _ := dishes[0].(map[string]any)["recipe_id"].(float64)
		if id == 0 {
			t.Fatalf("%s, %s: блюдо без рецепта", date, title)
		}
		return id
	}
	var soups []float64
	for _, d := range []string{"2026-11-16", "2026-11-17", "2026-11-18", "2026-11-19", "2026-11-20", "2026-11-21", "2026-11-22"} {
		tasks := e.dayTasks(hm.o, d)
		lunch := "Обед в будни"
		if d == "2026-11-21" || d == "2026-11-22" {
			lunch = "Обед в выходные"
		}
		soups = append(soups, recipeOf(tasks, lunch, d))
		if a, b := recipeOf(tasks, "Обед", d), recipeOf(tasks, "Ужин", d); a == b {
			t.Errorf("%s: на обед и ужин одно и то же второе (%v)", d, a)
		}
	}
	for i := 1; i < len(soups); i++ {
		if soups[i] == soups[i-1] {
			t.Errorf("супы %v: день %d повторяет предыдущий", soups, i+1)
		}
	}
}
