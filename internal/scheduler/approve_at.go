package scheduler

import (
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
)

// Меню до закупки (NEW-09, PRD «еда без лишнего»). Утверждение — по правилам «Кухни» (пт 18:00). Для домов с флагом
// пачки: если по походам в магазин за 4 недели (shopping_trips.started_at и закрытые походом списки, по часам дома)
// закупка обычно раньше этого времени, черновик встаёт сам накануне дня закупки в то же время approve_at.
//
// У владелицы всегда есть ночь на просмотр: не раньше 09:00 следующего утра после сборки (и после пересборки руками,
// она отодвигает срок). Время не прыгает раньше: историю походов смотрим только до момента сборки недели по
// расписанию (BuildMoment), так что новые походы день закупки уже собранной недели не меняют, а пересборка может
// только отодвинуть утверждение. Поля «день закупки» нет (решение 16.12).

const (
	// ApproveByRules — время утверждения из правил «Кухни».
	ApproveByRules = "rules"
	// ApproveByShopping — накануне обычного дня закупки.
	ApproveByShopping = "shopping"
	// shopTripsWeeks — сколько недель походов смотрим.
	shopTripsWeeks = 4
	// shopTripsMin — меньше стольких походов в один день недели — привычки нет.
	shopTripsMin = 2
	// reviewMorningHour — утверждение до закупки не раньше этого часа утра после сборки (по часам дома).
	reviewMorningHour = 9
)

// AutoApproveAt — когда черновик недели week встанет сам и почему (ApproveByRules / ApproveByShopping). builtAt —
// когда черновик собран (нулевое — черновика ещё нет).
func AutoApproveAt(db *gorm.DB, org uint, week time.Time, r plans.Rules, loc *time.Location, builtAt time.Time) (time.Time, string) {
	build := BuildMoment(week, r, loc)
	def := ApproveMoment(build, r, loc)
	if !features.PrepLink(org) {
		return def, ApproveByRules
	}
	day, ok := shopWeekday(db, org, build, loc)
	if !ok {
		return def, ApproveByRules
	}
	// День закупки перед неделей: последний такой день недели до её понедельника.
	shop := time.Date(week.Year(), week.Month(), week.Day(), 0, 0, 0, 0, loc)
	for shop = shop.AddDate(0, 0, -1); shop.Weekday() != day; shop = shop.AddDate(0, 0, -1) {
	}
	h, m := hm(r.ApproveAt)
	eve := shop.AddDate(0, 0, -1)
	at := maxTime(time.Date(eve.Year(), eve.Month(), eve.Day(), h, m, 0, 0, loc), reviewFloor(maxTime(build, builtAt), loc))
	if !at.Before(def) {
		return def, ApproveByRules
	}
	return at, ApproveByShopping
}

// reviewFloor — 09:00 по часам дома на следующий день после built.
func reviewFloor(built time.Time, loc *time.Location) time.Time {
	d := built.In(loc).AddDate(0, 0, 1)
	return time.Date(d.Year(), d.Month(), d.Day(), reviewMorningHour, 0, 0, 0, loc)
}

// shopWeekday — день недели, в который дом чаще всего ходил в магазин за 4 недели до upto (по часам дома).
func shopWeekday(db *gorm.DB, org uint, upto time.Time, loc *time.Location) (time.Weekday, bool) {
	// shopping_trips — только идущий поход человека; законченный становится закрытым списком (shopping_lists,
	// closed_at — последняя отметка). Считаем дни с походом: два похода в один день — один.
	from := upto.AddDate(0, 0, -7*shopTripsWeeks)
	var at []time.Time
	if err := db.Table("shopping_trips").Where("organization_id = ? AND started_at >= ? AND started_at < ?", org, from, upto).
		Pluck("started_at", &at).Error; err != nil {
		return 0, false
	}
	var closed []time.Time
	if err := db.Table("shopping_lists").Where("organization_id = ? AND status = ? AND closed_at >= ? AND closed_at < ?", org,
		models.ShoppingListClosed, from, upto).Pluck("closed_at", &closed).Error; err != nil {
		return 0, false
	}
	var n [7]int
	seen := map[string]bool{}
	for _, t := range append(at, closed...) {
		d := t.In(loc)
		if k := d.Format(time.DateOnly); !seen[k] {
			seen[k] = true
			n[d.Weekday()]++
		}
	}
	best := -1
	for d := range n {
		// Равенство — более ранний день перед понедельником (пт раньше сб): утвердить раньше безопаснее.
		if n[d] >= shopTripsMin && (best < 0 || n[d] > n[best] || n[d] == n[best] && daysBeforeMonday(time.Weekday(d)) > daysBeforeMonday(time.Weekday(best))) {
			best = d
		}
	}
	return time.Weekday(max(best, 0)), best >= 0
}

// daysBeforeMonday — за сколько дней до понедельника этот день: вс 1, сб 2 … пн 7.
func daysBeforeMonday(d time.Weekday) int { return 8 - ((int(d)+6)%7 + 1) }

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
