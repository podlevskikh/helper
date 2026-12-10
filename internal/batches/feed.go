package batches

import (
	"errors"
	"log"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/routines"
	"podlevskikh/awesomeProject/internal/shopping"
)

// Детский ужин из семейного (PRD автоплана С3, «как кормим» = часть другой еды): когда в день встаёт детская еда
// FeedFromMeal, каждое её блюдо получает часть «сразу» из еды-источника того же дня — до соли, если рецепт «малышу
// можно» (H3, H4). Не вышло (рецепт нельзя малышу, готовка уже кормит три еды, источника в этот день нет) — у малыша
// остаётся своё блюдо. Только при заведении дня: отменённую часть сверка не возвращает.

func init() { routines.FeedKids = FeedFromMeal }

// FeedFromMeal — части для новых задач kids (детские еды «часть другой еды») дня date.
func FeedFromMeal(db *gorm.DB, org uint, date time.Time, kids []uint) {
	if date.Before(clock.OrgToday(db, org)) {
		return
	}
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := Lock(tx, org); err != nil {
			return err
		}
		fed := false
		for _, id := range kids {
			ok, err := feed(tx, org, date, id)
			if err != nil {
				return err
			}
			fed = fed || ok
		}
		if !fed {
			return nil
		}
		if err := SyncTx(tx, org); err != nil {
			return err
		}
		return shopping.SyncTx(tx, org, nil)
	})
	if err != nil {
		log.Printf("batches: kid meals of org %d, %s: %v", org, date.Format(dateFormat), err)
	}
}

// skip — правило не пускает эту часть: у малыша остаётся своё блюдо.
func skip(err error) bool {
	for _, e := range []error{ErrBadDay, ErrSalty, ErrTooMany, ErrReady, ErrCompleted, ErrPast, ErrNotInMeal} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// feed ставит части в детскую еду kidID. ok — поставили хоть одну.
func feed(tx *gorm.DB, org uint, date time.Time, kidID uint) (bool, error) {
	kid, err := loadMeal(tx, org, kidID)
	if err != nil || kid == nil || kid.Completed || kid.RoutineID == nil {
		return false, err
	}
	var r models.Routine
	if err := tx.First(&r, *kid.RoutineID).Error; err != nil {
		return false, err
	}
	if !r.ForKid || r.FeedMode != models.FeedFromMeal || r.FeedFromRoutineID == nil {
		return false, nil
	}
	var srcID uint
	if err := tx.Model(&models.ScheduleTask{}).Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND schedule_tasks.routine_id = ? AND schedule_tasks.task_type = 'meal' AND schedule_tasks.completed = false AND ds.date = ?",
			org, *r.FeedFromRoutineID, date).Order("schedule_tasks.time, schedule_tasks.id").Limit(1).Pluck("schedule_tasks.id", &srcID).Error; err != nil || srcID == 0 {
		return false, err
	}
	src, err := loadMeal(tx, org, srcID)
	if err != nil || src == nil {
		return false, err
	}
	want, err := slots(tx, kid)
	if err != nil {
		return false, err
	}
	have, err := slots(tx, src)
	if err != nil {
		return false, err
	}
	used := map[uint]bool{}
	fed := false
	for i, k := range want {
		for _, j := range order(k, have, i) {
			rec := have[j].recipe
			if rec == 0 || used[rec] {
				continue
			}
			ok, err := feedOne(tx, src, kid, rec, i)
			if err != nil {
				return fed, err
			}
			if ok {
				used[rec], fed = true, true
				break
			}
		}
	}
	return fed, nil
}

// order — в каком порядке пробовать блюда источника для детского блюда k (номер i): того же типа, тот же номер, остальные.
func order(k slot, have []slot, i int) []int {
	out := []int{}
	seen := map[int]bool{}
	push := func(j int) {
		if j >= 0 && j < len(have) && !seen[j] {
			seen[j] = true
			out = append(out, j)
		}
	}
	if k.row != nil && k.row.DishTypeID != nil {
		for j, h := range have {
			if h.row != nil && h.row.DishTypeID != nil && *h.row.DishTypeID == *k.row.DishTypeID {
				push(j)
			}
		}
	}
	push(i)
	for j := range have {
		push(j)
	}
	return out
}

// feedOne — часть рецепта rec из еды src на место i детской еды. ok=false — правило не пустило.
func feedOne(tx *gorm.DB, src, kid *models.ScheduleTask, rec uint, i int) (bool, error) {
	var r models.Recipe
	if err := tx.Where("organization_id = ?", src.OrganizationID).First(&r, rec).Error; err != nil {
		return false, err
	}
	if !r.FeedsKid() {
		return false, nil
	}
	cook, day, err := cookMeal(tx, src.OrganizationID, src.ID, rec)
	if skip(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	parts, err := cookParts(tx, src.ID, rec)
	if err != nil {
		return false, err
	}
	var c *models.Cook
	if len(parts) > 0 {
		if c, err = cookOf(tx, &parts[0]); err != nil {
			return false, err
		}
	} else {
		c = &models.Cook{OrganizationID: src.OrganizationID, RecipeID: rec, RecipeName: r.Name, TaskID: cook.ID, Date: day,
			Total: servingsOf(tx, cook, rec), State: models.CookPlanned}
	}
	// Готовку заводим только под удачную часть: точка сохранения откатит и её.
	err = tx.Transaction(func(tx *gorm.DB) error {
		if c.ID == 0 {
			if err := tx.Create(c).Error; err != nil {
				return err
			}
		}
		if err := addPart(tx, cook, c, r, kid.ID, i, nil); err != nil {
			return err
		}
		return retotal(tx, c, cook)
	})
	if skip(err) {
		return false, nil
	}
	return err == nil, err
}
