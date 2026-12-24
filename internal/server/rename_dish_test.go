package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// Ужин 20.12.2026: рецепт переименовали, потом блюдо заменили, а в еде осталось старое название, как будто это
// комментарий. Подпись из названий блюд идёт за рецептом, комментарий человека остаётся.
func TestRenamedRecipeRenamesMealCaption(t *testing.T) {
	e := newEnv(t, 1000)
	hm := rtSetup(e, "rename")
	withNow(t, "2026-11-16T06:00:00Z") // понедельник
	lunch := e.dishType(hm.o, "Обед")
	roast := e.recipe(hm.o, "Pot roast with pumpkin", lunch)
	e.routine(hm.o, map[string]any{"kind": "food", "title": "Обед", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5},
		"time_mode": "exact", "times": []string{"13:00"}, "assigned_to_user_id": hm.h.UserID,
		"dishes": []map[string]any{{"dish_type_id": lunch, "servings": 2}}})
	meal := func(date string) (uint, any) {
		t.Helper()
		task := findTask(e.dayTasks(hm.h, date), "Обед")
		if task == nil {
			t.Fatalf("%s: нет обеда", date)
		}
		return uint(task["id"].(float64)), task["description"]
	}
	want := func(date, text string) {
		t.Helper()
		if _, got := meal(date); got != text {
			t.Errorf("%s: %q, ждали %q", date, got, text)
		}
	}
	tue, _ := meal("2026-11-17")
	wed, _ := meal("2026-11-18")
	want("2026-11-17", "Pot roast with pumpkin")
	note := "Подать в 13:30, гости"
	if err := e.db.Model(&models.ScheduleTask{}).Where("id = ?", wed).Update("description", note).Error; err != nil {
		t.Fatal(err)
	}

	// Правка в приложении.
	path := fmt.Sprintf("/admin/api/recipes/%.0f", roast)
	w := e.do(req{method: "GET", path: path, token: hm.o.Token, org: hm.o.Org})
	e.expect("рецепт", w, 200)
	body := e.json(w)
	body["name"] = "Beef Stew"
	e.expect("переименовать", e.do(req{method: "PUT", path: path, token: hm.o.Token, org: hm.o.Org, body: body}), 200)
	want("2026-11-17", "Beef Stew")
	want("2026-11-18", note)

	// Правка через Claude: одна и пачкой.
	access, _ := e.connect(hm.o, hm.o.Org)
	e.mustTool(access, "update_recipe", map[string]any{"id": roast, "name": "Beef Stew with Pumpkin"})
	want("2026-11-17", "Beef Stew with Pumpkin")
	e.mustTool(access, "update_recipes", map[string]any{"recipes": []any{
		map[string]any{"id": roast, "name": "Pumpkin Stew"}}})
	want("2026-11-17", "Pumpkin Stew")

	// Замена после переименования меняет подпись, комментарий человека остаётся.
	kofta := e.recipe(hm.o, "Beef Kofta", lunch)
	for _, id := range []uint{tue, wed} {
		e.expect("замена", e.do(req{method: "POST", path: fmt.Sprintf("/admin/api/tasks/%d/swap", id), token: hm.o.Token, org: hm.o.Org,
			body: map[string]any{"from_recipe_id": roast, "to_recipe_id": kofta}}), 200)
	}
	want("2026-11-17", "Beef Kofta")
	want("2026-11-18", note)
}
