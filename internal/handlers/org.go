package handlers

import (
	"errors"
	"net/http"
	"time"

	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// OrgHandler — эндпоинты уровня организации (участники, настройки и т.п.).
type OrgHandler struct {
	db *gorm.DB
}

func NewOrgHandler(db *gorm.DB) *OrgHandler {
	return &OrgHandler{db: db}
}

// MemberView — то, что отдаём наружу (без лишних полей).
type MemberView struct {
	ID             uint                    `json:"id"`
	UserID         uint                    `json:"user_id"`
	OrganizationID uint                    `json:"organization_id"`
	Role           models.Role             `json:"role"`
	Status         models.MembershipStatus `json:"status"`
	InvitedBy      *uint                   `json:"invited_by,omitempty"`
	Name           string                  `json:"name"`         // имя в команде, иначе — из аккаунта
	DisplayName    string                  `json:"display_name"` // как назвал админ (может быть пустым)
	AccountName    string                  `json:"account_name"` // имя, которое человек указал сам
	Email          string                  `json:"email"`
	AvatarURL      string                  `json:"avatar_url,omitempty"`
	CreatedAt      string                  `json:"created_at"`
	// Язык интерфейса человека (один из языков приложения; пусто — не из списка): приложение заранее готовит перевод
	// с языков тех, кто пишет в доме (автоперевод).
	Locale string `json:"locale,omitempty"`
	// Выходные и праздники — для подписи в списке команды
	DaysOff             []int  `json:"days_off"`
	HolidayCountry      string `json:"holiday_country"`
	VacationDaysPerYear int    `json:"vacation_days_per_year"`
	// Что осталось настроить новому помощнику (day_setup.go); нет — напоминать не о чем.
	Setup *DaySetup `json:"setup,omitempty"`
	// Повторяющиеся задачи человека — строка «Распорядок» на его карточке (помощник и участник).
	Routines *MemberRoutines `json:"routines,omitempty"`
}

// GetMembers возвращает всех участников организации.
// GET /orgs/:orgId/members  (authMw + orgMw + Require(CapManageTeam))
func (h *OrgHandler) GetMembers(c *gin.Context) {
	m := middleware.MustMembership(c)
	orgID := m.OrganizationID

	var memberships []models.Membership
	if err := h.db.
		Where("organization_id = ? AND status != ?", orgID, models.MembershipDisabled).
		Order("created_at ASC").
		Find(&memberships).Error; err != nil {
		serverError(c, err)
		return
	}

	// Собираем user_id-ы и загружаем пользователей одним запросом
	userIDs := make([]uint, len(memberships))
	for i, mb := range memberships {
		userIDs[i] = mb.UserID
	}

	var users []models.User
	if len(userIDs) > 0 {
		if err := h.db.Where("id IN ?", userIDs).Find(&users).Error; err != nil {
			serverError(c, err)
			return
		}
	}

	// Индексируем пользователей по ID
	userMap := make(map[uint]models.User, len(users))
	for _, u := range users {
		userMap[u.ID] = u
	}

	// Формируем ответ
	result := make([]MemberView, 0, len(memberships))
	full := middleware.Can(m, middleware.CapManageTeam)
	var routinesBy map[uint]*MemberRoutines
	if full {
		var err error
		if routinesBy, err = memberRoutines(h.db, orgID); err != nil {
			serverError(c, err)
			return
		}
	}
	for _, mb := range memberships {
		v := memberView(mb, userMap[mb.UserID])
		if full {
			r := routinesBy[mb.UserID]
			n := 0
			if r != nil {
				n = r.Count
			}
			v.Setup = daySetupFor(mb, n)
			if mb.Role == models.RoleHelper || mb.Role == models.RoleManager {
				if r == nil {
					r = &MemberRoutines{Titles: []string{}}
				}
				v.Routines = r
			}
		}
		if !full { // модератор: только кто есть кто — без почты, приглашений и настроек выходных
			v = MemberView{ID: v.ID, UserID: v.UserID, OrganizationID: v.OrganizationID, Role: v.Role, Status: v.Status,
				Name: v.Name, DisplayName: v.DisplayName, AccountName: v.AccountName, AvatarURL: v.AvatarURL, CreatedAt: v.CreatedAt,
				Locale: v.Locale, DaysOff: []int{}}
		}
		result = append(result, v)
	}

	c.JSON(http.StatusOK, result)
}

// memberView — участник для ответа API: имя в команде важнее имени из аккаунта.
func memberView(mb models.Membership, u models.User) MemberView {
	name := mb.DisplayName
	if name == "" {
		name = u.Name
	}
	return MemberView{
		ID:                  mb.ID,
		UserID:              mb.UserID,
		OrganizationID:      mb.OrganizationID,
		Role:                mb.Role,
		Status:              mb.Status,
		InvitedBy:           mb.InvitedBy,
		Name:                name,
		DisplayName:         mb.DisplayName,
		AccountName:         u.Name,
		Email:               u.Email,
		AvatarURL:           u.AvatarURL,
		CreatedAt:           mb.CreatedAt.Format("2006-01-02T15:04:05Z"),
		Locale:              models.LangStr(models.LangOf(u.Locale)),
		DaysOff:             daysOffList(mb.DaysOff),
		HolidayCountry:      calendar.PersonFrom(mb).Country,
		VacationDaysPerYear: mb.VacationDaysPerYear,
	}
}

// ── TaskCategory CRUD ────────────────────────────────────────────────────────

// GetTaskCategories возвращает все категории задач организации.
// GET /orgs/:orgId/task-categories
func (h *OrgHandler) GetTaskCategories(c *gin.Context) {
	m := middleware.MustMembership(c)
	var cats []models.TaskCategory
	if err := h.db.
		Where("organization_id = ?", m.OrganizationID).
		Order("sort_order ASC, id ASC").
		Find(&cats).Error; err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, cats)
}

// CreateTaskCategory создаёт новую пользовательскую категорию.
// POST /orgs/:orgId/task-categories  (CapManageSettings)
func (h *OrgHandler) CreateTaskCategory(c *gin.Context) {
	m := middleware.MustMembership(c)
	var input struct {
		Name      string `json:"name" binding:"required"`
		Icon      string `json:"icon"`
		Color     string `json:"color"`
		SortOrder int    `json:"sort_order"`
		Priority  string `json:"priority"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	cat := models.TaskCategory{
		OrganizationID: m.OrganizationID,
		Name:           input.Name,
		Icon:           input.Icon,
		Color:          input.Color,
		IsDefault:      false,
		SortOrder:      input.SortOrder,
		Priority:       normalizePriority(input.Priority),
		Lang:           models.AuthorLang(h.db, m.UserID),
	}
	if err := h.db.Create(&cat).Error; err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusCreated, cat)
}

// UpdateTaskCategory обновляет категорию.
// PUT /orgs/:orgId/task-categories/:id  (CapManageSettings)
func (h *OrgHandler) UpdateTaskCategory(c *gin.Context) {
	m := middleware.MustMembership(c)
	id := middleware.ID(c, "id")

	var cat models.TaskCategory
	if err := h.db.Where("id = ? AND organization_id = ?", id, m.OrganizationID).First(&cat).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "category not found"})
		return
	}

	var input struct {
		Name      string `json:"name"`
		Icon      string `json:"icon"`
		Color     string `json:"color"`
		SortOrder *int   `json:"sort_order"`
		Priority  string `json:"priority"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if input.Name != "" && input.Name != cat.Name {
		cat.Name = input.Name
		cat.Lang = models.AuthorLang(h.db, m.UserID) // название написано заново — на языке правящего
	}
	cat.Icon = input.Icon
	cat.Color = input.Color
	if input.SortOrder != nil {
		cat.SortOrder = *input.SortOrder
	}
	if input.Priority != "" {
		cat.Priority = normalizePriority(input.Priority)
	}

	if err := h.db.Save(&cat).Error; err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, cat)
}

// DeleteTaskCategory удаляет пользовательскую категорию (is_default=false).
// DELETE /orgs/:orgId/task-categories/:id  (CapManageSettings)
func (h *OrgHandler) DeleteTaskCategory(c *gin.Context) {
	m := middleware.MustMembership(c)
	id := middleware.ID(c, "id")

	var cat models.TaskCategory
	if err := h.db.Where("id = ? AND organization_id = ?", id, m.OrganizationID).First(&cat).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "category not found"})
		} else {
			serverError(c, err)
		}
		return
	}
	if cat.IsDefault {
		c.JSON(http.StatusForbidden, gin.H{"error": "cannot delete system category"})
		return
	}

	// Отвязываем всё, что стоит в этой категории: задачи дней, старые повторения и регулярные задачи
	// (без этого регулярная задача пропадала из новых дней). Всё или ничего.
	err := h.db.Transaction(func(tx *gorm.DB) error {
		for _, table := range []string{"schedule_tasks", "recurring_tasks", "routines"} {
			if err := tx.Exec("UPDATE "+table+" SET task_category_id = NULL WHERE task_category_id = ? AND organization_id = ?",
				cat.ID, m.OrganizationID).Error; err != nil {
				return err
			}
		}
		return tx.Delete(&cat).Error
	})
	if err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusNoContent, nil)
}

// normalizePriority приводит важность к одному из high | mid | normal.
func normalizePriority(p string) string {
	switch p {
	case "high", "mid":
		return p
	default:
		return "normal"
	}
}

// GetOrgSettings — настройки организации, нужные клиенту.
// GET /orgs/:orgId/settings
func (h *OrgHandler) GetOrgSettings(c *gin.Context) {
	m := middleware.MustMembership(c)
	var org models.Organization
	if err := h.db.First(&org, m.OrganizationID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "organization not found"})
		return
	}
	limit := org.HighPriorityLimit
	if limit <= 0 {
		limit = 3
	}
	tz := org.Timezone
	if tz == "" {
		tz = "Europe/Nicosia"
	}
	week := org.WeekStart
	if week == 0 {
		week = calendar.WeekStartFor(tz)
	}
	c.JSON(http.StatusOK, gin.H{"name": org.Name, "high_priority_limit": limit, "timezone": tz,
		"week_start": week, "week_start_auto": org.WeekStart == 0,
		"kid_stock_enabled": models.KidStockOn(h.db, org.ID), "member_langs": memberLangs(h.db, org.ID)})
}

// memberLangs — языки интерфейса тех, кто сейчас в доме (без повторов, по алфавиту): приложение готовит перевод с них
// заранее, когда человек выбрал язык или вступил в дом (автоперевод). Видно всем в доме — только языки, без того, чей
// какой (кто есть кто — в /members для тех, кто ведёт дом).
func memberLangs(db *gorm.DB, orgID uint) []string {
	var locales []string
	db.Model(&models.User{}).Distinct("users.locale").
		Joins("JOIN memberships m ON m.user_id = users.id").
		Where("m.organization_id = ? AND m.status = ?", orgID, models.MembershipActive).
		Order("users.locale").Pluck("users.locale", &locales)
	out := []string{}
	for _, l := range locales {
		if models.IsUILang(l) {
			out = append(out, l)
		}
	}
	return out
}

// UpdateOrgSettings — изменить настройки организации.
// PUT /orgs/:orgId/settings  (CapManageSettings)
func (h *OrgHandler) UpdateOrgSettings(c *gin.Context) {
	m := middleware.MustMembership(c)
	var input struct {
		HighPriorityLimit *int    `json:"high_priority_limit"`
		Timezone          *string `json:"timezone"`
		WeekStart         *int    `json:"week_start"` // 1, 6, 7 или 0 — по часовому поясу
		// Детской еде — пакеты запаса (задача 06): включать после ответа специалиста (PRD автоплана 7).
		KidStockEnabled *bool `json:"kid_stock_enabled"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if input.HighPriorityLimit != nil {
		l := *input.HighPriorityLimit
		if l < 1 || l > 10 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "high_priority_limit must be 1..10"})
			return
		}
		h.db.Model(&models.Organization{}).Where("id = ?", m.OrganizationID).Update("high_priority_limit", l)
	}
	if input.Timezone != nil {
		if _, err := time.LoadLocation(*input.Timezone); err != nil || *input.Timezone == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "unknown timezone"})
			return
		}
		h.db.Model(&models.Organization{}).Where("id = ?", m.OrganizationID).Update("timezone", *input.Timezone)
	}
	if input.WeekStart != nil {
		switch *input.WeekStart {
		case 0, calendar.Monday, calendar.Saturday, calendar.Sunday:
		default:
			c.JSON(http.StatusBadRequest, gin.H{"error": "week_start must be 0, 1, 6 or 7"})
			return
		}
		h.db.Model(&models.Organization{}).Where("id = ?", m.OrganizationID).Update("week_start", *input.WeekStart)
	}
	if input.KidStockEnabled != nil {
		h.db.Model(&models.Organization{}).Where("id = ?", m.OrganizationID).Update("kid_stock_enabled", *input.KidStockEnabled)
	}
	h.GetOrgSettings(c)
}
