// Package plans — план недели в базе (PRD автоплана 6.1, 6.5, 6.6, С5, 8.1, 8.3; задача 09).
//
// План — единственный источник правды о меню недели, пока она не прошла. Задачи дней — его проекция: Sync ставит в
// заведённые дни то, что решил план, и сверяет дни с планом. Расхождение он молча не отменяет: ручная правка дня
// закрепляет слот, остальное помечает план «нужно пересобрать».
//
// Порядок блокировок (как у всех, кто меняет меню): shopping.LockLive → посуда (models.LockKitchenEquipment) → batches.Lock →
// план недели (lockWeek) → routines.LockDay. Неделя пишется по дням, а не одной транзакцией.
package plans

import (
	"encoding/json"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// Rules — правила кухни дома (PRD 6.7) и расписание сборки (задача 10).
type Rules struct {
	// Autoplan — автоплан включён: дни недели без плана ждут его («соберётся в чт»), утверждённый план идёт в дни.
	Autoplan        bool `json:"autoplan"`
	BudgetMin       int  `json:"budget_min"`
	FreshDinners    int  `json:"fresh_dinners"`
	AdultMaxRepeats int  `json:"adult_max_repeats"`
	KidMaxRepeats   int  `json:"kid_max_repeats"`
	KidBuffer       int  `json:"kid_buffer"`
	RefusalWeeks    int  `json:"refusal_weeks"`
	// День и время сборки и утверждения следующей недели по часам дома (time.Weekday: 4 — чт).
	BuildWeekday   int    `json:"build_weekday"`
	BuildAt        string `json:"build_at"`
	ApproveWeekday int    `json:"approve_weekday"`
	ApproveAt      string `json:"approve_at"`
	// KidSimpleUntil — «Малыш на простом» по этот день включительно (ГГГГ-ММ-ДД, пусто — нет).
	KidSimpleUntil string `json:"kid_simple_until,omitempty"`
	// Vacuum — копия ответа из «Посуды и техники» (правда там, models.LoadKitchen): в доме есть
	// вакууматор, новые пакеты в морозилку получают вакуумный срок рецепта (PRD сроков, 4.3).
	Vacuum bool `json:"vacuum"`
	// ApproveAuto — план утверждается сам: по сроку, перед магазином, после поздней сборки. Нет в строке — да.
	ApproveAuto bool `json:"approve_auto"`
}

// DefaultRules — по умолчанию (PRD 6.7): автоплан выключен, пока владелица его не включит.
func DefaultRules() Rules {
	d := weekplan.DefaultRules()
	return Rules{BudgetMin: d.BudgetMin, FreshDinners: d.FreshDinners, AdultMaxRepeats: d.AdultMaxRepeats,
		KidMaxRepeats: d.KidMaxRepeats, KidBuffer: d.KidBuffer, RefusalWeeks: d.RefusalWeeks,
		BuildWeekday: int(time.Thursday), BuildAt: "18:00", ApproveWeekday: int(time.Friday), ApproveAt: "18:00",
		ApproveAuto: true}
}

// ErrBadRules — правило вне пределов.
var ErrBadRules = errors.New("bad_rules")

// Valid — правила в пределах: бюджет 10–600 мин, свежих ужинов 0–7, повторы 1–7, буфер 0–10, «Не ела» 0–26 недель.
func (r Rules) Valid() bool {
	in := func(v, lo, hi int) bool { return v >= lo && v <= hi }
	clockOK := func(s string) bool { _, err := time.Parse("15:04", s); return err == nil && len(s) == 5 }
	if r.KidSimpleUntil != "" {
		if _, err := time.Parse(time.DateOnly, r.KidSimpleUntil); err != nil {
			return false
		}
	}
	return in(r.BudgetMin, 10, 600) && in(r.FreshDinners, 0, 7) && in(r.AdultMaxRepeats, 1, 7) &&
		in(r.KidMaxRepeats, 1, 7) && in(r.KidBuffer, 0, 10) && in(r.RefusalWeeks, 0, 26) &&
		in(r.BuildWeekday, 0, 6) && in(r.ApproveWeekday, 0, 6) && clockOK(r.BuildAt) && clockOK(r.ApproveAt)
}

// LoadRules — правила дома; нет строки или она испорчена — по умолчанию (испорченные поля — по умолчанию).
func LoadRules(db *gorm.DB, org uint) Rules {
	r := DefaultRules()
	var row models.KitchenRules
	if db.Where("organization_id = ?", org).Limit(1).Find(&row).Error != nil || row.OrganizationID == 0 {
		return r
	}
	saved := r
	if json.Unmarshal([]byte(row.Rules), &saved) != nil || !saved.Valid() {
		return r
	}
	return saved
}

// SaveRules записывает правила дома.
func SaveRules(db *gorm.DB, org uint, r Rules) error {
	if !r.Valid() {
		return ErrBadRules
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	row := models.KitchenRules{OrganizationID: org, Rules: string(raw)}
	return db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "organization_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"rules", "updated_at"})}).Create(&row).Error
}

// core — правила для ядра: остальное (H2, H6) — по умолчанию ядра. prepLink — дом пачки: число свежих ужинов хранится и
// отдаётся, но подбор его не читает (Р16).
func (r Rules) core(kidStock, prepLink bool) weekplan.Rules {
	c := weekplan.DefaultRules()
	c.BudgetMin, c.FreshDinners, c.AdultMaxRepeats, c.KidMaxRepeats = r.BudgetMin, r.FreshDinners, r.AdultMaxRepeats, r.KidMaxRepeats
	c.KidBuffer, c.RefusalWeeks, c.KidStockEnabled = r.KidBuffer, r.RefusalWeeks, kidStock
	c.NoFreshRule = prepLink
	return c
}

// kidSimple — день d в «Малыш на простом».
func (r Rules) kidSimple(d time.Time) bool {
	return r.KidSimpleUntil != "" && d.Format(time.DateOnly) <= r.KidSimpleUntil
}
