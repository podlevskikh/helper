package recipelink

import (
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/auth"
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

// weekStart — понедельник 00:00 этой недели. По UTC, а не по поясу дома: пояс меняют в настройках, и вместе с ним
// обнулялся бы лимит.
func weekStart() time.Time {
	y, m, d := clock.Now().UTC().Date()
	t := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	return t.AddDate(0, 0, -(int(t.Weekday())+6)%7)
}

// personKey — отпечаток почты удалённого аккаунта. Саму почту не храним.
func personKey(email string) string {
	return auth.MAC("recipe-link-limit", strings.ToLower(strings.TrimSpace(email)))
}

// weekUse — неделя: ответов модели, всех обращений, долларов.
type weekUse struct {
	Done  int
	Calls int
	USD   float64
}

// used — неделя дома и неделя человека (во всех его домах, и удалённых тоже).
func used(db *gorm.DB, org, user uint) (byOrg, byUser weekUse, err error) {
	var u models.User
	if err = db.Select("id", "email").First(&u, user).Error; err != nil {
		return
	}
	sum := func(out *weekUse, where string, args ...any) error {
		return db.Model(&models.RecipeLinkCall{}).Where("created_at >= ?", weekStart()).Where(where, args...).
			Select("COUNT(*) AS calls, COALESCE(SUM(usd), 0) AS usd, COUNT(*) FILTER (WHERE state IN (?, ?) OR (state = ? AND created_at > ?)) AS done",
				models.RecipeLinkDone, models.RecipeLinkSpent, models.RecipeLinkPending, clock.Now().Add(-pendingFor)).Scan(out).Error
	}
	if err = sum(&byOrg, "organization_id = ?", org); err == nil {
		err = sum(&byUser, "(user_id = ? OR (user_id = 0 AND key = ?))", user, personKey(u.Email))
	}
	return
}

// left — сколько ещё ответов модели осталось на неделе: меньшее из лимитов дома и человека.
func left(db *gorm.DB, org, user uint) (int, error) {
	o, u, err := used(db, org, user)
	return max(0, WeekLimit-max(o.Done, u.Done)), err
}

// ForgetHome — дом удаляют: черновики стираем, попытки людей остаются без дома.
func ForgetHome(tx *gorm.DB, org uint) error {
	return tx.Model(&models.RecipeLinkCall{}).Where("organization_id = ?", org).Updates(map[string]any{"organization_id": 0, "result": ""}).Error
}

// ForgetPerson — аккаунт удаляют: вместо человека остаётся отпечаток почты (Sweep сотрёт, когда лимит недели кончится).
func ForgetPerson(tx *gorm.DB, user uint) error {
	var u models.User
	if err := tx.Select("id", "email").First(&u, user).Error; err != nil {
		return err
	}
	return tx.Model(&models.RecipeLinkCall{}).Where("user_id = ?", user).
		Updates(map[string]any{"user_id": 0, "key": personKey(u.Email), "result": ""}).Error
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
		o, u, err := used(tx, org, user)
		if err != nil {
			return err
		}
		if max(o.Done, u.Done) >= WeekLimit {
			return errWeek
		}
		var pending int64
		if err := tx.Model(&models.RecipeLinkCall{}).Where("(organization_id = ? OR user_id = ?) AND state = ? AND created_at > ?",
			org, user, models.RecipeLinkPending, now.Add(-pendingFor)).Count(&pending).Error; err != nil {
			return err
		}
		if max(o.Calls, u.Calls) >= weekCalls || pending >= maxPending ||
			max(o.USD, u.USD)+worst > max(cfg.MonthlyUSD*weekShare, minCalls*worst) {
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
		c := models.RecipeLinkCall{OrganizationID: org, UserID: user, Key: key, State: models.RecipeLinkPending, USD: worst, CreatedAt: now}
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
	call := map[string]any{"state": state, "result": result}
	if u.known {
		usd := cost(cfg.Model, u.in, u.out)
		call["usd"] = usd
		if err := db.Model(&models.RecipeLinkSpend{}).Where("id = ?", t.spend).Updates(map[string]any{
			"usd": usd, "input_tokens": u.in, "output_tokens": u.out, "settled": true}).Error; err != nil {
			return err
		}
	}
	return db.Model(&models.RecipeLinkCall{}).Where("id = ?", t.call).Updates(call).Error
}

// Sweep — раз в час: черновики старше суток стираем, строки попыток старше месяца удаляем, а отпечатки удалённых
// аккаунтов — как только кончится неделя лимита.
func Sweep(db *gorm.DB) error {
	now := clock.Now()
	if err := db.Model(&models.RecipeLinkCall{}).Where("result <> '' AND created_at < ?", now.Add(-resultFor)).Update("result", "").Error; err != nil {
		return err
	}
	return db.Where("created_at < ? OR (user_id = 0 AND created_at < ?)", now.AddDate(0, 0, -30), weekStart()).Delete(&models.RecipeLinkCall{}).Error
}
