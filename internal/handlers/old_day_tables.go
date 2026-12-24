package handlers

import (
	"errors"

	"gorm.io/gorm"
)

// Таблицы прежней «Истории дней»: журнал изменений графика (staff_day_events) и дни удаливших аккаунт без имени
// (staff_formers, staff_former_days). Сервер их больше не читает и не пополняет, но, пока они лежат в базе, обещания
// политики действуют: с аккаунтом и домом строки стираются, дни без имени живут не дольше 30 дней.
// Таблицы удаляет следующий релиз (миграция drop-day-history), этот файл уходит вместе с ними.
// Таблиц может уже не быть (новая база; следующий релиз выкатывается, а эта версия ещё работает) — тогда делать нечего.

type oldDayStep struct{ table, sql string }

func runOldDaySteps(db *gorm.DB, steps []oldDayStep, args ...any) error {
	for _, s := range steps {
		var there bool
		if err := db.Raw("SELECT to_regclass(?) IS NOT NULL", s.table).Scan(&there).Error; err != nil {
			return err
		}
		if !there {
			continue
		}
		if err := db.Exec(s.sql, args...).Error; err != nil {
			return err
		}
	}
	return nil
}

// forgetInOldDayTables — человек удаляет аккаунт: его журнал стирается, в чужом журнале не остаётся его номера.
func forgetInOldDayTables(tx *gorm.DB, userID uint) error {
	return runOldDaySteps(tx, []oldDayStep{
		{"staff_day_events", "DELETE FROM staff_day_events WHERE user_id = ?"},
		{"staff_day_events", "UPDATE staff_day_events SET created_by = 0 WHERE created_by = ?"},
	}, userID)
}

// dropHomeFromOldDayTables — дом удаляют целиком.
func dropHomeFromOldDayTables(tx *gorm.DB, orgID uint) error {
	return runOldDaySteps(tx, []oldDayStep{
		{"staff_day_events", "DELETE FROM staff_day_events WHERE organization_id = ?"},
		{"staff_former_days", "DELETE FROM staff_former_days WHERE organization_id = ?"},
		{"staff_formers", "DELETE FROM staff_formers WHERE organization_id = ?"},
	}, orgID)
}

// cleanOldDayTables — ежечасная очистка: срок дней без имени вышел; строки без хозяина (аккаунт или дом удалила
// прежняя версия сервера во время выкатки).
// Шаги независимы: ошибка в одном не мешает сроку дней без имени в другом.
func cleanOldDayTables(db *gorm.DB) error {
	var errs []error
	for _, s := range []oldDayStep{
		{"staff_formers", "DELETE FROM staff_formers f WHERE f.delete_after < now() OR NOT EXISTS (SELECT 1 FROM organizations o WHERE o.id = f.organization_id)"},
		{"staff_former_days", "DELETE FROM staff_former_days d WHERE NOT EXISTS (SELECT 1 FROM staff_formers f WHERE f.id = d.former_id)"},
		{"staff_day_events", "DELETE FROM staff_day_events e WHERE NOT EXISTS (SELECT 1 FROM memberships m WHERE m.organization_id = e.organization_id AND m.user_id = e.user_id)"},
	} {
		errs = append(errs, runOldDaySteps(db, []oldDayStep{s}))
	}
	return errors.Join(errs...)
}
