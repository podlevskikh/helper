package handlers

import (
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
)

// Журнал приглашений: кто и почему создал, отозвал ссылку, кто по ней вошёл. Пишется в той же транзакции,
// что и само изменение, и дублируется строкой в логе сервера (без токенов и почты).

// maxInviteEvents — сколько событий одного приглашения отдаёт история.
const maxInviteEvents = 20

func actorPtr(actor uint) *uint {
	if actor == 0 {
		return nil
	}
	return &actor
}

// logInviteEvents пишет одно событие на каждое приглашение. actor 0 — сервер сам или аккаунт удалён.
func logInviteEvents(tx *gorm.DB, invites []models.Invite, event, reason string, actor uint) error {
	if len(invites) == 0 {
		return nil
	}
	rows := make([]models.InviteEvent, 0, len(invites))
	for _, inv := range invites {
		rows = append(rows, models.InviteEvent{InviteID: inv.ID, OrganizationID: inv.OrganizationID,
			ActorUserID: actorPtr(actor), Event: event, Reason: reason})
	}
	if err := tx.Create(&rows).Error; err != nil {
		return err
	}
	for _, inv := range invites {
		log.Printf("invite_event event=%s reason=%s invite=%d org=%d actor=%d", event, reason, inv.ID, inv.OrganizationID, actor)
	}
	return nil
}

func logInviteEvent(tx *gorm.DB, inv *models.Invite, event, reason string, actor uint) error {
	return logInviteEvents(tx, []models.Invite{{ID: inv.ID, OrganizationID: inv.OrganizationID}}, event, reason, actor)
}

// revokeInvites отзывает ожидающие приглашения, подходящие под where, и пишет в журнал строку на каждое.
// Сначала выбирает их (с той же блокировкой, что взял бы UPDATE), потом отзывает ровно их — по номерам.
// Вызывать в транзакции.
func revokeInvites(tx *gorm.DB, reason string, actor uint, where string, args ...any) ([]models.Invite, error) {
	var list []models.Invite
	if err := tx.Clauses(clause.Locking{Strength: "NO KEY UPDATE"}).Select("id", "organization_id").
		Where("status = ?", models.InvitePending).Where("("+where+")", args...).Order("id").Find(&list).Error; err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	ids := make([]uint, len(list))
	for i, inv := range list {
		ids[i] = inv.ID
	}
	if err := tx.Model(&models.Invite{}).Where("id IN ?", ids).Update("status", models.InviteRevoked).Error; err != nil {
		return nil, err
	}
	return list, logInviteEvents(tx, list, models.InviteEventRevoked, reason, actor)
}

// inviteHistoryLimit — сколько приглашений отдаёт история за раз (по умолчанию и наибольшее).
const (
	inviteHistoryDefault = 50
	inviteHistoryMax     = 200
)

// InviteHistory — GET /orgs/:orgId/invites/history?limit=50 (manage_team): последние приглашения дома с журналом.
// Ни токенов, ни почты: роль, подсказка имени, кто и когда создал, что с ссылкой сейчас и почему.
func (h *InviteHandler) InviteHistory(c *gin.Context) {
	orgID := middleware.MustMembership(c).OrganizationID
	limit := inviteHistoryDefault
	if s := c.Query("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "bad limit"})
			return
		}
		limit = min(n, inviteHistoryMax)
	}
	var invites []models.Invite
	if err := h.db.Where("organization_id = ?", orgID).Order("created_at DESC, id DESC").Limit(limit).Find(&invites).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	ids := make([]uint, 0, len(invites))
	people := map[uint]bool{}
	for _, inv := range invites {
		ids = append(ids, inv.ID)
		if inv.InvitedBy != 0 {
			people[inv.InvitedBy] = true
		}
	}
	var events []models.InviteEvent
	if len(ids) > 0 {
		if err := h.db.Where("organization_id = ? AND invite_id IN ?", orgID, ids).Order("created_at, id").Find(&events).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
			return
		}
	}
	byInvite := map[uint][]models.InviteEvent{}
	for _, ev := range events {
		byInvite[ev.InviteID] = append(byInvite[ev.InviteID], ev)
		if ev.ActorUserID != nil {
			people[*ev.ActorUserID] = true
		}
	}
	names, err := teamNames(h.db, orgID, people)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	actorName := func(id *uint) string {
		if id == nil {
			return ""
		}
		return names[*id]
	}

	now := time.Now()
	out := make([]gin.H, 0, len(invites))
	for _, inv := range invites {
		status := string(inv.Status)
		if inv.Status == models.InvitePending && now.After(inv.ExpiresAt) {
			status = string(models.InviteExpired)
		}
		item := gin.H{
			"id": inv.ID, "role": inv.Role, "name": inv.Name, "status": status,
			"created_at": inv.CreatedAt, "expires_at": inv.ExpiresAt,
			"invited_by": inv.InvitedBy, "inviter_name": names[inv.InvitedBy],
		}
		evs := make([]gin.H, 0, len(byInvite[inv.ID]))
		for _, ev := range byInvite[inv.ID] {
			e := gin.H{"event": ev.Event, "reason": ev.Reason, "created_at": ev.CreatedAt, "actor_name": actorName(ev.ActorUserID)}
			evs = append(evs, e)
			switch ev.Event {
			case models.InviteEventRevoked:
				item["revoke_reason"], item["revoked_at"], item["revoked_by_name"] = ev.Reason, ev.CreatedAt, actorName(ev.ActorUserID)
			case models.InviteEventAccepted:
				item["accepted_at"], item["accepted_by_name"] = ev.CreatedAt, actorName(ev.ActorUserID)
			}
		}
		// Повторные «пригласить» продлевают ту же ссылку и пишут событие каждый раз: в ответе — первое и последние.
		if len(evs) > maxInviteEvents {
			evs = append([]gin.H{evs[0]}, evs[len(evs)-maxInviteEvents+1:]...)
		}
		item["events"] = evs
		out = append(out, item)
	}
	c.JSON(http.StatusOK, out)
}

// teamNames — как людей зовут в этом доме: имя в команде, иначе имя аккаунта. Только тех, кто был в этом доме
// (членство есть, хоть и выключенное); удалённых аккаунтов в ответе нет.
func teamNames(db *gorm.DB, orgID uint, people map[uint]bool) (map[uint]string, error) {
	out := map[uint]string{}
	if len(people) == 0 {
		return out, nil
	}
	ids := make([]uint, 0, len(people))
	for id := range people {
		ids = append(ids, id)
	}
	var rows []struct {
		ID   uint
		Name string
	}
	err := db.Raw(`SELECT u.id, COALESCE(NULLIF(m.display_name, ''), u.name) AS name FROM users u
		JOIN memberships m ON m.user_id = u.id AND m.organization_id = ? WHERE u.id IN ?`, orgID, ids).Scan(&rows).Error
	for _, r := range rows {
		out[r.ID] = r.Name
	}
	return out, err
}
