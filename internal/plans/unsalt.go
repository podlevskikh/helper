package plans

import (
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// unsaltKid — при утверждении: у малыша в дне блюдо не «малышу до соли», а черновик его не ставит (H4, «нет блюда»).
// Раньше блюдо оставалось в дне как правка, и план возвращал его — черновик говорил одно, неделя делала другое (QA
// релиза 20). Решение владелицы 16.12.2026: такое блюдо уходит из дня (еда впереди и не отмечена), слот подбирается
// заново, сверка ставит новое блюдо в день. Возвращает слоты, которые освободили.
func unsaltKid(tx *gorm.DB, org uint, p *Plan) ([]weekplan.SlotKey, error) {
	now := clock.OrgNow(tx, org)
	today := wdate(clock.OrgToday(tx, org))
	minute := weekplan.Clock(now.Hour()*60 + now.Minute())
	var out []weekplan.SlotKey
	for _, sp := range p.Core.Slots {
		k := sp.Key
		if sp.Source.Kind != weekplan.SourceNone || !pinNotKid(sp) || k.Date < today || (k.Date == today && k.Time <= minute) {
			continue
		}
		ds, err := loadDays(tx, org, tdate(k.Date), tdate(k.Date))
		if err != nil {
			return nil, err
		}
		m := ds.meals[mealKey{k.RoutineID, k.Date, p.at(k)}]
		if m == nil || m.task.Completed || m.eats[k.Position] != nil {
			continue
		}
		d := m.dishes[k.Position]
		if d == nil || d.RecipeID == nil || d.BatchID != nil {
			continue
		}
		rec := *d.RecipeID
		before := mealNames(tx, m.task.ID)
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{"UPDATE task_dishes SET recipe_id = NULL WHERE id = ? AND recipe_id = ?", []any{d.ID, rec}},
			{"DELETE FROM meal_recipes WHERE schedule_task_id = ? AND recipe_id = ? AND NOT EXISTS " +
				"(SELECT 1 FROM task_dishes WHERE task_id = ? AND recipe_id = ?)", []any{m.task.ID, rec, m.task.ID, rec}},
			{"UPDATE schedule_tasks SET recipe_id = NULL WHERE id = ? AND recipe_id = ?", []any{m.task.ID, rec}},
		} {
			if err := tx.Exec(q.sql, q.args...).Error; err != nil {
				return nil, err
			}
		}
		d.RecipeID = nil
		// Подпись еды — названия блюд, если её не правили руками (как setDish): иначе осталось бы убранное блюдо.
		var r models.Routine
		if m.task.RoutineID != nil && tx.Select("id", "description").First(&r, *m.task.RoutineID).Error == nil && r.Description == "" {
			if err := tx.Model(&models.ScheduleTask{}).Where("id = ? AND description = ?", m.task.ID, before).
				Update("description", mealNames(tx, m.task.ID)).Error; err != nil {
				return nil, err
			}
		}
		out = append(out, k)
	}
	return out, nil
}

// pinNotKid — слот малыша пуст, потому что в дне стоит блюдо не «малышу можно».
func pinNotKid(sp weekplan.SlotPlan) bool {
	for _, r := range sp.Reasons {
		if r.Code == weekplan.ReasonNoSource && r.Params["why"] == weekplan.WhyPinNotKid {
			return true
		}
	}
	return false
}
