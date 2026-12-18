package database

import (
	"fmt"
	"log"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipeterms"
	"podlevskikh/awesomeProject/internal/shopping"
)

// Версионированные миграции данных. Схема (новые таблицы и колонки) — через AutoMigrate,
// она только добавляет. Всё, что меняет или удаляет данные, — здесь: каждый шаг выполняется
// один раз, в транзакции, и записывается в schema_migrations. Ошибка шага останавливает старт
// сервера (Initialize вернёт ошибку → log.Fatal), healthcheck не пройдёт, и Railway оставит
// работать предыдущую версию.
//
// Правило expand/contract: колонку или таблицу не удаляем и не переименовываем в том же релизе,
// где перестаём ими пользоваться, — только следующим релизом, когда старый код уже не работает.

type dataMigration struct {
	id  string
	run func(tx *gorm.DB) error
	// legacy — шаг выполнялся до появления schema_migrations; на существующей базе он уже применён.
	legacy bool
}

// migrationsState — то, что нужно шагам из состояния до AutoMigrate.
type migrationsState struct {
	categoryPriorityAppeared bool
}

func dataMigrations(st migrationsState) []dataMigration {
	return []dataMigration{
		{id: "2026-06-recipes-is-active-default", legacy: true, run: func(tx *gorm.DB) error {
			return tx.Exec("UPDATE recipes SET is_active = true WHERE is_active IS NULL").Error
		}},
		{id: "2026-06-settings-drop-old-unique", legacy: true, run: func(tx *gorm.DB) error {
			return tx.Exec("DROP INDEX IF EXISTS uni_settings_key").Error
		}},
		{id: "2026-11-category-childcare-priority", legacy: true, run: func(tx *gorm.DB) error {
			if !st.categoryPriorityAppeared {
				return nil
			}
			return tx.Exec("UPDATE task_categories SET priority = 'high' WHERE is_default = true AND name = ?", "Уход за ребёнком").Error
		}},
		{id: "2026-11-daily-schedules-unique-day", run: dedupeDailySchedules},
		// Дома, зарегистрированные без приёмов пищи, получают завтрак, обед и ужин (иначе меню пустое).
		{id: "2026-11-default-meal-times", run: func(tx *gorm.DB) error {
			var orgIDs []uint
			tx.Raw(`SELECT o.id FROM organizations o WHERE NOT EXISTS
				(SELECT 1 FROM meal_times m WHERE m.organization_id = o.id)`).Scan(&orgIDs)
			for _, id := range orgIDs {
				if err := EnsureDefaultMealTimes(tx, id); err != nil {
					return err
				}
			}
			return nil
		}},
		// «Ритм дома»: приёмы пищи, зоны, повторяющиеся задачи и распорядок ребёнка → регулярные задачи.
		{id: "2026-11-routines-from-legacy", run: migrateRoutinesFromLegacy},
		// Гонка сборки дня (до блокировки LockDay) ставила задачу регулярной задачи несколько раз.
		{id: "2026-11-dedupe-routine-tasks", run: dedupeRoutineTasks},
		// Регулярные задачи тех, кто уже покинул команду, висели на них, и их никто не видел:
		// отдаём тому, кто поставил (если он в команде), иначе основному админу (решение 22.11.2026).
		{id: "2026-11-routines-of-left-members", run: func(tx *gorm.DB) error {
			return tx.Exec(models.ReassignOrphanRoutinesSQL).Error
		}},
		// Почта доказана у тех, кто задал пароль по ссылке из письма и потом почту не менял.
		{id: "2026-11-email-verified-backfill", run: func(tx *gorm.DB) error {
			return tx.Exec(`UPDATE users SET email_verified_at = now() WHERE email_verified_at IS NULL
				AND EXISTS (SELECT 1 FROM password_resets r WHERE r.user_id = users.id AND r.used_at IS NOT NULL)
				AND NOT EXISTS (SELECT 1 FROM email_changes e WHERE e.user_id = users.id AND e.confirmed_at IS NOT NULL)`).Error
		}},
		// Имя в команде — только то, что админ дал в карточке. Раньше при вступлении туда копировалось имя из
		// приглашения, и смена своего имени до команды не доходила. Снимаем только совпавшее с именем аккаунта.
		// Различаются — не узнать, скопировано оно или выбрано админом («Бабушка» и «Галина»; users.updated_at
		// меняют и язык, и пароль), а стёртое не вернуть: такое админ очищает в карточке сам. updated_at не трогаем.
		{id: "2026-11-team-names-own", run: clearInviteTeamNames},
		// Личное, что больше не нужно: имя и почта в принятых приглашениях, текст отправленных пушей,
		// номера основных админов, которых в доме уже нет.
		{id: "2026-11-drop-stale-personal-data", run: dropStalePersonalData},
		// Покупки: открытые списки и черновики → один живой список на дом (сборка 6).
		{id: "2026-11-one-shopping-list", run: shopping.Migrate},
		// История дней помощника: прошедшее — по нынешнему графику, с пометкой «восстановлен».
		{id: "2026-11-day-history-start", run: startDayHistory},
		// Разовые, поставленные на выходной помощника до обновления: выбраны намеренно — не переходят.
		{id: "2026-12-oneoff-rest-kept", run: keepDeliberateOneOffs},
		// Задачи регулярных про питомцев — в категорию «Питомцы» с лапой (были «Другое», выглядели как разовые).
		// Только те, что стоят в «Другом» или без категории: выбранную руками категорию не трогаем.
		{id: "2026-12-pet-category", run: petCategory},
		// Покупки по отделам: некупленное в живых списках — по новому словарю (7 отделов, en и ru).
		{id: "2026-12-shopping-departments", run: shopping.Recategorize},
		// Покупки: ключ продукта теперь без множественного числа и нарезки — память «есть дома» под новый ключ.
		{id: "2026-12-shopping-memory-rekey", run: shopping.RekeyMemory},
		// Автоплан недели: «для кого» — новое поле audience вместо family_member (expand/contract). Рецепты
		// «для малыша» становятся детскими, остальные остаются «для всех» (значение колонки по умолчанию).
		{id: "2026-12-recipes-audience", run: recipesAudience},
		// Порции в половинках (½ — детская порция): servings × 2 → servings_half, триггер для сервера прошлой версии.
		{id: "2026-12-servings-half", run: servingsHalfStep},
		// Готовка отдельно от частей: каждая партия «на два раза» → готовка + часть, триггеры для сервера прошлой версии.
		{id: "2026-12-cooks", run: cooksStep},
		// Готовка кормит до трёх еды (часть «сразу», задача 04): триггеры сервера прошлой версии ведут все части готовки.
		{id: "2026-12-cook-parts", run: cookPartsStep},
		// Contract порций в половинках: триггер servings_half_sync и колонки servings больше не нужны (выкатка 16 их не знает).
		{id: "2026-12-servings-contract", run: servingsContractStep},
		// План недели (задача 09): у недели дома один черновик и один утверждённый план.
		{id: "2026-12-week-plans-unique", run: func(tx *gorm.DB) error {
			return tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_week_plans_draft ON week_plans (organization_id, week) WHERE state = 'draft';
				CREATE UNIQUE INDEX IF NOT EXISTS idx_week_plans_approved ON week_plans (organization_id, week) WHERE state = 'approved'`).Error
		}},
		// Детские пакеты из запаса — во всех домах (ответ специалиста 10.12.2026, задача 14); флаг остаётся выключателем.
		{id: "2026-12-kid-stock-on", run: kidStockOn},
		// Убранные рецепты вместо «Сейчас готовим» (recipe-cleanup, релиз 20): выключенные — убраны руками, в доме с
		// оценкой 1–2 — убраны оценкой; у оценённых — время оценки (для «Поправить»). Замена в меню с завтрашнего дня —
		// не здесь, а после старта ведущим сервером (recipestore.SweepRemoved): ей нужны замки дня, плана и покупок.
		{id: "2026-12-removed-recipes", run: removedRecipes},
		// Сроки хранения у рецептов всех домов (PRD сроков, 4.1, решение 12.12.2026): пустые — по справочнику, «примерно».
		{id: "2026-12-recipe-storage-estimated", run: recipeterms.Fill},
		// Сколько дней блюдо держит вкус (NEW-01): пустое у рецептов всех домов — по классу блюда, «примерно».
		{id: "2026-12-recipe-keeps", run: recipeterms.FillKeeps},
		// Её дом (SVC-05): разметка повара поверх оценки по классу — keeps_days с источником manual, штуки у штучных.
		// Только её рецепты по id; поставленное человеком не трогаем (migrate_recipe_keeps_home.go).
		{id: "2026-12-recipe-keeps-home", run: func(tx *gorm.DB) error {
			return markHomeKeeps(tx, ownerHomeOrgID, ownerHomeMarks)
		}},
		{id: "2026-12-recipe-pieces", run: func(tx *gorm.DB) error {
			return markHomePieces(tx, ownerHomeOrgID, ownerHomeMarks)
		}},
		// «Готовка впрок» вместо стандартных «День заготовки» и «Заготовка» (SVC-06): свои названия не трогаем.
		{id: "2026-12-routine-prep-title", run: prepTitles},
	}
}

// kidStockOn — детские пакеты включены у всех домов и по умолчанию у новых. Откат кода на выкатку 17 не мешает:
// она тоже читает этот флаг (детские пакеты при нём работают по её правилам).
func kidStockOn(tx *gorm.DB) error {
	// Пакеты до соли, положенные по сроку рецепта (до 6 месяцев), — детские порции: не дольше 3 месяцев со дня,
	// когда положили (models.KidFreezerMonths). Покупные (recipe_id = 0) не трогаем: у них срок с упаковки (задача 15).
	return tx.Exec(`ALTER TABLE organizations ALTER COLUMN kid_stock_enabled SET DEFAULT true;
		UPDATE organizations SET kid_stock_enabled = true WHERE NOT kid_stock_enabled;
		UPDATE batches SET best_before = (eat_date + interval '3 months')::date
			WHERE before_salt AND place = 'freezer' AND state = 'in_stock' AND recipe_id <> 0
				AND best_before > (eat_date + interval '3 months')::date`).Error
}

// runMigrations выполняет шаги, которых ещё нет в schema_migrations.
func runMigrations(db *gorm.DB, st migrationsState) error {
	fresh := !db.Migrator().HasTable("schema_migrations")
	if err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		id TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`).Error; err != nil {
		return fmt.Errorf("schema_migrations: %w", err)
	}
	// База уже жила до schema_migrations (есть дома) — старые шаги на ней выполнены: только отмечаем.
	var orgs int64
	db.Raw("SELECT count(*) FROM organizations").Scan(&orgs)
	baseline := fresh && orgs > 0

	for _, m := range dataMigrations(st) {
		var n int64
		db.Raw("SELECT count(*) FROM schema_migrations WHERE id = ?", m.id).Scan(&n)
		if n > 0 {
			continue
		}
		if baseline && m.legacy {
			if err := db.Exec("INSERT INTO schema_migrations (id) VALUES (?) ON CONFLICT DO NOTHING", m.id).Error; err != nil {
				return err
			}
			continue
		}
		start := time.Now()
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := m.run(tx); err != nil {
				return err
			}
			return tx.Exec("INSERT INTO schema_migrations (id) VALUES (?)", m.id).Error
		})
		if err != nil {
			return fmt.Errorf("миграция %s: %w", m.id, err)
		}
		log.Printf("migration %s: ok (%s)", m.id, time.Since(start).Round(time.Millisecond))
	}
	return nil
}

// dedupeDailySchedules: один день дома — одна строка.
//  1. Дата приводится к полуночи UTC (старые строки, созданные сервером не в UTC, лежали в 21:00/22:00 UTC накануне).
//  2. Дубли дня сливаются в самую раннюю строку (mergeDuplicateDay): разовые задачи переносятся,
//     собранные планировщиком и повторяющиеся — сливаются по типу и названию без потери отметок
//     «сделано» и выбранных блюд.
//  3. Уникальный индекс (organization_id, date).
func dedupeDailySchedules(tx *gorm.DB) error {
	if err := tx.Exec(`UPDATE daily_schedules
		SET date = (date_trunc('day', (date AT TIME ZONE 'UTC') + interval '12 hours')) AT TIME ZONE 'UTC'
		WHERE (date AT TIME ZONE 'UTC')::time <> '00:00'`).Error; err != nil {
		return err
	}
	type dup struct {
		Keep uint
		Drop uint
	}
	var dups []dup
	if err := tx.Raw(`SELECT k.keep, d.id AS drop FROM daily_schedules d
		JOIN (SELECT organization_id, date, min(id) AS keep FROM daily_schedules
		      GROUP BY organization_id, date HAVING count(*) > 1) k
		  ON k.organization_id = d.organization_id AND k.date = d.date AND d.id <> k.keep`).Scan(&dups).Error; err != nil {
		return err
	}
	for _, d := range dups {
		if err := mergeDuplicateDay(tx, d.Keep, d.Drop); err != nil {
			return err
		}
		if err := tx.Exec("UPDATE schedule_tasks SET schedule_id = ? WHERE schedule_id = ?", d.Keep, d.Drop).Error; err != nil {
			return err
		}
		if err := tx.Exec(`UPDATE daily_schedules SET generated = generated OR (SELECT generated FROM daily_schedules WHERE id = ?) WHERE id = ?`, d.Drop, d.Keep).Error; err != nil {
			return err
		}
		if err := tx.Exec("DELETE FROM daily_schedules WHERE id = ?", d.Drop).Error; err != nil {
			return err
		}
	}
	if len(dups) > 0 {
		log.Printf("daily_schedules: слито дублей дней: %d", len(dups))
	}
	return tx.Exec("CREATE UNIQUE INDEX IF NOT EXISTS idx_daily_schedules_org_date ON daily_schedules (organization_id, date)").Error
}

// mergeDuplicateDay переносит задачи дня-дубля drop в основной день keep.
//   - Собранные планировщиком (еда, уборка, ребёнок): если в keep задач этого типа нет — переносятся
//     целиком. Если есть — копия из drop с тем же названием отдаёт свою отметку «сделано» и выбранные
//     блюда задаче в keep и удаляется; несовпавшие удаляются, кроме отмеченных выполненными (переносятся).
//   - Повторяющиеся: копия той же повторяющейся задачи сливается так же (отметка «сделано» сохраняется).
//   - Остальные (разовые) переносятся как есть.
func mergeDuplicateDay(tx *gorm.DB, keep, drop uint) error {
	exec := func(q string, args ...any) error { return tx.Exec(q, args...).Error }
	for _, typ := range []string{"meal", "cleaning", "childcare"} {
		var inKeep int64
		tx.Raw(`SELECT count(*) FROM schedule_tasks WHERE schedule_id = ? AND task_type = ?`, keep, typ).Scan(&inKeep)
		if inKeep == 0 {
			continue // переедут общим UPDATE ниже
		}
		steps := []struct {
			q    string
			args []any
		}{
			{`UPDATE schedule_tasks k SET completed = true, completed_at = COALESCE(k.completed_at, d.completed_at)
				FROM schedule_tasks d
				WHERE k.schedule_id = ? AND d.schedule_id = ? AND k.task_type = ? AND d.task_type = k.task_type
				  AND k.title = d.title AND d.completed AND NOT k.completed`, []any{keep, drop, typ}},
			{`UPDATE meal_recipes mr SET schedule_task_id = k.id
				FROM schedule_tasks d, schedule_tasks k
				WHERE mr.schedule_task_id = d.id AND d.schedule_id = ? AND k.schedule_id = ?
				  AND d.task_type = ? AND k.task_type = d.task_type AND k.title = d.title
				  AND NOT EXISTS (SELECT 1 FROM meal_recipes x WHERE x.schedule_task_id = k.id)`, []any{drop, keep, typ}},
		}
		// Удаляем копии: совпавшие по названию — всегда (их отметки уже в keep), несовпавшие — если не выполнены.
		dropIDs := `SELECT d.id FROM schedule_tasks d WHERE d.schedule_id = ? AND d.task_type = ?
			AND (NOT d.completed OR EXISTS (SELECT 1 FROM schedule_tasks k WHERE k.schedule_id = ? AND k.task_type = d.task_type AND k.title = d.title))`
		for _, q := range []string{
			"DELETE FROM meal_recipes WHERE schedule_task_id IN (" + dropIDs + ")",
			"DELETE FROM task_zones WHERE schedule_task_id IN (" + dropIDs + ")",
			"DELETE FROM schedule_tasks WHERE id IN (" + dropIDs + ")",
		} {
			steps = append(steps, struct {
				q    string
				args []any
			}{q, []any{drop, typ, keep}})
		}
		for _, st := range steps {
			if err := exec(st.q, st.args...); err != nil {
				return err
			}
		}
	}
	// Повторяющаяся задача уже есть в основном дне: переносим отметку «сделано» и убираем копию.
	if err := exec(`UPDATE schedule_tasks k SET completed = true, completed_at = COALESCE(k.completed_at, d.completed_at)
		FROM schedule_tasks d
		WHERE k.schedule_id = ? AND d.schedule_id = ? AND k.recurring_task_id IS NOT NULL
		  AND d.recurring_task_id = k.recurring_task_id AND d.completed AND NOT k.completed`, keep, drop); err != nil {
		return err
	}
	return exec(`DELETE FROM schedule_tasks t WHERE t.schedule_id = ? AND t.recurring_task_id IS NOT NULL
		AND EXISTS (SELECT 1 FROM schedule_tasks k WHERE k.schedule_id = ? AND k.recurring_task_id = t.recurring_task_id)`,
		drop, keep)
}

// dedupeRoutineTasks — шаг миграции: копии по всей базе.
func dedupeRoutineTasks(tx *gorm.DB) error {
	_, err := DedupeRoutineTasks(tx, time.Time{})
	return err
}

// DedupeRoutineTasks убирает копии задачи регулярной задачи в одном дне (тот же день, задача и время),
// поставленные гонкой сборки дня: созданные в пределах 5 минут от оставляемой. Задача, перенесённая
// вручную в день, где эта регулярная задача уже стоит, создана раньше — её не трогаем.
// Остаётся «самая живая» копия: выполненная → с заменой блюда → изменённая вручную → самая ранняя.
// since — только дни с этой даты (нулевое время — все дни). Возвращает, сколько задач убрано.
func DedupeRoutineTasks(db *gorm.DB, since time.Time) (int, error) {
	var ids []uint
	if err := db.Raw(`SELECT id FROM (
		SELECT st.id, st.created_at,
			row_number() OVER w AS rn,
			first_value(st.created_at) OVER w AS keep_created
		FROM schedule_tasks st JOIN daily_schedules ds ON ds.id = st.schedule_id
		WHERE st.routine_id IS NOT NULL AND ds.date >= ?
		WINDOW w AS (
			PARTITION BY st.schedule_id, st.routine_id, COALESCE(st.time, '')
			ORDER BY COALESCE(st.completed, false) DESC,
				EXISTS (SELECT 1 FROM meal_swaps ms WHERE ms.task_id = st.id) DESC,
				COALESCE(st.updated_at > st.created_at + interval '2 seconds', false) DESC,
				st.id ASC)) r
		WHERE rn > 1 AND abs(extract(epoch FROM (created_at - keep_created))) < 300`, since).Scan(&ids).Error; err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	err := db.Transaction(func(tx *gorm.DB) error {
		for _, q := range []string{
			"DELETE FROM meal_recipes WHERE schedule_task_id IN ?",
			"DELETE FROM task_zones WHERE schedule_task_id IN ?",
			"DELETE FROM task_dishes WHERE task_id IN ?",
			"DELETE FROM meal_swaps WHERE task_id IN ?",
			"DELETE FROM schedule_tasks WHERE id IN ?",
		} {
			if err := tx.Exec(q, ids).Error; err != nil {
				return fmt.Errorf("%s: %w", q, err)
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	log.Printf("schedule_tasks: убрано копий задач регулярных задач: %d", len(ids))
	return len(ids), nil
}

func clearInviteTeamNames(tx *gorm.DB) error {
	return tx.Exec(`UPDATE memberships m SET display_name = '' FROM users u
		WHERE u.id = m.user_id AND m.display_name <> '' AND m.display_name = TRIM(u.name)`).Error
}

// dropStalePersonalData — то же, что с этой версии делается сразу: joinHome стирает имя и почту принятого приглашения,
// отправщик — текст ушедшего пуша, удаление аккаунта — следы удалённого человека. Здесь — накопившееся раньше.
func dropStalePersonalData(tx *gorm.DB) error {
	const gone = " NOT EXISTS (SELECT 1 FROM users u WHERE u.id = "
	for _, q := range []string{
		"UPDATE invites SET email = '', name = '' WHERE status = 'accepted' AND (email <> '' OR name <> '')",
		"UPDATE notifications SET params = '' WHERE status <> 'queued' AND params <> ''",
		// Передача роли раньше не меняла owner_user_id.
		`UPDATE organizations o SET owner_user_id = m.user_id
			FROM (SELECT DISTINCT ON (organization_id) organization_id, user_id FROM memberships
			      WHERE role = 'owner' AND status = 'active' ORDER BY organization_id, id) m
			WHERE m.organization_id = o.id AND o.owner_user_id IS DISTINCT FROM m.user_id`,
		// Аккаунты, удалённые до этой версии.
		"UPDATE recipes SET updated_by_id = NULL, updated_by_name = '' WHERE updated_by_id IS NOT NULL AND" + gone + "recipes.updated_by_id)",
		"UPDATE recipe_imports SET user_id = 0, user_name = '' WHERE user_id <> 0 AND" + gone + "recipe_imports.user_id)",
		"DELETE FROM o_auth_tokens t WHERE NOT EXISTS (SELECT 1 FROM o_auth_grants g JOIN users u ON u.id = g.user_id JOIN organizations o ON o.id = g.org_id WHERE g.id = t.grant_id)",
		"DELETE FROM o_auth_codes WHERE" + gone + "o_auth_codes.user_id)",
		"DELETE FROM o_auth_grants WHERE" + gone + "o_auth_grants.user_id) OR NOT EXISTS (SELECT 1 FROM organizations o WHERE o.id = o_auth_grants.org_id)",
		"UPDATE meal_swaps SET created_by_user_id = NULL WHERE created_by_user_id IS NOT NULL AND" + gone + "meal_swaps.created_by_user_id)",
		"UPDATE staff_day_overrides SET created_by = 0 WHERE created_by <> 0 AND" + gone + "staff_day_overrides.created_by)",
		"UPDATE routine_day_decisions SET decided_by = 0 WHERE decided_by <> 0 AND" + gone + "routine_day_decisions.decided_by)",
		"DELETE FROM routine_day_decisions WHERE user_id IS NOT NULL AND" + gone + "routine_day_decisions.user_id)",
		"UPDATE invites SET invited_by = 0 WHERE status <> 'pending' AND invited_by <> 0 AND" + gone + "invites.invited_by)",
		"UPDATE invites SET role_set_by = 0 WHERE status <> 'pending' AND role_set_by <> 0 AND" + gone + "invites.role_set_by)",
		// Их регулярные задачи: исполнителя нет, и новые дни собирались ни для кого.
		models.ReassignOrphanRoutinesSQL,
		`UPDATE routines r SET created_by = COALESCE((SELECT m.user_id FROM memberships m
			WHERE m.organization_id = r.organization_id AND m.role = 'owner' AND m.status = 'active' ORDER BY m.id LIMIT 1), 0)
			WHERE created_by <> 0 AND` + gone + "r.created_by)",
		"UPDATE schedule_tasks t SET assigned_to_user_id = r.assigned_to_user_id FROM routines r WHERE r.id = t.routine_id AND NOT t.completed AND t.assigned_to_user_id IS NOT NULL AND" + gone + "t.assigned_to_user_id)",
		"UPDATE schedule_tasks SET assigned_to_user_id = NULL WHERE assigned_to_user_id IS NOT NULL AND" + gone + "schedule_tasks.assigned_to_user_id)",
		// Дома, удалённые до этой версии.
		"DELETE FROM task_dishes WHERE NOT EXISTS (SELECT 1 FROM schedule_tasks t WHERE t.id = task_dishes.task_id)",
		"DELETE FROM routine_dishes WHERE routine_id IN (" + orphanRoutines + ")",
		"DELETE FROM routine_checklist_items WHERE routine_id IN (" + orphanRoutines + ")",
		"DELETE FROM routine_skips WHERE routine_id IN (" + orphanRoutines + ")",
		"DELETE FROM routine_day_decisions WHERE routine_id IN (" + orphanRoutines + ")",
		"DELETE FROM routines WHERE id IN (" + orphanRoutines + ")",
		"DELETE FROM dish_types WHERE NOT EXISTS (SELECT 1 FROM organizations o WHERE o.id = dish_types.organization_id)",
		"DELETE FROM recipe_imports WHERE NOT EXISTS (SELECT 1 FROM organizations o WHERE o.id = recipe_imports.organization_id)",
	} {
		res := tx.Exec(q)
		if res.Error != nil {
			return fmt.Errorf("%s: %w", q, res.Error)
		}
		if res.RowsAffected > 0 {
			log.Printf("drop-stale-personal-data: %d строк: %.60s", res.RowsAffected, q)
		}
	}
	return nil
}

const orphanRoutines = "SELECT r.id FROM routines r WHERE NOT EXISTS (SELECT 1 FROM organizations o WHERE o.id = r.organization_id)"

// petCategory — дома с регулярными задачами про питомцев получают категорию «Питомцы», их задачи переходят в неё.
func petCategory(tx *gorm.DB) error {
	var orgIDs []uint
	if err := tx.Raw(`SELECT DISTINCT organization_id FROM routines WHERE kind = ?`, models.RoutinePet).Scan(&orgIDs).Error; err != nil {
		return err
	}
	for _, org := range orgIDs {
		cat := models.EnsurePetCategory(tx, org)
		if cat == nil {
			continue // «Питомцами» назвали другую системную категорию — задачи остаются, где были
		}
		if err := tx.Exec(`UPDATE schedule_tasks t SET task_category_id = ?
			FROM routines r
			WHERE t.routine_id = r.id AND r.kind = ? AND r.organization_id = ? AND t.organization_id = r.organization_id
			  AND r.task_category_id IS NULL
			  AND (t.task_category_id IS NULL OR t.task_category_id IN
			       (SELECT id FROM task_categories WHERE organization_id = ? AND system_key = 'custom'))`,
			*cat, models.RoutinePet, org, org).Error; err != nil {
			return err
		}
	}
	return nil
}

// recipesAudience — рецепты «для малыша» (family_member = baby) → audience = child. Повторный запуск ничего не меняет.
func recipesAudience(tx *gorm.DB) error {
	return tx.Exec("UPDATE recipes SET audience = 'child' WHERE family_member = 'baby' AND audience <> 'child'").Error
}

// removedRecipes — состояние «убран» из прежнего выключателя и правила оценок. Повторный запуск ничего не меняет:
// у убранного removed_at уже стоит, у оценённого — rated_at.
func removedRecipes(tx *gorm.DB) error {
	// Подпись журнала рецептов (триггер recipes_log): система убрала, а не «unknown».
	return tx.Exec(`SELECT set_config('helper.rc_actor', 'system', true), set_config('helper.rc_cause', 'recipe_edit', true),
			set_config('helper.rc_reason', 'recipe_removed', true);
		UPDATE recipes SET removed_at = now(), removed_reason = 'manual'
			WHERE is_active = false AND removed_at IS NULL;
		UPDATE recipes SET is_active = false, removed_at = now(), removed_reason = 'rating'
			WHERE is_active = true AND rating >= 1 AND rating <= 2;
		UPDATE recipes SET rated_at = updated_at WHERE rating > 0 AND rated_at IS NULL`).Error
}

// prepTitles — распорядки готовки впрок со стандартным названием («День заготовки», «Заготовка», «Prep day» …) и их
// задачи в днях получают «Готовка впрок» на том же языке; разовые задачи готовки впрок — тоже. Своё название человека
// не трогаем. UpdatedAt не меняем: переименовал сервер, а не люди. Повторный запуск ничего не меняет.
func prepTitles(tx *gorm.DB) error {
	var rs []models.Routine
	if err := tx.Select("id", "title", "lang").Where("kind = ?", models.RoutinePrep).Find(&rs).Error; err != nil {
		return err
	}
	for _, r := range rs {
		title, ok := models.RenamedPrepTitle(r.Title, r.Lang)
		if !ok {
			continue
		}
		if err := tx.Model(&models.Routine{}).Where("id = ?", r.ID).UpdateColumn("title", title).Error; err != nil {
			return err
		}
		if err := tx.Model(&models.ScheduleTask{}).Where("routine_id = ? AND lower(trim(title)) = lower(trim(?))", r.ID, r.Title).
			UpdateColumn("title", title).Error; err != nil {
			return err
		}
	}
	var ts []models.ScheduleTask
	if err := tx.Select("id", "title", "lang").Where("task_type = ? AND routine_id IS NULL", models.TaskPrep).Find(&ts).Error; err != nil {
		return err
	}
	for _, t := range ts {
		if title, ok := models.RenamedPrepTitle(t.Title, t.Lang); ok {
			if err := tx.Model(&models.ScheduleTask{}).Where("id = ?", t.ID).UpdateColumn("title", title).Error; err != nil {
				return err
			}
		}
	}
	return nil
}
