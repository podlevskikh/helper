package database

import (
	"fmt"
	"os"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

// DEL-09: накопившееся до этой версии — имена в принятых приглашениях и отправленных пушах, следы удалённых аккаунтов
// и домов — убирается; живое не тронуто.
func TestDropStalePersonalData(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("REQUIRE_DB") == "1" {
			t.Fatal("TEST_DATABASE_URL не задан, а REQUIRE_DB=1")
		}
		t.Skip("TEST_DATABASE_URL не задан")
	}
	if err := Initialize(url); err != nil {
		t.Fatal(err)
	}
	u := fmt.Sprint(time.Now().UnixNano())
	create := func(v any) {
		t.Helper()
		if err := DB.Create(v).Error; err != nil {
			t.Fatal(err)
		}
	}
	const nobody = 1 << 30
	gone := uint(nobody)
	owner := models.User{Email: "stale" + u + "@test.local", PasswordHash: "x", Name: "Живой"}
	create(&owner)
	org := models.Organization{Name: "stale", OwnerUserID: nobody}
	create(&org)
	create(&models.Membership{UserID: owner.ID, OrganizationID: org.ID, Role: models.RoleOwner, Status: models.MembershipActive})
	invite := func(st models.InviteStatus) *models.Invite {
		i := &models.Invite{OrganizationID: org.ID, Email: "m@test.local", Name: "Мария", Role: models.RoleHelper, Token: string(st) + u, Status: st, ExpiresAt: time.Now()}
		create(i)
		return i
	}
	accepted, pending := invite(models.InviteAccepted), invite(models.InvitePending)
	push := func(st string) *models.Notification {
		n := &models.Notification{OrganizationID: org.ID, UserID: owner.ID, Kind: "x", DedupKey: st + u, Status: st, Params: `{"name":"Мария"}`, ScheduledFor: time.Now()}
		create(n)
		return n
	}
	sent, queued := push(models.NotificationSent), push(models.NotificationQueued)
	old := models.Recipe{OrganizationID: org.ID, Name: "от удалённого", UpdatedByID: &gone, UpdatedByName: "Мария"}
	mine := models.Recipe{OrganizationID: org.ID, Name: "от живого", UpdatedByID: &owner.ID, UpdatedByName: "Живой"}
	create(&old)
	create(&mine)
	day := time.Now()
	orphan := models.Routine{OrganizationID: nobody, Kind: "food", Title: "x", RepeatKind: "weekdays", StartDate: day, AnchorDate: day,
		Dishes: []models.RoutineDish{{Position: 1, DishTypeID: 1}}}
	kept := models.Routine{OrganizationID: org.ID, Kind: "food", Title: "x", RepeatKind: "weekdays", StartDate: day, AnchorDate: day, CreatedBy: owner.ID, AssignedToUserID: owner.ID,
		Dishes: []models.RoutineDish{{Position: 1, DishTypeID: 1}}}
	left := models.Routine{OrganizationID: org.ID, Kind: "other", Title: "удалённого", RepeatKind: "weekdays", StartDate: day, AnchorDate: day, CreatedBy: nobody, AssignedToUserID: nobody}
	create(&left)
	sched := models.DailySchedule{OrganizationID: org.ID, Date: day}
	create(&sched)
	ghost := models.ScheduleTask{OrganizationID: org.ID, ScheduleID: sched.ID, TaskType: "custom", Title: "x", RoutineID: &left.ID, AssignedToUserID: &gone}
	create(&ghost)
	create(&orphan)
	create(&kept)
	grant := models.OAuthGrant{ClientID: "c", UserID: nobody, OrgID: org.ID}
	live := models.OAuthGrant{ClientID: "c", UserID: owner.ID, OrgID: org.ID}
	create(&grant)
	create(&live)
	create(&models.OAuthToken{TokenHash: "g" + u, Kind: "access", GrantID: grant.ID, ExpiresAt: day})
	create(&models.OAuthToken{TokenHash: "l" + u, Kind: "access", GrantID: live.ID, ExpiresAt: day})

	if err := DB.Transaction(dropStalePersonalData); err != nil {
		t.Fatal(err)
	}
	for _, p := range []any{accepted, pending, sent, queued, &old, &mine, &org, &left, &ghost} {
		if err := DB.First(p).Error; err != nil {
			t.Fatal(err)
		}
	}
	n := func(m any, where string, args ...any) (c int64) {
		DB.Model(m).Where(where, args...).Count(&c)
		return
	}
	for what, ok := range map[string]bool{
		"принятое приглашение":        accepted.Email == "" && accepted.Name == "",
		"ожидающее приглашение":       pending.Email != "" && pending.Name != "",
		"отправленный пуш":            sent.Params == "",
		"пуш в очереди":               queued.Params != "",
		"рецепт удалённого":           old.UpdatedByName == "" && old.UpdatedByID == nil,
		"рецепт живого":               mine.UpdatedByName == "Живой" && mine.UpdatedByID != nil,
		"основной админ":              org.OwnerUserID == owner.ID,
		"рутина удалённого человека":  left.AssignedToUserID == owner.ID && left.CreatedBy == owner.ID,
		"её задача дня":               ghost.AssignedToUserID != nil && *ghost.AssignedToUserID == owner.ID,
		"рутина удалённого дома":      n(&models.Routine{}, "id = ?", orphan.ID) == 0 && n(&models.RoutineDish{}, "routine_id = ?", orphan.ID) == 0,
		"рутина живого дома":          n(&models.Routine{}, "id = ?", kept.ID) == 1 && n(&models.RoutineDish{}, "routine_id = ?", kept.ID) == 1,
		"подключение удалённого":      n(&models.OAuthGrant{}, "id = ?", grant.ID) == 0 && n(&models.OAuthToken{}, "grant_id = ?", grant.ID) == 0,
		"подключение живого человека": n(&models.OAuthGrant{}, "id = ?", live.ID) == 1 && n(&models.OAuthToken{}, "grant_id = ?", live.ID) == 1,
	} {
		if !ok {
			t.Error(what)
		}
	}
}
