package database

import (
	"log"

	"gorm.io/gorm"
)

// Представления для метрик (план аналитики фронта, §3 и §8): таблицы для еженедельного разбора, которые читает
// пользователь только для чтения (scripts/metrics/weekly.sh). Сделаны функциями на SQL, а не VIEW: VIEW держит
// зависимость от столбцов, и будущая миграция, меняющая тип столбца, не прошла бы — сервер бы не стартовал (в том
// числе при откате выкатки). Тело функции на LANGUAGE sql в зависимостях не записывается.
//
// Свои аккаунты не считаются: дом свой, если его основной админ — users.is_internal. Дни отметок — по времени дома.
// Пересоздаются при каждом старте; ошибка — только в журнал (метрики не важнее работы).

var analyticsFunctions = []struct{ name, sql string }{
	// Отметки задач: из журнала task_marks (с 05.12.2026: кто, откуда), раньше — из самих задач (приближение:
	// «помощник» — задача назначена помощнику, источник неизвестен).
	{"analytics_marks", `CREATE FUNCTION analytics_marks()
RETURNS TABLE(home_id bigint, at timestamptz, day date, role text, source text, backdated boolean)
LANGUAGE sql STABLE AS $f$
  SELECT k.organization_id::bigint, k.created_at,
         (k.created_at AT TIME ZONE COALESCE(NULLIF(o.timezone, ''), 'UTC'))::date, k.role::text, k.source::text, k.backdated
  FROM task_marks k JOIN organizations o ON o.id = k.organization_id
  WHERE k.done
  UNION ALL
  SELECT t.organization_id::bigint, t.completed_at,
         (t.completed_at AT TIME ZONE COALESCE(NULLIF(o.timezone, ''), 'UTC'))::date,
         CASE WHEN EXISTS (SELECT 1 FROM memberships m WHERE m.organization_id = t.organization_id
                           AND m.user_id = t.assigned_to_user_id AND m.role = 'helper') THEN 'helper' ELSE '' END,
         '', false
  FROM schedule_tasks t JOIN organizations o ON o.id = t.organization_id
  WHERE t.completed AND t.completed_at IS NOT NULL AND NOT EXISTS (SELECT 1 FROM task_marks k WHERE k.task_id = t.id)
$f$`},
	// Дома: ранний сигнал, активация, дни с отметками на 1/2/4/8-й неделе. Активация (план §3): дом с помощником —
	// отметки помощника в приложении или на сайте (не через ИИ-приложение) в 2+ днях за 7 дней; соло — 3+ дня.
	{"analytics_homes", `CREATE FUNCTION analytics_homes()
RETURNS TABLE(home_id bigint, created_at timestamptz, cohort date, with_helper boolean, first_touch_source text,
              first_touch_campaign text, early_48h boolean, activated boolean,
              days_w1 bigint, days_w2 bigint, days_w4 bigint, days_w8 bigint)
LANGUAGE sql STABLE AS $f$
  WITH homes AS (
    SELECT o.id::bigint AS id, o.created_at, ow.first_touch_source::text AS src, ow.first_touch_campaign::text AS camp,
           EXISTS (SELECT 1 FROM memberships m WHERE m.organization_id = o.id AND m.role = 'helper'
                   AND m.created_at < o.created_at + interval '7 days') AS with_helper
    FROM organizations o JOIN users ow ON ow.id = o.owner_user_id
    WHERE NOT ow.is_internal
  ), marks AS (
    SELECT k.home_id, k.day, k.at - h.created_at AS since,
           (k.role = 'helper' AND k.source <> 'mcp') AS by_helper_app
    FROM homes h JOIN analytics_marks() k ON k.home_id = h.id
  )
  SELECT h.id, h.created_at, date_trunc('week', h.created_at)::date, h.with_helper, NULLIF(h.src, ''), NULLIF(h.camp, ''),
         EXISTS (SELECT 1 FROM onboarding_plans p WHERE p.organization_id = h.id AND p.first_done_at IS NOT NULL
                 AND p.first_done_at <= p.created_at + interval '48 hours'),
         CASE WHEN h.with_helper
              THEN (SELECT count(DISTINCT day) FROM marks k WHERE k.home_id = h.id AND k.since < interval '7 days' AND k.by_helper_app) >= 2
              ELSE (SELECT count(DISTINCT day) FROM marks k WHERE k.home_id = h.id AND k.since < interval '7 days') >= 3 END,
         (SELECT count(DISTINCT day) FROM marks k WHERE k.home_id = h.id AND k.since < interval '7 days'),
         (SELECT count(DISTINCT day) FROM marks k WHERE k.home_id = h.id AND k.since >= interval '7 days' AND k.since < interval '14 days'),
         (SELECT count(DISTINCT day) FROM marks k WHERE k.home_id = h.id AND k.since >= interval '21 days' AND k.since < interval '28 days'),
         (SELECT count(DISTINCT day) FROM marks k WHERE k.home_id = h.id AND k.since >= interval '49 days' AND k.since < interval '56 days')
  FROM homes h
$f$`},
	// Дашборд 2 (план §8): когорты домов по неделе создания. «Жив» — отметки в 3+ днях недели; неделя ещё не
	// прошла — null.
	{"analytics_cohorts", `CREATE FUNCTION analytics_cohorts(weeks int DEFAULT 12)
RETURNS TABLE(cohort date, kind text, homes bigint, early_48h bigint, activated bigint, alive_w2 bigint, alive_w4 bigint, alive_w8 bigint)
LANGUAGE sql STABLE AS $f$
  SELECT cohort, CASE WHEN with_helper THEN 'with_helper' ELSE 'solo' END, count(*),
         count(*) FILTER (WHERE early_48h), count(*) FILTER (WHERE activated),
         CASE WHEN max(created_at) < now() - interval '14 days' THEN count(*) FILTER (WHERE days_w2 >= 3) END,
         CASE WHEN max(created_at) < now() - interval '28 days' THEN count(*) FILTER (WHERE days_w4 >= 3) END,
         CASE WHEN max(created_at) < now() - interval '56 days' THEN count(*) FILTER (WHERE days_w8 >= 3) END
  FROM analytics_homes()
  WHERE cohort >= (date_trunc('week', now()) - make_interval(weeks => weeks))::date
  GROUP BY 1, 2 ORDER BY 1 DESC, 2
$f$`},
	// North Star (план §3): дома, живые на неделе, — двусторонние и соло отдельно.
	{"analytics_alive_weeks", `CREATE FUNCTION analytics_alive_weeks(weeks int DEFAULT 8)
RETURNS TABLE(week date, alive_homes bigint, with_helper bigint, solo bigint)
LANGUAGE sql STABLE AS $f$
  WITH w AS (
    SELECT generate_series(date_trunc('week', now()) - make_interval(weeks => weeks - 1), date_trunc('week', now()), interval '1 week')::date AS week
  ), alive AS (
    SELECT date_trunc('week', k.day)::date AS week, k.home_id
    FROM analytics_marks() k JOIN organizations o ON o.id = k.home_id JOIN users ow ON ow.id = o.owner_user_id AND NOT ow.is_internal
    WHERE k.day >= (date_trunc('week', now()) - make_interval(weeks => weeks))::date
    GROUP BY 1, 2 HAVING count(DISTINCT k.day) >= 3
  )
  SELECT w.week, count(a.home_id),
         count(a.home_id) FILTER (WHERE EXISTS (SELECT 1 FROM memberships m WHERE m.organization_id = a.home_id AND m.role = 'helper' AND m.status = 'active')),
         count(a.home_id) FILTER (WHERE NOT EXISTS (SELECT 1 FROM memberships m WHERE m.organization_id = a.home_id AND m.role = 'helper' AND m.status = 'active'))
  FROM w LEFT JOIN alive a ON a.week = w.week
  GROUP BY w.week ORDER BY w.week DESC
$f$`},
	// Дашборд 1 (план §8): «Реклама → регистрация → активация» по неделям и метке первого касания.
	// Заходы на лендинг — по той же метке из landing_viewed (без людей). Самоотчёт — analytics_heard_from().
	{"analytics_ads_weekly", `CREATE FUNCTION analytics_ads_weekly(weeks int DEFAULT 8)
RETURNS TABLE(week date, source text, campaign text, landing_views bigint, signups bigint, homes bigint, early_48h bigint, activated bigint)
LANGUAGE sql STABLE AS $f$
  WITH since AS (SELECT (date_trunc('week', now()) - make_interval(weeks => weeks))::date AS d),
  views AS (
    SELECT date_trunc('week', created_at)::date AS week, COALESCE(props::jsonb ->> 'source', '') AS source,
           COALESCE(props::jsonb ->> 'campaign', '') AS campaign, count(*) AS n
    FROM app_events WHERE name = 'landing_viewed' AND created_at >= (SELECT d FROM since) GROUP BY 1, 2, 3
  ), signups AS (
    SELECT date_trunc('week', created_at)::date AS week, first_touch_source::text AS source, first_touch_campaign::text AS campaign, count(*) AS n
    FROM users WHERE NOT is_internal AND created_at >= (SELECT d FROM since) GROUP BY 1, 2, 3
  ), homes AS (
    SELECT cohort AS week, COALESCE(first_touch_source, '') AS source, COALESCE(first_touch_campaign, '') AS campaign,
           count(*) AS n, count(*) FILTER (WHERE early_48h) AS early, count(*) FILTER (WHERE activated) AS act
    FROM analytics_homes() WHERE cohort >= (SELECT d FROM since) GROUP BY 1, 2, 3
  ), keys AS (
    SELECT week, source, campaign FROM views UNION SELECT week, source, campaign FROM signups UNION SELECT week, source, campaign FROM homes
  )
  SELECT k.week, NULLIF(k.source, ''), NULLIF(k.campaign, ''), COALESCE(v.n, 0), COALESCE(s.n, 0), COALESCE(h.n, 0), COALESCE(h.early, 0), COALESCE(h.act, 0)
  FROM keys k
  LEFT JOIN views v USING (week, source, campaign)
  LEFT JOIN signups s USING (week, source, campaign)
  LEFT JOIN homes h USING (week, source, campaign)
  ORDER BY 1 DESC, 5 DESC
$f$`},
	// Самоотчёт «Откуда вы о нас узнали?» по неделям (без людей; свои аккаунты помечены internal с 05.12.2026).
	{"analytics_heard_from", `CREATE FUNCTION analytics_heard_from(weeks int DEFAULT 8)
RETURNS TABLE(week date, answer text, answers bigint)
LANGUAGE sql STABLE AS $f$
  SELECT date_trunc('week', created_at)::date, props::jsonb ->> 'answer', count(*)
  FROM app_events
  WHERE name = 'heard_from' AND COALESCE((props::jsonb ->> 'internal')::boolean, false) = false
    AND created_at >= (date_trunc('week', now()) - make_interval(weeks => weeks))::date
  GROUP BY 1, 2 ORDER BY 1 DESC, 3 DESC
$f$`},
	// Двусторонняя воронка (план §3): приглашения по неделям — создано → открыто → принято, и как открыли.
	{"analytics_invites_weekly", `CREATE FUNCTION analytics_invites_weekly(weeks int DEFAULT 8)
RETURNS TABLE(week date, role text, created bigint, opened bigint, accepted bigint, opened_by_link bigint, opened_by_paste bigint, expired bigint, revoked bigint)
LANGUAGE sql STABLE AS $f$
  SELECT date_trunc('week', i.created_at)::date, i.role::text, count(*),
         count(*) FILTER (WHERE i.opened_via <> ''), count(*) FILTER (WHERE i.status = 'accepted'),
         count(*) FILTER (WHERE i.opened_via = 'link'), count(*) FILTER (WHERE i.opened_via = 'paste'),
         count(*) FILTER (WHERE i.status = 'expired' OR (i.status = 'pending' AND i.expires_at < now())),
         count(*) FILTER (WHERE i.status = 'revoked')
  FROM invites i JOIN organizations o ON o.id = i.organization_id JOIN users ow ON ow.id = o.owner_user_id AND NOT ow.is_internal
  WHERE i.created_at >= (date_trunc('week', now()) - make_interval(weeks => weeks))::date
  GROUP BY 1, 2 ORDER BY 1 DESC, 2
$f$`},
	// Использование функций (план §3): доля живых на неделе домов, где были рецепты, покупки, «Регулярное», MCP.
	{"analytics_features_weekly", `CREATE FUNCTION analytics_features_weekly(weeks int DEFAULT 8)
RETURNS TABLE(week date, alive_homes bigint, recipes bigint, shopping bigint, routines bigint, mcp bigint)
LANGUAGE sql STABLE AS $f$
  WITH alive AS (
    SELECT date_trunc('week', k.day)::date AS week, k.home_id, bool_or(k.source = 'mcp') AS mcp
    FROM analytics_marks() k JOIN organizations o ON o.id = k.home_id JOIN users ow ON ow.id = o.owner_user_id AND NOT ow.is_internal
    WHERE k.day >= (date_trunc('week', now()) - make_interval(weeks => weeks))::date
    GROUP BY 1, 2 HAVING count(DISTINCT k.day) >= 3
  )
  SELECT a.week, count(*),
         count(*) FILTER (WHERE EXISTS (SELECT 1 FROM schedule_tasks t JOIN daily_schedules d ON d.id = t.schedule_id
              WHERE t.organization_id = a.home_id AND t.recipe_id IS NOT NULL AND d.date >= a.week AND d.date < a.week + 7)),
         count(*) FILTER (WHERE EXISTS (SELECT 1 FROM shopping_list_items s WHERE s.organization_id = a.home_id
              AND s.created_at >= a.week AND s.created_at < a.week + 7)),
         count(*) FILTER (WHERE EXISTS (SELECT 1 FROM routines r WHERE r.organization_id = a.home_id)),
         count(*) FILTER (WHERE a.mcp)
  FROM alive a GROUP BY 1 ORDER BY 1 DESC
$f$`},
	// Ключевые действия по неделям (05.12.2026): счётчики сводки usage_summary и редкие события поштучно.
	// people/homes — сколько разных людей и домов, total — сколько раз. Свои аккаунты не считаем.
	{"analytics_actions_weekly", `CREATE FUNCTION analytics_actions_weekly(weeks int DEFAULT 8)
RETURNS TABLE(week date, action text, people bigint, homes bigint, total bigint)
LANGUAGE sql STABLE AS $f$
  SELECT date_trunc('week', e.created_at)::date, x.action, count(DISTINCT e.user_id), count(DISTINCT e.organization_id), sum(x.n)::bigint
  FROM app_events e
  CROSS JOIN LATERAL (
    SELECT j.key AS action, j.value::int AS n FROM jsonb_each_text(e.props::jsonb) j
      WHERE e.name = 'usage_summary' AND j.key IN ('recipe_opened', 'recipe_from_task', 'menu_opened', 'shopping_opened', 'items_added', 'early_check_tapped', 'items_from_recipe', 'recipe_photo_viewed', 'dept_changed', 'shopping_by_dept', 'parts_same_day', 'parts_kid', 'week_opened', 'kid_refused',
        'rated_in_day', 'rated_on_card', 'rated_in_evening', 'recipe_removed', 'recipe_restored', 'recipe_auto_removed', 'fix_opened', 'fix_saved',
        'stock_opened', 'pantry_opened', 'translated_auto', 'translate_failed', 'translate_unavailable', 'past_kept', 'past_cleared',
        'meal_opened_one', 'meal_opened_many', 'recipe_steps_seen', 'recipe_note_opened', 'meal_replace',
        'more_opened', 'more_edit_day', 'more_remove_day', 'more_edit_routine', 'more_edit_recipe', 'more_remove_recipe', 'rated_day_bottom', 'rated_yesterday', 'rated_past_day', 'rating_undone',
        'recipe_from_prep', 'prep_from_week', 'prep_fit_warned', 'recipes_no_ware')
    UNION ALL
    SELECT e.name, 1 WHERE e.name IN ('translate_used', 'translate_original', 'support_opened', 'language_changed', 'time_off_set',
      'recipes_imported', 'mcp_connected', 'push_opened', 'recipe_photo_added', 'stock_pack_added', 'stock_pack_closed',
      'stock_pack_to_meal', 'prep_cook_added', 'prep_cook_done', 'pantry_from_trip', 'pantry_item_changed', 'pantry_swap_warned',
      'week_plan_built', 'week_plan_approved', 'week_plan_action', 'evening_card_later', 'problem_reported',
      'recipe_storage_edited', 'prep_cook_changed', 'prep_day_changed', 'prep_fit_choice', 'prep_recount',
      'kitchen_ware_saved', 'kitchen_ware_ask', 'kitchen_ware_bought', 'recipe_needs_set', 'missing_ware_placed', 'slot_empty_ware', 'base_meal_done')
    UNION ALL
    -- Вызовы инструментов MCP (сводка раз в час): action = mcp_calls, total — сколько вызовов.
    SELECT 'mcp_calls', (e.props::jsonb ->> 'calls')::int WHERE e.name = 'mcp_summary'
  ) x
  WHERE e.created_at >= date_trunc('week', now()) - make_interval(weeks => weeks)
    AND coalesce(e.props::jsonb ->> 'internal', '') <> 'true'
  GROUP BY 1, 2 ORDER BY 1 DESC, 5 DESC
$f$`},
	// Неудачи по неделям (12.12.2026, ANL-33, ANL-34): что не получилось и почему. source — app (action_failed
	// приложения), server (5xx маршрута), mcp (отказ инструмента), qr (отказ входа по QR). Свои аккаунты не считаем.
	{"analytics_failures_weekly", `CREATE FUNCTION analytics_failures_weekly(weeks int DEFAULT 4)
RETURNS TABLE(week date, source text, action text, reason text, people bigint, homes bigint, total bigint)
LANGUAGE sql STABLE AS $f$
  SELECT date_trunc('week', e.created_at)::date, x.source, x.action, x.reason,
         count(DISTINCT e.user_id), count(DISTINCT e.organization_id), count(*)
  FROM app_events e
  CROSS JOIN LATERAL (SELECT e.props::jsonb AS p) j
  CROSS JOIN LATERAL (
    SELECT 'app' AS source, p ->> 'action' AS action, concat_ws(' ', p ->> 'status', p ->> 'code') AS reason
      WHERE e.name = 'action_failed'
    UNION ALL SELECT 'server', p ->> 'route', p ->> 'status' WHERE e.name = 'request_failed'
    UNION ALL SELECT 'mcp', p ->> 'tool', p ->> 'code' WHERE e.name = 'mcp_tool_failed'
    UNION ALL SELECT 'qr', p ->> 'stage', p ->> 'reason' WHERE e.name = 'qr_login_failed'
  ) x
  WHERE e.created_at >= date_trunc('week', now()) - make_interval(weeks => weeks)
    AND coalesce(e.props::jsonb ->> 'internal', '') <> 'true'
  GROUP BY 1, 2, 3, 4 ORDER BY 1 DESC, 7 DESC
$f$`},
}

// EnsureAnalyticsViews — пересоздать функции метрик. Порядок важен: следующие вызывают предыдущие.
func EnsureAnalyticsViews(db *gorm.DB) {
	err := db.Transaction(func(tx *gorm.DB) error {
		for i := len(analyticsFunctions) - 1; i >= 0; i-- {
			if err := tx.Exec("DROP FUNCTION IF EXISTS " + analyticsFunctions[i].name + " CASCADE").Error; err != nil {
				return err
			}
		}
		for _, f := range analyticsFunctions {
			if err := tx.Exec(f.sql).Error; err != nil {
				log.Printf("analytics: %s: %v", f.name, err)
				return err
			}
		}
		return nil
	})
	if err != nil {
		log.Printf("analytics: функции метрик не созданы: %v", err)
	}
}
