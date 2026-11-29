package database

import (
	"fmt"
	"os"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

// INV-21: имя, скопированное из приглашения, снимается, если человек потом сменил своё; имена от админа остаются.
func TestClearInviteTeamNames(t *testing.T) {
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
	org := models.Organization{Name: "names test"}
	DB.Create(&org)
	joined := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	cases := []struct {
		what, invite, team, account string
		changed                     bool // человек менял аккаунт после вступления
		want                        string
	}{
		{"сменил своё имя (случай владелицы)", "Anna", "Anna", "Аня", true, ""},
		{"имена совпадают", "Мария", "Мария", "Мария", false, ""},
		{"различались с самого начала", "Бабушка", "Бабушка", "Галина", false, "Бабушка"},
		{"админ переименовал в карточке", "Лан", "Ланочка", "Lan", true, "Ланочка"},
		{"без имени в аккаунте", "Петя", "Петя", "", true, "Петя"},
	}
	ids := map[string]uint{}
	for i, c := range cases {
		u := models.User{Email: fmt.Sprintf("names-%d-%d@test.local", org.ID, i), PasswordHash: "x", Name: c.account}
		DB.Create(&u)
		at := joined.Add(time.Duration(i) * time.Minute) // вступили в разное время
		if c.changed {
			DB.Model(&u).UpdateColumn("updated_at", at.Add(20*time.Second))
		} else {
			DB.Model(&u).UpdateColumn("updated_at", at)
		}
		inv := models.Invite{OrganizationID: org.ID, Name: c.invite, Role: models.RoleHelper, Token: fmt.Sprintf("names-%d-%d", org.ID, i),
			Status: models.InviteAccepted, ExpiresAt: at}
		DB.Create(&inv)
		DB.Model(&inv).UpdateColumn("updated_at", at)
		m := models.Membership{UserID: u.ID, OrganizationID: org.ID, Role: models.RoleHelper, Status: models.MembershipActive, DisplayName: c.team}
		DB.Create(&m)
		DB.Model(&m).UpdateColumns(map[string]any{"created_at": at, "updated_at": at})
		ids[c.what] = m.ID
	}
	if err := DB.Transaction(clearInviteTeamNames); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		var m models.Membership
		DB.First(&m, ids[c.what])
		if m.DisplayName != c.want {
			t.Errorf("%s: %q, ждали %q", c.what, m.DisplayName, c.want)
		}
	}
}
