package batches

import (
	"errors"
	"sort"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

// «Не сделано» у готовки (NEW-08). Без отметки план считает готовку сделанной. С отметкой еды, которые ждут её части,
// пока стоят как были (покупки не меняются), а админ видит «Суп не сварили — обед ср и чт без супа» и выбирает:
//   - «Сварить в ср на 2 обеда» (redo): готовка переезжает в первую такую еду, остальные получают части из неё;
//   - «Подобрать другое» (other): части уходят, в едах снова прежнее блюдо (план дальше подбирает сам).
// «Снять отметку» до выбора — всё как было, двойных покупок нет: ничего не трогали.

var (
	ErrNotMarked = errors.New("not_marked")    // «Не сделано» не отмечено (или уже выбрали вариант)
	ErrBadChoice = errors.New("bad_choice")    // choice — redo | other; redo — в одну из ждущих еды
	ErrNoDepends = errors.New("no_dependents") // «Сварить в …» некуда: готовку не ждёт ни одна еда
)

// NotDoneMeal — еда, которая ждала часть готовки.
type NotDoneMeal struct {
	TaskID   uint          `json:"task_id"`
	Date     string        `json:"date"`
	Time     string        `json:"time,omitempty"`
	Meal     string        `json:"meal"`
	Servings models.Halves `json:"servings"`
	Replaces string        `json:"replaces,omitempty"` // «Сварить в …» плашки «уже куплены»: вместо какого блюда
}

// NotDoneView — что сломалось и что можно сделать.
type NotDoneView struct {
	CookID uint          `json:"cook_id"`
	Recipe string        `json:"recipe"`
	Meals  []NotDoneMeal `json:"meals"` // «обед ср и чт без супа»
	Packs  models.Halves `json:"packs,omitempty"`
	// «Сварить в ср на 2 обеда»: первая ждущая еда и сколько всего; нет — ждущих еды нет.
	Redo *NotDoneMeal `json:"redo,omitempty"`
	// «Подобрать другое», а продукты уже куплены (A3): плашка «… уже куплены. Приготовьте до …» (строка ready_bought).
	Bought *BoughtView `json:"bought,omitempty"`
}

// dependents — части готовки c в будущих неотмеченных едах (кроме своей) и задуманные заготовки.
func dependents(tx *gorm.DB, c *models.Cook) ([]models.Batch, []NotDoneMeal, []models.Batch, error) {
	var list []models.Batch
	if err := tx.Where("cook_id = ? AND state = ?", c.ID, models.BatchPlanned).Order("id").Find(&list).Error; err != nil {
		return nil, nil, nil, err
	}
	today := clock.OrgToday(tx, c.OrganizationID).Format(dateFormat)
	var parts, packs []models.Batch
	var meals []NotDoneMeal
	for _, b := range list {
		if b.EatTaskID == 0 {
			packs = append(packs, b)
			continue
		}
		if !c.Prep && b.EatTaskID == c.TaskID {
			continue
		}
		t, err := loadMeal(tx, c.OrganizationID, b.EatTaskID)
		if err != nil {
			return nil, nil, nil, err
		}
		if t == nil || t.Completed {
			continue
		}
		day, err := dateOf(tx, t.ScheduleID)
		if err != nil {
			return nil, nil, nil, err
		}
		if d := day.Format(dateFormat); d >= today {
			parts = append(parts, b)
			meals = append(meals, NotDoneMeal{TaskID: t.ID, Date: d, Time: t.Time, Meal: models.MealTitle(t.Title), Servings: b.Servings})
		}
	}
	idx := make([]int, len(parts))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool {
		x, y := meals[idx[a]], meals[idx[b]]
		return x.Date+" "+x.Time < y.Date+" "+y.Time
	})
	sp, sm := make([]models.Batch, len(parts)), make([]NotDoneMeal, len(meals))
	for i, j := range idx {
		sp[i], sm[i] = parts[j], meals[j]
	}
	return sp, sm, packs, nil
}

func notDoneView(c *models.Cook, meals []NotDoneMeal, packs []models.Batch) *NotDoneView {
	v := &NotDoneView{CookID: c.ID, Recipe: c.RecipeName, Meals: meals}
	if v.Meals == nil {
		v.Meals = []NotDoneMeal{}
	}
	for _, b := range packs {
		v.Packs += b.Servings
	}
	if len(meals) > 0 {
		r := meals[0]
		for _, m := range meals[1:] {
			r.Servings += m.Servings
		}
		v.Redo = &r
	}
	return v
}

// markable — задуманная готовка дома пачки (приготовленную «Не сделано» не отмечают: есть «Вышло меньше»).
func markable(tx *gorm.DB, org, id uint) (*models.Cook, error) {
	if !link(org) {
		return nil, ErrLinkOff
	}
	c, err := loadCook(tx, org, id)
	if err != nil {
		return nil, err
	}
	if c.State != models.CookPlanned || c.Yield != nil {
		return nil, ErrAnswered
	}
	return c, nil
}

// MarkNotDone — «Не сделано». Повтор ничего не меняет.
func MarkNotDone(tx *gorm.DB, org, id uint) (*NotDoneView, error) {
	c, err := markable(tx, org, id)
	if err != nil {
		return nil, err
	}
	_, meals, packs, err := dependents(tx, c)
	if err != nil {
		return nil, err
	}
	v := notDoneView(c, meals, packs)
	if c.NotDoneAt != nil {
		return v, nil
	}
	now := clock.Now()
	if err := saveCook(tx, c.ID, map[string]any{"not_done_at": now}); err != nil {
		return nil, err
	}
	if len(meals) == 0 {
		return v, nil // готовку ничего не ждёт: строке нечего сказать
	}
	list := make([]map[string]any, 0, len(meals))
	for _, m := range meals {
		list = append(list, map[string]any{"task_id": m.TaskID, "date": m.Date, "meal": m.Meal})
	}
	return v, note(tx, org, models.NoteNotDone, map[string]any{"recipe": c.RecipeName, "meals": list}, noteRef{cook: c.ID})
}

// UnmarkNotDone — «Снять отметку»: план как был (части и заготовки не трогали), строка уходит.
func UnmarkNotDone(tx *gorm.DB, org, id uint) (*models.Cook, error) {
	c, err := markable(tx, org, id)
	if err != nil {
		return nil, err
	}
	if c.NotDoneAt == nil {
		return nil, ErrNotMarked
	}
	if err := tx.Where("cook_id = ? AND code = ?", c.ID, models.NoteNotDone).Delete(&models.ReadyNote{}).Error; err != nil {
		return nil, err
	}
	c.NotDoneAt = nil
	return c, saveCook(tx, c.ID, map[string]any{"not_done_at": nil})
}

// ChooseNotDone — выбор после «Не сделано»: redo (в еду taskID, 0 — первая ждущая) или other.
func ChooseNotDone(tx *gorm.DB, org, id uint, choice string, taskID uint) (*NotDoneView, error) {
	c, err := markable(tx, org, id)
	if err != nil {
		return nil, err
	}
	if c.NotDoneAt == nil {
		return nil, ErrNotMarked
	}
	parts, meals, packs, err := dependents(tx, c)
	if err != nil {
		return nil, err
	}
	v := notDoneView(c, meals, packs)
	switch choice {
	case "other":
		own := boughtKey{date: clock.Day(c.Date.UTC()).Format(dateFormat)}
		var t models.ScheduleTask
		if err := tx.Select("id", "title").Limit(1).Find(&t, c.TaskID).Error; err != nil {
			return nil, err
		}
		if t.ID != 0 {
			own.meal = models.MealTitle(t.Title)
		}
		keys := []boughtKey{own}
		for _, m := range meals {
			keys = append(keys, boughtKey{m.Date, m.Meal})
		}
		for i := range parts {
			if err := dropPart(tx, &parts[i]); err != nil {
				return nil, err
			}
		}
		if v.Bought, err = boughtFor(tx, c, keys); err != nil { // после: в едах снова прежнее блюдо
			return nil, err
		}
	case "redo":
		if len(parts) == 0 {
			return nil, ErrNoDepends
		}
		at := -1
		for i, m := range meals {
			if taskID == 0 && i == 0 || m.TaskID == taskID {
				at = i
				break
			}
		}
		if at < 0 {
			return nil, ErrBadChoice
		}
		rest := []uint{}
		for i := range parts { // части уходят, блюдо в еде остаётся: его готовят там (или ждут из новой готовки)
			if err := unlinkPart(tx, &parts[i]); err != nil {
				return nil, err
			}
			if i != at {
				rest = append(rest, meals[i].TaskID)
			}
		}
		if err := Set(tx, org, meals[at].TaskID, c.RecipeID, rest, nil); err != nil {
			return nil, err
		}
		v.Redo = &meals[at]
	default:
		return nil, ErrBadChoice
	}
	for i := range packs {
		if err := unlinkPart(tx, &packs[i]); err != nil {
			return nil, err
		}
	}
	if err := tx.Where("cook_id = ? AND code = ?", c.ID, models.NoteNotDone).Delete(&models.ReadyNote{}).Error; err != nil {
		return nil, err
	}
	if err := tx.Where("batch_id IN (?) AND code IN ?", tx.Model(&models.Batch{}).Select("id").Where("cook_id = ?", c.ID),
		[]string{models.NoteShort, models.NoteGone}).Delete(&models.ReadyNote{}).Error; err != nil { // «не хватило» — не про «не сделано»
		return nil, err
	}
	if b := v.Bought; b != nil {
		p := map[string]any{"recipe": b.Recipe, "recipe_id": b.RecipeID, "products": b.Products, "until": b.Until}
		ref := noteRef{cook: c.ID}
		if b.Redo != nil {
			p["redo"] = b.Redo
			ref.task = b.Redo.TaskID
		}
		if err := note(tx, org, NoteBought, p, ref); err != nil {
			return nil, err
		}
	}
	return v, saveCook(tx, c.ID, map[string]any{"state": models.CookCancelled})
}

// unlinkPart — часть или заготовка уходит, блюдо в еде остаётся (без источника).
func unlinkPart(tx *gorm.DB, b *models.Batch) error {
	if err := tx.Model(&models.TaskDish{}).Where("batch_id = ?", b.ID).Update("batch_id", nil).Error; err != nil {
		return err
	}
	if err := dropThaw(tx, b); err != nil {
		return err
	}
	b.State, b.Servings = models.BatchCancelled, 0
	return save(tx, b)
}
