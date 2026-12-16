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

// Рецепт, который уже показан, сам не меняется (RT-68, 05.12.2026: «в обед был cabbage soup, а потом рецепт
// поменялся»). Правка повторяющейся задачи убирает её невыполненные дни с сегодняшнего и ставит заново — раньше
// при этом рецепт выбирался заново, наугад. Теперь:
//   - carried: задача, вставшая на место убранной (та же повторяющаяся или новая вместо неё), берёт те же рецепты;
//   - Handover: приём пищи на сегодня убрали, а вместо него уже стоит новый (обед разделили на будни и выходные,
//     новую задачу завели раньше, чем поправили старую), — сегодняшнее блюдо переходит к нему. «Вместо» — регулярная
//     заведена незадолго до убирания (handoverSlack) и такая одна: другой приём пищи того же типа блюда не трогаем
//     (12.12.2026: удалили обед — сегодняшний завтрак получил блюдо обеда);
//   - пустое блюдо сегодняшнего дня, которое опустело не само (рецепт удалили, блюдо убрали), не заполняется
//     наугад (notEmptiedToday).
// Всё это видно в журнале (models.RecipeChange): reason carry_over, handover.

// keepWindow — сколько помним блюда убранных задач (пересборка и новая задача — обычно в одну минуту).
const keepWindow = "24 hours"

// handoverSlack — насколько раньше убирания могла появиться регулярная, вставшая вместо убранной: в приложении
// новую заводят и сразу правят или удаляют старую — в пределах минуты-двух. Раньше — это другой приём пищи
// (завели завтрак, через 10 минут удалили другой завтрак): блюдо ему не передаём. Таких новых регулярных
// с этим типом блюда сегодня больше одной — неясно, какая встала вместо убранной: не передаём никому.
const handoverSlack = "3 minutes"

// carried — рецепт одного из типов блюда (основной и совместимые), который стоял в этот день в задаче, убранной пересборкой, и сейчас нигде в дне
// не стоит. Сначала — своей повторяющейся задачи, потом последней убранной; внутри задачи — в порядке блюд
// (два супа на 1 и 2 порции не меняются местами: смоук RT-68 на выкатке 11). Задача другой регулярной — только
// в то же время (at) и убранная не раньше handoverSlack назад: деление обеда на будни и выходные, а не новая еда
// после удаления другой (QA 12.12.2026: «Alice 1» 07:30 получила блюда удалённой «Alice 2» 10:00).
func carried(tx *gorm.DB, r models.Routine, scheduleID uint, date time.Time, at string, dishTypes []uint, used map[uint]bool) *models.Recipe {
	var ids []uint
	tx.Raw(`SELECT rc.old_recipe_id FROM recipe_changes rc
		JOIN recipes r ON r.id = rc.old_recipe_id
		WHERE rc.organization_id = ? AND rc.task_date = ? AND rc.action = 'removed' AND rc.reason = ?
		  AND rc.created_at > now() - interval '`+keepWindow+`'
		  AND (rc.routine_id = ? OR (rc.task_time = ? AND rc.created_at > now() - interval '`+handoverSlack+`'))
		  AND r.organization_id = ? AND r.is_active = true AND r.dish_type_id IN ?
		  AND NOT EXISTS (SELECT 1 FROM meal_recipes mr JOIN schedule_tasks st ON st.id = mr.schedule_task_id
		                  WHERE st.schedule_id = ? AND mr.recipe_id = r.id)
		ORDER BY COALESCE(rc.routine_id = ?, false) DESC, rc.task_id DESC, rc.id`,
		r.OrganizationID, day(date).Format("2006-01-02"), recipelog.ReasonRebuild, r.ID, at,
		r.OrganizationID, dishTypes, scheduleID, r.ID).Scan(&ids)
	for _, id := range ids {
		if used[id] {
			continue
		}
		var rec models.Recipe
		if tx.First(&rec, id).Error == nil {
			return &rec
		}
	}
	return nil
}

// notEmptied — условие для заполнения пустых блюд в сегодняшнем и прошлых днях: только у задач, где рецепт ещё никто
// не убирал (рецептов этого типа не было, когда день заводился). Опустевшее (удалили рецепт, убрали блюдо) ждёт
// человека. st — задача дня.
const notEmptied = `NOT EXISTS (SELECT 1 FROM recipe_changes rc WHERE rc.task_id = st.id AND rc.action IN ('removed', 'replaced'))`

// dishNames — подпись приёма пищи из названий блюд («Борщ · Котлеты»).
func dishNames(db *gorm.DB, taskID uint) string {
	var ns []string
	db.Model(&models.TaskDish{}).Select("recipes.name").
		Joins("JOIN recipes ON recipes.id = task_dishes.recipe_id").
		Where("task_dishes.task_id = ?", taskID).Order("task_dishes.position").Pluck("recipes.name", &ns)
	return strings.Join(ns, " · ")
}

// Handover — после правки или удаления повторяющейся задачи: блюда сегодняшних приёмов пищи, которые ушли вместе
// с задачей и ни во что не вернулись, переходят к задаче, что встала вместо убранной, — того же типа блюда, из
// повторяющейся задачи, заведённой позже убранной задачи дня и не раньше чем за handoverSlack до убирания, в то же
// время (и такая одна). Её блюдо должно быть выбрано само (не руками, не заменой, не «на два раза») или пустым: время
// еды сегодня прошло, план и подбор его не заполняют (обед делят вечером, QA релиза 20). Передаём одно блюдо на задачу.
// Действующее лицо — из контекста db.
func Handover(db *gorm.DB, orgID uint) {
	today := clock.OrgToday(db, orgID) // день задачи — полночь UTC; в журнале — дата
	var gone []struct {
		OldRecipeID   uint
		DishTypeID    uint
		RoutineID     *uint
		TaskCreatedAt time.Time
		CreatedAt     time.Time
		TaskTime      string
	}
	db.Raw(`SELECT rc.old_recipe_id, rc.dish_type_id, rc.routine_id, rc.task_created_at, rc.created_at, rc.task_time FROM recipe_changes rc
		WHERE rc.organization_id = ? AND rc.task_date = ? AND rc.action = 'removed' AND rc.reason = ?
		  AND rc.created_at > now() - interval '`+keepWindow+`'
		  AND rc.dish_type_id IS NOT NULL AND rc.task_created_at IS NOT NULL AND rc.old_recipe_id IS NOT NULL
		  AND EXISTS (SELECT 1 FROM recipes r WHERE r.id = rc.old_recipe_id AND r.is_active = true)
		  AND NOT EXISTS (SELECT 1 FROM meal_recipes mr JOIN schedule_tasks st ON st.id = mr.schedule_task_id
		                  JOIN daily_schedules ds ON ds.id = st.schedule_id
		                  WHERE ds.organization_id = rc.organization_id AND ds.date = ? AND mr.recipe_id = rc.old_recipe_id)
		ORDER BY rc.id DESC`, orgID, today.Format("2006-01-02"), recipelog.ReasonRebuild, today).Scan(&gone)
	for _, g := range gone {
		var to struct {
			DishID   uint
			TaskID   uint
			RecipeID *uint // nil — блюдо пустое
		}
		err := db.Raw(`SELECT td.id AS dish_id, td.task_id, td.recipe_id FROM task_dishes td
			JOIN schedule_tasks st ON st.id = td.task_id
			JOIN daily_schedules ds ON ds.id = st.schedule_id
			JOIN routines ro ON ro.id = st.routine_id
			WHERE ds.organization_id = ? AND ds.date = ? AND st.completed = false
			  AND td.dish_type_id = ? AND td.recipe_id IS DISTINCT FROM ? AND td.batch_id IS NULL
			  AND st.routine_id IS DISTINCT FROM ? AND ro.created_at > ? AND COALESCE(st.time, '') = ?
			  AND ro.created_at >= ?::timestamptz - interval '`+handoverSlack+`'
			  AND NOT EXISTS (SELECT 1 FROM meal_pins mp WHERE mp.task_id = st.id)
			  AND NOT EXISTS (SELECT 1 FROM meal_swaps ms WHERE ms.task_id = st.id)
			  AND NOT EXISTS (SELECT 1 FROM cooks c WHERE c.task_id = st.id)
			  AND NOT EXISTS (SELECT 1 FROM batches b WHERE b.eat_task_id = st.id)
			  AND NOT EXISTS (SELECT 1 FROM recipe_changes x WHERE x.task_id = st.id
			                  AND (x.reason = ? OR (x.new_recipe_id = td.recipe_id AND x.reason NOT IN ?)))
			  AND (td.recipe_id IS NOT NULL OR NOT EXISTS (SELECT 1 FROM recipe_changes y WHERE y.task_id = st.id
			                                               AND y.action IN ('removed', 'replaced'))) -- опустошили руками — ждёт человека
			ORDER BY ro.created_at DESC, td.position LIMIT 1`,
			orgID, today, g.DishTypeID, g.OldRecipeID, g.RoutineID, g.TaskCreatedAt, g.TaskTime, g.CreatedAt,
			recipelog.ReasonHandover, []string{recipelog.ReasonAutoPick, recipelog.ReasonFillEmpty, recipelog.ReasonCarryOver}).Scan(&to).Error
		if err != nil {
			log.Printf("routines: handover in org %d: %v", orgID, err)
			continue
		}
		if to.DishID == 0 {
			continue
		}
		var fits int64
		db.Raw(`SELECT COUNT(DISTINCT st.routine_id) FROM task_dishes td
			JOIN schedule_tasks st ON st.id = td.task_id
			JOIN daily_schedules ds ON ds.id = st.schedule_id
			JOIN routines ro ON ro.id = st.routine_id
			WHERE ds.organization_id = ? AND ds.date = ? AND td.dish_type_id = ?
			  AND st.routine_id IS DISTINCT FROM ? AND ro.created_at > ? AND COALESCE(st.time, '') = ?
			  AND ro.created_at >= ?::timestamptz - interval '`+handoverSlack+`'`,
			orgID, today, g.DishTypeID, g.RoutineID, g.TaskCreatedAt, g.TaskTime, g.CreatedAt).Scan(&fits)
		if fits != 1 {
			continue
		}
		err = db.Transaction(func(tx *gorm.DB) error {
			if err := recipelog.Tag(tx, recipelog.CauseRoutineEdit, recipelog.ReasonHandover); err != nil {
				return err
			}
			before := dishNames(tx, to.TaskID)
			res := tx.Model(&models.TaskDish{}).Where("id = ? AND recipe_id IS NOT DISTINCT FROM ? AND batch_id IS NULL", to.DishID, to.RecipeID).
				Update("recipe_id", g.OldRecipeID)
			if res.Error != nil || res.RowsAffected == 0 {
				return res.Error
			}
			for _, q := range []struct {
				sql  string
				args []any
			}{
				{"DELETE FROM meal_recipes WHERE schedule_task_id = ? AND recipe_id = ?", []any{to.TaskID, to.RecipeID}},
				{"INSERT INTO meal_recipes (schedule_task_id, recipe_id) VALUES (?, ?) ON CONFLICT DO NOTHING", []any{to.TaskID, g.OldRecipeID}},
				{"UPDATE schedule_tasks SET recipe_id = ? WHERE id = ? AND recipe_id IS NOT DISTINCT FROM ?", []any{g.OldRecipeID, to.TaskID, to.RecipeID}},
				{"UPDATE schedule_tasks SET description = ? WHERE id = ? AND description = ?", []any{dishNames(tx, to.TaskID), to.TaskID, before}},
			} {
				if err := tx.Exec(q.sql, q.args...).Error; err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			log.Printf("routines: handover to task %d: %v", to.TaskID, err)
		}
	}
}
