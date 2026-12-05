package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/routines"
)

// TeamHandler — команда дома: роль и имя человека, убрать из команды, покинуть команду,
// передать роль основного админа (owner) другому админу.
//
// Правила (docs/brand/voice.md, роли):
//   - основной админ один; его нельзя убрать, понизить или пригласить — только передать роль;
//   - чужое имя не меняют: каждый меняет своё в профиле;
//   - свою роль не меняют и себя не убирают: для этого «Покинуть команду»;
//   - основной админ покинуть команду не может — сначала передаёт роль или удаляет дом.
type TeamHandler struct {
	db *gorm.DB
}

func NewTeamHandler(db *gorm.DB) *TeamHandler {
	return &TeamHandler{db: db}
}

const maxTeamName = 80

// cleanTeamName — имя человека в команде: без лишних пробелов, не длиннее maxTeamName символов,
// без управляющих и невидимых символов (NUL ломает запрос к базе, смена направления текста и
// символы нулевой ширины позволяют подделать, как имя выглядит у других).
func cleanTeamName(s string) (string, bool) {
	s = strings.Join(strings.Fields(s), " ")
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return "", false
		}
	}
	return s, utf8.RuneCountInString(s) <= maxTeamName
}

// teamDisplayName — что хранить как имя в команде: совпало с именем аккаунта — ничего, команда видит имя
// из аккаунта (и его смену самим человеком).
func teamDisplayName(teamName, accountName string) string {
	if teamName == strings.TrimSpace(accountName) {
		return ""
	}
	return teamName
}

// activeMember — активное членство userId в доме orgID; иначе 404.
func (h *TeamHandler) activeMember(c *gin.Context, orgID uint) (*models.Membership, bool) {
	uid, err := strconv.ParseUint(c.Param("userId"), 10, 64)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "member not found"})
		return nil, false
	}
	var t models.Membership
	if err := h.db.Where("user_id = ? AND organization_id = ? AND status = ?", uint(uid), orgID, models.MembershipActive).
		First(&t).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "member not found"})
		return nil, false
	}
	return &t, true
}

// UpdateMember — PATCH /orgs/:orgId/members/:userId {role?, name?} (manage_team). name — только чтобы вернуть
// собственное имя человека (пустое или совпадающее с именем аккаунта).
func (h *TeamHandler) UpdateMember(c *gin.Context) {
	me := middleware.MustMembership(c)
	var body struct {
		Role *models.Role `json:"role"`
		Name *string      `json:"name"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || (body.Role == nil && body.Name == nil) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "role or name is required"})
		return
	}
	t, ok := h.activeMember(c, me.OrganizationID)
	if !ok {
		return
	}
	updates := map[string]any{}
	if body.Role != nil && *body.Role != t.Role {
		switch {
		case !models.IsInvitableRole(*body.Role):
			c.JSON(http.StatusBadRequest, gin.H{"error": "role must be admin, manager or helper", "code": "bad_role"})
			return
		case t.Role == models.RoleOwner:
			c.JSON(http.StatusForbidden, gin.H{"error": "the main admin's role is changed only by transfer", "code": "owner_role"})
			return
		case t.UserID == me.UserID:
			c.JSON(http.StatusBadRequest, gin.H{"error": "you can't change your own role", "code": "own_role"})
			return
		}
		updates["role"] = *body.Role
	}
	if body.Name != nil {
		name, ok := cleanTeamName(*body.Name)
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "name is too long", "code": "name_too_long"})
			return
		}
		var u models.User
		if err := h.db.Select("id", "name").First(&u, t.UserID).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
			return
		}
		// Имя человек меняет себе сам (решение владелицы 30.11.2026). Здесь можно только вернуть собственное имя
		// тому, кого раньше назвали иначе; прежнее имя, присланное ещё раз, ничего не меняет.
		display := teamDisplayName(name, u.Name)
		if display != "" && display != t.DisplayName {
			c.JSON(http.StatusForbidden, gin.H{"error": "people change their own name", "code": "own_name"})
			return
		}
		// Непустое здесь — прежнее имя: не пишем, иначе вернули бы то, что параллельно уже сняли.
		if display == "" {
			updates["display_name"] = ""
		}
	}
	if len(updates) > 0 {
		// Роль могла поменяться между чтением и записью (передача роли основного админа, выход) —
		// пишем, только если человек всё ещё активен и не стал основным админом.
		err := h.db.Transaction(func(tx *gorm.DB) error {
			role, changes := updates["role"].(models.Role)
			var now models.Membership
			if changes {
				if err := tx.Clauses(clause.Locking{Strength: "NO KEY UPDATE"}).First(&now, t.ID).Error; errors.Is(err, gorm.ErrRecordNotFound) {
					return errTeamChanged
				} else if err != nil {
					return err
				}
				// Перестал быть помощником — сегодняшний день ещё записан; стал — записываем с сегодняшнего.
				if err := endHistory(tx, now); err != nil {
					return err
				}
			}
			q := tx.Model(&models.Membership{}).Where("id = ? AND status = ?", t.ID, models.MembershipActive)
			if changes {
				q = q.Where("role <> ?", models.RoleOwner)
			}
			res := q.Updates(updates)
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return errTeamChanged
			}
			// Без права вести рецепты подключение ИИ-приложения не работает; отзываем в той же транзакции,
			// чтобы не ожило при новом повышении, даже если отзыв не удался бы отдельно.
			if _, changed := updates["role"]; changed {
				var m models.Membership
				if err := tx.First(&m, t.ID).Error; err != nil {
					return err
				}
				if !middleware.Can(&m, middleware.CapManageRecipes) {
					if err := models.RevokeOAuthGrants(tx, t.UserID, t.OrganizationID); err != nil {
						return err
					}
				}
			}
			if !changes || now.Role == role {
				return nil
			}
			if role == models.RoleHelper {
				if err := beginHistory(tx, t.OrganizationID, t.UserID); err != nil {
					return err
				}
			}
			return logSetting(tx, models.DayEventRole, t.OrganizationID, t.UserID, me.UserID, "role", string(now.Role), string(role))
		})
		if err != nil && !errors.Is(err, errTeamChanged) {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
			return
		}
		if err != nil {
			c.JSON(http.StatusConflict, gin.H{"error": "the team has changed, reload", "code": "team_changed"})
			return
		}
	}
	if role, changed := updates["role"]; changed && (role == models.RoleHelper || t.Role == models.RoleHelper) {
		// Выходные есть только у помощников: собранные дни — сразу по новой роли.
		today := clock.OrgToday(h.db, t.OrganizationID)
		routines.Reassign(h.db, t.OrganizationID, today, today.AddDate(0, 0, routines.Days))
		taskDayOff(h.db, t.OrganizationID, me.UserID, today, today.AddDate(1, 0, 0))
	}
	h.db.First(t, t.ID)
	var u models.User
	h.db.First(&u, t.UserID)
	c.JSON(http.StatusOK, memberView(*t, u))
}

// RemoveMember — DELETE /orgs/:orgId/members/:userId (manage_team): убрать человека из команды.
// Аккаунт и сделанные задачи остаются; вернуть можно новой ссылкой.
func (h *TeamHandler) RemoveMember(c *gin.Context) {
	me := middleware.MustMembership(c)
	t, ok := h.activeMember(c, me.OrganizationID)
	if !ok {
		return
	}
	if t.Role == models.RoleOwner {
		c.JSON(http.StatusForbidden, gin.H{"error": "the main admin can't be removed", "code": "owner_role"})
		return
	}
	if t.UserID == me.UserID {
		c.JSON(http.StatusBadRequest, gin.H{"error": "use leave to leave the team", "code": "use_leave"})
		return
	}
	if !h.deactivate(c, t) {
		return
	}
	helperRemoved(c, h.db, t, "disabled")
	c.Status(http.StatusNoContent)
}

// deactivate — deactivateMember в транзакции с ответом об ошибке; false — ответ уже отправлен.
func (h *TeamHandler) deactivate(c *gin.Context, m *models.Membership) bool {
	err := h.db.Transaction(func(tx *gorm.DB) error { return deactivateMember(tx, m, middleware.MustMembership(c).UserID) })
	if errors.Is(err, errTeamChanged) {
		c.JSON(http.StatusConflict, gin.H{"error": "the team has changed, reload", "code": "team_changed"})
		return false
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return false
	}
	return true
}

// Leave — POST /orgs/:orgId/leave: покинуть команду (все, кроме основного админа).
func (h *TeamHandler) Leave(c *gin.Context) {
	me := middleware.MustMembership(c)
	if me.Role == models.RoleOwner {
		c.JSON(http.StatusConflict, gin.H{"error": "the main admin must transfer the role or delete the home", "code": "owner_cannot_leave"})
		return
	}
	if !h.deactivate(c, me) {
		return
	}
	helperRemoved(c, h.db, me, "left")
	c.Status(http.StatusNoContent)
}

var errTeamChanged = errors.New("membership changed concurrently")

// deactivateMember — человек больше не в команде: членство выключено (по новой ссылке вернётся),
// его ссылки-приглашения отозваны, регулярные задачи и несделанные задачи с сегодняшнего дня
// остаются без исполнителя. Основного админа так не выключить — даже если он стал им только что.
func deactivateMember(tx *gorm.DB, m *models.Membership, actor uint) error {
	if err := lockHome(tx, m.OrganizationID); err != nil {
		return err
	}
	// Роль и график могли поменяться; членство — до дней: тот же порядок блокировок, что у правок графика.
	var now models.Membership
	if err := tx.Clauses(clause.Locking{Strength: "NO KEY UPDATE"}).First(&now, m.ID).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return errTeamChanged
	} else if err != nil {
		return err
	}
	if err := endHistory(tx, now); err != nil {
		return err
	}
	res := tx.Model(&models.Membership{}).
		Where("id = ? AND status = ? AND role <> ?", m.ID, models.MembershipActive, models.RoleOwner).
		Update("status", models.MembershipDisabled)
	if res.Error != nil {
		return res.Error
	}
	// Подключения (Claude) к этому дому больше не нужны.
	if err := models.RevokeOAuthGrants(tx, m.UserID, m.OrganizationID); err != nil {
		return err
	}
	if res.RowsAffected != 1 {
		return errTeamChanged
	}
	if err := logSetting(tx, models.DayEventLeft, m.OrganizationID, m.UserID, actor, "", "", ""); err != nil {
		return err
	}
	// Ссылки, которые он создал или в которых поменял роль, больше не работают — иначе мог бы вернуться по своей же ссылке.
	// В журнале — кто убрал (или сам ушёл): причина inviter_left.
	if _, err := revokeInvites(tx, models.InviteRevokeInviterLeft, actor,
		"organization_id = ? AND (invited_by = ? OR role_set_by = ?)", m.OrganizationID, m.UserID, m.UserID); err != nil {
		return err
	}
	return releaseMemberWork(tx, m.OrganizationID, m.UserID)
}

// releaseMemberWork — дела человека, которого больше нет в команде (членство уже выключено или удалено).
func releaseMemberWork(tx *gorm.DB, orgID, userID uint) error {
	if err := tx.Model(&models.RecurringTask{}).
		Where("organization_id = ? AND assigned_to_user_id = ?", orgID, userID).
		Update("assigned_to_user_id", nil).Error; err != nil {
		return err
	}
	// Даты дней хранятся то с UTC-, то с местной полуночью — берём со вчерашнего дня с запасом.
	since := clock.Now().AddDate(0, 0, -1)
	days := tx.Model(&models.DailySchedule{}).Select("id").Where("organization_id = ? AND date >= ?", orgID, since)
	// «Ритм дома»: его регулярные задачи — тому, кто их поставил, или основному админу (решение 22.11.2026).
	// Уже собранные несделанные задачи этих рутин с сегодняшнего дня — туда же, а не «без исполнителя».
	var rs []models.Routine
	if err := tx.Where("organization_id = ? AND assigned_to_user_id = ?", orgID, userID).Find(&rs).Error; err != nil {
		return err
	}
	if len(rs) > 0 {
		if err := tx.Exec(models.ReassignOrphanRoutinesSQL).Error; err != nil {
			return err
		}
		for _, r := range rs {
			var now models.Routine
			if err := tx.First(&now, r.ID).Error; err != nil || now.AssignedToUserID == userID {
				continue
			}
			if err := tx.Model(&models.ScheduleTask{}).
				Where("routine_id = ? AND assigned_to_user_id = ? AND completed = ? AND schedule_id IN (?)", r.ID, userID, false, days).
				Update("assigned_to_user_id", now.AssignedToUserID).Error; err != nil {
				return err
			}
		}
	}
	// Чужие регулярные задачи, которые на день отдали ему (решение на выходной): тому, кто поставил, или основному админу.
	if err := tx.Exec(`UPDATE schedule_tasks t SET assigned_to_user_id = COALESCE(
			(SELECT m.user_id FROM memberships m WHERE m.organization_id = r.organization_id AND m.user_id = r.created_by AND m.status = 'active'),
			(SELECT m.user_id FROM memberships m WHERE m.organization_id = r.organization_id AND m.role = 'owner' AND m.status = 'active' ORDER BY m.id LIMIT 1))
		FROM routines r WHERE r.id = t.routine_id AND t.organization_id = ? AND t.assigned_to_user_id = ?
			AND NOT t.completed AND t.schedule_id IN (?)`, orgID, userID, days).Error; err != nil {
		return err
	}
	if err := routines.ReleaseOneOffs(tx, orgID, userID, days); err != nil {
		return err
	}
	return tx.Model(&models.ScheduleTask{}).
		Where("organization_id = ? AND assigned_to_user_id = ? AND completed = ? AND schedule_id IN (?)", orgID, userID, false, days).
		Update("assigned_to_user_id", nil).Error
}

// TransferOwnership — POST /orgs/:orgId/transfer-ownership {user_id, password | reauth} (own_home):
// основной админ передаёт роль другому админу и сам становится админом.
func (h *TeamHandler) TransferOwnership(c *gin.Context) {
	me := middleware.MustMembership(c)
	var body struct {
		UserID uint `json:"user_id" binding:"required"`
		confirmation
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.empty() {
		c.JSON(http.StatusBadRequest, gin.H{"error": "user_id and password are required"})
		return
	}
	var user models.User
	if err := h.db.First(&user, me.UserID).Error; err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "user not found"})
		return
	}
	if !(&AuthHandler{db: h.db}).confirmed(c, &user, body.confirmation) {
		return
	}
	err := h.db.Transaction(func(tx *gorm.DB) error {
		// Дом раньше билета подтверждения — тот же порядок, что у удаления аккаунта.
		if err := lockHome(tx, me.OrganizationID); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return errTeamChanged
			}
			return err
		}
		if err := useReauth(tx, &user, body.confirmation); err != nil {
			return err
		}
		return transferOwnership(tx, me.OrganizationID, me.UserID, body.UserID)
	})
	if errors.Is(err, errReauthGone) {
		reauthRequired(c)
		return
	}
	if errors.Is(err, errNotAdmin) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "the new main admin must be an admin of this home", "code": "successor_not_admin"})
		return
	}
	if errors.Is(err, errTeamChanged) {
		c.JSON(http.StatusConflict, gin.H{"error": "the team has changed, reload", "code": "team_changed"})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	c.Status(http.StatusNoContent)
}

var errNotAdmin = errors.New("successor is not an active admin")

// transferOwnership — to (активный админ) становится основным админом, from — админом.
// Сначала понижаем from: две одновременные передачи не дадут двух основных админов —
// вторая не найдёт from основным админом и откатится. Вызывать внутри транзакции.
func transferOwnership(tx *gorm.DB, orgID, from, to uint) error {
	if from == to {
		return errNotAdmin
	}
	// Дом — первым, как в deactivateMember и DeleteAccount: иначе встречная блокировка с выходом из команды.
	if err := lockHome(tx, orgID); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errTeamChanged
		}
		return err
	}
	res := tx.Model(&models.Membership{}).
		Where("organization_id = ? AND user_id = ? AND status = ? AND role = ?", orgID, from, models.MembershipActive, models.RoleOwner).
		Update("role", models.RoleAdmin)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return errTeamChanged
	}
	res = tx.Model(&models.Membership{}).
		Where("organization_id = ? AND user_id = ? AND status = ? AND role = ?", orgID, to, models.MembershipActive, models.RoleAdmin).
		Update("role", models.RoleOwner)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return errNotAdmin
	}
	// Основной админ по членству, но это поле читает «Ритм дома» (кому достаются задачи ушедших).
	return tx.Model(&models.Organization{}).Where("id = ?", orgID).UpdateColumn("owner_user_id", to).Error
}
