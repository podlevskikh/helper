package database

import (
	"fmt"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
)

// Порции в половинках (models.Halves, PRD автоплана 6.3 и 8.3). Expand этого релиза:
//   - AutoMigrate добавил колонки servings_half (NULL в старых строках);
//   - шаг переносит servings × 2 в servings_half и вешает триггер servings_half_sync: прежняя колонка servings
//     остаётся целыми порциями (вверх: 2½ → 3) для сервера прошлой версии (выкатка с перекрытием, откат), а его
//     записи попадают в servings_half: вставка без servings_half — servings × 2; правка servings на то же число
//     (сохранил прочитанное) ½ не трогает, на другое — servings × 2;
//   - «другие дни» (routines.day_groups) получают servings_half рядом с servings (models.DayGroups).
//
// Contract — следующим релизом, когда сервер прошлой версии уже не работает: снять триггер и функцию, удалить
// servings у этих таблиц и servings из JSON «других дней».
var servingsHalfTables = []string{"schedule_tasks", "routine_dishes", "task_dishes", "batches", "shopping_menu_dishes"}

const servingsHalfFunc = `CREATE OR REPLACE FUNCTION servings_half_sync() RETURNS trigger LANGUAGE plpgsql AS $fn$
BEGIN
	IF TG_OP = 'INSERT' THEN
		IF NEW.servings_half IS NULL THEN
			NEW.servings_half := COALESCE(NEW.servings, 0) * 2;
		ELSE
			NEW.servings := (GREATEST(NEW.servings_half, 0) + 1) / 2;
		END IF;
	ELSIF NEW.servings_half IS NOT NULL AND NEW.servings_half IS DISTINCT FROM OLD.servings_half THEN
		NEW.servings := (GREATEST(NEW.servings_half, 0) + 1) / 2;
	ELSIF NEW.servings IS DISTINCT FROM OLD.servings OR NEW.servings_half IS NULL THEN
		NEW.servings_half := COALESCE(NEW.servings, 0) * 2;
	END IF;
	RETURN NEW;
END
$fn$`

func servingsHalfStep(tx *gorm.DB) error {
	// Сервер прошлой версии ещё работает: долгая его транзакция не должна держать выкатку (ошибка — старт не
	// пройдёт, останется прежняя версия, следующий старт повторит шаг).
	if err := tx.Exec("SET LOCAL lock_timeout = '5s'").Error; err != nil {
		return err
	}
	if err := tx.Exec(servingsHalfFunc).Error; err != nil {
		return fmt.Errorf("servings_half_sync: %w", err)
	}
	for _, t := range servingsHalfTables {
		for _, q := range []string{
			// Новая база: прежней колонки нет (модель её не знает) — заводим, чтобы триггер был один на все базы.
			"ALTER TABLE " + t + " ADD COLUMN IF NOT EXISTS servings bigint",
			"ALTER TABLE " + t + " ADD COLUMN IF NOT EXISTS servings_half bigint",
			// Сначала триггер (его блокировка ждёт чужие записи), потом перенос: вставка сервера прошлой версии
			// не проскочит между ними с пустым servings_half.
			"DROP TRIGGER IF EXISTS servings_half_sync ON " + t,
			"CREATE TRIGGER servings_half_sync BEFORE INSERT OR UPDATE ON " + t +
				" FOR EACH ROW EXECUTE FUNCTION servings_half_sync()",
			"UPDATE " + t + " SET servings_half = COALESCE(servings, 0) * 2 WHERE servings_half IS NULL",
		} {
			if err := tx.Exec(q).Error; err != nil {
				return fmt.Errorf("%s: %w", q, err)
			}
		}
	}
	// «Другие дни»: читаются и старые (servings × 2), записываем с servings_half — для сервера этой версии.
	var rs []struct {
		ID        uint
		DayGroups models.DayGroups
		Raw       string
	}
	if err := tx.Model(&models.Routine{}).Select("id, day_groups, day_groups AS raw").
		Where("day_groups IS NOT NULL AND day_groups NOT IN ('', 'null', '[]') AND day_groups NOT LIKE '%servings_half%'").
		Find(&rs).Error; err != nil {
		return err
	}
	for _, r := range rs {
		v, err := r.DayGroups.Value()
		if err != nil {
			return err
		}
		// Поменяли за это время (сервер прошлой версии) — не трогаем: и так читается (models.DayGroups).
		if err := tx.Exec("UPDATE routines SET day_groups = ? WHERE id = ? AND day_groups = ?", v, r.ID, r.Raw).Error; err != nil {
			return err
		}
	}
	return nil
}
