package database

import (
	"fmt"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
)

// Готовка отдельно от частей (PRD автоплана 8.1 cooks, 8.2 batches; задача 03). Expand этого релиза:
//   - AutoMigrate завёл cooks и у batches — cook_id, label, position; eat_task_id стал необязательным (пакет запаса, 06);
//   - шаг делает из каждой партии готовку и часть: готовка берёт рецепт, задачу и день готовки, отметку «приготовили»
//     и «Да, разогреем»; партии отменённые и съеденные тоже — у каждой строки batches есть готовка;
//   - прежние колонки batches (cook_task_id, cook_date, cooked_at, answered) остаются для сервера прошлой версии
//     (выкатка с перекрытием, откат). Их держат триггеры:
//     batches_cooks_sync — вставка без cook_id (сервер прошлой версии) заводит готовку, вставка с cook_id берёт
//     прежние колонки из готовки, правка прежних колонок старым сервером переносится в готовку (и снятый автор
//     при удалении аккаунта);
//     cooks_batches_sync — правка готовки (сервер этой версии) переписывает прежние колонки её частей;
//     batches_cooks_gone — старый сервер удаляет партии (рецепт, дом): уходит и готовка без частей.
//
// Contract — следующим релизом, когда сервер прошлой версии уже не работает: снять триггеры и функции
// (cooks_from_batch, cooks_legacy_total, batches_cooks_*, cooks_batches_sync), удалить у batches cook_task_id,
// cook_date, cooked_at, answered; cook_id сделать NOT NULL.

// cooksLegacyTotal — сколько всего готовили по партии старого вида: порции блюда в еде готовки (свои, иначе еды,
// иначе обычные) и отложенное. Как models.BatchView.Total.
var cooksLegacyTotal = fmt.Sprintf(`CREATE OR REPLACE FUNCTION cooks_legacy_total(task bigint, recipe bigint, part bigint)
RETURNS bigint LANGUAGE sql STABLE AS $fn$
	SELECT COALESCE(
		(SELECT td.servings_half FROM task_dishes td WHERE td.task_id = task AND td.recipe_id = recipe AND td.servings_half > 0
			ORDER BY td.id LIMIT 1),
		(SELECT st.servings_half FROM schedule_tasks st WHERE st.id = task AND st.servings_half > 0),
		%d) + COALESCE(part, 0)
$fn$`, models.DefaultMealServings)

// cooksFromBatch заводит готовку по строке batches старого вида и отвечает её id.
// Состояние: отменённая — отменена; отметили готовку или часть лежит готовой — приготовлена; иначе задумана
// (съеденная без отметки тоже: так её понимает и сверка, когда отметку «сделано» снимают).
const cooksFromBatch = `CREATE OR REPLACE FUNCTION cooks_from_batch(b batches) RETURNS bigint LANGUAGE plpgsql AS $fn$
DECLARE
	id bigint;
BEGIN
	INSERT INTO cooks (organization_id, recipe_id, recipe_name, task_id, date, ready_by, total_half, state, answered,
		cooked_at, created_by_user_id, created_at, updated_at)
	VALUES (b.organization_id, b.recipe_id, COALESCE((SELECT r.name FROM recipes r WHERE r.id = b.recipe_id), ''),
		b.cook_task_id, b.cook_date, '',
		cooks_legacy_total(b.cook_task_id, b.recipe_id, COALESCE(b.servings_half, 0)),
		CASE WHEN b.state = 'cancelled' THEN 'cancelled' WHEN b.cooked_at IS NOT NULL OR b.state = 'cooked' THEN 'cooked' ELSE 'planned' END,
		COALESCE(b.answered, false), b.cooked_at, b.created_by_user_id, COALESCE(b.created_at, now()), COALESCE(b.updated_at, now()))
	RETURNING cooks.id INTO id;
	RETURN id;
END
$fn$`

// batchesCooksSync — BEFORE INSERT OR UPDATE ON batches. Изнутри cooks_batches_sync (глубина > 1) не срабатывает.
const batchesCooksSync = `CREATE OR REPLACE FUNCTION batches_cooks_sync() RETURNS trigger LANGUAGE plpgsql AS $fn$
DECLARE
	c cooks%ROWTYPE;
BEGIN
	IF pg_trigger_depth() > 1 THEN
		RETURN NEW;
	END IF;
	IF TG_OP = 'INSERT' THEN
		IF NEW.cook_id IS NULL THEN -- сервер прошлой версии: строка — и готовка, и часть
			NEW.cook_id := cooks_from_batch(NEW);
			IF COALESCE(NEW.label, '') = '' THEN
				NEW.label := COALESCE((SELECT r.name FROM recipes r WHERE r.id = NEW.recipe_id), '');
			END IF;
		ELSE -- сервер этой версии: прежние колонки — из готовки того же дома
			SELECT * INTO c FROM cooks WHERE cooks.id = NEW.cook_id AND cooks.organization_id = NEW.organization_id;
			IF NOT FOUND THEN
				RAISE EXCEPTION 'batches: cook % not found in organization %', NEW.cook_id, NEW.organization_id;
			END IF;
			NEW.cook_task_id := c.task_id;
			NEW.cook_date := c.date;
			NEW.cooked_at := c.cooked_at;
			NEW.answered := c.answered;
		END IF;
		RETURN NEW;
	END IF;
	-- Правка. Прежние колонки меняет только сервер прошлой версии: этот пишет их через готовку. У готовки бывает
	-- несколько частей (04) — прежние колонки остальных частей следом (старый сервер читает их у каждой строки).
	IF NEW.cooked_at IS DISTINCT FROM OLD.cooked_at OR NEW.answered IS DISTINCT FROM OLD.answered THEN
		UPDATE cooks SET cooked_at = NEW.cooked_at, answered = COALESCE(NEW.answered, false), updated_at = now(),
			state = CASE WHEN state = 'cancelled' THEN state WHEN NEW.cooked_at IS NOT NULL OR NEW.state = 'cooked' THEN 'cooked' ELSE 'planned' END
		WHERE cooks.id = NEW.cook_id AND cooks.organization_id = NEW.organization_id;
		UPDATE batches SET cooked_at = NEW.cooked_at, answered = COALESCE(NEW.answered, false)
		WHERE cook_id = NEW.cook_id AND id <> NEW.id AND organization_id = NEW.organization_id;
	ELSIF NEW.state IS DISTINCT FROM OLD.state AND NEW.state IN ('planned', 'cooked') THEN
		-- Часть снова задумана или снова лежит готовой (сверка после снятой отметки) — так же и готовка.
		UPDATE cooks SET state = NEW.state, updated_at = now()
		WHERE cooks.id = NEW.cook_id AND cooks.organization_id = NEW.organization_id AND state NOT IN ('cancelled', NEW.state);
	END IF;
	-- Удалили аккаунт (forgetAuthor старого сервера): номера автора не остаётся и у готовки.
	IF NEW.created_by_user_id IS NULL AND OLD.created_by_user_id IS NOT NULL THEN
		UPDATE cooks SET created_by_user_id = NULL WHERE cooks.id = NEW.cook_id AND created_by_user_id = OLD.created_by_user_id;
	END IF;
	-- Отменили последнюю часть — отменена и готовка (так же делает и сервер этой версии).
	IF NEW.state = 'cancelled' AND OLD.state IS DISTINCT FROM 'cancelled' AND NOT EXISTS (
		SELECT 1 FROM batches x WHERE x.cook_id = NEW.cook_id AND x.id <> NEW.id AND x.state <> 'cancelled') THEN
		UPDATE cooks SET state = 'cancelled', updated_at = now()
		WHERE cooks.id = NEW.cook_id AND cooks.organization_id = NEW.organization_id AND state <> 'cancelled';
	END IF;
	RETURN NEW;
END
$fn$`

// cooksBatchesSync — AFTER UPDATE ON cooks: прежние колонки частей следуют за готовкой. Правку готовки из
// batches_cooks_sync (глубина > 1) не возвращаем: та же строка batches сейчас пишется.
const cooksBatchesSync = `CREATE OR REPLACE FUNCTION cooks_batches_sync() RETURNS trigger LANGUAGE plpgsql AS $fn$
BEGIN
	IF pg_trigger_depth() > 1 THEN
		RETURN NULL;
	END IF;
	IF NEW.task_id IS DISTINCT FROM OLD.task_id OR NEW.date IS DISTINCT FROM OLD.date
		OR NEW.cooked_at IS DISTINCT FROM OLD.cooked_at OR NEW.answered IS DISTINCT FROM OLD.answered THEN
		UPDATE batches SET cook_task_id = NEW.task_id, cook_date = NEW.date, cooked_at = NEW.cooked_at, answered = NEW.answered
		WHERE cook_id = NEW.id AND organization_id = NEW.organization_id;
	END IF;
	RETURN NULL;
END
$fn$`

// batchesCooksGone — AFTER DELETE ON batches: удаление дома и рецепта сервером прошлой версии не оставляет готовок.
// Сервер этой версии удаляет готовки сам; готовка без частей до contract бывает только так.
const batchesCooksGone = `CREATE OR REPLACE FUNCTION batches_cooks_gone() RETURNS trigger LANGUAGE plpgsql AS $fn$
BEGIN
	DELETE FROM cooks WHERE cooks.id = OLD.cook_id AND NOT EXISTS (SELECT 1 FROM batches x WHERE x.cook_id = OLD.cook_id);
	RETURN NULL;
END
$fn$`

// cookPartsStep — у готовки несколько частей (задача 04): функции триггеров сервера прошлой версии — в новом виде на
// базах, где шаг 2026-12-cooks прошёл с прежними (до выкатки — только копии для проверки; повтор безвреден).
func cookPartsStep(tx *gorm.DB) error {
	if err := tx.Exec("SET LOCAL lock_timeout = '5s'").Error; err != nil {
		return err
	}
	for _, q := range []string{cooksFromBatch, batchesCooksSync} {
		if err := tx.Exec(q).Error; err != nil {
			return fmt.Errorf("%.60s: %w", q, err)
		}
	}
	return nil
}

func cooksStep(tx *gorm.DB) error {
	// Сервер прошлой версии ещё работает: долгая его транзакция не должна держать выкатку (ошибка — старт не
	// пройдёт, останется прежняя версия, следующий старт повторит шаг).
	if err := tx.Exec("SET LOCAL lock_timeout = '5s'").Error; err != nil {
		return err
	}
	for _, q := range []string{
		// Новая база: прежних колонок нет (модель их не знает) — заводим, чтобы триггеры были одни на все базы.
		"ALTER TABLE batches ADD COLUMN IF NOT EXISTS cook_task_id bigint",
		"ALTER TABLE batches ADD COLUMN IF NOT EXISTS cook_date date",
		"ALTER TABLE batches ADD COLUMN IF NOT EXISTS cooked_at timestamptz",
		"ALTER TABLE batches ADD COLUMN IF NOT EXISTS answered boolean DEFAULT false",
		"ALTER TABLE batches ALTER COLUMN eat_task_id DROP NOT NULL",
		cooksLegacyTotal,
		cooksFromBatch,
		batchesCooksSync,
		cooksBatchesSync,
		batchesCooksGone,
		// Сначала триггеры (их блокировка ждёт чужие записи), потом перенос: вставка сервера прошлой версии не
		// проскочит между ними без готовки.
		"DROP TRIGGER IF EXISTS batches_cooks_sync ON batches",
		"CREATE TRIGGER batches_cooks_sync BEFORE INSERT OR UPDATE ON batches FOR EACH ROW EXECUTE FUNCTION batches_cooks_sync()",
		"DROP TRIGGER IF EXISTS batches_cooks_gone ON batches",
		"CREATE TRIGGER batches_cooks_gone AFTER DELETE ON batches FOR EACH ROW EXECUTE FUNCTION batches_cooks_gone()",
		"DROP TRIGGER IF EXISTS cooks_batches_sync ON cooks",
		"CREATE TRIGGER cooks_batches_sync AFTER UPDATE ON cooks FOR EACH ROW EXECUTE FUNCTION cooks_batches_sync()",
		// Каждая партия → готовка + часть. Номер блюда — у блюда «Распорядка», куда её поставили.
		`UPDATE batches SET cook_id = cooks_from_batch(batches),
			label = COALESCE((SELECT r.name FROM recipes r WHERE r.id = batches.recipe_id), ''),
			position = (SELECT td.position FROM task_dishes td WHERE td.batch_id = batches.id ORDER BY td.id LIMIT 1)
		WHERE cook_id IS NULL`,
	} {
		if err := tx.Exec(q).Error; err != nil {
			return fmt.Errorf("%.60s: %w", q, err)
		}
	}
	return nil
}
