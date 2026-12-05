package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/routines"
)

// StaffCalendarHandler — выходные дни, страна праздников, отпуска и особые дни сотрудников.
// Всё настраивает наниматель (manage_team); помощник только видит итог в своём расписании.
type StaffCalendarHandler struct {
	db *gorm.DB
	// EnsureSchedule собирает расписание дня, если его ещё нет (день стал рабочим по договорённости).
	EnsureSchedule func(date time.Time)
	// RefreshCleaning пересобирает уборку ближайших дней (сменились выходные сотрудника).
	RefreshCleaning func(orgID uint)
}

func NewStaffCalendarHandler(db *gorm.DB) *StaffCalendarHandler {
	return &StaffCalendarHandler{db: db}
}

func parseDay(s string) (time.Time, error) {
	return time.Parse("2006-01-02", strings.TrimSpace(s))
}

// targetMember — участник этой организации из :userId.
func (h *StaffCalendarHandler) targetMember(c *gin.Context) (*models.Membership, bool) {
	orgID := middleware.MustMembership(c).OrganizationID
	uid, err := strconv.ParseUint(c.Param("userId"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user id"})
		return nil, false
	}
	var m models.Membership
	if err := h.db.Where("organization_id = ? AND user_id = ?", orgID, uint(uid)).First(&m).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "member not found"})
		return nil, false
	}
	return &m, true
}

func daysOffList(s string) []int {
	set := calendar.ParseDaysOff(s)
	out := []int{}
	for d := 1; d <= 7; d++ {
		if set[d] {
			out = append(out, d)
		}
	}
	return out
}

type scheduleSettingsView struct {
	UserID              uint   `json:"user_id"`
	DaysOff             []int  `json:"days_off"`
	HolidayCountry      string `json:"holiday_country"`
	VacationDaysPerYear int    `json:"vacation_days_per_year"`
	Year                int    `json:"year"`
	VacationUsed        int    `json:"vacation_used"`
	HolidaysStatus      string `json:"holidays_status,omitempty"` // ok | error | loading
	WorkStartedOn       string `json:"work_started_on,omitempty"` // пусто — со дня вступления
	JoinedOn            string `json:"joined_on"`
}

func (h *StaffCalendarHandler) settingsView(m models.Membership) scheduleSettingsView {
	p := calendar.PersonFrom(m)
	year := clock.OrgToday(h.db, m.OrganizationID).Year()
	v := scheduleSettingsView{
		JoinedOn:            ymd(clock.Day(m.CreatedAt.In(clock.OrgLocation(h.db, m.OrganizationID)))),
		UserID:              m.UserID,
		DaysOff:             daysOffList(m.DaysOff),
		HolidayCountry:      p.Country,
		VacationDaysPerYear: m.VacationDaysPerYear,
		Year:                year,
		VacationUsed:        calendar.VacationUsed(h.db, p, year),
	}
	if m.WorkStartedOn != nil {
		v.WorkStartedOn = ymd(*m.WorkStartedOn)
	}
	if p.Country != calendar.NoHolidays {
		var s models.HolidaySync
		if err := h.db.Where("country_code = ?", p.Country).First(&s).Error; err == nil {
			v.HolidaysStatus = s.Status
		} else {
			v.HolidaysStatus = "loading"
		}
	}
	return v
}

// GET /orgs/:orgId/members/:userId/schedule-settings
func (h *StaffCalendarHandler) GetSettings(c *gin.Context) {
	m, ok := h.targetMember(c)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, h.settingsView(*m))
}

// PATCH /orgs/:orgId/members/:userId/schedule-settings
// {days_off?: [1..7], holiday_country?: "CY" | "-", vacation_days_per_year?: 0..60, work_started_on?: "YYYY-MM-DD" | ""}
// Действует с сегодняшнего дня: прошедшие дни записаны по прежнему графику и не меняются.
func (h *StaffCalendarHandler) UpdateSettings(c *gin.Context) {
	m, ok := h.targetMember(c)
	if !ok {
		return
	}
	var in struct {
		DaysOff             *[]int  `json:"days_off"`
		HolidayCountry      *string `json:"holiday_country"`
		VacationDaysPerYear *int    `json:"vacation_days_per_year"`
		WorkStartedOn       *string `json:"work_started_on"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	upd := map[string]interface{}{}
	if in.DaysOff != nil {
		for _, d := range *in.DaysOff {
			if d < 1 || d > 7 {
				c.JSON(http.StatusBadRequest, gin.H{"error": "days_off: 1 = Mon … 7 = Sun"})
				return
			}
		}
		if len(*in.DaysOff) == 7 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "days_off: at least one working day is required"})
			return
		}
		upd["days_off"] = calendar.FormatDaysOff(*in.DaysOff)
		upd["days_off_set_at"] = time.Now() // выходные выбрали явно (даже те же): шаг напоминания сделан
	}
	if in.HolidayCountry != nil {
		code := strings.ToUpper(strings.TrimSpace(*in.HolidayCountry))
		if !calendar.Supported(code) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "holiday_country: unsupported country"})
			return
		}
		upd["holiday_country"] = code
	}
	if in.VacationDaysPerYear != nil {
		if *in.VacationDaysPerYear < 0 || *in.VacationDaysPerYear > 60 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "vacation_days_per_year: 0…60"})
			return
		}
		upd["vacation_days_per_year"] = *in.VacationDaysPerYear
	}
	if in.WorkStartedOn != nil {
		upd["work_started_on"] = nil
		if strings.TrimSpace(*in.WorkStartedOn) != "" {
			d, err := parseDay(*in.WorkStartedOn)
			today := clock.OrgToday(h.db, m.OrganizationID)
			if err != nil || d.After(today) || d.Before(today.AddDate(0, 0, -maxHistoryDays)) {
				c.JSON(http.StatusBadRequest, gin.H{"error": "work_started_on: YYYY-MM-DD, not in the future, up to 10 years ago"})
				return
			}
			upd["work_started_on"] = d
			var n int64
			h.db.Model(&models.StaffDay{}).Where("organization_id = ? AND user_id = ?", m.OrganizationID, m.UserID).Limit(1).Count(&n)
			if m.Role != models.RoleHelper && n == 0 {
				c.JSON(http.StatusBadRequest, gin.H{"error": "work_started_on: only for helpers"})
				return
			}
		}
	}
	daysOff, country := m.DaysOff, m.HolidayCountry
	if len(upd) > 0 {
		if err := h.saveSettings(m, upd, middleware.MustMembership(c).UserID); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	}
	h.db.First(m, m.ID)
	if code, ok := upd["holiday_country"].(string); ok {
		calendar.EnsureFresh(h.db, code)
	}
	if h.RefreshCleaning != nil {
		h.RefreshCleaning(m.OrganizationID)
	}
	if in.DaysOff != nil || in.HolidayCountry != nil {
		today := clock.OrgToday(h.db, m.OrganizationID)
		routines.Reassign(h.db, m.OrganizationID, today, today.AddDate(0, 0, routines.Days))
		if m.DaysOff != daysOff || m.HolidayCountry != country {
			taskDayOff(h.db, m.OrganizationID, middleware.MustMembership(c).UserID, today, today.AddDate(1, 0, 0))
		}
	}
	c.JSON(http.StatusOK, h.settingsView(*m))
}

// saveSettings — новый график с записью в журнал. Прошедшие дни сначала записываются по прежнему.
func (h *StaffCalendarHandler) saveSettings(old *models.Membership, upd map[string]interface{}, actor uint) error {
	return h.db.Transaction(func(tx *gorm.DB) error {
		// Две правки сразу: вторая ждёт, иначе в журнале у обеих было бы одно и то же «было».
		var m models.Membership
		if err := tx.Clauses(clause.Locking{Strength: "NO KEY UPDATE"}).First(&m, old.ID).Error; err != nil {
			return err
		}
		if err := calendar.CloseYesterday(tx, m); err != nil {
			return err
		}
		started := func(t *time.Time) string {
			if t == nil {
				return ""
			}
			return ymd(*t)
		}
		before := map[string]string{"days_off": m.DaysOff, "holiday_country": calendar.PersonFrom(m).Country,
			"vacation_days_per_year": strconv.Itoa(m.VacationDaysPerYear), "work_started_on": started(m.WorkStartedOn)}
		for _, k := range []string{"days_off", "holiday_country", "vacation_days_per_year", "work_started_on"} {
			v, ok := upd[k]
			if !ok {
				continue
			}
			after := ""
			switch x := v.(type) {
			case time.Time:
				after = ymd(x)
			case string:
				after = x
			case int:
				after = strconv.Itoa(x)
			}
			if after == before[k] {
				continue
			}
			if err := logSetting(tx, models.DayEventSchedule, m.OrganizationID, m.UserID, actor, k, before[k], after); err != nil {
				return err
			}
		}
		// UpdateColumns: по updated_at joinHome решает, пустит ли убранного человека его ссылка.
		if err := tx.Model(&models.Membership{}).Where("id = ?", m.ID).UpdateColumns(upd).Error; err != nil {
			return err
		}
		if d, ok := upd["work_started_on"].(time.Time); ok {
			// График могли поменять тем же запросом: заполняем по новому.
			if err := tx.First(&m, m.ID).Error; err != nil {
				return err
			}
			return calendar.RestoreFrom(tx, m, d)
		}
		return nil
	})
}

// GET /orgs/:orgId/members/:userId/day-overrides — отпуска и особые дни с начала года и за последние 3 месяца;
// всё остальное — в истории дней.
func (h *StaffCalendarHandler) ListOverrides(c *gin.Context) {
	m, ok := h.targetMember(c)
	if !ok {
		return
	}
	today := clock.OrgToday(h.db, m.OrganizationID)
	from := time.Date(today.Year(), 1, 1, 0, 0, 0, 0, time.UTC)
	if d := today.AddDate(0, -3, 0); d.Before(from) {
		from = d
	}
	var list []models.StaffDayOverride
	if err := h.db.Where("organization_id = ? AND user_id = ? AND end_date >= ?", m.OrganizationID, m.UserID, from).
		Order("start_date, id").Find(&list).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	p := calendar.PersonFrom(*m)
	type row struct {
		models.StaffDayOverride
		WorkDays int `json:"work_days,omitempty"` // для отпуска — сколько рабочих дней он занимает
	}
	out := make([]row, 0, len(list))
	for _, o := range list {
		r := row{StaffDayOverride: o}
		if o.Kind == models.DayOverrideVacation {
			r.WorkDays = calendar.CountVacationDays(h.db, p, o.StartDate, o.EndDate)
		}
		out = append(out, r)
	}
	c.JSON(http.StatusOK, out)
}

// POST /orgs/:orgId/members/:userId/day-overrides
// {kind: vacation|day_off|work, start_date, end_date?, note?, paid?} — можно и за прошедший день: он останется в журнале.
func (h *StaffCalendarHandler) CreateOverride(c *gin.Context) {
	m, ok := h.targetMember(c)
	if !ok {
		return
	}
	var in struct {
		Kind      string `json:"kind"`
		StartDate string `json:"start_date"`
		EndDate   string `json:"end_date"`
		Note      string `json:"note"`
		Paid      *bool  `json:"paid"` // только отгул
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	switch in.Kind {
	case models.DayOverrideVacation, models.DayOverrideDayOff, models.DayOverrideWork:
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "kind: vacation | day_off | work"})
		return
	}
	start, err := parseDay(in.StartDate)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "start_date: YYYY-MM-DD"})
		return
	}
	today := clock.OrgToday(h.db, m.OrganizationID)
	if start.Before(today.AddDate(0, 0, -maxHistoryDays)) || start.After(today.AddDate(5, 0, 0)) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "start_date is out of range"})
		return
	}
	end := start
	if in.Kind == models.DayOverrideVacation && in.EndDate != "" {
		if end, err = parseDay(in.EndDate); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "end_date: YYYY-MM-DD"})
			return
		}
		if end.Before(start) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "end_date is before start_date"})
			return
		}
		if end.Sub(start) > 366*24*time.Hour {
			c.JSON(http.StatusBadRequest, gin.H{"error": "vacation is longer than a year"})
			return
		}
	}

	o := models.StaffDayOverride{
		OrganizationID: m.OrganizationID,
		UserID:         m.UserID,
		Kind:           in.Kind,
		StartDate:      start,
		EndDate:        end,
		Note:           strings.TrimSpace(in.Note),
		CreatedBy:      middleware.MustMembership(c).UserID,
	}
	if in.Kind == models.DayOverrideDayOff {
		o.Paid = in.Paid
	}
	actor := o.CreatedBy
	err = h.db.Transaction(func(tx *gorm.DB) error {
		// По одному на человека: две одинаковые отметки сразу не дадут двух записей на день.
		if err := lockMember(tx, m.ID); err != nil {
			return err
		}
		if err := calendar.CloseYesterday(tx, *m); err != nil {
			return err
		}
		// Один день — одна договорённость: «рабочий» и «выходной» на ту же дату заменяют друг друга.
		if in.Kind != models.DayOverrideVacation {
			var replaced []models.StaffDayOverride
			if err := tx.Where("organization_id = ? AND user_id = ? AND kind IN ? AND start_date = ? AND end_date = ?",
				m.OrganizationID, m.UserID, []string{models.DayOverrideDayOff, models.DayOverrideWork}, start, start).
				Find(&replaced).Error; err != nil {
				return err
			}
			for _, r := range replaced {
				if err := tx.Delete(&models.StaffDayOverride{}, r.ID).Error; err != nil {
					return err
				}
				if err := logOverride(tx, models.DayEventRemoved, r, actor); err != nil {
					return err
				}
			}
		}
		if err := tx.Create(&o).Error; err != nil {
			return err
		}
		return logOverride(tx, models.DayEventAdded, o, actor)
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	// Сразу после записи: иначе переход «съел» бы тот, кто в эту секунду открыл день.
	mine := taskDayOff(h.db, m.OrganizationID, actor, start, end)
	// Прошедший день сделали рабочим — задачи задним числом не собираем.
	if in.Kind == models.DayOverrideWork && h.EnsureSchedule != nil && !start.Before(today) {
		h.EnsureSchedule(start)
	}
	// Регулярные задачи уже собранных дней — к тому, кто теперь их делает.
	routines.Reassign(h.db, m.OrganizationID, start, end)
	timeOffSet(h.db, c, m.OrganizationID, actor, m.UserID, in.Kind, int(end.Sub(start).Hours()/24)+1)
	c.JSON(http.StatusCreated, struct {
		models.StaffDayOverride
		TasksToYou int `json:"tasks_to_you"` // сколько разовых перешло к тому, кто поставил выходной
	}{o, mine})
}

// DELETE /orgs/:orgId/members/:userId/day-overrides/:id
func (h *StaffCalendarHandler) DeleteOverride(c *gin.Context) {
	m, ok := h.targetMember(c)
	if !ok {
		return
	}
	var o models.StaffDayOverride
	if err := h.db.Where("id = ? AND organization_id = ? AND user_id = ?", middleware.ID(c, "id"), m.OrganizationID, m.UserID).
		First(&o).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := lockMember(tx, m.ID); err != nil {
			return err
		}
		if err := calendar.CloseYesterday(tx, *m); err != nil {
			return err
		}
		res := tx.Where("id = ? AND organization_id = ? AND user_id = ?", o.ID, m.OrganizationID, m.UserID).
			Delete(&models.StaffDayOverride{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		return logOverride(tx, models.DayEventRemoved, o, middleware.MustMembership(c).UserID)
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	routines.Reassign(h.db, m.OrganizationID, o.StartDate, o.EndDate)
	taskDayOff(h.db, m.OrganizationID, middleware.MustMembership(c).UserID, o.StartDate, o.EndDate)
	c.JSON(http.StatusOK, gin.H{"message": "deleted"})
}

// GET /orgs/:orgId/calendar?user_id=&from=YYYY-MM-DD&to=YYYY-MM-DD
// Рабочие и выходные дни сотрудника. Помощник видит только свои; наниматель — любого.
func (h *StaffCalendarHandler) GetCalendar(c *gin.Context) {
	me := middleware.MustMembership(c)
	uid := me.UserID
	if s := c.Query("user_id"); s != "" {
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user_id"})
			return
		}
		uid = uint(n)
	}
	if uid != me.UserID && !middleware.Can(me, middleware.CapManageSchedule) {
		c.JSON(http.StatusForbidden, gin.H{"error": "insufficient permissions"})
		return
	}
	from, err1 := parseDay(c.Query("from"))
	to, err2 := parseDay(c.Query("to"))
	if err1 != nil || err2 != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "from, to: YYYY-MM-DD"})
		return
	}
	if to.Before(from) || to.Sub(from) > 62*24*time.Hour {
		c.JSON(http.StatusBadRequest, gin.H{"error": "range: up to 62 days"})
		return
	}
	p, err := calendar.LoadPerson(h.db, me.OrganizationID, uid)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "member not found"})
		return
	} else if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	// Ушедших и отметку об оплате видят только админы (как в истории дней); свои дни человек видит целиком.
	team := middleware.Can(me, middleware.CapManageTeam)
	if uid != me.UserID && !team {
		var n int64
		h.db.Model(&models.Membership{}).Where("organization_id = ? AND user_id = ? AND status = ?", me.OrganizationID, uid, models.MembershipActive).Count(&n)
		if n == 0 {
			c.JSON(http.StatusNotFound, gin.H{"error": "member not found"})
			return
		}
	}
	calendar.EnsureFresh(h.db, p.Country)
	days, err := calendar.Range(h.db, p, from, to)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	if uid != me.UserID && !team {
		for i := range days {
			days[i].Paid = nil
		}
	}
	// «Заметка для себя» — для тех, кто ведёт дом; помощнику её не отдаём.
	if !middleware.Can(me, middleware.CapManageSchedule) {
		for i := range days {
			days[i].Note = ""
		}
	}
	c.JSON(http.StatusOK, days)
}

// lockMember — правки особых дней и графика одного человека идут по очереди.
func lockMember(tx *gorm.DB, id uint) error {
	var m models.Membership
	return tx.Clauses(clause.Locking{Strength: "NO KEY UPDATE"}).Select("id").First(&m, id).Error
}
