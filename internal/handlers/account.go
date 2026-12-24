package handlers

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/analytics"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipelink"
	"podlevskikh/awesomeProject/internal/recipelog"
)

// DeleteMe — DELETE /auth/me {password | reauth, homes?: [{org_id, successor_id | delete}]}: удалить свой аккаунт навсегда
// (App Store, Guideline 5.1.1(v)). Пароль (или подтверждение Apple, Google, кодом) спрашиваем ещё раз,
// чтобы удаление не случилось по ошибке.
//
// Основной админ решает про каждый свой дом, где есть кто-то ещё (список — GET /auth/me/homes):
//   - successor_id — передать роль этому админу, дом остаётся;
//   - delete       — удалить дом целиком (у остальных пропадает доступ, аккаунты остаются);
//   - решения про какой-то из домов нет — 409 home_decision_required со списком таких домов, не меняется ничего.
//
// Дом, где больше никого нет, удаляется вместе с аккаунтом. Остальные просто уходят из команды:
// их задачи остаются без исполнителя.
//
// Сборки 1–2 шлют одно решение без номера дома (successor_id, delete_home): оно — про открытый у них дом (legacyChoice).
func (h *AuthHandler) DeleteMe(c *gin.Context) {
	user, ok := h.currentUser(c)
	if !ok {
		return
	}
	var body struct {
		confirmation
		Homes       *[]homeChoice `json:"homes"`
		SuccessorID uint          `json:"successor_id"`
		DeleteHome  bool          `json:"delete_home"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.empty() {
		c.JSON(http.StatusBadRequest, gin.H{"error": "password is required"})
		return
	}
	choices, ok := choicesByHome(body.Homes)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "each home needs exactly one decision", "code": "bad_homes"})
		return
	}
	if !h.confirmed(c, user, body.confirmation) {
		return
	}
	// Дома человека до удаления: какие из них исчезнут вместе с аккаунтом — тем после коммита удалим файлы фото.
	var homesBefore []uint
	h.db.Model(&models.Membership{}).Where("user_id = ?", user.ID).Pluck("organization_id", &homesBefore)
	var pending []gin.H
	err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := lockHomesOf(tx, user.ID); err != nil {
			return err
		}
		if err := lockUser(tx, user.ID); err != nil {
			return err
		}
		// Пока решаем и удаляем, роль человека ни в одном доме не меняется: дом, переданный ему в эту секунду,
		// удалился бы без всякого решения.
		if err := lockMembershipsOf(tx, user.ID); err != nil {
			return err
		}
		homes, err := ownedHomes(tx, user.ID)
		if err != nil {
			return err
		}
		if body.Homes == nil {
			choices = legacyChoice(c.GetHeader("X-Org-Id"), homes, homeChoice{SuccessorID: body.SuccessorID, Delete: body.DeleteHome})
		}
		for _, home := range homes {
			choice, decided := choices[home.OrgID]
			switch {
			case decided && choice.Delete, !decided && home.Others == 0:
				// дом удалит DeleteAccount: пользователь в нём всё ещё основной админ
			case decided && home.hasAdmin(choice.SuccessorID):
				if err := transferOwnership(tx, home.OrgID, user.ID, choice.SuccessorID); err != nil {
					return err
				}
			default: // не решили или преемника в доме уже нет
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
	h.purgeGoneHomes(homesBefore)
	analytics.Forget(user.ID) // PostHog (если включён): человек и его события удаляются вместе с аккаунтом
	c.Status(http.StatusNoContent)
}

var errDecisionRequired = errors.New("home decision required")

// homeChoice — что сделать с домом: передать админу или удалить. Ровно одно из двух.
type homeChoice struct {
	OrgID       uint `json:"org_id"`
	SuccessorID uint `json:"successor_id"`
	Delete      bool `json:"delete"`
}

// choicesByHome — решения по номеру дома; false — решение не одно: противоречивое, пустое или два на один дом.
func choicesByHome(list *[]homeChoice) (map[uint]homeChoice, bool) {
	out := map[uint]homeChoice{}
	if list == nil {
		return out, true
	}
	for _, ch := range *list {
		if _, twice := out[ch.OrgID]; twice || ch.OrgID == 0 || ch.Delete == (ch.SuccessorID != 0) {
			return nil, false
		}
		out[ch.OrgID] = ch
	}
	return out, true
}

// legacyChoice — решение старого приложения без номера дома. Оно спрашивало про открытый дом (X-Org-Id) и относится
// только к нему. Дом не назван — только если он у человека единственный. Нельзя понять — не применяем ни к какому.
func legacyChoice(orgHeader string, homes []homeDecision, choice homeChoice) map[uint]homeChoice {
	if !choice.Delete && choice.SuccessorID == 0 {
		return nil
	}
	if choice.Delete {
		choice.SuccessorID = 0 // прислали оба — раньше дом удалялся; преемник тут ничего не значит
	}
	if orgHeader != "" {
		if id, err := strconv.ParseUint(orgHeader, 10, 64); err == nil {
			return map[uint]homeChoice{uint(id): choice}
		}
		return nil
	}
	if len(homes) == 1 {
		return map[uint]homeChoice{homes[0].OrgID: choice}
	}
	return nil
}

// MyHomes — GET /auth/me/homes: дома, где человек основной админ, — что с ними решать перед удалением аккаунта.
func (h *AuthHandler) MyHomes(c *gin.Context) {
	user, ok := h.currentUser(c)
	if !ok {
		return
	}
	homes, err := ownedHomes(h.db, user.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	out := make([]gin.H, 0, len(homes))
	for _, d := range homes {
		out = append(out, d.view())
	}
	c.JSON(http.StatusOK, gin.H{"homes": out})
}

type homeDecision struct {
	OrgID   uint
	OrgName string
	Admins  []models.Membership
	Others  int64   // сколько ещё людей в команде
	People  []gin.H // кто они: имя в команде и почта — как в «Команде дома», которую основной админ и так видит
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
	return gin.H{"org_id": d.OrgID, "org_name": d.OrgName, "admins": admins, "members": d.Others, "people": d.People}
}

// ownedHomes — дома, где userID основной админ: кто в команде кроме него и кому дом можно передать.
func ownedHomes(tx *gorm.DB, userID uint) ([]homeDecision, error) {
	var owned []models.Membership
	if err := tx.Where("user_id = ? AND role = ? AND status = ?", userID, models.RoleOwner, models.MembershipActive).
		Order("id").Find(&owned).Error; err != nil {
		return nil, err
	}
	var out []homeDecision
	for _, o := range owned {
		d := homeDecision{OrgID: o.OrganizationID, People: []gin.H{}, names: map[uint]string{}}
		var others []models.Membership
		if err := tx.Where("organization_id = ? AND status = ? AND user_id <> ?", o.OrganizationID, models.MembershipActive, userID).
			Order("created_at ASC, id").Find(&others).Error; err != nil {
			return nil, err
		}
		d.Others = int64(len(others))
		for _, m := range others {
			var u models.User
			if err := tx.First(&u, m.UserID).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, err
			}
			name := memberView(m, u).Name
			d.People = append(d.People, gin.H{"user_id": m.UserID, "name": name, "email": u.Email, "role": m.Role})
			if m.Role == models.RoleAdmin {
				d.Admins = append(d.Admins, m)
				d.names[m.UserID] = name
			}
		}
		var org models.Organization
		if err := tx.First(&org, o.OrganizationID).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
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

// lockShoppingOf — живые списки домов человека: правки покупок идут под этой блокировкой (пакет shopping) и ждут конца
// удаления; после него членства уже нет, и запоздавшая отметка не запишет номер удалённого.
func lockShoppingOf(tx *gorm.DB, userID uint) error {
	var ids []uint
	return tx.Raw(`SELECT id FROM shopping_lists WHERE status = 'open'
		AND organization_id IN (SELECT organization_id FROM memberships WHERE user_id = ?)
		ORDER BY id FOR UPDATE`, userID).Scan(&ids).Error
}

// lockMembershipsOf — роли и членства человека не меняются до конца транзакции. Звать после lockHomesOf.
func lockMembershipsOf(tx *gorm.DB, userID uint) error {
	var ids []uint
	return tx.Raw("SELECT id FROM memberships WHERE user_id = ? ORDER BY id FOR UPDATE", userID).Scan(&ids).Error
}

// DeleteAccount удаляет пользователя и всё, что ему принадлежит. Вызывать внутри транзакции.
// Какие таблицы это касается и что в них остаётся — account_tables_test.go.
func DeleteAccount(tx *gorm.DB, userID uint) error {
	if err := lockHomesOf(tx, userID); err != nil {
		return err
	}
	if err := lockUser(tx, userID); err != nil {
		return err
	}
	if err := lockShoppingOf(tx, userID); err != nil {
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
			for _, f := range []string{"purchased_by_user_id", "removed_by_user_id"} {
				if err := tx.Model(&models.ShoppingListItem{}).Where(f+" = ?", userID).UpdateColumn(f, nil).Error; err != nil {
					return err
				}
			}
			return nil
		},
		func() error {
			return tx.Model(&models.ShoppingEvent{}).Where("user_id = ?", userID).Update("user_id", nil).Error
		},
		func() error {
			return tx.Model(&models.ShoppingMenuDish{}).Where("added_by_user_id = ?", userID).Update("added_by_user_id", nil).Error
		},
		func() error { return tx.Where("user_id = ?", userID).Delete(&models.ShoppingTrip{}).Error },
		func() error { return tx.Where("user_id = ?", userID).Delete(&models.ShoppingOp{}).Error },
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
		// Входы раньше устройств (sessions.go).
		func() error { return tx.Where("user_id = ?", userID).Delete(&models.RefreshToken{}).Error },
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
		func() error { return tx.Where("user_id = ?", userID).Delete(&models.PasswordReset{}).Error },
		func() error { return tx.Where("user_id = ?", userID).Delete(&models.QRLogin{}).Error },
		func() error { return tx.Where("user_id = ?", userID).Delete(&models.EmailChange{}).Error },
		func() error { return dropOAuth(tx, "user_id = ?", userID) },
		func() error { return tx.Where("user_id = ?", userID).Delete(&models.OAuthRequest{}).Error },
		func() error { return tx.Where("user_id = ?", userID).Delete(&models.MCPOp{}).Error },
		func() error { return recipelink.ForgetPerson(tx, userID) },
		func() error { return tx.Where("user_id = ?", userID).Delete(&models.AppEvent{}).Error },
		// Отметки дома остаются (North Star дома не проседает задним числом), кто нажал — забываем.
		func() error {
			return tx.Model(&models.TaskMark{}).Where("user_id = ?", userID).UpdateColumn("user_id", 0).Error
		},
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
		func() error {
			// Подписка с анкеты /tool на ту же почту: удалили аккаунт — писем тоже не будет.
			return tx.Where("email = (SELECT LOWER(email) FROM users WHERE id = ?)", userID).Delete(&models.ToolSubscriber{}).Error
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
	if err := revokeForDeleted(tx, userID); err != nil {
		return err
	}
	for _, q := range []string{
		"UPDATE recipes SET updated_by_id = NULL, updated_by_name = '' WHERE updated_by_id = ?",
		"UPDATE recipe_photos SET created_by_id = NULL WHERE created_by_id = ?",
		"UPDATE recipe_photo_uploads SET created_by_id = NULL WHERE created_by_id = ?",
		"UPDATE recipe_imports SET user_id = 0, user_name = '' WHERE user_id = ?",
		"UPDATE meal_swaps SET created_by_user_id = NULL WHERE created_by_user_id = ?",
		"UPDATE recipe_changes SET actor_user_id = NULL WHERE actor_user_id = ?",
		"UPDATE batches SET created_by_user_id = NULL WHERE created_by_user_id = ?",
		"UPDATE batches SET thaw_user_id = NULL WHERE thaw_user_id = ?",
		"UPDATE cooks SET created_by_user_id = NULL WHERE created_by_user_id = ?",
		"UPDATE week_plans SET approved_by_user_id = NULL WHERE approved_by_user_id = ?",
		"UPDATE week_plan_cooks SET person_id = 0 WHERE person_id = ?",
		// Минуты и предупреждения плана недели (JSON): номер человека — 0.
		`UPDATE week_plans w SET minutes = regexp_replace(minutes, '"person_id":' || x.u || '([,}])', '"person_id":0\1', 'g'),
			warnings = regexp_replace(warnings, '"person_id":' || x.u || '([,}])', '"person_id":0\1', 'g')
			FROM (SELECT ?::bigint AS u) x WHERE w.minutes ~ ('"person_id":' || x.u || '[,}]') OR w.warnings ~ ('"person_id":' || x.u || '[,}]')`,
		"UPDATE kid_refusals SET by_user_id = NULL WHERE by_user_id = ?",
		"UPDATE staff_day_overrides SET created_by = 0 WHERE created_by = ?",
		"UPDATE staff_day_events SET created_by = 0 WHERE created_by = ?",
		"UPDATE routine_day_decisions SET decided_by = 0 WHERE decided_by = ?",
		"UPDATE schedule_tasks SET created_by = NULL WHERE created_by = ?",
		"UPDATE schedule_tasks SET rest_from_user_id = NULL WHERE rest_from_user_id = ?",
		"UPDATE task_day_decisions SET decided_by = 0 WHERE decided_by = ?",
		"DELETE FROM task_day_decisions WHERE from_user_id = ?",
		// Слепок «не делаем»: номер автора не остаётся и в нём.
		`UPDATE task_day_decisions d SET kept = regexp_replace(kept, '"created_by":' || x.u || '([,}])', '"created_by":null\1', 'g')
			FROM (SELECT ?::bigint AS u) x WHERE d.kept ~ ('"created_by":' || x.u || '[,}]')`,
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
		// Его ожидающие ссылки уже отозваны (revokeForDeleted): номер автора не остаётся ни в одной.
		"UPDATE invites SET invited_by = 0 WHERE invited_by = ? AND status <> 'pending'",
		"UPDATE invites SET role_set_by = 0 WHERE role_set_by = ? AND status <> 'pending'",
		"UPDATE invite_events SET actor_user_id = NULL WHERE actor_user_id = ?",
	} {
		if err := tx.Exec(q, userID).Error; err != nil {
			return err
		}
	}
	return nil
}

// revokeForDeleted — аккаунт удаляют: его ожидающие ссылки и ожидающие приглашения на его доказанную почту
// отзываются с причиной account_deleted (в журнале дома видно, куда делась ссылка). В отозванных ссылках
// автора не остаётся ни имени, ни почты приглашённого: их вводил он.
func revokeForDeleted(tx *gorm.DB, userID uint) error {
	if _, err := revokeInvites(tx, models.InviteRevokeAccountDeleted, 0, "invited_by = ? OR role_set_by = ?", userID, userID); err != nil {
		return err
	}
	// Имя и почта приглашённых — подсказки удалённого человека: стираем во всех его приглашениях, не только в ждавших.
	if err := tx.Model(&models.Invite{}).Where("invited_by = ? OR role_set_by = ?", userID, userID).
		UpdateColumns(map[string]any{"email": "", "name": ""}).Error; err != nil {
		return err
	}
	// Как в forgetAuthor ниже: недоказанная почта чужие приглашения не гасит.
	_, err := revokeInvites(tx, models.InviteRevokeAccountDeleted, 0,
		"EXISTS (SELECT 1 FROM users u WHERE u.id = ? AND LOWER(u.email) = LOWER(invites.email) AND u.email_verified_at IS NOT NULL)", userID)
	return err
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
	// Дом уходит весь — журнал рецептов о его удалении не пишем (и сам журнал удаляется ниже).
	if err := recipelog.TagAs(tx, recipelog.Actor{Kind: recipelog.ActorSystem}, recipelog.ReasonSilent); err != nil {
		return err
	}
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
	// План недели: у слотов и готовок своего organization_id нет.
	plans := inOrg(&models.WeekPlan{})
	for _, m := range []any{&models.WeekPlanSlot{}, &models.WeekPlanCook{}} {
		if err := tx.Where("week_plan_id IN (?)", plans).Delete(m).Error; err != nil {
			return err
		}
	}
	if err := tx.Where("organization_id = ?", orgID).Delete(&models.WeekPlan{}).Error; err != nil {
		return err
	}
	if err := dropOAuth(tx, "org_id = ?", orgID); err != nil {
		return err
	}
	if err := recipelink.ForgetHome(tx, orgID); err != nil {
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
		&models.MealPin{},
		&models.MCPOp{},
		&models.TaskMark{},
		&models.HomeDaySummary{},
		&models.AppEvent{},
		&models.RecipeComment{},
		// Фото: строки — здесь, файлы в бакете без строки удалит ночная уборка (RunPhotoSweep).
		&models.RecipePhoto{},
		&models.RecipePhotoUpload{},
		&models.PantryUse{},
		&models.PantryItem{},
		&models.KidRefusal{},
		&models.KitchenRules{},
		&models.KitchenEquipment{},
		&models.ShoppingTrip{},
		&models.ShoppingOp{},
		&models.ShoppingEvent{},
		&models.ShoppingNeed{},
		&models.ShoppingMenuDish{},
		&models.ShoppingMemory{},
		&models.ShoppingListItem{},
		&models.ShoppingList{},
		&models.MealSwap{},
		&models.TaskDayDecision{},
		&models.ReadyNote{},
		&models.ReadyCheck{},
		&models.Batch{},
		&models.Cook{},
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
		&models.OnboardingPlan{},
		&models.DishType{},
		&models.Settings{},
		&models.InviteEvent{},
		&models.Invite{},
		&models.RecipeChange{},
		&models.Membership{},
	}
	for _, m := range scoped {
		if err := tx.Where("organization_id = ?", orgID).Delete(m).Error; err != nil {
			return err
		}
	}
	return tx.Delete(&models.Organization{}, orgID).Error
}

// purgeGoneHomes — из этих домов те, которых больше нет: их файлы фото удаляются в фоне (бакет подключён).
func (h *AuthHandler) purgeGoneHomes(homes []uint) {
	if h.Photos == nil || len(homes) == 0 {
		return
	}
	var alive []uint
	if err := h.db.Model(&models.Organization{}).Where("id IN ?", homes).Pluck("id", &alive).Error; err != nil {
		return
	}
	left := map[uint]bool{}
	for _, id := range alive {
		left[id] = true
	}
	var gone []uint
	for _, id := range homes {
		if !left[id] {
			gone = append(gone, id)
		}
	}
	if len(gone) > 0 {
		go purgeHomePhotos(h.Photos, gone)
	}
}
