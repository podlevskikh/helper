package database

import (
	"fmt"
	"os"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

// CAL-17: первый запуск истории — прошлое по нынешнему графику с пометкой, у ушедшего до ухода; повтор ничего не меняет.
func TestStartDayHistory(t *testing.T) {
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
	tx := DB.Begin()
	defer tx.Rollback()
	now := time.Now()
	org := models.Organization{Name: "hist", Timezone: "Europe/Nicosia"}
	if err := tx.Create(&org).Error; err != nil {
		t.Fatal(err)
	}
	mk := func(role models.Role, status models.MembershipStatus, from, upd time.Time) uint {
		u := models.User{Email: fmt.Sprintf("h%d%s@test.local", now.UnixNano(), string(role)+string(status)), PasswordHash: "x"}
		if err := tx.Create(&u).Error; err != nil {
			t.Fatal(err)
		}
		m := models.Membership{UserID: u.ID, OrganizationID: org.ID, Role: role, Status: status, DaysOff: "7", HolidayCountry: "-"}
		tx.Create(&m)
		tx.Model(&m).UpdateColumns(map[string]any{"created_at": from, "updated_at": upd})
		return u.ID
	}
	active := mk(models.RoleHelper, models.MembershipActive, now.AddDate(0, 0, -20), now)
	left := mk(models.RoleHelper, models.MembershipDisabled, now.AddDate(0, 0, -20), now.AddDate(0, 0, -10))
	admin := mk(models.RoleAdmin, models.MembershipActive, now.AddDate(0, 0, -20), now)
	tx.Create(&models.StaffDayOverride{OrganizationID: org.ID, UserID: active, Kind: models.DayOverrideDayOff, StartDate: now.AddDate(0, 0, -3), EndDate: now.AddDate(0, 0, -3)})

	for i := 0; i < 2; i++ {
		if err := startDayHistory(tx); err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			user uint
			min  int64
			max  int64
		}{{active, 19, 21}, {left, 10, 12}, {admin, 0, 0}} {
			var n, fresh int64
			tx.Model(&models.StaffDay{}).Where("user_id = ?", c.user).Count(&n)
			tx.Model(&models.StaffDay{}).Where("user_id = ? AND NOT restored", c.user).Count(&fresh)
			if n < c.min || n > c.max || fresh != 0 {
				t.Errorf("проход %d, человек %d: дней %d (ждали %d–%d), без пометки %d", i, c.user, n, c.min, c.max, fresh)
			}
		}
	}
	var m models.Membership
	tx.Where("user_id = ?", left).First(&m)
	if m.HistoryFrom == nil || now.Sub(m.UpdatedAt) < 9*24*time.Hour {
		t.Errorf("членство ушедшего: %v, updated_at %v", m.HistoryFrom, m.UpdatedAt)
	}
}
