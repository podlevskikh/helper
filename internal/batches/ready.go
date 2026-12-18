package batches

import (
	"encoding/json"
	"errors"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

// Приготовленное не пропадает (CR-04 PRD «еда без лишнего»; только дома пачки). Часть готовки снимают с еды
// (замена, отмена, «Не делать», удалили распорядок или рецепт, сверка): ещё не приготовлено — отменяется, как раньше;
// уже приготовлено — остаётся порцией без еды (пакет запаса: EatTaskID = 0, «съесть до» по П-1, название-снимок),
// и дальше её ставит план, как части прошлой недели. Приготовлено — отметка или прошло время готовки (П-4).

// cookPassed — время готовки c прошло (П-4: готовое есть в объёме плана и без отметки). День готовки раньше
// сегодняшнего — прошло; сегодня — по «готово к», времени еды готовки или концу дня заготовки.
func cookPassed(tx *gorm.DB, c *models.Cook) bool {
	today := clock.OrgToday(tx, c.OrganizationID)
	day := clock.Day(c.Date.UTC())
	switch {
	case day.Before(today):
		return true
	case day.After(today):
		return false
	}
	var t models.ScheduleTask
	if tx.Select("id", "time", "task_type", "duration").Limit(1).Find(&t, c.TaskID).Error != nil || t.ID == 0 {
		return false
	}
	now := clock.OrgNow(tx, c.OrganizationID)
	if t.TaskType == models.TaskPrep {
		return !now.Before(prepEnd(tx, c.OrganizationID, &t, day))
	}
	at := c.ReadyBy
	if at == "" {
		at = t.Time
	}
	return at != "" && at <= now.Format("15:04")
}

// cookedNow — часть b уже приготовлена: отметили (часть или готовка) или, когда byTime, прошло время готовки.
func cookedNow(tx *gorm.DB, b *models.Batch, byTime bool) (bool, *models.Cook, error) {
	if b.State != models.BatchPlanned && b.State != models.BatchCooked {
		return false, nil, nil
	}
	c, err := cookOf(tx, b)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	if b.State == models.BatchCooked || c.State == models.CookCooked || c.State == models.CookPartial || c.Answered {
		return true, c, nil
	}
	return byTime && c.State == models.CookPlanned && cookPassed(tx, c), c, nil
}

// orphan — приготовленная часть b остаётся порцией без еды: еда, где она стояла, получает прежнее блюдо (keep —
// оставляет то же), «Достать» уходит; размороженная в морозилку не возвращается (24 часа). Строка админу.
func orphan(tx *gorm.DB, b *models.Batch, c *models.Cook, keep bool) error {
	org := b.OrganizationID
	var eat *models.ScheduleTask
	if b.EatTaskID != 0 {
		var err error
		if eat, err = loadMeal(tx, org, b.EatTaskID); err != nil {
			return err
		}
		if eat != nil && has(eat, b.RecipeID) && !eat.Completed && !keep {
			if err := restore(tx, eat, b); err != nil {
				return err
			}
		}
	}
	if err := tx.Model(&models.TaskDish{}).Where("batch_id = ?", b.ID).Update("batch_id", nil).Error; err != nil {
		return err
	}
	thawed := b.Place == models.PlaceFreezer && thawDone(tx, b) != nil
	var thawedAt *time.Time
	if thawed {
		thawedAt = thawDone(tx, b)
	}
	if err := dropThaw(tx, b); err != nil {
		return err
	}
	var rec models.Recipe
	if b.RecipeID != 0 {
		if err := tx.Limit(1).Find(&rec, b.RecipeID).Error; err != nil {
			return err
		}
	}
	place, loc := b.Place, clock.OrgLocation(tx, org)
	var best time.Time
	switch {
	case thawed:
		place = models.PlaceFridge
		best = clock.Day(thawedAt.In(loc).Add(models.ThawHours * time.Hour))
	case place == models.PlaceFreezer:
		best = models.PackLimit(models.PlaceFreezer, c.Date, rec, b.BeforeSalt)
	default:
		place = models.PlaceFridge
		best = models.EatBy(rec, clock.Day(c.Date.UTC()), b.BeforeSalt)
	}
	from := ""
	if eat != nil {
		from = models.MealTitle(eat.Title)
	}
	fromDate := b.EatDate
	b.EatTaskID, b.Position, b.PrevRecipeID, b.EatAdded, b.State, b.ThawTaskID, b.ThawUserID = 0, nil, nil, false, models.BatchInStock, nil, nil
	b.Place, b.BestBefore, b.ThawedAt = place, &best, thawedAt
	if err := tx.Model(&models.Batch{}).Where("id = ?", b.ID).Updates(map[string]any{"eat_task_id": nil, "position": nil,
		"prev_recipe_id": nil, "eat_added": false, "state": models.BatchInStock, "thaw_task_id": nil, "thaw_user_id": nil,
		"place": place, "best_before": best, "thawed_at": thawedAt}).Error; err != nil {
		return err
	}
	if c.State == models.CookPlanned { // готовое есть: готовка приготовлена (П-4)
		now := clock.Now()
		c.State, c.CookedAt, c.Answered = models.CookCooked, &now, true
		if err := saveCook(tx, c.ID, map[string]any{"state": c.State, "cooked_at": now, "answered": true}); err != nil {
			return err
		}
	}
	p := map[string]any{"recipe": b.Label, "servings": b.Servings, "place": place, "best_before": best.Format(dateFormat)}
	if from != "" {
		p["from_date"], p["from_meal"] = fromDate.Format(dateFormat), from
	}
	return note(tx, org, models.NoteOrphan, p, noteRef{batch: b.ID, cook: c.ID})
}

// noteRef — к чему строка.
type noteRef struct{ batch, cook, task uint }

func ptr(id uint) *uint {
	if id == 0 {
		return nil
	}
	return &id
}

// note — строка админу (только дома пачки).
func note(tx *gorm.DB, org uint, code string, params map[string]any, ref noteRef) error {
	if !link(org) {
		return nil
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	return tx.Create(&models.ReadyNote{OrganizationID: org, Code: code, Params: string(raw), BatchID: ptr(ref.batch),
		CookID: ptr(ref.cook), TaskID: ptr(ref.task)}).Error
}

// NoteView — строка админу в ответе.
type NoteView struct {
	ID        uint           `json:"id"`
	Code      string         `json:"code"`
	Params    map[string]any `json:"params"`
	BatchID   *uint          `json:"batch_id,omitempty"`
	CookID    *uint          `json:"cook_id,omitempty"`
	TaskID    *uint          `json:"task_id,omitempty"`
	CreatedAt time.Time      `json:"created_at"`
}

// NoteDays — сколько дней строки видны в «Запасе».
const NoteDays = 7

// Notes — строки админу за последние NoteDays дней, новые первыми; since > 0 — только новее этого id.
func Notes(db *gorm.DB, org uint, since uint) ([]NoteView, error) {
	var rows []models.ReadyNote
	q := db.Where("organization_id = ? AND created_at >= ?", org, clock.Now().AddDate(0, 0, -NoteDays))
	if since > 0 {
		q = q.Where("id > ?", since)
	}
	if err := q.Order("id DESC").Limit(50).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]NoteView, 0, len(rows))
	today := ""
	for _, r := range rows {
		v := NoteView{ID: r.ID, Code: r.Code, Params: map[string]any{}, BatchID: r.BatchID, CookID: r.CookID, TaskID: r.TaskID, CreatedAt: r.CreatedAt}
		_ = json.Unmarshal([]byte(r.Params), &v.Params)
		if r.Code == NoteBought { // «приготовьте до …»: после этого дня плашка ни к чему
			if today == "" {
				today = clock.OrgToday(db, org).Format(dateFormat)
			}
			if until, _ := v.Params["until"].(string); until < today {
				continue
			}
		}
		out = append(out, v)
	}
	return out, nil
}

// LastNote — номер последней строки дома (0 — нет): ответ правки отдаёт строки новее него.
func LastNote(db *gorm.DB, org uint) uint {
	var id uint
	db.Model(&models.ReadyNote{}).Where("organization_id = ?", org).Select("COALESCE(MAX(id), 0)").Scan(&id)
	return id
}

// keepCooked — готовку уже приготовили (прошло время), а её еду убрали или заменили: части в других едах остаются
// там готовыми (П-4), а не возвращают прежнее блюдо.
func keepCooked(tx *gorm.DB, b *models.Batch, c *models.Cook) error {
	c.Answered = true
	return markCooked(tx, b, c)
}

// cancelCookParts — блюдо готовки убирают из её еды: задуманные части отменяются; в домах пачки, если время готовки
// прошло (П-4), части остаются в своих едах готовыми (CR-04).
func cancelCookParts(tx *gorm.DB, list []models.Batch) error {
	for i := range list {
		b := &list[i]
		if link(b.OrganizationID) {
			cooked, c, err := cookedNow(tx, b, true)
			if err != nil {
				return err
			}
			if cooked {
				if err := keepCooked(tx, b, c); err != nil {
					return err
				}
				continue
			}
		}
		if err := cancel(tx, b); err != nil {
			return err
		}
	}
	return nil
}

// ErrTableOnly — блюдо «к столу» (keeps_days = 0): в морозилку его не кладём (П-3).
var ErrTableOnly = errors.New("table_only")

// checkPacks — заготовки из готовки рецепта rec можно: только дома пачки, блюдо морозится и держит вкус (П-3),
// порции каждой — от ½ до предела, заготовок — не больше MaxPrepParts.
func checkPacks(org uint, rec models.Recipe, packs []models.Halves) error {
	if len(packs) == 0 {
		return nil
	}
	switch {
	case !link(org) || len(packs) > models.MaxPrepParts:
		return ErrBadParts
	case !rec.FreezerOK:
		return models.ErrFreezerNotOK
	case keepsDays(rec) < 1:
		return ErrTableOnly
	}
	for _, n := range packs {
		if !models.ValidServings(n) {
			return ErrBadParts
		}
	}
	return nil
}

// toStock — заготовку приготовили: она в запасе со сроком морозилки от дня готовки.
func toStock(tx *gorm.DB, b *models.Batch, c *models.Cook) error {
	var rec models.Recipe
	if b.RecipeID != 0 {
		if err := tx.Limit(1).Find(&rec, b.RecipeID).Error; err != nil {
			return err
		}
	}
	best := models.PackLimit(b.Place, clock.Day(c.Date.UTC()), rec, b.BeforeSalt)
	b.State, b.BestBefore = models.BatchInStock, &best
	return tx.Model(&models.Batch{}).Where("id = ?", b.ID).Updates(map[string]any{"state": models.BatchInStock, "best_before": best}).Error
}

// AddStockPack — новая заготовка из уже приготовленной готовки c (NEW-04: «Вышло больше», остаток, порция без еды):
// сразу в запасе, морозилка, срок от дня готовки.
func AddStockPack(tx *gorm.DB, c *models.Cook, n models.Halves, actor *uint) (*models.Batch, error) {
	var rec models.Recipe
	if c.RecipeID != 0 {
		if err := tx.Limit(1).Find(&rec, c.RecipeID).Error; err != nil {
			return nil, err
		}
	}
	best := models.PackLimit(models.PlaceFreezer, clock.Day(c.Date.UTC()), rec, false)
	b := models.Batch{OrganizationID: c.OrganizationID, CookID: c.ID, RecipeID: c.RecipeID, Label: c.RecipeName, Lang: rec.Lang,
		EatDate: c.Date, Servings: n, Place: models.PlaceFreezer, State: models.BatchInStock, BestBefore: &best, CreatedByUserID: actor}
	if rec.ID != 0 {
		b.Label = rec.Name
	}
	return &b, tx.Create(&b).Error
}
