package calendar

import (
	"errors"
	"log"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

// История дней: что записано о прошедших днях и что не меняется вместе с графиком (models.StaffDay).

// recordDays записывает дни с from по to включительно по текущему графику; уже записанные не трогает.
func recordDays(db *gorm.DB, m models.Membership, from, to time.Time, restored bool) error {
	from, to = day(from), day(to)
	if to.Before(from) {
		return nil
	}
	p := PersonFrom(m)
	var rows []models.StaffDay
	list, err := Range(db, p, from, to)
	if err != nil {
		return err
	}
	for i, s := range list {
		d := from.AddDate(0, 0, i)
		rows = append(rows, models.StaffDay{OrganizationID: m.OrganizationID, UserID: m.UserID, Date: d,
			Weekly: p.DaysOff[ISOWeekday(d)], Holiday: s.Holiday, Restored: restored})
	}
	return db.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(rows, 200).Error
}

// HistoryStart — с какого дня записываем дни участника подряд.
func HistoryStart(db *gorm.DB, m models.Membership) time.Time {
	if m.HistoryFrom != nil {
		return day(*m.HistoryFrom)
	}
	return clock.Day(m.CreatedAt.In(clock.OrgLocation(db, m.OrganizationID)))
}

// CloseMember записывает незаписанные дни помощника по to включительно. Вызывать до смены графика, праздников и роли.
// Членство перечитывается под блокировкой: пока ждали, человек мог удалить аккаунт, и записывать уже некому
// (порядок блокировок везде один: дом → членство → дни).
func CloseMember(db *gorm.DB, m models.Membership, to time.Time) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var cur models.Membership
		err := tx.Clauses(clause.Locking{Strength: "NO KEY UPDATE"}).First(&cur, m.ID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil || cur.Role != models.RoleHelper || cur.Status != models.MembershipActive {
			return err
		}
		from := HistoryStart(tx, cur)
		var last []models.StaffDay
		if err := tx.Where("organization_id = ? AND user_id = ? AND date >= ?", cur.OrganizationID, cur.UserID, from).
			Order("date DESC").Limit(1).Find(&last).Error; err != nil {
			return err
		}
		if len(last) > 0 {
			from = day(last[0].Date).AddDate(0, 0, 1)
		}
		return recordDays(tx, cur, from, to, false)
	})
}

// CloseYesterday — CloseMember по вчерашний день дома.
func CloseYesterday(db *gorm.DB, m models.Membership) error {
	return CloseMember(db, m, clock.OrgToday(db, m.OrganizationID).AddDate(0, 0, -1))
}

// holidayWait — сколько дней ждём праздники страны, которые ещё не загрузились.
const holidayWait = 7

// closeFinished — то же без спешки (ежечасно и при чтении): пока праздники страны не загружены, день не записываем,
// иначе праздник навсегда остался бы рабочим днём. Уже записано — не блокируем членство.
func closeFinished(db *gorm.DB, m models.Membership) error {
	to := clock.OrgToday(db, m.OrganizationID).AddDate(0, 0, -1)
	if c := PersonFrom(m).Country; c != NoHolidays {
		var n int64
		if err := db.Model(&models.PublicHoliday{}).Where("country_code = ?", c).Limit(1).Count(&n).Error; err != nil {
			return err
		}
		if n == 0 {
			to = to.AddDate(0, 0, -holidayWait)
		}
	}
	var n int64
	if err := db.Model(&models.StaffDay{}).Where("organization_id = ? AND user_id = ? AND date >= ?", m.OrganizationID, m.UserID, to).
		Count(&n).Error; err != nil || n > 0 {
		return err
	}
	return CloseMember(db, m, to)
}

// CloseForRead — перед показом истории: вчерашний день мог закончиться, а ежечасная запись ещё не прошла.
func CloseForRead(db *gorm.DB, m models.Membership) error { return closeFinished(db, m) }

// StartDate — с какого дня человек работает: дата, которую поставил админ, или день вступления.
func StartDate(db *gorm.DB, m models.Membership) time.Time {
	if m.WorkStartedOn != nil {
		return day(*m.WorkStartedOn)
	}
	return clock.Day(m.CreatedAt.In(clock.OrgLocation(db, m.OrganizationID)))
}

// RestoreFrom — админ поставил дату начала работы from: незаписанные дни с неё заполняются по текущему графику
// с пометкой «восстановлен». Раньше первой записи — до неё; внутри перерыва (ушёл и вернулся) — до возвращения.
// Восстановленное раньше новой даты и вступления стирается: дату поправили.
func RestoreFrom(db *gorm.DB, m models.Membership, from time.Time) error {
	from = day(from)
	joined := clock.Day(m.CreatedAt.In(clock.OrgLocation(db, m.OrganizationID)))
	mine := func() *gorm.DB {
		return db.Where("organization_id = ? AND user_id = ?", m.OrganizationID, m.UserID)
	}
	if err := mine().Where("restored AND date < ? AND date < ?", from, joined).Delete(&models.StaffDay{}).Error; err != nil {
		return err
	}
	var next []models.StaffDay
	if err := mine().Where("date >= ?", from).Order("date").Limit(1).Find(&next).Error; err != nil {
		return err
	}
	to := clock.OrgToday(db, m.OrganizationID).AddDate(0, 0, -1)
	if len(next) > 0 {
		to = day(next[0].Date).AddDate(0, 0, -1)
	}
	return recordDays(db, m, from, to, true)
}

// CloseCountry — вчерашние и более ранние дни всех помощников с этой страной праздников.
func CloseCountry(db *gorm.DB, code string) error {
	var ms []models.Membership
	q := db.Where("role = ? AND status = ?", models.RoleHelper, models.MembershipActive)
	if code == DefaultCountry {
		q = q.Where("holiday_country = ? OR holiday_country = '' OR holiday_country IS NULL", code)
	} else {
		q = q.Where("holiday_country = ?", code)
	}
	if err := q.Find(&ms).Error; err != nil {
		return err
	}
	for _, m := range ms {
		if err := CloseYesterday(db, m); err != nil {
			return err
		}
	}
	return nil
}

// CloseAll — раз в час на ведущем сервере: дни, которые в поясе дома закончились.
func CloseAll(db *gorm.DB) {
	var ms []models.Membership
	if err := db.Where("role = ? AND status = ?", models.RoleHelper, models.MembershipActive).Find(&ms).Error; err != nil {
		log.Printf("day history: %v", err)
		return
	}
	for _, m := range ms {
		if err := closeFinished(db, m); err != nil {
			log.Printf("day history: member %d: %v", m.ID, err)
		}
	}
}

// HistoryDay — день в истории.
type HistoryDay struct {
	Date         string `json:"date"`
	UsualWorking bool   `json:"usual_working"`
	Working      bool   `json:"working"`
	Reason       string `json:"reason,omitempty"`
	Holiday      string `json:"holiday,omitempty"`
	Paid         *bool  `json:"paid,omitempty"`
	Note         string `json:"note,omitempty"`
	OverrideID   *uint  `json:"override_id,omitempty"`
	Restored     bool   `json:"restored,omitempty"`  // по графику, а не записан в тот день
	Corrected    bool   `json:"corrected,omitempty"` // особый день поменяли, когда он уже прошёл
}

// HistoryTotals — итоги: только дни, без денег.
type HistoryTotals struct {
	Days        int `json:"days"` // сколько дней записано
	Working     int `json:"working"`
	NotWorking  int `json:"not_working"`
	WeekendWork int `json:"weekend_work"` // вышел в постоянный выходной
	HolidayWork int `json:"holiday_work"` // вышел в праздник
	Vacation    int `json:"vacation"`
	DayOff      int `json:"day_off"`
	DayOffPaid  int `json:"day_off_paid"`
	DayOffFree  int `json:"day_off_unpaid"`
	Holidays    int `json:"holidays"` // праздники, в которые отдыхал
	Weekly      int `json:"weekly"`   // постоянные выходные, в которые отдыхал
}

// Totals считает итоги.
func Totals(days []HistoryDay) HistoryTotals {
	t := HistoryTotals{Days: len(days)}
	for _, d := range days {
		if d.Working {
			t.Working++
			if !d.UsualWorking {
				if d.Holiday != "" {
					t.HolidayWork++
				} else {
					t.WeekendWork++
				}
			}
			continue
		}
		t.NotWorking++
		switch d.Reason {
		case ReasonVacation:
			t.Vacation++
		case ReasonDayOff:
			t.DayOff++
			if d.Paid != nil && *d.Paid {
				t.DayOffPaid++
			} else if d.Paid != nil {
				t.DayOffFree++
			}
		case ReasonHoliday:
			t.Holidays++
		case ReasonWeekly:
			t.Weekly++
		}
	}
	return t
}

// History — записанные дни участника с from по to; дни до начала работы не входят.
func History(db *gorm.DB, m models.Membership, from, to time.Time) ([]HistoryDay, error) {
	from, to = day(from), day(to)
	if start := StartDate(db, m); from.Before(start) {
		from = start
	}
	out := []HistoryDay{}
	if to.Before(from) {
		return out, nil
	}
	var rows []models.StaffDay
	if err := db.Where("organization_id = ? AND user_id = ? AND date >= ? AND date <= ?", m.OrganizationID, m.UserID, from, to).
		Order("date").Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return out, nil
	}
	from, to = day(rows[0].Date), day(rows[len(rows)-1].Date)
	list, err := Range(db, PersonFrom(m), from, to)
	if err != nil {
		return nil, err
	}
	byDate := make(map[string]DayStatus, len(list))
	for _, s := range list {
		byDate[s.Date] = s
	}
	var events []models.StaffDayEvent
	if err := db.Where("organization_id = ? AND user_id = ? AND action IN ? AND start_date <= ? AND end_date >= ?",
		m.OrganizationID, m.UserID, []string{models.DayEventAdded, models.DayEventRemoved, models.DayEventChanged}, to, from).
		Find(&events).Error; err != nil {
		return nil, err
	}
	loc := clock.OrgLocation(db, m.OrganizationID)
	for _, r := range rows {
		d := day(r.Date)
		s := byDate[d.Format("2006-01-02")]
		x := HistoryDay{Date: s.Date, UsualWorking: s.Usual, Working: s.Working, Reason: s.Reason, Holiday: s.Holiday,
			Paid: s.Paid, Note: s.Note, OverrideID: s.OverrideID, Restored: r.Restored}
		for _, e := range events {
			if !d.Before(day(*e.StartDate)) && !d.After(day(*e.EndDate)) && clock.Day(e.CreatedAt.In(loc)).After(d) {
				x.Corrected = true
				break
			}
		}
		out = append(out, x)
	}
	return out, nil
}

// Bounds — первый и последний записанный день участника (ok=false — записей нет).
func Bounds(db *gorm.DB, m models.Membership) (first, last time.Time, ok bool) {
	var b struct{ Min, Max *time.Time }
	db.Model(&models.StaffDay{}).Select("min(date) AS min, max(date) AS max").
		Where("organization_id = ? AND user_id = ?", m.OrganizationID, m.UserID).Scan(&b)
	if b.Min == nil || b.Max == nil {
		return first, last, false
	}
	first, last = day(*b.Min), day(*b.Max)
	if start := StartDate(db, m); first.Before(start) {
		first = start
	}
	return first, last, !last.Before(first)
}

// Restore — дни с from по to по текущему графику, с пометкой «восстановлен» (первый запуск истории).
func Restore(db *gorm.DB, m models.Membership, from, to time.Time) error {
	return recordDays(db, m, from, to, true)
}
