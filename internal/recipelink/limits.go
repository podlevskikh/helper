package recipelink

import (
	"errors"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

var (
	errWeek   = errors.New("week limit")
	errBudget = errors.New("budget or call limit")
)

const (
	budgetLock = 7203451 // pg_advisory_xact_lock: резервы идут строго по одному на весь сервер
	// pendingFor — дольше обращение не живёт (modelTimeout и запас): после — считаем нашим сбоем (сервер перезапустили).
	pendingFor = 3 * time.Minute
	resultFor  = 24 * time.Hour // столько лежит готовый черновик: повтор той же ссылки попытку не тратит
	maxPending = 2              // одновременных разборов на дом
)

// weekStart — понедельник 00:00 этой недели в поясе дома.
func weekStart(db *gorm.DB, org uint) time.Time {
	now := clock.OrgNow(db, org)
	y, m, d := now.Date()
	return time.Date(y, m, d-(int(now.Weekday())+6)%7, 0, 0, 0, 0, now.Location())
}

// left — сколько ещё ответов модели осталось на неделе: меньшее из лимитов дома и человека.
func left(db *gorm.DB, org, user uint) (int, error) {
	since := weekStart(db, org)
	used := func(col string, id uint) (int64, error) {
		var n int64
		err := db.Model(&models.RecipeLinkCall{}).Where(col+" = ? AND created_at >= ?", id, since).
			Where("state = ? OR (state = ? AND created_at > ?)", models.RecipeLinkDone, models.RecipeLinkPending, clock.Now().Add(-pendingFor)).
			Count(&n).Error
		return n, err
	}
	byOrg, err := used("organization_id", org)
	if err != nil {
		return 0, err
	}
	byUser, err := used("user_id", user)
	if err != nil {
		return 0, err
	}
	return max(0, WeekLimit-int(max(byOrg, byUser))), nil
}

// ticket — зарезервированное обращение к модели.
type ticket struct{ call, spend uint }

// reserve — занять попытку и деньги до обращения к модели. Всё под одним замком: параллельные запросы видят резервы
// друг друга. joined — точно такой же разбор уже идёт или готов, новый не нужен.
func reserve(db *gorm.DB, cfg Config, org, user uint, key string, worst float64, images int) (t ticket, joined bool, err error) {
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(?)", budgetLock).Error; err != nil {
			return err
		}
		now := clock.Now()
		if c, err := sameCall(tx, org, key); err != nil {
			return err
		} else if c != nil {
			joined = true
			return nil
		}
		n, err := left(tx, org, user)
		if err != nil {
			return err
		}
		if n == 0 {
			return errWeek
		}
		var calls, pending int64
		if err := tx.Model(&models.RecipeLinkCall{}).Where("(organization_id = ? OR user_id = ?) AND created_at >= ?", org, user, weekStart(tx, org)).
			Count(&calls).Error; err != nil {
			return err
		}
		if err := tx.Model(&models.RecipeLinkCall{}).Where("(organization_id = ? OR user_id = ?) AND state = ? AND created_at > ?",
			org, user, models.RecipeLinkPending, now.Add(-pendingFor)).Count(&pending).Error; err != nil {
			return err
		}
		if calls >= weekCalls || pending >= maxPending {
			return errBudget
		}
		ok, err := affordable(tx, cfg, worst)
		if err != nil {
			return err
		}
		if !ok {
			return errBudget
		}
		s := models.RecipeLinkSpend{Model: cfg.Model, Images: images, USD: worst, CreatedAt: now}
		if err := tx.Create(&s).Error; err != nil {
			return err
		}
		c := models.RecipeLinkCall{OrganizationID: org, UserID: user, Key: key, State: models.RecipeLinkPending, CreatedAt: now}
		if err := tx.Create(&c).Error; err != nil {
			return err
		}
		t = ticket{call: c.ID, spend: s.ID}
		return nil
	})
	return t, joined, err
}

// affordable — ещё worst долларов не выйдут ни за потолок месяца, ни за потолок последних суток.
func affordable(db *gorm.DB, cfg Config, worst float64) (bool, error) {
	now := clock.Now().UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	for _, l := range []struct {
		since time.Time
		usd   float64
	}{{month, cfg.MonthlyUSD}, {now.Add(-24 * time.Hour), cfg.MonthlyUSD * dayShare}} {
		var spent float64
		if err := db.Model(&models.RecipeLinkSpend{}).Where("created_at >= ?", l.since).Select("COALESCE(SUM(usd), 0)").Scan(&spent).Error; err != nil {
			return false, err
		}
		if spent+worst > l.usd {
			return false, nil
		}
	}
	return true, nil
}

// sameCall — такой же разбор этого дома за сутки: готовый или идущий прямо сейчас; nil — нет.
func sameCall(db *gorm.DB, org uint, key string) (*models.RecipeLinkCall, error) {
	now := clock.Now()
	var list []models.RecipeLinkCall
	err := db.Where("organization_id = ? AND key = ?", org, key).
		Where("(state = ? AND result <> '' AND created_at > ?) OR (state = ? AND created_at > ?)",
			models.RecipeLinkDone, now.Add(-resultFor), models.RecipeLinkPending, now.Add(-pendingFor)).
		Order("id DESC").Limit(1).Find(&list).Error
	if err != nil || len(list) == 0 {
		return nil, err
	}
	return &list[0], nil
}

// settle — что вышло. Цена неизвестна (обрыв, тайм-аут) — остаётся худший случай: модель могла успеть посчитать.
func settle(db *gorm.DB, t ticket, cfg Config, u usage, state, result string) error {
	if u.known {
		if err := db.Model(&models.RecipeLinkSpend{}).Where("id = ?", t.spend).Updates(map[string]any{
			"usd": cost(cfg.Model, u.in, u.out), "input_tokens": u.in, "output_tokens": u.out, "settled": true}).Error; err != nil {
			return err
		}
	}
	return db.Model(&models.RecipeLinkCall{}).Where("id = ?", t.call).Updates(map[string]any{"state": state, "result": result}).Error
}

// Sweep — раз в час: черновики старше суток стираем, строки попыток старше месяца удаляем (лимиту нужна неделя).
func Sweep(db *gorm.DB) error {
	now := clock.Now()
	if err := db.Model(&models.RecipeLinkCall{}).Where("result <> '' AND created_at < ?", now.Add(-resultFor)).Update("result", "").Error; err != nil {
		return err
	}
	return db.Where("created_at < ?", now.AddDate(0, 0, -30)).Delete(&models.RecipeLinkCall{}).Error
}
