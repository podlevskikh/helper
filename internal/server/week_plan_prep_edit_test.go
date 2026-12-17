package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
)

// approvedRow — утверждённый план недели 23.11 из базы.
func (s *wp) approvedRow() models.WeekPlan {
	s.t.Helper()
	var row models.WeekPlan
	s.db.Where("organization_id = ? AND week = ? AND state = ?", s.o.Org, "2026-11-23", models.PlanApproved).First(&row)
	if row.ID == 0 {
		s.t.Fatal("нет утверждённого плана")
	}
	return row
}

// quietAfter — правка дня принята один раз: план без «нужно пересобрать», а повторные сверки (неделя, Tick) версию
// не трогают.
func (s *wp) quietAfter(name string) {
	s.t.Helper()
	row := s.approvedRow()
	if row.NeedsRebuild {
		s.t.Errorf("%s: «нужно пересобрать» %s", name, row.Rebuild)
	}
	for i := 0; i < 2; i++ {
		if err := plans.SyncWeek(s.db, s.o.Org, prepFilledWeek); err != nil {
			s.t.Fatal(err)
		}
	}
	s.runPlans(1)
	again := s.approvedRow()
	if again.Version != row.Version || again.NeedsRebuild {
		s.t.Errorf("%s: сверки после правки: версия %d → %d, пересобрать %v %s", name, row.Version, again.Version,
			again.NeedsRebuild, again.Rebuild)
	}
}

// liveEats — живые части и пакеты, которые едят в еде task.
func (s *wp) liveEats(task uint) int64 {
	s.t.Helper()
	var n int64
	s.db.Model(&models.Batch{}).Where("eat_task_id = ? AND state <> ?", task, models.BatchCancelled).Count(&n)
	return n
}

// prepPacks — «состояние порции» заготовок без еды в днях заготовки дома.
func (s *wp) prepPacks() string {
	s.t.Helper()
	var rows []struct {
		ID       uint
		State    string
		Servings int
	}
	s.db.Raw(`SELECT b.id, b.state, b.servings_half AS servings FROM batches b JOIN cooks c ON c.id = b.cook_id
		WHERE c.organization_id = ? AND c.prep AND b.eat_task_id IS NULL ORDER BY b.id`, s.o.Org).Scan(&rows)
	return fmt.Sprint(rows)
}

// PL-B92: еду, которая ест часть готовки впрок (план поставил её в блюдо, где рецепт уже стоял), поменяли руками.
// Правка принимается один раз: часть отменена, готовка впрок без неё (одна — отменена целиком), план без «нужно
// пересобрать», сверки дальше тихие (пересборка не падала на «готовке вдвое» в уже заведённой готовке, H8).
func TestWeekPlanPrepPartEditedSettles(t *testing.T) {
	s, stew, soup, fish := prepFilledHome(t, "wp-prep-edit")
	s.prepRoutine(1)
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true, "fresh_dinners": 1})
	plan := s.approve(s.build("2026-11-23", 0))
	planID := uint(plan["id"].(float64))
	prep := s.prepID("2026-11-23")
	mon, tue := s.dinnerID("2026-11-23"), s.dinnerID("2026-11-24")
	if got := s.prepCooks(prep, planID); got[stew] != fmt.Sprint([]uint{mon}) || got[soup] != fmt.Sprint([]uint{tue}) {
		t.Fatalf("готовки дня заготовки: %v", got)
	}
	packs := s.prepPacks()

	s.swap(tue, soup, fish)
	s.wantDishes("вт после правки", tue, "Рыба")
	if n := s.liveEats(tue); n != 0 {
		t.Errorf("вт: живых частей %d", n)
	}
	if got := s.prepCooks(prep, planID); len(got) != 1 || got[stew] != fmt.Sprint([]uint{mon}) {
		t.Errorf("готовки после правки вт: %v", got)
	}
	s.quietAfter("правка части")
	if sl := slotOf(s.weekPlans(s.o, "2026-11-23")["approved"].(map[string]any), "2026-11-24"); sl == nil || uint(sl["recipe_id"].(float64)) != fish || sl["pinned"] != true {
		t.Errorf("план, вт: %v", sl)
	}
	if got := s.prepPacks(); got != packs {
		t.Errorf("заготовки: было %s, стало %s", packs, got)
	}
	s.wantDishes("вт после сверок", tue, "Рыба")
}

// PL-B93: то же с готовкой впрок, которую добавили руками (часть к ужину вт) до утверждения плана.
func TestWeekPlanManualPrepPartEditedSettles(t *testing.T) {
	s, stew, soup, fish := prepFilledHome(t, "wp-prep-edit-manual")
	s.prepRoutine(1)
	var ids []uint // пустой день заготовки с флагом скрыт: id из базы
	s.db.Model(&models.ScheduleTask{}).Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("ds.organization_id = ? AND ds.date = ? AND schedule_tasks.task_type = ?", s.o.Org, prepFilledWeek, models.TaskPrep).
		Pluck("schedule_tasks.id", &ids)
	if len(ids) != 1 {
		t.Fatalf("дни заготовки пн: %v", ids)
	}
	prep := ids[0]
	tue := s.dinnerID("2026-11-24")
	if r := s.addCook(s.o, prep, map[string]any{"recipe_id": stew, "eat_task_ids": []uint{tue}, "packs": 1, "pack_servings": 2}); r["_code"] != 200 {
		t.Fatalf("рагу руками: %v", r)
	}
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true, "fresh_dinners": 1})
	s.approve(s.build("2026-11-23", 0))
	s.wantDishes("вт ест рагу", tue, "Рагу")
	packs := s.prepPacks()

	s.swap(tue, stew, fish)
	s.wantDishes("вт после правки", tue, "Рыба")
	if n := s.liveEats(tue); n != 0 {
		t.Errorf("вт: живых частей %d", n)
	}
	s.quietAfter("правка части готовки руками")
	if got := s.prepPacks(); got != packs {
		t.Errorf("заготовки: было %s, стало %s", packs, got)
	}
	s.wantDishes("вт после сверок", tue, "Рыба")
	_ = soup
}
