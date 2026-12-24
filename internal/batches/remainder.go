package batches

import (
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

// Остаток готовки (NEW-03 PRD «еда без лишнего», только дома пачки): вышло (или задумали) минус съеденные части и
// пакеты в запасе. Своя еда готовки и часть считаются съеденными, когда прошло время их еды (П-4: план по
// умолчанию выполнен). Вкладка «Холодильник» показывает готовки с остатком.

// CookMeal — еда, которую кормит готовка.
type CookMeal struct {
	TaskID   uint          `json:"task_id"`
	Date     string        `json:"date"`
	Time     string        `json:"time"`
	Meal     string        `json:"meal"`
	Servings models.Halves `json:"servings"`
	Eaten    bool          `json:"eaten"`
	Own      bool          `json:"own,omitempty"` // своя еда готовки
	partID   uint
}

// CookStock — готовка с остатком на вкладке «Холодильник».
type CookStock struct {
	CookID   uint          `json:"cook_id"`
	RecipeID uint          `json:"recipe_id"`
	Recipe   string        `json:"recipe"`
	Date     string        `json:"date"`
	Total    models.Halves `json:"total"`
	Left     models.Halves `json:"left"`
	EatBy    string        `json:"eat_by"`
	Meals    []CookMeal    `json:"meals"`
	// Штучное блюдо (NEW-05): осталось штук («Вафли: 6 шт.»).
	PiecesPerServing int `json:"pieces_per_serving,omitempty"`
	LeftPieces       int `json:"left_pieces,omitempty"`
}

// CookStockDays — готовки старше стольких дней на вкладке не показываем: окно порции (П-1) не длиннее.
const CookStockDays = 3

// mealPassed — время еды прошло (или её отметили).
func mealPassed(tx *gorm.DB, org uint, t *models.ScheduleTask, day time.Time) bool {
	if t.Completed {
		return true
	}
	return !(models.PackMeal{Date: day, Time: t.Time, Loc: clock.OrgLocation(tx, org)}).At().After(clock.Now())
}

// remainder — сколько осталось у готовки c и чьи еды она кормит.
func remainder(tx *gorm.DB, c *models.Cook) (left models.Halves, meals []CookMeal, err error) {
	org := c.OrganizationID
	made := c.Total
	if c.Yield != nil {
		made = *c.Yield
	}
	used := models.Halves(0)
	meals = []CookMeal{}
	if !c.Prep {
		if own, err := loadMeal(tx, org, c.TaskID); err == nil && own != nil {
			day := clock.Day(c.Date.UTC())
			m := CookMeal{TaskID: own.ID, Date: day.Format(dateFormat), Time: own.Time, Meal: models.MealTitle(own.Title),
				Servings: servingsOf(tx, own, c.RecipeID), Own: true}
			m.Eaten = mealPassed(tx, org, own, day)
			meals = append(meals, m)
		}
	}
	var parts []models.Batch
	// done — еду отметили или день прошёл (SyncTx); discarded — выброшенная заготовка: из кастрюли её тоже нет.
	if err := tx.Where("cook_id = ? AND state IN ?", c.ID, []string{models.BatchPlanned, models.BatchCooked, models.BatchEaten,
		models.BatchInStock, models.BatchBase, models.BatchDone, models.BatchDiscarded}).
		Order("eat_date, id").Find(&parts).Error; err != nil {
		return 0, nil, err
	}
	for _, b := range parts {
		if b.EatTaskID == 0 || b.State == models.BatchInStock || b.State == models.BatchDiscarded {
			if b.BestBefore != nil || b.State == models.BatchInStock || b.State == models.BatchDiscarded {
				used += b.Servings // пакет в запасе — уже не в кастрюле
			}
			continue
		}
		t, err := loadMeal(tx, org, b.EatTaskID)
		if err != nil || t == nil {
			continue
		}
		day := clock.Day(b.EatDate.UTC())
		m := CookMeal{TaskID: t.ID, Date: day.Format(dateFormat), Time: t.Time, Meal: models.MealTitle(t.Title), Servings: b.Servings,
			Eaten: b.State == models.BatchEaten || b.State == models.BatchDone || mealPassed(tx, org, t, day), partID: b.ID}
		meals = append(meals, m)
	}
	for _, m := range meals {
		if m.Eaten {
			used += m.Servings
		}
	}
	return max(0, made-used), meals, nil
}

// CookStocks — готовки дома с остатком (приготовленные; П-4 — и неотмеченные, чьё время прошло), новые первыми.
func CookStocks(db *gorm.DB, org uint) ([]CookStock, error) {
	out := []CookStock{}
	if !link(org) {
		return out, nil
	}
	from := clock.OrgToday(db, org).AddDate(0, 0, -CookStockDays)
	var list []models.Cook
	if err := db.Where("organization_id = ? AND task_id <> 0 AND date >= ? AND state IN ?", org, from,
		[]string{models.CookCooked, models.CookPartial, models.CookPlanned}).Order("date DESC, id DESC").Find(&list).Error; err != nil {
		return nil, err
	}
	for i := range list {
		c := &list[i]
		if c.State == models.CookPlanned && !cookPassed(db, c) {
			continue
		}
		left, meals, err := remainder(db, c)
		if err != nil {
			return nil, err
		}
		if left <= 0 {
			continue
		}
		rec, _ := recipeOf(db, c)
		out = append(out, CookStock{CookID: c.ID, RecipeID: c.RecipeID, Recipe: rec.Name, Date: clock.Day(c.Date.UTC()).Format(dateFormat),
			Total: c.Total, Left: left, EatBy: adultEatBy(rec, clock.Day(c.Date.UTC())).Format(dateFormat), Meals: meals,
			PiecesPerServing: rec.Pieces(), LeftPieces: models.PiecesOf(left, rec.Pieces())})
	}
	return out, nil
}

// CookLeftResult — что сделали по «Осталось N».
type CookLeftResult struct {
	Cook  *models.Cook
	Left  models.Halves
	Extra *models.Batch // лишнее сверх будущих еды — в холодильник без еды (план поставит сам)
}

// CookLeft — у готовки id осталось n порций (отметка mark — для повтора). Будущим едам не хватает — снимаем с конца,
// детские последними (как «Вышло меньше»); больше, чем им нужно, — лишнее в холодильник без еды.
func CookLeft(tx *gorm.DB, org, id uint, n models.Halves, mark string, actor *uint) (*CookLeftResult, error) {
	if !link(org) {
		return nil, ErrLinkOff
	}
	if n < 0 || n > MaxYield {
		return nil, ErrBadLeft
	}
	c, err := loadCook(tx, org, id)
	if err != nil {
		return nil, err
	}
	if mark != "" && c.LeftMark == mark {
		left, _, err := remainder(tx, c)
		return &CookLeftResult{Cook: c, Left: left}, err
	}
	if c.State == models.CookPlanned {
		if !cookPassed(tx, c) {
			return nil, ErrNotYet
		}
		if err := cookAll(tx, c); err != nil {
			return nil, err
		}
	}
	left, meals, err := remainder(tx, c)
	if err != nil {
		return nil, err
	}
	need := models.Halves(0)
	future := []models.Batch{}
	for _, m := range meals {
		if m.Eaten {
			continue
		}
		need += m.Servings
		if m.partID != 0 {
			var b models.Batch
			if tx.First(&b, m.partID).Error == nil {
				future = append(future, b)
			}
		}
	}
	res := &CookLeftResult{Cook: c, Left: n}
	switch {
	case n < need:
		if err := trimParts(tx, org, future, need-n); err != nil {
			return nil, err
		}
	case n > need:
		if res.Extra, err = fridgePack(tx, c, n-need, actor); err != nil {
			return nil, err
		}
	}
	yield := c.Total
	if c.Yield != nil {
		yield = *c.Yield
	}
	yield += n - left // вышло = съели + пакеты + осталось
	c.Yield, c.LeftMark = &yield, mark
	return res, saveCook(tx, c.ID, map[string]any{"yield_half": yield, "left_mark": mark})
}

// fridgePack — n порций готовки c в холодильник без еды, «съесть до» по окну порции (П-1).
func fridgePack(tx *gorm.DB, c *models.Cook, n models.Halves, actor *uint) (*models.Batch, error) {
	rec, err := recipeOf(tx, c)
	if err != nil {
		return nil, err
	}
	return fridgePackAs(tx, c, rec, n, actor, models.NoteOrphan)
}

// fridgePackAs — fridgePack со строкой админу code (NoteOrphan — остаток, NoteMore — «Вышло больше»).
func fridgePackAs(tx *gorm.DB, c *models.Cook, rec models.Recipe, n models.Halves, actor *uint, code string) (*models.Batch, error) {
	best := adultEatBy(rec, clock.Day(c.Date.UTC()))
	b := models.Batch{OrganizationID: c.OrganizationID, CookID: c.ID, RecipeID: c.RecipeID, Label: rec.Name, Lang: rec.Lang,
		EatDate: c.Date, Servings: n, Place: models.PlaceFridge, State: models.BatchInStock, BestBefore: &best, CreatedByUserID: actor}
	if err := tx.Create(&b).Error; err != nil {
		return nil, err
	}
	return &b, note(tx, c.OrganizationID, code, map[string]any{"recipe": rec.Name, "servings": n,
		"place": models.PlaceFridge, "best_before": best.Format(dateFormat)}, noteRef{batch: b.ID, cook: c.ID})
}
