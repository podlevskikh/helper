package batches

import (
	"encoding/json"
	"errors"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

// «Вернуть» ответ «Вышло N» (макет X1–X4): порции частей и заготовок, лишнее и рецепт — как до ответа. Безопасно
// только пока с ответа ничего не трогали: каждая часть и заготовка в том же виде, что после ответа, еды частей не
// отмечены; иначе 409 — приложение кнопку не покажет.

// ErrUndoUnsafe — отменить нельзя: порцию уже съели, переставили или поменяли.
var ErrUndoUnsafe = errors.New("undo_unsafe")

// partState — часть или заготовка: как была и как стала.
type partState struct {
	ID       uint          `json:"id"`
	Servings models.Halves `json:"servings"`
	State    string        `json:"state"`
	Eat      uint          `json:"eat"`
}

// yieldUndo — снимок до ответа и после него.
type yieldUndo struct {
	At          time.Time     `json:"at"`
	State       string        `json:"state"`
	Total       models.Halves `json:"total"`
	Before      []partState   `json:"before"`
	After       []partState   `json:"after"`
	Created     []uint        `json:"created"` // заведённые ответом (лишнее в еду или морозилку)
	RecipeID    uint          `json:"recipe_id"`
	RecipeServ  int           `json:"recipe_servings"`
	RecipeYield string        `json:"recipe_yield_last"`
	dropped     bool
}

func partsOf(tx *gorm.DB, c *models.Cook) ([]partState, error) {
	var list []models.Batch
	if err := tx.Where("cook_id = ?", c.ID).Order("id").Find(&list).Error; err != nil {
		return nil, err
	}
	out := make([]partState, 0, len(list))
	for _, b := range list {
		out = append(out, partState{ID: b.ID, Servings: b.Servings, State: b.State, Eat: b.EatTaskID})
	}
	return out, nil
}

// snapshot — как было до ответа (после того как готовку сочли приготовленной).
func snapshot(tx *gorm.DB, c *models.Cook, rec models.Recipe) (*yieldUndo, error) {
	before, err := partsOf(tx, c)
	return &yieldUndo{At: clock.Now(), State: c.State, Total: c.Total, Before: before, RecipeID: rec.ID, RecipeServ: rec.Servings,
		RecipeYield: rec.YieldLast}, err
}

// finish — как стало после ответа: новые партии и состояния.
func (u *yieldUndo) finish(tx *gorm.DB, c *models.Cook) error {
	after, err := partsOf(tx, c)
	if err != nil {
		return err
	}
	u.After = after
	had := map[uint]partState{}
	for _, p := range u.Before {
		had[p.ID] = p
	}
	for _, p := range after {
		old, ok := had[p.ID]
		if !ok {
			u.Created = append(u.Created, p.ID)
		} else if old.Eat != 0 && p.Eat == 0 || old.State != models.BatchCancelled && p.State == models.BatchCancelled && old.Eat != 0 {
			u.dropped = true
		}
	}
	return nil
}

func (u *yieldUndo) json() string {
	if u.dropped { // часть ушла из еды (там снова прежнее блюдо) — вернуть её в еду сами не беремся
		return ""
	}
	b, _ := json.Marshal(u)
	return string(b)
}

// UndoYield — «Вернуть» ответ «Вышло N» у готовки id.
func UndoYield(tx *gorm.DB, org, id uint) (*models.Cook, error) {
	if !link(org) {
		return nil, ErrLinkOff
	}
	c, err := loadCook(tx, org, id)
	if err != nil {
		return nil, err
	}
	if c.Yield == nil || c.YieldUndo == "" {
		return nil, ErrUndoUnsafe
	}
	var u yieldUndo
	if err := json.Unmarshal([]byte(c.YieldUndo), &u); err != nil {
		return nil, ErrUndoUnsafe
	}
	now, err := partsOf(tx, c)
	if err != nil {
		return nil, err
	}
	after := map[uint]partState{}
	for _, p := range u.After {
		after[p.ID] = p
	}
	if len(now) != len(u.After) {
		return nil, ErrUndoUnsafe
	}
	for _, p := range now {
		if a, ok := after[p.ID]; !ok || a != p {
			return nil, ErrUndoUnsafe // с ответа часть или заготовку трогали
		}
		if p.Eat != 0 && p.State != models.BatchCancelled {
			if t, err := loadMeal(tx, org, p.Eat); err != nil || t == nil || t.Completed {
				return nil, errOr(err, ErrUndoUnsafe)
			}
		}
	}
	created := map[uint]bool{}
	for _, id := range u.Created {
		created[id] = true
		var b models.Batch
		if err := tx.First(&b, id).Error; err != nil {
			return nil, err
		}
		if b.EatTaskID != 0 { // лишнее в еду — еда снова с прежним блюдом, без строки
			if err := dropPartQuiet(tx, &b); err != nil {
				return nil, err
			}
		}
		if err := tx.Model(&models.Batch{}).Where("id = ?", id).Update("state", models.BatchCancelled).Error; err != nil {
			return nil, err
		}
	}
	for _, p := range u.Before {
		if created[p.ID] {
			continue
		}
		var b models.Batch
		if err := tx.First(&b, p.ID).Error; err != nil {
			return nil, err
		}
		b.Servings, b.State = p.Servings, p.State
		if err := save(tx, &b); err != nil {
			return nil, err
		}
		if b.EatTaskID != 0 {
			if err := syncThaw(tx, &b); err != nil {
				return nil, err
			}
		}
	}
	if u.RecipeID != 0 {
		if err := tx.Model(&models.Recipe{}).Where("id = ?", u.RecipeID).Updates(map[string]any{"servings": u.RecipeServ,
			"yield_last": u.RecipeYield}).Error; err != nil {
			return nil, err
		}
	}
	if err := tx.Where("cook_id = ? AND created_at >= ?", c.ID, u.At).Delete(&models.ReadyNote{}).Error; err != nil {
		return nil, err
	}
	c.Yield, c.Pieces, c.State, c.Total = nil, nil, u.State, u.Total
	return c, saveCook(tx, c.ID, map[string]any{"yield_half": nil, "pieces": nil, "state": u.State, "total_half": u.Total,
		"extra_to": "", "extra_half": 0, "extra_task_id": nil, "yield_undo": ""})
}

// dropPartQuiet — dropPart без строки админу (отмена ответа).
func dropPartQuiet(tx *gorm.DB, b *models.Batch) error {
	if err := dropPart(tx, b); err != nil {
		return err
	}
	return tx.Where("batch_id = ? AND code IN ?", b.ID, []string{models.NoteShort, models.NoteGone}).Delete(&models.ReadyNote{}).Error
}

// ErrNotDiscarded — вернуть можно только выброшенную порцию.
var ErrNotDiscarded = errors.New("not_discarded")

// ReopenPack — «Вернуть» после «Выбросить» (макет A5, детская порция): порция снова в запасе, если её не трогали.
func ReopenPack(tx *gorm.DB, org, id uint) (*models.Batch, error) {
	if !link(org) {
		return nil, ErrLinkOff
	}
	var b models.Batch
	if err := tx.Where("organization_id = ? AND best_before IS NOT NULL", org).First(&b, id).Error; err != nil {
		return nil, err
	}
	if b.State != models.BatchDiscarded || b.EatTaskID != 0 {
		return nil, ErrNotDiscarded
	}
	b.State = models.BatchInStock
	return &b, tx.Model(&models.Batch{}).Where("id = ? AND state = ?", b.ID, models.BatchDiscarded).Update("state", models.BatchInStock).Error
}
