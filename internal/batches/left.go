package batches

import (
	"errors"

	"podlevskikh/awesomeProject/internal/clock"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
)

// «Осталось N» у пакета в запасе (CR-09 PRD «еда без лишнего», только дома пачки). 0 — закончилось.
// Если пакет отдан еде и теперь его на неё не хватает, пакет уходит из еды: там снова прежнее блюдо (подбор замены
// планом — за планом недели), админу строка ready_gone.

// ErrBadLeft — «осталось» больше, чем было, или меньше нуля.
var ErrBadLeft = errors.New("bad_left")

// LeftResult — что стало с пакетом.
type LeftResult struct {
	Pack    *models.Batch
	Dropped bool // ушёл из еды: на неё не хватает
}

// PackLeft — у пакета id осталось n порций (половинки). Повтор с тем же числом ничего не меняет. canPlan — человек
// правит меню (manage_schedule): без него пакет из еды не снять (ErrPackInMeal), как в ClosePack.
func PackLeft(tx *gorm.DB, org, id uint, n models.Halves, canPlan bool) (*LeftResult, error) {
	if !link(org) {
		return nil, ErrLinkOff
	}
	if err := SyncTx(tx, org); err != nil {
		return nil, err
	}
	b, err := lockPack(tx, org, id)
	if err != nil {
		return nil, err
	}
	switch b.State {
	case models.BatchInStock, models.BatchPlanned, models.BatchCooked, models.BatchBase:
	default:
		return nil, models.ErrPackTaken
	}
	if n < 0 || n > b.Servings {
		return nil, ErrBadLeft
	}
	res := &LeftResult{Pack: b}
	if n == b.Servings {
		return res, nil
	}
	if n == 0 && models.PackExpired(*b, clock.Now(), clock.OrgLocation(tx, org)) {
		return nil, models.ErrExpired // просроченную — «Выбросили», а не «Съели»
	}
	drop := b.EatTaskID != 0 && (n == 0 || n < needOf(tx, org, b))
	if b.BaseTaskID != nil && !holdsBase(b) {
		if err := freeBase(tx, b); err != nil {
			return nil, err
		}
	}
	if b.BaseTaskID != nil { // отложена для блюда: хватит ли ему того, что осталось
		ok, err := baseEnough(tx, b, n)
		if err != nil {
			return nil, err
		}
		if !ok {
			if !canPlan {
				return nil, ErrPackInMeal
			}
			if err := freeBase(tx, b); err != nil {
				return nil, err
			}
		}
	}
	if drop && !canPlan {
		return nil, ErrPackInMeal
	}
	if n > 0 && b.CookID != 0 { // съеденная доля — соседней партией: остаток готовки её не потеряет (NEW-03)
		eaten := models.Batch{OrganizationID: b.OrganizationID, CookID: b.CookID, RecipeID: b.RecipeID, Label: b.Label, Lang: b.Lang,
			Place: b.Place, BestBefore: b.BestBefore, EatDate: b.EatDate, State: models.BatchEaten, Servings: b.Servings - n}
		if err := tx.Create(&eaten).Error; err != nil {
			return nil, err
		}
	}
	if drop {
		p := map[string]any{"recipe": b.Label, "servings": n}
		eatID := b.EatTaskID
		if eat, err := loadMeal(tx, org, eatID); err == nil && eat != nil {
			p["date"], p["meal"] = b.EatDate.Format(dateFormat), models.MealTitle(eat.Title)
		}
		if err := release(tx, b); err != nil {
			return nil, err
		}
		res.Dropped = true
		if err := note(tx, org, models.NoteGone, p, noteRef{batch: b.ID, cook: b.CookID, task: eatID}); err != nil {
			return nil, err
		}
	}
	b.Servings = n
	upd := map[string]any{"servings_half": n}
	if n == 0 { // закончилось: порции пакета в базе не обнуляем — по ним считается остаток готовки (NEW-03)
		b.State, upd = models.BatchEaten, map[string]any{"state": models.BatchEaten}
	}
	return res, tx.Model(&models.Batch{}).Where("id = ?", b.ID).Updates(upd).Error
}

// needOf — сколько порций ждёт еда, которой отдан пакет (не больше пакета).
func needOf(tx *gorm.DB, org uint, b *models.Batch) models.Halves {
	eat, err := loadMeal(tx, org, b.EatTaskID)
	if err != nil || eat == nil || b.RecipeID == 0 {
		return b.Servings
	}
	return min(b.Servings, servingsOf(tx, eat, b.RecipeID))
}

// PiecesLeft — «Осталось N штук» у пакета (cook = false) или готовки (cook = true) в порциях (NEW-05).
// Не штучное блюдо — ErrBadLeft.
func PiecesLeft(db *gorm.DB, org, id uint, cook bool, n int) (models.Halves, error) {
	var recipe uint
	if cook {
		c, err := loadCook(db, org, id)
		if err != nil {
			return 0, err
		}
		recipe = c.RecipeID
	} else {
		b, err := loadPack(db, org, id)
		if err != nil {
			return 0, err
		}
		recipe = b.RecipeID
	}
	var rec models.Recipe
	if recipe != 0 {
		if err := db.Where("organization_id = ?", org).Limit(1).Find(&rec, recipe).Error; err != nil {
			return 0, err
		}
	}
	if rec.Pieces() == 0 || n < 0 {
		return 0, ErrBadLeft
	}
	return models.HalvesOfPiecesLeft(n, rec.Pieces()), nil
}
