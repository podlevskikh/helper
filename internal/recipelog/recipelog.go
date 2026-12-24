// Package recipelog — журнал блюд в задачах дня (models.RecipeChange): кто и почему поставил, убрал или сменил рецепт.
//
// Запись делает триггер базы на meal_recipes (Install): любое изменение блюд задачи попадает в журнал, даже сделанное
// путём, который никто не подписал. Подпись — пометки транзакции: кто (человек, ИИ-приложение, система), что запустило
// (cause) и что сделали с блюдом (reason). Пометки ставит Tag внутри той же транзакции, что меняет блюда; без пометок
// запись — «система, unknown»: такие строки в журнале — повод найти и подписать новый путь.
//
// Кто действует, едет в context.Context запроса (With): db.WithContext(ctx) — и Tag внутри транзакции его видит.
package recipelog

import (
	"context"
	"strconv"

	"gorm.io/gorm"
)

// Кто меняет.
const (
	ActorUser   = "user"
	ActorMCP    = "mcp"
	ActorSystem = "system"
)

// Что запустило (cause).
const (
	CauseRoutineCreate = "routine_create"
	CauseRoutineEdit   = "routine_edit"
	CauseRoutinePause  = "routine_pause"
	CauseRoutineDelete = "routine_delete"
	CauseDayOff        = "day_off"     // решение на день, когда исполнитель отдыхает; выходные и отпуск
	CauseDayBuild      = "day_build"   // день собрали: открыли расписание, планировщик, пуши
	CauseRecipeEdit    = "recipe_edit" // рецепт завели, поменяли или загрузили списком
	CauseRecipeDelete  = "recipe_delete"
	CauseMenu          = "menu"       // блюда дня поменяли руками: замена, добавили, убрали
	CauseCookTwice     = "cook_twice" // еда на два раза
	CauseRegenerate    = "regenerate" // пересборка ближайших дней по кнопке
	CauseTask          = "task"       // задачу дня удалили или поправили
)

// Что сделали с блюдом (reason).
const (
	ReasonAutoPick   = "auto_pick"  // день заводился — рецепт выбран по кругу
	ReasonCarryOver  = "carry_over" // задачу пересобрали — встал тот же рецепт, что стоял до пересборки
	ReasonFillEmpty  = "fill_empty" // пустое блюдо получило рецепт (рецепты этого типа появились)
	ReasonRebuild    = "rebuild"    // задачу убрали, чтобы собрать заново по новым правилам
	ReasonHandover   = "handover"   // приём пищи убрали — его блюдо перешло задаче, что встала вместо него
	ReasonStash      = "stash"      // задачу убрали на день (не делать, перенос)
	ReasonUnstash    = "unstash"    // задачу вернули в день с теми же блюдами
	ReasonSwap       = "swap"       // заменили блюдо
	ReasonSwapUndo   = "swap_undo"  // вернули исходное блюдо
	ReasonDishAdd    = "dish_added"
	ReasonDishRemove = "dish_removed"
	ReasonDishesSet  = "dishes_set" // блюда задачи задали списком (правка задачи, меню из ИИ-приложения)
	ReasonRecipeGone = "recipe_deleted"
	ReasonRecipeAdd  = "recipe_added"  // рецепт завели (руками или загрузкой)
	ReasonRecipeEdit = "recipe_edited" // поправили текст, тип блюда, «готовим сейчас»
	// Рецепт убрали из дома (руками или оценкой 1–2): с завтрашнего дня в меню похожее блюдо (recipe-cleanup).
	// По этим строкам новая оценка 3–5 возвращает блюда, которые с тех пор никто не трогал.
	ReasonRecipeRemoved  = "recipe_removed"
	ReasonRecipeRestored = "recipe_restored" // рецепт вернули: заменённые из-за него блюда снова им
	ReasonImportUndo     = "import_undone"   // отменили загрузку списком
	ReasonCookTwice      = "cook_twice"
	ReasonCookCancel     = "cook_twice_cancelled"
	ReasonTaskGone       = "task_deleted"
	ReasonRegenerate     = "regenerate"
	// ReasonSilent — не писать: служебный перенос того же блюда (старое поле recipe_id → meal_recipes), удаление дома.
	ReasonSilent = "silent"
)

// Actor — кто действует и что запустило.
type Actor struct {
	Kind   string
	UserID uint
	Cause  string
}

type ctxKey struct{}

// With — запрос от имени a: db.WithContext(With(ctx, a)) несёт его в транзакции routines и batches.
func With(ctx context.Context, a Actor) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, ctxKey{}, a)
}

// DB — db с действующим лицом a.
func DB(db *gorm.DB, a Actor) *gorm.DB {
	return db.WithContext(With(db.Statement.Context, a))
}

// From — действующее лицо из контекста db; нет — система с причиной fallback.
func From(db *gorm.DB, fallback string) Actor {
	if db != nil && db.Statement != nil && db.Statement.Context != nil {
		if a, ok := db.Statement.Context.Value(ctxKey{}).(Actor); ok {
			if a.Cause == "" {
				a.Cause = fallback
			}
			return a
		}
	}
	return Actor{Kind: ActorSystem, Cause: fallback}
}

// Tag — пометки для триггера до конца транзакции tx: кто (из контекста tx, иначе система с причиной cause) и reason.
// Вне транзакции пометки живут один оператор — Tag тогда бесполезен.
func Tag(tx *gorm.DB, cause, reason string) error {
	return TagAs(tx, From(tx, cause), reason)
}

// TagAs — то же с явным действующим лицом.
func TagAs(tx *gorm.DB, a Actor, reason string) error {
	if a.Kind == "" {
		a.Kind = ActorSystem
	}
	uid := ""
	if a.UserID != 0 {
		uid = strconv.FormatUint(uint64(a.UserID), 10)
	}
	return tx.Exec(`SELECT set_config('helper.rc_actor', ?, true), set_config('helper.rc_user', ?, true),
		set_config('helper.rc_cause', ?, true), set_config('helper.rc_reason', ?, true)`, a.Kind, uid, a.Cause, reason).Error
}

// Scope — пометка reason на время одного шага внутри чужой транзакции; вернуть прежнюю — вызвать результат.
// Нужна там, где шаг (отмена «на два раза», служебный перенос) идёт посреди замены блюда.
func Scope(tx *gorm.DB, reason string) func() {
	var prev string
	tx.Raw("SELECT COALESCE(current_setting('helper.rc_reason', true), '')").Scan(&prev)
	tx.Exec("SELECT set_config('helper.rc_reason', ?, true)", reason)
	return func() { tx.Exec("SELECT set_config('helper.rc_reason', ?, true)", prev) }
}

// Install ставит триггер журнала (идемпотентно, при каждом старте: правка функции доезжает с выкаткой).
func Install(db *gorm.DB) error {
	if err := db.Exec(triggerFunc).Error; err != nil {
		return err
	}
	if err := db.Exec(recipeFunc).Error; err != nil {
		return err
	}
	// Триггер ставим, только если его нет: пересоздание взяло бы таблицу под исключительную блокировку на каждом старте,
	// а во время выкатки прежний сервер ещё работает. Функции выше заменяются без блокировки таблиц.
	return db.Exec(`DO $do$ BEGIN
		IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'meal_recipes_log' AND tgrelid = 'meal_recipes'::regclass) THEN
			CREATE TRIGGER meal_recipes_log AFTER INSERT OR DELETE ON meal_recipes
			FOR EACH ROW EXECUTE FUNCTION log_recipe_change();
		END IF;
		IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'recipes_log' AND tgrelid = 'recipes'::regclass) THEN
			CREATE TRIGGER recipes_log AFTER INSERT OR UPDATE OR DELETE ON recipes
			FOR EACH ROW EXECUTE FUNCTION log_recipe_edit();
		END IF;
	END $do$`).Error
}

// Рецепт в библиотеке: завели, поправили (Fields — что именно; оценка, фото и служебные поля не в счёт), удалили.
const recipeFunc = `CREATE OR REPLACE FUNCTION log_recipe_edit() RETURNS trigger LANGUAGE plpgsql AS $fn$
DECLARE
	v_reason text := COALESCE(NULLIF(current_setting('helper.rc_reason', true), ''), 'unknown');
	v_actor  text := COALESCE(NULLIF(current_setting('helper.rc_actor', true), ''), 'system');
	v_user   bigint := NULLIF(current_setting('helper.rc_user', true), '')::bigint;
	v_cause  text := COALESCE(NULLIF(current_setting('helper.rc_cause', true), ''), 'unknown');
	v_fields text[] := '{}';
BEGIN
	IF v_reason = 'silent' THEN
		RETURN NULL;
	END IF;
	IF TG_OP = 'UPDATE' THEN
		IF NEW.name IS DISTINCT FROM OLD.name THEN v_fields := v_fields || 'name'::text; END IF;
		IF NEW.short_name IS DISTINCT FROM OLD.short_name THEN v_fields := v_fields || 'short_name'::text; END IF;
		IF NEW.description IS DISTINCT FROM OLD.description THEN v_fields := v_fields || 'description'::text; END IF;
		IF NEW.ingredients IS DISTINCT FROM OLD.ingredients THEN v_fields := v_fields || 'ingredients'::text; END IF;
		IF NEW.instructions IS DISTINCT FROM OLD.instructions THEN v_fields := v_fields || 'instructions'::text; END IF;
		IF NEW.servings IS DISTINCT FROM OLD.servings THEN v_fields := v_fields || 'servings'::text; END IF;
		IF NEW.kcal IS DISTINCT FROM OLD.kcal THEN v_fields := v_fields || 'kcal'::text; END IF;
		IF NEW.dish_type_id IS DISTINCT FROM OLD.dish_type_id THEN v_fields := v_fields || 'dish_type'::text; END IF;
		IF NEW.is_active IS DISTINCT FROM OLD.is_active THEN v_fields := v_fields || 'cooking_now'::text; END IF;
		IF NEW.needs IS DISTINCT FROM OLD.needs THEN v_fields := v_fields || 'needs'::text; END IF;
		IF array_length(v_fields, 1) IS NULL THEN
			RETURN NULL;
		END IF;
		INSERT INTO recipe_changes (organization_id, created_at, task_id, task_title, dish_type_id, action, fields,
			old_recipe_id, old_name, new_recipe_id, new_name, actor_kind, actor_user_id, cause, reason, tx_id)
		VALUES (NEW.organization_id, clock_timestamp(), 0, '', NEW.dish_type_id, 'recipe_edited', array_to_string(v_fields, ','),
			OLD.id, OLD.name, NEW.id, NEW.name, v_actor, v_user, v_cause, v_reason, txid_current());
	ELSIF TG_OP = 'INSERT' THEN
		INSERT INTO recipe_changes (organization_id, created_at, task_id, task_title, dish_type_id, action, fields,
			old_name, new_recipe_id, new_name, actor_kind, actor_user_id, cause, reason, tx_id)
		VALUES (NEW.organization_id, clock_timestamp(), 0, '', NEW.dish_type_id, 'recipe_created', '',
			'', NEW.id, NEW.name, v_actor, v_user, v_cause, v_reason, txid_current());
	ELSE
		INSERT INTO recipe_changes (organization_id, created_at, task_id, task_title, dish_type_id, action, fields,
			old_recipe_id, old_name, new_name, actor_kind, actor_user_id, cause, reason, tx_id)
		VALUES (OLD.organization_id, clock_timestamp(), 0, '', OLD.dish_type_id, 'recipe_deleted', '',
			OLD.id, OLD.name, '', v_actor, v_user, v_cause, v_reason, txid_current());
	END IF;
	RETURN NULL;
END
$fn$`

// Пара «убрали — поставили» в одной транзакции у одной задачи — одна строка replaced (тип блюда совпадает — первым).
// Задачи уже нет (её удаляют вместе с домом) — дом берём у рецепта; нет и его — не пишем.
const triggerFunc = `CREATE OR REPLACE FUNCTION log_recipe_change() RETURNS trigger LANGUAGE plpgsql AS $fn$
DECLARE
	v_reason text := COALESCE(NULLIF(current_setting('helper.rc_reason', true), ''), 'unknown');
	v_actor  text := COALESCE(NULLIF(current_setting('helper.rc_actor', true), ''), 'system');
	v_user   bigint := NULLIF(current_setting('helper.rc_user', true), '')::bigint;
	v_cause  text := COALESCE(NULLIF(current_setting('helper.rc_cause', true), ''), 'unknown');
	v_task   bigint;
	v_recipe bigint;
	v_org    bigint;
	v_title  text;
	v_routine bigint;
	v_date   date;
	v_tcreated timestamptz;
	v_ttime  text;
	v_name   text;
	v_type   bigint;
	v_rorg   bigint;
	v_pair   bigint;
BEGIN
	IF v_reason = 'silent' THEN
		RETURN NULL;
	END IF;
	IF TG_OP = 'INSERT' THEN
		v_task := NEW.schedule_task_id; v_recipe := NEW.recipe_id;
	ELSE
		v_task := OLD.schedule_task_id; v_recipe := OLD.recipe_id;
	END IF;
	-- День хранится полуночью UTC (clock.Day): в дату — по UTC, а не по поясу сеанса.
	SELECT st.organization_id, st.title, st.routine_id, (ds.date AT TIME ZONE 'UTC')::date, st.created_at, st.time
		INTO v_org, v_title, v_routine, v_date, v_tcreated, v_ttime
		FROM schedule_tasks st LEFT JOIN daily_schedules ds ON ds.id = st.schedule_id WHERE st.id = v_task;
	SELECT r.name, r.dish_type_id, r.organization_id INTO v_name, v_type, v_rorg FROM recipes r WHERE r.id = v_recipe;
	v_org := COALESCE(v_org, v_rorg);
	IF v_org IS NULL THEN
		RETURN NULL;
	END IF;
	IF TG_OP = 'INSERT' THEN
		SELECT id INTO v_pair FROM recipe_changes
			WHERE tx_id = txid_current() AND task_id = v_task AND action = 'removed' AND new_recipe_id IS NULL
			ORDER BY (dish_type_id IS NOT DISTINCT FROM v_type) DESC, id DESC LIMIT 1;
		IF v_pair IS NOT NULL THEN
			UPDATE recipe_changes SET action = 'replaced', new_recipe_id = v_recipe, new_name = COALESCE(v_name, ''),
				reason = v_reason, cause = v_cause, actor_kind = v_actor, actor_user_id = v_user WHERE id = v_pair;
			RETURN NULL;
		END IF;
		INSERT INTO recipe_changes (organization_id, created_at, task_id, task_date, task_title, task_created_at, task_time, routine_id,
			dish_type_id, action, new_recipe_id, new_name, old_name, actor_kind, actor_user_id, cause, reason, tx_id)
		VALUES (v_org, clock_timestamp(), v_task, v_date, COALESCE(v_title, ''), v_tcreated, COALESCE(v_ttime, ''), v_routine,
			v_type, 'added', v_recipe, COALESCE(v_name, ''), '', v_actor, v_user, v_cause, v_reason, txid_current());
	ELSE
		SELECT id INTO v_pair FROM recipe_changes
			WHERE tx_id = txid_current() AND task_id = v_task AND action = 'added' AND old_recipe_id IS NULL
			ORDER BY (dish_type_id IS NOT DISTINCT FROM v_type) DESC, id DESC LIMIT 1;
		IF v_pair IS NOT NULL THEN
			UPDATE recipe_changes SET action = 'replaced', old_recipe_id = v_recipe, old_name = COALESCE(v_name, '')
				WHERE id = v_pair;
			RETURN NULL;
		END IF;
		INSERT INTO recipe_changes (organization_id, created_at, task_id, task_date, task_title, task_created_at, task_time, routine_id,
			dish_type_id, action, old_recipe_id, old_name, new_name, actor_kind, actor_user_id, cause, reason, tx_id)
		VALUES (v_org, clock_timestamp(), v_task, v_date, COALESCE(v_title, ''), v_tcreated, COALESCE(v_ttime, ''), v_routine,
			v_type, 'removed', v_recipe, COALESCE(v_name, ''), '', v_actor, v_user, v_cause, v_reason, txid_current());
	END IF;
	RETURN NULL;
END
$fn$`
