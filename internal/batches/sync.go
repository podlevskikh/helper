package batches

import (
	"errors"
	"log"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/shopping"
)

// step — что сделать с частью и её готовкой, чтобы они отвечали задачам.
type step struct {
	b  models.Batch
	c  models.Cook
	do func(tx *gorm.DB, b *models.Batch, c *models.Cook) error
}

// onPart — шаг, которому готовка не нужна.
func onPart(f func(tx *gorm.DB, b *models.Batch) error) func(tx *gorm.DB, b *models.Batch, c *models.Cook) error {
	return func(tx *gorm.DB, b *models.Batch, _ *models.Cook) error { return f(tx, b) }
}

func markCooked(tx *gorm.DB, b *models.Batch, c *models.Cook) error {
	now := clock.Now()
	c.State, c.CookedAt = models.CookCooked, &now
	if err := saveCook(tx, c.ID, map[string]any{"state": c.State, "cooked_at": c.CookedAt, "answered": c.Answered}); err != nil {
		return err
	}
	b.State = models.BatchCooked
	return save(tx, b)
}

// setState — часть в состояние state. Снова задумана — отметки «приготовили» у готовки нет; снова лежит — приготовлена.
func setState(state string) func(tx *gorm.DB, b *models.Batch, c *models.Cook) error {
	return func(tx *gorm.DB, b *models.Batch, c *models.Cook) error {
		b.State = state
		switch state {
		case models.BatchPlanned:
			c.State, c.CookedAt = models.CookPlanned, nil
			if err := saveCook(tx, c.ID, map[string]any{"state": c.State, "cooked_at": nil}); err != nil {
				return err
			}
		case models.BatchCooked:
			c.State = models.CookCooked
			if err := saveCook(tx, c.ID, map[string]any{"state": c.State}); err != nil {
				return err
			}
		}
		return save(tx, b)
	}
}

// plan — расхождения партий дома с задачами. Без изменений в базе.
func plan(db *gorm.DB, org uint) ([]step, error) {
	today := clock.OrgToday(db, org)
	var list []models.Batch
	if err := db.Where("organization_id = ? AND (state IN ? OR (state = ? AND eat_date >= ? AND base_task_id IS NULL))", org,
		[]string{models.BatchPlanned, models.BatchCooked}, models.BatchDone, today).Order("id").Find(&list).Error; err != nil {
		return nil, err
	}
	cooks, err := models.CooksOf(db, list)
	if err != nil {
		return nil, err
	}
	out := []step{}
	// Задуманная готовка: «всего» — своя еда и части; часть «сразу» раньше своей еды — «готово к» (H1).
	totals := map[uint]models.Halves{}
	whole := map[uint]bool{} // у готовки все части сверены и задуманы — «всего» можно сверять
	ready := map[uint]string{}
	prepTotals := map[uint]models.Halves{}
	for _, b := range list {
		c := cooks[b.CookID]
		if c.Prep { // день заготовки: своей еды нет (prep.go)
			more, err := prepStep(db, org, today, b, c, prepTotals)
			if err != nil {
				return nil, err
			}
			out = append(out, more...)
			continue
		}
		cook, err := loadMeal(db, org, c.TaskID)
		if err != nil {
			return nil, err
		}
		if b.EatTaskID == 0 && b.BestBefore == nil && b.State == models.BatchPlanned { // заготовка из готовки (NEW-04)
			if _, ok := whole[c.ID]; !ok {
				whole[c.ID] = c.State == models.CookPlanned && cook != nil
				if whole[c.ID] {
					totals[c.ID] = servingsOf(db, cook, b.RecipeID)
				}
			}
			switch {
			case cook != nil && cook.Completed && has(cook, b.RecipeID), c.State == models.CookCooked, c.State == models.CookPartial,
				link(org) && cookPassed(db, &c):
				out = append(out, step{b, c, toStock})
				whole[c.ID] = false
			case cook == nil || !has(cook, b.RecipeID):
				out = append(out, step{b, c, onPart(cancel)})
				whole[c.ID] = false
			default:
				totals[c.ID] += b.Servings
			}
			continue
		}
		eat, err := loadMeal(db, org, b.EatTaskID)
		if err != nil {
			return nil, err
		}
		if _, ok := whole[c.ID]; !ok {
			whole[c.ID] = c.State == models.CookPlanned && cook != nil
			if whole[c.ID] {
				totals[c.ID] = servingsOf(db, cook, b.RecipeID)
			}
		}
		if cook != nil && eat != nil && !cook.Completed && b.State != models.BatchDone && b.EatDate.Equal(c.Date) && eat.Time != "" &&
			(cook.Time == "" || eat.Time < cook.Time) && (ready[cook.ID] == "" || eat.Time < ready[cook.ID]) {
			ready[cook.ID] = eat.Time
		}
		add := func(do func(tx *gorm.DB, b *models.Batch, c *models.Cook) error) {
			out = append(out, step{b, c, do})
			whole[c.ID] = false
		}
		cooked := cook != nil && cook.Completed && has(cook, b.RecipeID)
		switch {
		case eat == nil || !holds(db, eat, &b): // еду части убрали или в ней уже другое
			if b.State != models.BatchDone {
				add(onPart(cancel))
			}
		case eat.Completed || b.EatDate.Before(today.AddDate(0, 0, -1)):
			if b.State != models.BatchDone {
				add(setState(models.BatchDone))
			} else if cooked && c.State == models.CookPlanned { // часть «сразу» съели раньше, чем отметили готовку
				add(func(tx *gorm.DB, _ *models.Batch, c *models.Cook) error {
					now := clock.Now()
					c.State, c.CookedAt = models.CookCooked, &now
					return saveCook(tx, c.ID, map[string]any{"state": c.State, "cooked_at": c.CookedAt})
				})
			}
		case b.State == models.BatchDone: // отметку «сделано» сняли
			if cooked || c.CookedAt != nil {
				add(setState(models.BatchCooked))
			} else {
				add(setState(models.BatchPlanned))
			}
		case b.State == models.BatchPlanned && (cook == nil || !has(cook, b.RecipeID)): // готовку отменили или заменили
			if link(org) && cookPassed(db, &c) {
				add(keepCooked) // уже приготовили (П-4): часть в своей еде остаётся готовой (CR-04)
			} else {
				add(onPart(cancel))
			}
		case b.State == models.BatchPlanned && cooked:
			add(markCooked)
		case b.State == models.BatchCooked && !c.Answered && cook != nil && !cook.Completed && has(cook, b.RecipeID):
			add(setState(models.BatchPlanned)) // готовку отметили по ошибке
		default:
			if b.State == models.BatchPlanned {
				// До готовки часть — сколько нужно её еде.
				n := servingsOf(db, eat, b.RecipeID)
				totals[c.ID] += n
				if n != b.Servings {
					out = append(out, step{b, c, func(tx *gorm.DB, b *models.Batch, _ *models.Cook) error {
						b.Servings = n
						return save(tx, b)
					}})
					continue
				}
			} else {
				whole[c.ID] = false
			}
		}
	}
	for _, c := range cooks {
		if whole[c.ID] && totals[c.ID] != c.Total {
			total := totals[c.ID]
			out = append(out, step{c: c, do: func(tx *gorm.DB, _ *models.Batch, c *models.Cook) error {
				c.Total = total
				return saveCook(tx, c.ID, map[string]any{"total_half": total})
			}})
		}
	}
	for id, total := range prepTotals {
		if c := cooks[id]; total != c.Total {
			out = append(out, step{c: c, do: func(tx *gorm.DB, _ *models.Batch, c *models.Cook) error {
				c.Total = total
				return saveCook(tx, c.ID, map[string]any{"total_half": total})
			}})
		}
	}
	more, err := readySteps(db, org, today, ready)
	return append(out, more...), err
}

// prepStep — сверка части готовки дня заготовки. Задуманная готовка: дня заготовки нет — часть отменяется; его отметили
// сделанным — приготовили всё, как задумали. Часть в еду — как «на два раза»; пакет без еды не трогаем. totals — «всего»
// задуманных готовок (пакеты и части с порциями своих еды); нет в totals — сверять нечего.
func prepStep(db *gorm.DB, org uint, today time.Time, b models.Batch, c models.Cook, totals map[uint]models.Halves) ([]step, error) {
	planned := c.State == models.CookPlanned
	if planned {
		var prep models.ScheduleTask
		err := db.Select("id", "completed").Where("task_type = ?", models.TaskPrep).First(&prep, c.TaskID).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound) && HeldPrep != nil && HeldPrep(db, org, c):
			// День заготовки «Не делать», а план ждёт ответа «перенести или пересобрать» (09, С5): готовки ждут с ним.
		case errors.Is(err, gorm.ErrRecordNotFound):
			return []step{{b, c, onPart(cancel)}}, nil
		case err != nil:
			return nil, err
		case prep.Completed:
			return []step{{b, c, func(tx *gorm.DB, _ *models.Batch, c *models.Cook) error {
				// Отметили всю задачу — готовки приготовлены. День «ещё не настал» (сменился пояс дома) не должен
				// валить сверку всего дома: пропускаем шаг, готовка остаётся задуманной.
				if _, err := PrepDone(tx, org, c.ID, nil); err != nil && !errors.Is(err, ErrNotPrepOK) {
					return err
				}
				return nil
			}}}, nil
		}
	}
	if b.EatTaskID == 0 {
		if planned {
			totals[c.ID] += b.Servings
		}
		return nil, nil
	}
	eat, err := loadMeal(db, org, b.EatTaskID)
	if err != nil {
		return nil, err
	}
	switch {
	case eat == nil || !has(eat, b.RecipeID): // еду убрали или в ней уже другое
		if b.State != models.BatchDone {
			return []step{{b, c, onPart(cancel)}}, nil
		}
		return nil, nil
	case eat.Completed || b.EatDate.Before(today.AddDate(0, 0, -1)):
		if b.State != models.BatchDone {
			return []step{{b, c, onPart(func(tx *gorm.DB, b *models.Batch) error {
				b.State = models.BatchDone
				return save(tx, b)
			})}}, nil
		}
		return nil, nil
	case b.State == models.BatchDone: // отметку еды сняли
		return []step{{b, c, onPart(func(tx *gorm.DB, b *models.Batch) error {
			b.State = models.BatchCooked
			if planned {
				b.State = models.BatchPlanned
			}
			return save(tx, b)
		})}}, nil
	}
	if planned {
		n := servingsOf(db, eat, b.RecipeID) // до готовки часть — сколько нужно её еде
		totals[c.ID] += n
		if n != b.Servings {
			return []step{{b, c, onPart(func(tx *gorm.DB, b *models.Batch) error {
				b.Servings = n
				return save(tx, b)
			})}}, nil
		}
	}
	return nil, nil
}

// readySteps — «готово к» у еды, где готовят: want — у каких задач оно должно быть (остальным — пусто). У готовок — то же.
func readySteps(db *gorm.DB, org uint, today time.Time, want map[uint]string) ([]step, error) {
	type row struct {
		ID      uint
		ReadyBy string
	}
	var rows []row
	if err := db.Model(&models.ScheduleTask{}).Select("schedule_tasks.id, schedule_tasks.ready_by").
		Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND ds.date >= ? AND schedule_tasks.completed = false AND (schedule_tasks.ready_by <> '' OR schedule_tasks.id IN ?)",
			org, today, append(keys(want), 0)).Scan(&rows).Error; err != nil {
		return nil, err
	}
	var cookRows []models.Cook
	if err := db.Select("id", "task_id", "ready_by").Where("organization_id = ? AND date >= ? AND state = ? AND (ready_by <> '' OR task_id IN ?)",
		org, today, models.CookPlanned, append(keys(want), 0)).Find(&cookRows).Error; err != nil {
		return nil, err
	}
	out := []step{}
	for _, r := range rows {
		if r.ReadyBy == want[r.ID] {
			continue
		}
		id, at := r.ID, want[r.ID]
		out = append(out, step{do: func(tx *gorm.DB, _ *models.Batch, _ *models.Cook) error {
			return tx.Model(&models.ScheduleTask{}).Where("id = ?", id).Update("ready_by", at).Error
		}})
	}
	for _, c := range cookRows {
		if c.ReadyBy == want[c.TaskID] {
			continue
		}
		id, at := c.ID, want[c.TaskID]
		out = append(out, step{do: func(tx *gorm.DB, _ *models.Batch, _ *models.Cook) error {
			return saveCook(tx, id, map[string]any{"ready_by": at})
		}})
	}
	return out, nil
}

func keys(m map[uint]string) []uint {
	out := make([]uint, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// HeldPrep — готовка дня заготовки, чья задача ушла в слепок «Не делать», ждёт решения плана недели (ставит пакет
// plans). Без него такая готовка отменяется при сверке.
var HeldPrep func(db *gorm.DB, org uint, c models.Cook) bool

// SyncTx приводит партии дома к задачам внутри транзакции изменения меню (под Lock).
func SyncTx(tx *gorm.DB, org uint) error {
	// Отмена одной партии может затронуть другую — повторяем, пока есть расхождения.
	for i := 0; i < 5; i++ {
		steps, err := plan(tx, org)
		if err != nil {
			return err
		}
		if len(steps) == 0 {
			break
		}
		for i := range steps {
			if err := steps[i].do(tx, &steps[i].b, &steps[i].c); err != nil {
				return err
			}
		}
	}
	return syncBases(tx, org) // последним: брони считаются от готового меню и запаса
}

// SyncNow — то же при чтении дня и отметках: ловит всё, что меняет задачи без нас, и подстраивает покупки.
func SyncNow(db *gorm.DB, org uint) {
	dropThaws(db, org)
	steps, err := plan(db, org)
	diff := len(steps) > 0
	if err == nil && !diff {
		var bases []baseStep
		bases, err = planBases(db, org)
		diff = len(bases) > 0
	}
	if err == nil && diff {
		err = db.Transaction(func(tx *gorm.DB) error {
			if err := Lock(tx, org); err != nil {
				return err
			}
			if err := SyncTx(tx, org); err != nil {
				return err
			}
			return shopping.SyncTx(tx, org, nil)
		})
	}
	if err != nil {
		log.Printf("batches: sync org %d: %v", org, err)
	}
}

// ── Прежние задачи «Достать из морозилки» ────────────────────────────────────
// Напоминание убрано 24.12.2026 (решение владелицы): новых таких задач нет. Старые, ещё не сделанные, с сегодняшнего
// дня убирает сверка; сделанные остаются в прошлых днях. Столбцы thaw_* и thawed_at уйдут следующим релизом.

// dropThaws убирает несделанные «Достать» дома с сегодняшнего дня и решения по ним.
func dropThaws(db *gorm.DB, org uint) {
	const open = `organization_id = ? AND thaw_batch_id IS NOT NULL AND completed = false AND schedule_id IN (
		SELECT id FROM daily_schedules WHERE organization_id = ? AND date >= ?)`
	today := clock.OrgToday(db, org)
	var ids []uint
	if db.Model(&models.ScheduleTask{}).Where(open, org, org, today).Pluck("id", &ids).Error != nil || len(ids) == 0 {
		return
	}
	err := db.Transaction(func(tx *gorm.DB) error {
		for _, q := range []string{"DELETE FROM meal_recipes WHERE schedule_task_id IN ?", "DELETE FROM task_zones WHERE schedule_task_id IN ?"} {
			if err := tx.Exec(q, ids).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("id IN ?", ids).Where(open, org, org, today).Delete(&models.ScheduleTask{}).Error; err != nil {
			return err
		}
		return tx.Where("organization_id = ? AND task_id IN ?", org, ids).Delete(&models.TaskDayDecision{}).Error
	})
	if err != nil {
		log.Printf("batches: thaw org %d: %v", org, err)
	}
}

// dropThaw убирает прежнюю задачу «Достать» этой части, если она ещё есть.
func dropThaw(tx *gorm.DB, b *models.Batch) error {
	if b.ThawTaskID == nil {
		return nil
	}
	for _, q := range []string{"DELETE FROM meal_recipes WHERE schedule_task_id = ?", "DELETE FROM task_zones WHERE schedule_task_id = ?"} {
		if err := tx.Exec(q, *b.ThawTaskID).Error; err != nil {
			return err
		}
	}
	// Сначала строка задачи, потом решение — как в решениях по выходному (routines), чтобы не ждать друг друга по кругу.
	var t models.ScheduleTask
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").Where("id = ?", *b.ThawTaskID).Limit(1).Find(&t).Error; err != nil {
		return err
	}
	// Её могли убрать решением на выходной («не делаем»): без партии возвращать нечего.
	if err := tx.Where("organization_id = ? AND task_id = ?", b.OrganizationID, *b.ThawTaskID).Delete(&models.TaskDayDecision{}).Error; err != nil {
		return err
	}
	return tx.Where("id = ? AND completed = false AND thaw_batch_id = ?", *b.ThawTaskID, b.ID).Delete(&models.ScheduleTask{}).Error
}
