package server

import (
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// potPacks — заготовки (без еды) обычных готовок дома, которые ещё живы: «запланировано» или «в запасе».
func (s *wp) potPacks() int64 {
	s.t.Helper()
	var n int64
	s.db.Table("batches b").Joins("JOIN cooks c ON c.id = b.cook_id").
		Where("b.organization_id = ? AND NOT c.prep AND b.eat_task_id IS NULL AND b.state IN ?", s.o.Org,
			[]string{models.BatchPlanned, models.BatchInStock}).Count(&n)
	return n
}

// Ревью NEW-09 (sync.go placeParts, SetPacks(nil) — «заготовки не трогаем»): остаток большой кастрюли — 2 заготовки.
// Пересборка после утверждения читает готовку из базы (fixed, её запланированных заготовок без срока во входе нет) и
// сверка не должна их снять: nil здесь — «без изменений», пустой срез стёр бы заготовки каждой готовки из базы.
// Кастрюля стала ровно на серию (2 → 0) — готовка утверждена, заготовки остаются, как и при 2 → 1.
func TestWeekPlanPotRestKeptOnRebuild(t *testing.T) {
	s := &wp{twice: newTwice(t, "wp-pot-rest")}
	withNow(t, "2026-11-19T07:00:00Z")
	s.prepLink()
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true})
	lunch := uint(s.dishType(s.o, "Обед"))
	stew := s.keeps(s.recipeOfType("Рагу", "Говядина — 200 г", lunch), 3, 3, true)
	s.db.Model(&models.Recipe{}).Where("id = ?", stew).Updates(map[string]any{"servings": 10, "freezer_months": 3})
	s.twice.routine(s.o, map[string]any{"kind": "food", "title": "Обед", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3},
		"start_date": "2026-11-16", "time_mode": "exact", "times": []string{"13:00"},
		"assigned_to_user_id": s.h.UserID, "dishes": []map[string]any{{"dish_type_id": lunch, "servings": 2}}})
	p := s.approve(s.build("2026-11-23", 0))
	if n := s.potPacks(); n != 2 {
		t.Fatalf("остаток кастрюли: заготовок %d, ждали 2; слоты %v", n, slots(p))
	}
	for _, servings := range []int{8, 6} {
		s.db.Model(&models.Recipe{}).Where("id = ?", stew).Update("servings", servings)
		p = s.rebuildApprove("2026-11-23", p) // CR-20: ничего не поменялось — черновика нет
		if n := s.potPacks(); n != 2 {
			t.Errorf("рецепт на %d порций после утверждения: заготовок %d, ждали 2 (готовка утверждена)", servings, n)
		}
	}
}
