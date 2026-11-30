package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
)

// maxHistoryDays — за сколько дней отдаём историю одним ответом (10 лет).
const maxHistoryDays = 3700

// ── Журнал ───────────────────────────────────────────────────────────────────

// logOverride — особый день поставили, изменили или убрали. Вызывать в транзакции с самим изменением.
func logOverride(tx *gorm.DB, action string, o models.StaffDayOverride, actor uint) error {
	start, end := o.StartDate, o.EndDate
	return tx.Create(&models.StaffDayEvent{OrganizationID: o.OrganizationID, UserID: o.UserID, CreatedBy: actor, Action: action,
		Kind: o.Kind, StartDate: &start, EndDate: &end, Paid: o.Paid, Note: o.Note, CreatedAt: clock.Now()}).Error
}

// logSetting — настройка графика или роль: было → стало.
func logSetting(tx *gorm.DB, action string, orgID, userID, actor uint, kind, before, after string) error {
	return tx.Create(&models.StaffDayEvent{OrganizationID: orgID, UserID: userID, CreatedBy: actor, Action: action,
		Kind: kind, Before: before, After: after, CreatedAt: clock.Now()}).Error
}

// beginHistory — человек пришёл, вернулся или стал помощником: записываем дни с сегодняшнего.
func beginHistory(tx *gorm.DB, orgID, userID uint) error {
	// UpdateColumn: по updated_at joinHome решает, пустит ли убранного человека его ссылка.
	today := clock.OrgToday(tx, orgID)
	if err := tx.Model(&models.Membership{}).Where("organization_id = ? AND user_id = ?", orgID, userID).
		UpdateColumn("history_from", today).Error; err != nil {
		return err
	}
	// Ушёл и вернулся в один день: сегодняшний день ещё не закончился.
	return tx.Where("organization_id = ? AND user_id = ? AND date >= ?", orgID, userID, today).Delete(&models.StaffDay{}).Error
}

// endHistory — человек уходит или перестаёт быть помощником: сегодняшний день ещё его. До смены статуса и роли.
func endHistory(tx *gorm.DB, m models.Membership) error {
	return calendar.CloseMember(tx, m, clock.OrgToday(tx, m.OrganizationID))
}

// ── Чтение ───────────────────────────────────────────────────────────────────

type historyView struct {
	UserID        uint                   `json:"user_id,omitempty"`
	Name          string                 `json:"name"`
	WorkStartedOn string                 `json:"work_started_on,omitempty"`
	JoinedOn      string                 `json:"joined_on,omitempty"`
	FirstDate     string                 `json:"first_date,omitempty"`
	LastDate      string                 `json:"last_date,omitempty"`
	Days          []calendar.HistoryDay  `json:"days"`
	Totals        calendar.HistoryTotals `json:"totals"`
	Events        []historyEvent         `json:"events,omitempty"`
}

type historyEvent struct {
	models.StaffDayEvent
	ByName string `json:"by_name,omitempty"`
}

func ymd(t time.Time) string { return t.Format("2006-01-02") }

func historyOf(db *gorm.DB, m models.Membership, from, to time.Time) (historyView, error) {
	v := historyView{UserID: m.UserID, JoinedOn: ymd(clock.Day(m.CreatedAt.In(clock.OrgLocation(db, m.OrganizationID)))), Days: []calendar.HistoryDay{}}
	if m.WorkStartedOn != nil {
		v.WorkStartedOn = ymd(*m.WorkStartedOn)
	}
	if first, last, ok := calendar.Bounds(db, m); ok {
		v.FirstDate, v.LastDate = ymd(first), ymd(last)
	}
	var err error
	if v.Days, err = calendar.History(db, m, from, to); err != nil {
		return v, err
	}
	v.Totals = calendar.Totals(v.Days)
	return v, nil
}

// historyRange — from и to запроса; без них — вся история до сегодняшнего дня.
func historyRange(c *gin.Context, today time.Time) (from, to time.Time, ok bool) {
	from, to = today.AddDate(0, 0, -maxHistoryDays), today
	var err1, err2 error
	if s := c.Query("from"); s != "" {
		from, err1 = parseDay(s)
	}
	if s := c.Query("to"); s != "" {
		to, err2 = parseDay(s)
	}
	if err1 != nil || err2 != nil || to.Before(from) || to.Sub(from) > maxHistoryDays*24*time.Hour {
		c.JSON(http.StatusBadRequest, gin.H{"error": "from, to: YYYY-MM-DD, up to 10 years"})
		return from, to, false
	}
	return from, to, true
}

// GET /orgs/:orgId/members/:userId/day-history?from=&to= — админ: любого (и ушедшего), остальные: только свою,
// без заметок и без журнала.
func (h *StaffCalendarHandler) GetHistory(c *gin.Context) {
	me := middleware.MustMembership(c)
	admin := middleware.Can(me, middleware.CapManageTeam)
	if !admin && c.Param("userId") != strconv.FormatUint(uint64(me.UserID), 10) {
		c.JSON(http.StatusForbidden, gin.H{"error": "insufficient permissions"})
		return
	}
	m, ok := h.targetMember(c)
	if !ok {
		return
	}
	from, to, ok := historyRange(c, clock.OrgToday(h.db, m.OrganizationID))
	if !ok {
		return
	}
	if err := calendar.CloseForRead(h.db, *m); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	v, err := historyOf(h.db, *m, from, to)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	if !admin {
		hideNotes(v.Days)
	} else if v.Events, err = h.events(*m, from, to); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	v.Name = notify.MemberName(h.db, m.OrganizationID, m.UserID)
	c.JSON(http.StatusOK, v)
}

func hideNotes(days []calendar.HistoryDay) {
	for i := range days {
		days[i].Note = ""
	}
}

// events — журнал: особые дни, которые попадают в период, и настройки, изменённые в нём.
func (h *StaffCalendarHandler) events(m models.Membership, from, to time.Time) ([]historyEvent, error) {
	var list []models.StaffDayEvent
	loc := clock.OrgLocation(h.db, m.OrganizationID)
	a := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, loc)
	b := time.Date(to.Year(), to.Month(), to.Day()+1, 0, 0, 0, 0, loc)
	if err := h.db.Where("organization_id = ? AND user_id = ?", m.OrganizationID, m.UserID).
		Where("(start_date IS NOT NULL AND start_date <= ? AND end_date >= ?) OR (start_date IS NULL AND created_at >= ? AND created_at < ?)", to, from, a, b).
		Order("id DESC").Limit(5000).Find(&list).Error; err != nil {
		return nil, err
	}
	names := map[uint]string{0: ""}
	out := make([]historyEvent, 0, len(list))
	for _, e := range list {
		if _, ok := names[e.CreatedBy]; !ok {
			names[e.CreatedBy] = notify.MemberName(h.db, m.OrganizationID, e.CreatedBy)
		}
		out = append(out, historyEvent{StaffDayEvent: e, ByName: names[e.CreatedBy]})
	}
	return out, nil
}

// GET /orgs/:orgId/former-members — кто был в доме: ушедшие из команды и (месяц, без имени) удалившие аккаунт.
func (h *StaffCalendarHandler) FormerMembers(c *gin.Context) {
	orgID := middleware.MustMembership(c).OrganizationID
	type row struct {
		UserID      uint   `json:"user_id,omitempty"`
		FormerID    uint   `json:"former_id,omitempty"`
		Name        string `json:"name,omitempty"`
		FirstDate   string `json:"first_date"`
		LastDate    string `json:"last_date"`
		DeleteAfter string `json:"delete_after,omitempty"`
	}
	out := []row{}
	var ms []models.Membership
	var formers []models.StaffFormer
	if err := h.db.Where("organization_id = ? AND status = ?", orgID, models.MembershipDisabled).Order("id").Find(&ms).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	for _, m := range ms {
		if first, last, ok := calendar.Bounds(h.db, m); ok {
			out = append(out, row{UserID: m.UserID, Name: notify.MemberName(h.db, orgID, m.UserID), FirstDate: ymd(first), LastDate: ymd(last)})
		}
	}
	// Срок истёк, а ежечасная очистка ещё не прошла — уже не показываем.
	if err := h.db.Where("organization_id = ? AND delete_after >= ?", orgID, time.Now()).Order("id").Find(&formers).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	loc := clock.OrgLocation(h.db, orgID)
	for _, f := range formers {
		out = append(out, row{FormerID: f.ID, FirstDate: ymd(f.FirstDate), LastDate: ymd(f.LastDate), DeleteAfter: ymd(f.DeleteAfter.In(loc))})
	}
	c.JSON(http.StatusOK, out)
}

// GET /orgs/:orgId/former-staff/:id/day-history — дни удалившего аккаунт, пока не прошёл месяц.
func (h *StaffCalendarHandler) FormerHistory(c *gin.Context) {
	orgID := middleware.MustMembership(c).OrganizationID
	var f models.StaffFormer
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || h.db.Where("id = ? AND organization_id = ? AND delete_after >= ?", id, orgID, time.Now()).First(&f).Error != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	from, to, ok := historyRange(c, clock.OrgToday(h.db, orgID))
	if !ok {
		return
	}
	var rows []models.StaffFormerDay
	if err := h.db.Where("former_id = ? AND date >= ? AND date <= ?", f.ID, from, to).Order("date").Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	v := historyView{FirstDate: ymd(f.FirstDate), LastDate: ymd(f.LastDate), Days: []calendar.HistoryDay{}}
	for _, r := range rows {
		v.Days = append(v.Days, calendar.HistoryDay{Date: ymd(r.Date), UsualWorking: r.UsualWorking, Working: r.Working,
			Reason: r.Reason, Holiday: r.Holiday, Paid: r.Paid, Restored: r.Restored})
	}
	v.Totals = calendar.Totals(v.Days)
	c.JSON(http.StatusOK, v)
}

// GET /me/day-history — вся своя история во всех домах: выгрузка перед удалением аккаунта.
func (h *StaffCalendarHandler) MyHistory(c *gin.Context) {
	var ms []models.Membership
	if err := h.db.Where("user_id = ?", currentUserID(c)).Order("id").Find(&ms).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	type home struct {
		OrgName string `json:"org_name"`
		historyView
	}
	out := []home{}
	for _, m := range ms {
		if err := calendar.CloseForRead(h.db, m); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
			return
		}
		today := clock.OrgToday(h.db, m.OrganizationID)
		v, err := historyOf(h.db, m, today.AddDate(0, 0, -maxHistoryDays), today)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
			return
		}
		if len(v.Days) == 0 {
			continue
		}
		hideNotes(v.Days)
		v.Name = notify.MemberName(h.db, m.OrganizationID, m.UserID)
		var org models.Organization
		h.db.Select("id", "name").First(&org, m.OrganizationID)
		out = append(out, home{OrgName: org.Name, historyView: v})
	}
	c.JSON(http.StatusOK, out)
}

// PATCH /orgs/:orgId/members/:userId/day-overrides/:id {paid: true | false | null} — оплачивается ли отгул.
func (h *StaffCalendarHandler) UpdateOverride(c *gin.Context) {
	m, ok := h.targetMember(c)
	if !ok {
		return
	}
	var in map[string]*bool
	var o models.StaffDayOverride
	if err := h.db.Where("id = ? AND organization_id = ? AND user_id = ?", middleware.ID(c, "id"), m.OrganizationID, m.UserID).First(&o).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	err := c.ShouldBindJSON(&in)
	paid, given := in["paid"]
	if err != nil || !given || o.Kind != models.DayOverrideDayOff {
		c.JSON(http.StatusBadRequest, gin.H{"error": "paid: only for a day off"})
		return
	}
	if (paid == nil) == (o.Paid == nil) && (paid == nil || *paid == *o.Paid) {
		c.JSON(http.StatusOK, o)
		return
	}
	o.Paid = paid
	err = h.db.Transaction(func(tx *gorm.DB) error {
		if err := lockMember(tx, m.ID); err != nil {
			return err
		}
		if err := calendar.CloseYesterday(tx, *m); err != nil {
			return err
		}
		res := tx.Model(&models.StaffDayOverride{}).Where("id = ?", o.ID).Update("paid", paid)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		return logOverride(tx, models.DayEventChanged, o, middleware.MustMembership(c).UserID)
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	c.JSON(http.StatusOK, o)
}

// ── Удаление аккаунта ────────────────────────────────────────────────────────

// keepFormer — человек удаляет аккаунт: дни, которые он был в этом доме, остаются у дома на месяц без имени, номера,
// заметок и журнала. Вызывать в транзакции, пока членство ещё есть.
func keepFormer(tx *gorm.DB, orgID, userID uint) error {
	var m models.Membership
	// Членство — до дней: тот же порядок блокировок, что у правок графика.
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("organization_id = ? AND user_id = ?", orgID, userID).First(&m).Error; err != nil {
		return err
	}
	if err := endHistory(tx, m); err != nil {
		return err
	}
	today := clock.OrgToday(tx, orgID)
	days, err := calendar.History(tx, m, today.AddDate(0, 0, -maxHistoryDays), today)
	if err != nil || len(days) == 0 {
		return err
	}
	date := func(s string) time.Time { d, _ := parseDay(s); return d }
	f := models.StaffFormer{OrganizationID: orgID, FirstDate: date(days[0].Date), LastDate: date(days[len(days)-1].Date),
		DeleteAfter: time.Now().AddDate(0, 0, models.FormerDays)}
	if err := tx.Create(&f).Error; err != nil {
		return err
	}
	rows := make([]models.StaffFormerDay, 0, len(days))
	for _, d := range days {
		rows = append(rows, models.StaffFormerDay{FormerID: f.ID, OrganizationID: orgID, Date: date(d.Date), UsualWorking: d.UsualWorking,
			Working: d.Working, Reason: d.Reason, Holiday: d.Holiday, Paid: d.Paid, Restored: d.Restored})
	}
	if err := tx.CreateInBatches(rows, 200).Error; err != nil {
		return err
	}
	notify.AccountDeleted(tx, orgID, f.ID, userID)
	return nil
}
