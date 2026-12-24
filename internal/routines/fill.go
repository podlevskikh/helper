package routines

import (
	"log"
	"strings"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipelog"
)

// FillRecipes — рецепты в уже заведённые дни. Блюдо приёма пищи из «Ритма дома», у которого рецепта нет
// (рецептов этого типа не было, когда день заводился), получает рецепт по тому же кругу, что и при заведении дня.
// Зовётся после того, как рецепт завели, поменяли или удалили. Блюда с рецептом (выбранным само или вручную),
// готовое из «на два раза», сделанные задачи и прошлые дни не трогаем. Ошибка — только в журнал: рецепт уже сохранён.
func FillRecipes(db *gorm.DB, orgID uint) {
	if err := db.Transaction(func(tx *gorm.DB) error { return fillRecipes(tx, orgID) }); err != nil {
		log.Printf("routines: fill recipes for org %d: %v", orgID, err)
	}
}

type emptyDish struct {
	DishID     uint
	TaskID     uint
	Position   int
	DishTypeID uint
	RoutineID  uint
	Date       time.Time
}

func fillRecipes(tx *gorm.DB, orgID uint) error {
	if err := recipelog.Tag(tx, recipelog.CauseRecipeEdit, recipelog.ReasonFillEmpty); err != nil {
		return err
	}
	today := clock.OrgToday(tx, orgID)
	var rows []emptyDish
	if err := tx.Raw(`SELECT td.id AS dish_id, td.task_id, td.position, td.dish_type_id, st.routine_id, ds.date
		FROM task_dishes td
		JOIN schedule_tasks st ON st.id = td.task_id
		JOIN daily_schedules ds ON ds.id = st.schedule_id
		WHERE st.organization_id = ? AND st.task_type = 'meal' AND st.routine_id IS NOT NULL AND st.completed = false
		  AND ds.date >= ? AND td.recipe_id IS NULL AND td.batch_id IS NULL AND td.dish_type_id IS NOT NULL
		  AND EXISTS (SELECT 1 FROM recipes r WHERE r.organization_id = st.organization_id AND r.is_active = true
		              AND (r.dish_type_id = td.dish_type_id OR EXISTS (SELECT 1 FROM routine_dishes rd
		                   WHERE rd.routine_id = st.routine_id AND rd.position = td.position AND rd.dish_type_id = td.dish_type_id
		                     AND rd.extra_dish_types @> to_jsonb(r.dish_type_id))))
		  AND (ds.date > ? OR `+notEmptied+`)
		ORDER BY ds.date, st.time, st.id, td.position`, orgID, today, today).Scan(&rows).Error; err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	var ids []uint
	for _, r := range rows {
		ids = append(ids, r.RoutineID)
	}
	var owners []models.Routine
	if err := tx.Select("id", "description").Where("id IN ?", ids).Find(&owners).Error; err != nil {
		return err
	}
	ownText := map[uint]bool{}
	for _, r := range owners {
		ownText[r.ID] = r.Description != ""
	}
	touched := map[uint]bool{}
	ware := models.LoadKitchen(tx, orgID)
	for _, e := range rows {
		// Рецепты, что уже стоят в этом приёме пищи: второе блюдо не повторит первое.
		var have []uint
		if err := tx.Model(&models.TaskDish{}).Where("task_id = ? AND recipe_id IS NOT NULL", e.TaskID).
			Pluck("recipe_id", &have).Error; err != nil {
			return err
		}
		used := map[uint]bool{}
		for _, id := range have {
			used[id] = true
		}
		r := models.Routine{ID: e.RoutineID, OrganizationID: orgID}
		rec := PickRecipeFor(tx, ware, r, models.RoutineDish{Position: e.Position, DishTypeID: e.DishTypeID}, clock.Day(e.Date), used)
		if rec == nil {
			continue
		}
		// Условно: пока выбирали, блюдо могли заполнить вручную.
		res := tx.Model(&models.TaskDish{}).Where("id = ? AND recipe_id IS NULL", e.DishID).Update("recipe_id", rec.ID)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			continue
		}
		if err := tx.Exec("INSERT INTO meal_recipes (schedule_task_id, recipe_id) VALUES (?, ?) ON CONFLICT DO NOTHING",
			e.TaskID, rec.ID).Error; err != nil {
			return err
		}
		if err := tx.Model(&models.ScheduleTask{}).Where("id = ? AND recipe_id IS NULL", e.TaskID).
			Update("recipe_id", rec.ID).Error; err != nil {
			return err
		}
		if !ownText[e.RoutineID] {
			touched[e.TaskID] = true
		}
	}
	// Описание задачи без своего текста — названия блюд, как при заведении дня.
	for taskID := range touched {
		var names []string
		if err := tx.Raw(`SELECT r.name FROM task_dishes td JOIN recipes r ON r.id = td.recipe_id
			WHERE td.task_id = ? ORDER BY td.position, td.id`, taskID).Scan(&names).Error; err != nil {
			return err
		}
		if err := tx.Model(&models.ScheduleTask{}).Where("id = ?", taskID).
			Update("description", strings.Join(names, " · ")).Error; err != nil {
			return err
		}
	}
	return nil
}
