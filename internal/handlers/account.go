package handlers

import (
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
)

// DeleteMe — DELETE /auth/me {password | reauth, successor_id?, delete_home?}: удалить свой аккаунт навсегда
// (App Store, Guideline 5.1.1(v)). Пароль (или подтверждение Apple, Google, кодом) спрашиваем ещё раз,
// чтобы удаление не случилось по ошибке.
//
// Основной админ решает, что будет с домом, где есть кто-то ещё:
//   - successor_id — передать роль этому админу, дом остаётся;
//   - delete_home  — удалить дом целиком (у остальных пропадает доступ, аккаунты остаются);
//   - ни того ни другого — 409 home_decision_required со списком админов, кому можно передать.
//
// Дом, где больше никого нет, удаляется вместе с аккаунтом. Остальные просто уходят из команды:
// их задачи остаются без исполнителя.
func (h *AuthHandler) DeleteMe(c *gin.Context) {
	user, ok := h.currentUser(c)
	if !ok {
		return
	}
	var body struct {
		confirmation
		SuccessorID uint `json:"successor_id"`
		DeleteHome  bool `json:"delete_home"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.empty() {
		c.JSON(http.StatusBadRequest, gin.H{"error": "password is required"})
		return
	}
	if !h.confirmed(c, user, body.confirmation) {
		return
	}
	var pending []gin.H
	err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := lockHomesOf(tx, user.ID); err != nil {
			return err
		}
		homes, err := homesNeedingDecision(tx, user.ID)
		if err != nil {
			return err
		}
		for _, home := range homes {
			switch {
			case body.DeleteHome:
				// дом удалит DeleteAccount: пользователь в нём всё ещё основной админ
			case body.SuccessorID != 0 && home.hasAdmin(body.SuccessorID):
				if err := transferOwnership(tx, home.OrgID, user.ID, body.SuccessorID); err != nil {
					return err
				}
			default:
				pending = append(pending, home.view())
			}
		}
		if len(pending) > 0 {
			return errDecisionRequired
		}
		if err := useReauth(tx, user, body.confirmation); err != nil {
			return err
		}
		return DeleteAccount(tx, user.ID)
	})
	if errors.Is(err, errReauthGone) {
		reauthRequired(c)
		return
	}
	if errors.Is(err, errTeamChanged) || errors.Is(err, errNotAdmin) {
		c.JSON(http.StatusConflict, gin.H{"error": "the team has changed, reload", "code": "team_changed"})
		return
	}
	if errors.Is(err, errDecisionRequired) {
		c.JSON(http.StatusConflict, gin.H{"error": "decide what happens to the home", "code": "home_decision_required", "homes": pending})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	h.RevokeAppleSoon()
	c.Status(http.StatusNoContent)
}

var errDecisionRequired = errors.New("home decision required")

type homeDecision struct {
	OrgID   uint
	OrgName string
	Admins  []models.Membership
	Others  int64 // сколько ещё людей в команде
	names   map[uint]string
}

func (d homeDecision) hasAdmin(userID uint) bool {
	for _, a := range d.Admins {
		if a.UserID == userID {
			return true
		}
	}
	return false
}

func (d homeDecision) view() gin.H {
	admins := make([]gin.H, 0, len(d.Admins))
	for _, a := range d.Admins {
		admins = append(admins, gin.H{"user_id": a.UserID, "name": d.names[a.UserID]})
	}
	return gin.H{"org_id": d.OrgID, "org_name": d.OrgName, "admins": admins, "members": d.Others}
}

// homesNeedingDecision — дома, где userID основной админ и в команде есть кто-то ещё.
func homesNeedingDecision(tx *gorm.DB, userID uint) ([]homeDecision, error) {
	var owned []models.Membership
	if err := tx.Where("user_id = ? AND role = ? AND status = ?", userID, models.RoleOwner, models.MembershipActive).Find(&owned).Error; err != nil {
		return nil, err
	}
	var out []homeDecision
	for _, o := range owned {
		d := homeDecision{OrgID: o.OrganizationID, names: map[uint]string{}}
		active := tx.Model(&models.Membership{}).Where("organization_id = ? AND status = ? AND user_id <> ?", o.OrganizationID, models.MembershipActive, userID)
		if err := active.Count(&d.Others).Error; err != nil {
			return nil, err
		}
		if d.Others == 0 {
			continue
		}
		if err := tx.Where("organization_id = ? AND status = ? AND role = ? AND user_id <> ?", o.OrganizationID, models.MembershipActive, models.RoleAdmin, userID).
			Order("created_at ASC").Find(&d.Admins).Error; err != nil {
			return nil, err
		}
		for _, a := range d.Admins {
			var u models.User
			tx.First(&u, a.UserID)
			d.names[a.UserID] = memberView(a, u).Name
		}
		var org models.Organization
		tx.First(&org, o.OrganizationID)
		d.OrgName = org.Name
		out = append(out, d)
	}
	return out, nil
}

// lockHomesOf — дома человека, в одном порядке у всех: приглашения и вступления этих домов ждут конца удаления
// (иначе ссылка, созданная в ту же секунду, пережила бы автора).
func lockHomesOf(tx *gorm.DB, userID uint) error {
	var ids []uint
	return tx.Raw(`SELECT id FROM organizations WHERE id IN (SELECT organization_id FROM memberships WHERE user_id = ?)
		ORDER BY id FOR NO KEY UPDATE`, userID).Scan(&ids).Error
}

// DeleteAccount удаляет пользователя и всё, что ему принадлежит. Вызывать внутри транзакции.
// Какие таблицы это касается и что в них остаётся — account_tables_test.go.
func DeleteAccount(tx *gorm.DB, userID uint) error {
	if err := lockHomesOf(tx, userID); err != nil {
		return err
	}
	// Дома, которыми владеет пользователь, удаляются целиком — если в доме нет другого владельца.
	// Владельца определяем по членству с ролью owner — так же, как права в middleware.
	var owned []uint
	err := tx.Model(&models.Membership{}).
		Where("user_id = ? AND role = ?", userID, models.RoleOwner).
		Where("NOT EXISTS (SELECT 1 FROM memberships o WHERE o.organization_id = memberships.organization_id AND o.role = ? AND o.user_id <> ?)", models.RoleOwner, userID).
		Pluck("organization_id", &owned).Error
	if err != nil {
		return err
	}
	for _, orgID := range owned {
		if err := deleteOrganization(tx, orgID); err != nil {
			return err
		}
	}

	// Чужие дома: человек выходит из команды, его дела достаются тем, кто остался (как при «Покинуть команду»).
	var others []uint
	if err := tx.Model(&models.Membership{}).Where("user_id = ?", userID).Pluck("organization_id", &others).Error; err != nil {
		return err
	}
	// По одному дому: передача регулярных задач (ReassignOrphanRoutinesSQL) смотрит на все дома сразу, и если выйти
	// из всех разом, первый дом забрал бы задачи остальных до того, как они их передадут.
	for _, orgID := range others {
		// Дни, которые он отработал в этом доме, ещё месяц остаются у дома без имени (решение 30.11.2026).
		if err := keepFormer(tx, orgID, userID); err != nil {
			return err
		}
		if err := tx.Where("user_id = ? AND organization_id = ?", userID, orgID).Delete(&models.Membership{}).Error; err != nil {
			return err
		}
		if err := releaseMemberWork(tx, orgID, userID); err != nil {
			return err
		}
	}
	if err := forgetAuthor(tx, userID); err != nil {
		return err
	}

	// В чужих домах: убрать имя из задач и списков, удалить личное.
	steps := []func() error{
		func() error {
			return tx.Model(&models.ScheduleTask{}).Where("assigned_to_user_id = ?", userID).Update("assigned_to_user_id", nil).Error
		},
		func() error {
			return tx.Model(&models.RecurringTask{}).Where("assigned_to_user_id = ?", userID).Update("assigned_to_user_id", nil).Error
		},
		func() error {
			return tx.Model(&models.ShoppingListItem{}).Where("added_by_user_id = ?", userID).Update("added_by_user_id", nil).Error
		},
		func() error {
			return tx.Model(&models.ShoppingList{}).Where("closed_by_user_id = ?", userID).Update("closed_by_user_id", nil).Error
		},
		func() error {
			return tx.Model(&models.ShoppingList{}).Where("created_by_user_id = ?", userID).Update("created_by_user_id", 0).Error
		},
		func() error {
			// UpdateColumn: по updated_at joinHome решает, пустит ли убранного человека его ссылка.
			return tx.Model(&models.Membership{}).Where("invited_by = ?", userID).UpdateColumn("invited_by", nil).Error
		},
		func() error { return tx.Where("user_id = ?", userID).Delete(&models.StaffDayOverride{}).Error },
		func() error { return tx.Where("user_id = ?", userID).Delete(&models.StaffDay{}).Error },
		func() error { return tx.Where("user_id = ?", userID).Delete(&models.StaffDayEvent{}).Error },
		func() error {
			return tx.Where("notification_id IN (?)", tx.Model(&models.Notification{}).Select("id").Where("user_id = ?", userID)).
				Delete(&models.PushTicket{}).Error
		},
		func() error {
			return tx.Where("device_id IN (?)", tx.Model(&models.PushDevice{}).Select("id").Where("user_id = ?", userID)).
				Delete(&models.PushTicket{}).Error
		},
		func() error { return tx.Where("user_id = ?", userID).Delete(&models.Notification{}).Error },
		func() error { return tx.Where("user_id = ?", userID).Delete(&models.NotificationPref{}).Error },
		func() error { return tx.Where("user_id = ?", userID).Delete(&models.PushDevice{}).Error },
		func() error {
			return tx.Where("(invited_by = ? OR role_set_by = ?) AND status = ?", userID, userID, models.InvitePending).Delete(&models.Invite{}).Error
		},
		func() error { return tx.Where("user_id = ?", userID).Delete(&models.RefreshToken{}).Error },
		func() error { return tx.Where("user_id = ?", userID).Delete(&models.PasswordReset{}).Error },
		func() error { return tx.Where("user_id = ?", userID).Delete(&models.EmailChange{}).Error },
		func() error { return dropOAuth(tx, "user_id = ?", userID) },
		func() error { return tx.Where("user_id = ?", userID).Delete(&models.OAuthRequest{}).Error },
		func() error { return dropIdentities(tx, userID, 0) },
		func() error {
			return dropTickets(tx, "user_id = ? OR LOWER(email) = (SELECT LOWER(email) FROM users WHERE id = ?)", userID, userID)
		},
		func() error {
			// Сами коды гаснут, адрес заменяется отпечатком: иначе удалением аккаунта обнуляли бы лимит писем на адрес.
			var u models.User
			if err := tx.Select("id", "email").First(&u, userID).Error; err != nil {
				return err
			}
			return tx.Model(&models.EmailCode{}).Where("LOWER(email) = LOWER(?)", u.Email).
				Updates(map[string]any{"email": codeLimitKey(u.Email), "expires_at": time.Now()}).Error
		},
		func() error { return tx.Delete(&models.User{}, userID).Error },
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

// forgetAuthor — записи, которые человек сделал в чужих домах, остаются у дома, но без его имени, почты и номера.
// updated_at не меняем: «Изменено» у рецепта не должно прыгать на день удаления чужого аккаунта.
func forgetAuthor(tx *gorm.DB, userID uint) error {
	for _, q := range []string{
		"UPDATE recipes SET updated_by_id = NULL, updated_by_name = '' WHERE updated_by_id = ?",
		"UPDATE recipe_imports SET user_id = 0, user_name = '' WHERE user_id = ?",
		"UPDATE meal_swaps SET created_by_user_id = NULL WHERE created_by_user_id = ?",
		"UPDATE staff_day_overrides SET created_by = 0 WHERE created_by = ?",
		"UPDATE staff_day_events SET created_by = 0 WHERE created_by = ?",
		"UPDATE routine_day_decisions SET decided_by = 0 WHERE decided_by = ?",
		// Решение «сделает он» больше некому выполнить: ещё не собранный день вернётся к тому, кто поставил задачу, или к основному админу
		// (собранный передаёт releaseMemberWork).
		"DELETE FROM routine_day_decisions WHERE user_id = ?",
		`UPDATE routines r SET created_by = COALESCE((SELECT m.user_id FROM memberships m
			WHERE m.organization_id = r.organization_id AND m.role = 'owner' AND m.status = 'active' ORDER BY m.id LIMIT 1), 0)
			WHERE created_by = ?`,
		"UPDATE routines SET assigned_to_user_id = 0 WHERE assigned_to_user_id = ?", // дом без основного админа
		`UPDATE organizations o SET owner_user_id = COALESCE((SELECT m.user_id FROM memberships m
			WHERE m.organization_id = o.id AND m.role = 'owner' AND m.status = 'active' ORDER BY m.id LIMIT 1), 0)
			WHERE owner_user_id = ?`,
		// Приглашения, отправленные на его почту в другие дома: адреса в них не остаётся. Ожидающее не может
		// превратиться в ссылку «для любого», поэтому отзывается — но только если почта доказана: иначе чужие
		// приглашения гасил бы любой, кто зарегистрировался на чужой адрес. Недоказанное уберёт RunRetention.
		`UPDATE invites SET email = '', name = '', status = CASE WHEN status = 'pending' THEN 'revoked' ELSE status END
			WHERE EXISTS (SELECT 1 FROM users u WHERE u.id = ? AND LOWER(u.email) = LOWER(invites.email)
			AND (invites.status <> 'pending' OR u.email_verified_at IS NOT NULL))`,
		"UPDATE invites SET invited_by = 0 WHERE invited_by = ? AND status <> 'pending'", // ожидающие удаляются ниже
		"UPDATE invites SET role_set_by = 0 WHERE role_set_by = ? AND status <> 'pending'",
	} {
		if err := tx.Exec(q, userID).Error; err != nil {
			return err
		}
	}
	return nil
}

// dropOAuth удаляет подключения (Claude) вместе с их кодами и токенами.
func dropOAuth(tx *gorm.DB, where string, args ...any) error {
	grants := func() *gorm.DB { return tx.Model(&models.OAuthGrant{}).Select("id").Where(where, args...) }
	if err := tx.Where("grant_id IN (?)", grants()).Delete(&models.OAuthToken{}).Error; err != nil {
		return err
	}
	if err := tx.Where(where, args...).Delete(&models.OAuthCode{}).Error; err != nil {
		return err
	}
	return tx.Where(where, args...).Delete(&models.OAuthGrant{}).Error
}

// deleteOrganization удаляет дом и все его данные. Новая таблица с данными дома — сюда и в account_tables_test.go
// (без этого тест падает). Порядок важен: сначала связи и дочерние
// таблицы, потом то, на что они ссылаются (задачи → рецепты, зоны, категории).
func deleteOrganization(tx *gorm.DB, orgID uint) error {
	inOrg := func(model any) *gorm.DB {
		return tx.Model(model).Select("id").Where("organization_id = ?", orgID)
	}
	tasks := inOrg(&models.ScheduleTask{})
	recipes := inOrg(&models.Recipe{})
	mealTimes := inOrg(&models.MealTime{})
	zones := inOrg(&models.CleaningZone{})

	// Таблицы связей many2many (без моделей).
	joins := []struct {
		table, where string
		arg          *gorm.DB
	}{
		{"meal_recipes", "schedule_task_id IN (?)", tasks},
		{"meal_recipes", "recipe_id IN (?)", recipes},
		{"task_zones", "schedule_task_id IN (?)", tasks},
		{"task_zones", "cleaning_zone_id IN (?)", zones},
		{"recipe_meal_times", "recipe_id IN (?)", recipes},
		{"recipe_meal_times", "meal_time_id IN (?)", mealTimes},
	}
	for _, j := range joins {
		if err := tx.Exec("DELETE FROM "+j.table+" WHERE "+j.where, j.arg).Error; err != nil {
			return err
		}
	}
	if err := tx.Where("recurring_task_id IN (?)", inOrg(&models.RecurringTask{})).Delete(&models.RecurringTaskSkip{}).Error; err != nil {
		return err
	}
	if err := tx.Where("notification_id IN (?)", inOrg(&models.Notification{})).Delete(&models.PushTicket{}).Error; err != nil {
		return err
	}
	// «Ритм дома»: у этих таблиц своего organization_id нет.
	for _, m := range []any{&models.RoutineDish{}, &models.RoutineChecklistItem{}, &models.RoutineSkip{}, &models.RoutineDayDecision{}} {
		if err := tx.Where("routine_id IN (?)", inOrg(&models.Routine{})).Delete(m).Error; err != nil {
			return err
		}
	}
	if err := tx.Where("task_id IN (?)", tasks).Delete(&models.TaskDish{}).Error; err != nil {
		return err
	}
	if err := dropOAuth(tx, "org_id = ?", orgID); err != nil {
		return err
	}

	scoped := []any{
		&models.Notification{},
		&models.NotificationPref{},
		&models.StaffDayOverride{},
		&models.StaffDay{},
		&models.StaffDayEvent{},
		&models.StaffFormerDay{},
		&models.StaffFormer{},
		&models.RecipeComment{},
		&models.ShoppingListItem{},
		&models.ShoppingList{},
		&models.MealSwap{},
		&models.ScheduleTask{},
		&models.DailySchedule{},
		&models.RecurringTask{},
		&models.Routine{},
		&models.TaskCategory{},
		&models.ChildcareSchedule{},
		&models.CleaningZone{},
		&models.MealTime{},
		&models.Recipe{},
		&models.RecipeImport{},
		&models.DishType{},
		&models.Settings{},
		&models.Invite{},
		&models.Membership{},
	}
	for _, m := range scoped {
		if err := tx.Where("organization_id = ?", orgID).Delete(m).Error; err != nil {
			return err
		}
	}
	return tx.Delete(&models.Organization{}, orgID).Error
}
