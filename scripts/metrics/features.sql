-- Чем пользуются в приложении (разбор «что лишнее», 12.12.2026). Только чтение, только сводки: ни имён, ни почты, ни
-- названий. Запуск — scripts/metrics/features.sh. Каждый раздел — отдельно: «свои» (основной админ дома is_internal)
-- и «другие» дома. Окно — 8 недель. Ошибка в одном разделе не останавливает остальные.

\echo '== A. Все события приложения за 8 недель: люди, дома, раз, когда последний раз =='
WITH h AS (SELECT o.id, ow.is_internal AS own FROM organizations o JOIN users ow ON ow.id = o.owner_user_id)
SELECT e.name,
       CASE WHEN coalesce(h.own, false) OR coalesce(e.props::jsonb ->> 'internal', '') = 'true' THEN 'свои' ELSE 'другие' END AS who,
       count(DISTINCT e.user_id) AS people, count(DISTINCT e.organization_id) AS homes, count(*) AS times,
       max(e.created_at)::date AS last_day
FROM app_events e LEFT JOIN h ON h.id = e.organization_id
WHERE e.created_at >= now() - interval '8 weeks'
GROUP BY 1, 2 ORDER BY 1, 2;

\echo '== B. Частые действия (сводка usage_summary) за 8 недель: сумма и сколько людей =='
WITH h AS (SELECT o.id, ow.is_internal AS own FROM organizations o JOIN users ow ON ow.id = o.owner_user_id)
SELECT j.key AS action,
       CASE WHEN coalesce(h.own, false) OR coalesce(e.props::jsonb ->> 'internal', '') = 'true' THEN 'свои' ELSE 'другие' END AS who,
       count(DISTINCT e.user_id) AS people, sum(j.value::int) AS total, max(e.created_at)::date AS last_day
FROM app_events e LEFT JOIN h ON h.id = e.organization_id
CROSS JOIN LATERAL jsonb_each_text(e.props::jsonb) j
WHERE e.name = 'usage_summary' AND j.key NOT IN ('days', 'internal') AND j.value ~ '^[0-9]+$'
  AND e.created_at >= now() - interval '8 weeks'
GROUP BY 1, 2 ORDER BY 1, 2;

\echo '== C. План недели: действия (week_plan_action) за 8 недель =='
WITH h AS (SELECT o.id, ow.is_internal AS own FROM organizations o JOIN users ow ON ow.id = o.owner_user_id)
SELECT e.props::jsonb ->> 'action' AS action,
       CASE WHEN coalesce(h.own, false) THEN 'свои' ELSE 'другие' END AS who,
       count(DISTINCT e.organization_id) AS homes, count(*) AS times, max(e.created_at)::date AS last_day
FROM app_events e LEFT JOIN h ON h.id = e.organization_id
WHERE e.name = 'week_plan_action' AND e.created_at >= now() - interval '8 weeks'
GROUP BY 1, 2 ORDER BY 1, 2;

\echo '== D. Что заведено в домах сейчас: сколько домов пользуется и сколько записей =='
WITH h AS (SELECT o.id, ow.is_internal AS own FROM organizations o JOIN users ow ON ow.id = o.owner_user_id),
f AS (
  SELECT 'рецепты: готовим сейчас' AS feature, organization_id AS org FROM recipes WHERE is_active
  UNION ALL SELECT 'рецепты: выключены', organization_id FROM recipes WHERE NOT is_active
  UNION ALL SELECT 'рецепты: с оценкой', organization_id FROM recipes WHERE rating > 0
  UNION ALL SELECT 'рецепты: с фото', organization_id FROM recipe_photos
  UNION ALL SELECT 'рецепты: комментарии', organization_id FROM recipe_comments
  UNION ALL SELECT 'рецепты: загрузки списком', organization_id FROM recipe_imports
  UNION ALL SELECT 'ритм дома: ' || kind || CASE WHEN for_kid THEN ' (малышу)' ELSE '' END, organization_id FROM routines WHERE active
  UNION ALL SELECT 'ритм дома: выключено', organization_id FROM routines WHERE NOT active
  UNION ALL SELECT 'продукты дома (pantry)', organization_id FROM pantry_items
  UNION ALL SELECT 'готовки «на несколько раз» / запас: ' || state, organization_id FROM batches
  UNION ALL SELECT 'замены блюда на день', organization_id FROM meal_swaps
  UNION ALL SELECT 'закреплённые блюда (MealPin)', organization_id FROM meal_pins
  UNION ALL SELECT '«не ела» у малыша', organization_id FROM kid_refusals
  UNION ALL SELECT 'план недели: ' || state, organization_id FROM week_plans
  UNION ALL SELECT 'покупки: строки', organization_id FROM shopping_list_items
  UNION ALL SELECT 'покупки: походы в магазин', organization_id FROM shopping_trips
  UNION ALL SELECT 'выходные / замены дня помощницы', organization_id FROM staff_day_overrides
  UNION ALL SELECT 'решения на день (не делать сегодня)', organization_id FROM task_day_decisions
  UNION ALL SELECT 'приглашения', organization_id FROM invites
  UNION ALL SELECT 'люди в доме: ' || role, organization_id FROM memberships
)
SELECT f.feature, CASE WHEN coalesce(h.own, false) THEN 'свои' ELSE 'другие' END AS who,
       count(DISTINCT f.org) AS homes, count(*) AS rows
FROM f LEFT JOIN h ON h.id = f.org
GROUP BY 1, 2 ORDER BY 1, 2;

\echo '== E. Правила кухни: у скольких домов включён автоплан =='
WITH h AS (SELECT o.id, ow.is_internal AS own FROM organizations o JOIN users ow ON ow.id = o.owner_user_id)
SELECT CASE WHEN coalesce(h.own, false) THEN 'свои' ELSE 'другие' END AS who,
       count(*) FILTER (WHERE (k.rules::jsonb ->> 'autoplan') = 'true') AS autoplan_on, count(*) AS homes_with_rules
FROM kitchen_rules k LEFT JOIN h ON h.id = k.organization_id
GROUP BY 1 ORDER BY 1;

\echo '== F. Дома всего и живые за 4 недели (отметки в 3+ днях за неделю хотя бы раз) =='
WITH h AS (SELECT o.id, ow.is_internal AS own FROM organizations o JOIN users ow ON ow.id = o.owner_user_id),
alive AS (SELECT DISTINCT k.home_id FROM analytics_marks() k WHERE k.day >= (now() - interval '4 weeks')::date
          GROUP BY k.home_id, date_trunc('week', k.day) HAVING count(DISTINCT k.day) >= 3)
SELECT CASE WHEN h.own THEN 'свои' ELSE 'другие' END AS who, count(*) AS homes,
       count(*) FILTER (WHERE h.id IN (SELECT home_id FROM alive)) AS alive_4w
FROM h GROUP BY 1 ORDER BY 1;
