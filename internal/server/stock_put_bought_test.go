package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

// boughtPack — покупное без рецепта в запасе (без типа оно лежит, не встаёт само), потом тип в базе — как будто указали.
func (s *wp) boughtPack(label string, typ uint) uint {
	s.t.Helper()
	r := s.api(s.o, "POST", "/stock", map[string]any{"label": label, "servings_half": 4, "place": "freezer", "best_before": "2026-12-31"})
	if r["_code"] != 201 || r["placed"] != nil {
		s.t.Fatalf("добавить %s: %v", label, r)
	}
	id := uint(r["id"].(float64))
	s.db.Model(&models.Batch{}).Where("id = ?", id).Update("dish_type_id", typ)
	return id
}

// rowsOf — блюда еды: номер → «рецепт/пакет/тип».
func (s *wp) rowsOf(task uint) map[int]models.TaskDish {
	s.t.Helper()
	var rows []models.TaskDish
	s.db.Where("task_id = ?", task).Order("position").Find(&rows)
	out := map[int]models.TaskDish{}
	for _, r := range rows {
		out[r.Position] = r
	}
	return out
}

// Ревью NEW-06: покупное «В еду…» (replace = 0) не садится на блюдо, которое уже кормит часть готовки впрок, и не
// занимает пустое блюдо другого типа (место супа) — встаёт новым блюдом.
func TestStockPutBoughtKeepsFedAndOtherType(t *testing.T) {
	s := &wp{twice: newTwice(t, "stock-put-bought")}
	withNow(t, "2026-11-19T07:00:00Z")
	s.prepLink()
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true, "fresh_dinners": 1})
	dinner := uint(s.dishType(s.o, "Ужин"))
	soup := uint(s.dishType(s.o, "Суп"))
	s.keeps(s.recipeOfType("Рагу", "Говядина — 200 г", dinner), 3, 3, true)
	s.keeps(s.recipeOfType("Суп", "Картофель — 2 шт", dinner), 3, 3, true)
	s.keeps(s.recipeOfType("Рыба", "Треска — 300 г", dinner), 1, 1, false)
	s.twice.routine(s.o, map[string]any{"kind": "food", "title": "Ужин", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6},
		"start_date": "2026-11-16", "time_mode": "exact", "times": []string{"19:00"},
		"assigned_to_user_id": s.h.UserID, "dishes": []map[string]any{{"dish_type_id": dinner, "servings": 2}}})
	s.prepRoutine(1)
	s.approve(s.build("2026-11-23", 0))

	// 1. Часть готовки впрок в пустом блюде ужина: пельмени встают рядом, часть остаётся при блюде.
	var part models.Batch
	s.db.Joins("JOIN cooks c ON c.id = batches.cook_id").
		Where("batches.organization_id = ? AND c.prep AND batches.eat_task_id IS NOT NULL AND batches.state = ? AND batches.eat_date > ?",
			s.o.Org, models.BatchPlanned, "2026-11-23").Order("batches.id").First(&part)
	if part.ID == 0 || part.Position == nil {
		t.Fatalf("нет части в пустом блюде после дня заготовки: %+v", part)
	}
	// Блюдо без рецепта и ссылки, а часть с его номером: план считает его занятым (plans/sync.go, m.eats[pos]).
	s.db.Model(&models.TaskDish{}).Where("task_id = ? AND position = ?", part.EatTaskID, *part.Position).
		Updates(map[string]any{"recipe_id": nil, "batch_id": nil})
	pack := s.boughtPack("Пельмени", dinner)
	if r := s.api(s.o, "PUT", fmt.Sprintf("/stock/%d/meal", pack), map[string]any{"task_id": part.EatTaskID}); r["_code"] != 200 {
		t.Fatalf("в еду: %v", r)
	}
	rows := s.rowsOf(part.EatTaskID)
	if row := rows[*part.Position]; row.BatchID != nil {
		t.Errorf("пельмени заняли блюдо части (№%d): %+v", *part.Position, row)
	}
	var got models.Batch
	s.db.First(&got, part.ID)
	if got.State == models.BatchCancelled || got.EatTaskID != part.EatTaskID {
		t.Errorf("часть ушла: %+v", got)
	}
	placed := false
	for _, r := range rows {
		placed = placed || r.BatchID != nil && *r.BatchID == pack
	}
	if !placed {
		t.Errorf("пельменей нет в еде: %+v", rows)
	}

	// 2. В еде только пустое место супа: пельмени (ужин) встают новым блюдом, суп ждёт своего.
	sc, err := models.EnsureDailySchedule(s.db, s.o.Org, clock.OrgToday(s.db, s.o.Org).AddDate(0, 0, 1), false)
	if err != nil {
		t.Fatal(err)
	}
	tk := models.ScheduleTask{OrganizationID: s.o.Org, ScheduleID: sc.ID, TaskType: "meal", Title: "Обед - all", Time: "13:00",
		Servings: models.Halves(4)}
	s.db.Create(&tk)
	s.db.Create(&models.TaskDish{TaskID: tk.ID, Position: 1, DishTypeID: &soup, Servings: 4})
	pack2 := s.boughtPack("Вареники", dinner)
	if r := s.api(s.o, "PUT", fmt.Sprintf("/stock/%d/meal", pack2), map[string]any{"task_id": tk.ID}); r["_code"] != 200 {
		t.Fatalf("в еду с супом: %v", r)
	}
	rows = s.rowsOf(tk.ID)
	if row := rows[1]; row.BatchID != nil {
		t.Errorf("вареники заняли место супа: %+v", row)
	}
	if row := rows[2]; row.BatchID == nil || *row.BatchID != pack2 {
		t.Errorf("вареники не новым блюдом: %+v", rows)
	}
}
