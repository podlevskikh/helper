package handlers

import (
	"testing"
	"time"

	"gorm.io/gorm"
)

// oldDayTablesDDL — прежние таблицы «Истории дней», как их создал AutoMigrate на проде (релиз 22).
const oldDayTablesDDL = `
CREATE TABLE staff_day_events (id bigserial PRIMARY KEY, organization_id bigint NOT NULL, user_id bigint NOT NULL,
	created_by bigint NOT NULL DEFAULT 0, action varchar(32) NOT NULL, kind varchar(32), start_date date, end_date date, paid boolean,
	note text, before text, after text, created_at timestamptz);
CREATE TABLE staff_formers (id bigserial PRIMARY KEY, organization_id bigint NOT NULL, first_date date NOT NULL, last_date date NOT NULL,
	delete_after timestamptz NOT NULL, created_at timestamptz);
CREATE TABLE staff_former_days (id bigserial PRIMARY KEY, former_id bigint NOT NULL, organization_id bigint NOT NULL, date date NOT NULL,
	usual_working boolean, working boolean, reason text, holiday text, paid boolean, restored boolean)`

// oldDayTables — таблицы в незавершённой транзакции: другим тестам и схеме базы они не видны.
func oldDayTables(t *testing.T) *gorm.DB {
	t.Helper()
	tx := deletionDB(t).Begin()
	t.Cleanup(func() { tx.Rollback() })
	must(t, tx.Exec(oldDayTablesDDL).Error)
	return tx
}

func oldEvent(t *testing.T, tx *gorm.DB, org, user, by uint) {
	t.Helper()
	must(t, tx.Exec("INSERT INTO staff_day_events (organization_id, user_id, created_by, action, note) VALUES (?, ?, ?, 'override_added', 'к врачу')", org, user, by).Error)
}

func oldFormer(t *testing.T, tx *gorm.DB, org uint, until time.Time) {
	t.Helper()
	must(t, tx.Exec(`WITH f AS (INSERT INTO staff_formers (organization_id, first_date, last_date, delete_after) VALUES (@org, now(), now(), @until) RETURNING id)
		INSERT INTO staff_former_days (former_id, organization_id, date) SELECT id, @org, now() FROM f`, map[string]any{"org": org, "until": until}).Error)
}

func oldRows(t *testing.T, tx *gorm.DB, table, where string, args ...any) (n int64) {
	t.Helper()
	must(t, tx.Table(table).Where(where, args...).Count(&n).Error)
	return
}

// CAL-12: пока прежние таблицы лежат в базе, удаление аккаунта стирает журнал человека и его номер в чужих строках.
func TestDeleteAccountCleansOldDayTables(t *testing.T) {
	tx := oldDayTables(t)
	owner, gone := mkPerson(t, tx, "owner"), mkPerson(t, tx, "gone")
	home := mkHome(t, tx, owner, gone)
	oldEvent(t, tx, home, gone.ID, owner.ID)
	oldEvent(t, tx, home, owner.ID, gone.ID)
	oldFormer(t, tx, home, time.Now().AddDate(0, 0, 5))

	must(t, DeleteAccount(tx, gone.ID))

	if n := oldRows(t, tx, "staff_day_events", "user_id = ? OR created_by = ?", gone.ID, gone.ID); n != 0 {
		t.Errorf("в журнале остался удалённый: строк %d", n)
	}
	if n := oldRows(t, tx, "staff_day_events", "user_id = ? AND created_by = 0", owner.ID); n != 1 {
		t.Errorf("журнал другого человека: строк %d, ждали 1", n)
	}
	// Новых «ушедших» сервер не создаёт.
	if n := oldRows(t, tx, "staff_formers", "organization_id = ?", home); n != 1 {
		t.Errorf("ушедших %d, ждали 1 прежнего", n)
	}
}

// CAL-27: с домом уходят все три таблицы — и только этого дома.
func TestDeleteHomeCleansOldDayTables(t *testing.T) {
	tx := oldDayTables(t)
	owner, other := mkPerson(t, tx, "owner"), mkPerson(t, tx, "other")
	helper := mkPerson(t, tx, "helper")
	home, kept := mkHome(t, tx, owner, helper), mkHome(t, tx, other, helper)
	for _, h := range []uint{home, kept} {
		oldEvent(t, tx, h, helper.ID, 0)
		oldFormer(t, tx, h, time.Now().AddDate(0, 0, 5))
	}
	must(t, deleteOrganization(tx, home))
	for _, table := range []string{"staff_day_events", "staff_formers", "staff_former_days"} {
		if n := oldRows(t, tx, table, "organization_id = ?", home); n != 0 {
			t.Errorf("%s: осталось %d", table, n)
		}
		if n := oldRows(t, tx, table, "organization_id = ?", kept); n != 1 {
			t.Errorf("%s: в другом доме %d, ждали 1", table, n)
		}
	}
}

// DEL-09: срок дней без имени вышел — стираются; строки без хозяина (выкатка, откат) — тоже; остальное на месте.
func TestRetentionCleansOldDayTables(t *testing.T) {
	tx := oldDayTables(t)
	owner, helper := mkPerson(t, tx, "owner"), mkPerson(t, tx, "helper")
	home := mkHome(t, tx, owner, helper)
	const noHome = 1 << 40
	oldEvent(t, tx, home, helper.ID, owner.ID)
	oldEvent(t, tx, home, noHome, owner.ID) // человека в доме нет
	oldFormer(t, tx, home, time.Now().AddDate(0, 0, 5))
	oldFormer(t, tx, home, time.Now().Add(-time.Hour))
	oldFormer(t, tx, noHome, time.Now().AddDate(0, 0, 5))

	RunRetention(tx)

	for _, table := range []string{"staff_day_events", "staff_formers", "staff_former_days"} {
		if n := oldRows(t, tx, table, "true"); n != 1 {
			t.Errorf("%s: строк %d, ждали 1", table, n)
		}
	}
}
