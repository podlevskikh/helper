package database

import (
	"fmt"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
)

// Contract порций в половинках (задача 01 автоплана; expand — migrate_servings_half.go, выкатка 16). Сервер прошлой
// версии (выкатка 16) уже пишет только servings_half, прежние колонки servings ему не нужны:
//   - «другие дни» (routines.day_groups): строку без servings_half (её мог записать сервер до половинок после отката)
//     переводим в половинки, servings из JSON убираем (models.DayGroups больше его не пишет);
//   - cooks_from_batch (триггер готовок для сервера прошлой версии, migrate_cooks.go) больше не читает batches.servings;
//   - снимаем триггер servings_half_sync и его функцию, удаляем servings у пяти таблиц.
//
// Порядок: сначала то, что читает колонки (функции, триггеры), потом колонки. Откат на выкатку 16 после шага
// работает: та версия колонок servings не знает (их держал только триггер).
func servingsContractStep(tx *gorm.DB) error {
	if err := tx.Exec("SET LOCAL lock_timeout = '5s'").Error; err != nil {
		return err
	}
	var rs []struct {
		ID        uint
		DayGroups models.DayGroups
		Raw       string
	}
	if err := tx.Model(&models.Routine{}).Select("id, day_groups, day_groups AS raw").
		Where(`day_groups IS NOT NULL AND day_groups LIKE '%"servings"%'`).Find(&rs).Error; err != nil {
		return err
	}
	for _, r := range rs {
		v, err := r.DayGroups.Value()
		if err != nil {
			return err
		}
		// Сравнение со строкой, которую прочли: шаг идёт в транзакции под lock_timeout, но сервер прошлой версии мог
		// записать между чтением и записью — тогда его строку не затираем (её servings_half читается и так).
		if err := tx.Exec("UPDATE routines SET day_groups = ? WHERE id = ? AND day_groups = ?", v, r.ID, r.Raw).Error; err != nil {
			return err
		}
	}
	steps := []string{cooksFromBatch}
	for _, t := range servingsHalfTables {
		steps = append(steps, "DROP TRIGGER IF EXISTS servings_half_sync ON "+t)
	}
	steps = append(steps, "DROP FUNCTION IF EXISTS servings_half_sync()")
	for _, t := range servingsHalfTables {
		steps = append(steps, "ALTER TABLE "+t+" DROP COLUMN IF EXISTS servings")
	}
	for _, q := range steps {
		if err := tx.Exec(q).Error; err != nil {
			return fmt.Errorf("%.60s: %w", q, err)
		}
	}
	return nil
}
