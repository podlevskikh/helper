-- Еженедельный отчёт по метрикам (план: фронт, docs/work/analytics/plan.md, раздел 3). Только чтение, только сводки:
-- ни имён, ни почты, ни названий. Запуск — scripts/metrics/weekly.sh. Свои аккаунты (users.is_internal) не считаются:
-- дом считается своим, если свой — его основной админ (owner).
-- Недели — ISO, с понедельника, по UTC; «дни» отметок — по часовому поясу дома.
-- Приближения этапа 1: «отметка помощника» = выполненная задача, назначенная участнику с ролью helper
-- (кто именно нажал, сервер пока не хранит — этап 2); MCP-отметки от отметок в приложении пока не отличить.

\echo '== 1. Регистрации по неделям и метке рекламы (первое касание) =='
SELECT to_char(date_trunc('week', u.created_at), 'YYYY-MM-DD') AS week,
       COALESCE(NULLIF(u.first_touch_source, ''), '(нет метки)') AS source,
       NULLIF(u.first_touch_campaign, '') AS campaign,
       count(*) AS signups,
       count(*) FILTER (WHERE EXISTS (SELECT 1 FROM organizations o WHERE o.owner_user_id = u.id)) AS owners
FROM users u
WHERE NOT u.is_internal AND u.created_at >= date_trunc('week', now()) - interval '7 weeks'
GROUP BY 1, 2, 3
ORDER BY 1 DESC, signups DESC;

\echo '== 2. Заходы на лендинг по неделям и метке (люди, без роботов) =='
SELECT to_char(date_trunc('week', e.created_at), 'YYYY-MM-DD') AS week,
       COALESCE(e.props::jsonb ->> 'source', '(нет метки)') AS source,
       e.props::jsonb ->> 'campaign' AS campaign,
       count(*) FILTER (WHERE e.props::jsonb ->> 'page' = 'home') AS home_views,
       count(*) FILTER (WHERE e.props::jsonb ->> 'page' = 'guide') AS guide_views,
       count(*) FILTER (WHERE e.props::jsonb ->> 'page' = 'tool') AS tool_views
FROM app_events e
WHERE e.name = 'landing_viewed' AND e.created_at >= date_trunc('week', now()) - interval '7 weeks'
GROUP BY 1, 2, 3
ORDER BY 1 DESC, home_views DESC;

\echo '== 2b. Анкета /tool: начали, PDF, печать, ссылка, в приложение (tool_clicked) =='
SELECT to_char(date_trunc('week', created_at), 'YYYY-MM-DD') AS week,
       props::jsonb ->> 'lang' AS lang,
       count(*) FILTER (WHERE props::jsonb ->> 'event' = 'start') AS started,
       count(*) FILTER (WHERE props::jsonb ->> 'event' = 'pdf') AS pdf,
       count(*) FILTER (WHERE props::jsonb ->> 'event' = 'print') AS printed,
       count(*) FILTER (WHERE props::jsonb ->> 'event' = 'send') AS sent,
       count(*) FILTER (WHERE props::jsonb ->> 'event' IN ('plan', 'app')) AS to_app
FROM app_events
WHERE name = 'tool_clicked' AND created_at >= date_trunc('week', now()) - interval '7 weeks'
GROUP BY 1, 2
ORDER BY 1 DESC, started DESC;

\echo '== 3. «Откуда вы о нас узнали?» по неделям =='
SELECT to_char(date_trunc('week', created_at), 'YYYY-MM-DD') AS week,
       props::jsonb ->> 'answer' AS answer,
       count(*) AS answers
FROM app_events
WHERE name = 'heard_from' AND created_at >= date_trunc('week', now()) - interval '7 weeks'
GROUP BY 1, 2
ORDER BY 1 DESC, answers DESC;

\echo '== 4. Когорты домов: создан → ранний сигнал → активирован → жив на 2/4/8-й неделе =='
WITH homes AS (
  SELECT o.id, o.created_at, COALESCE(NULLIF(o.timezone, ''), 'UTC') AS tz,
         EXISTS (SELECT 1 FROM memberships m WHERE m.organization_id = o.id AND m.role = 'helper'
                 AND m.status = 'active' AND m.created_at < o.created_at + interval '7 days') AS with_helper
  FROM organizations o
  JOIN users ow ON ow.id = o.owner_user_id
  WHERE NOT ow.is_internal AND o.created_at >= date_trunc('week', now()) - interval '11 weeks'
),
marks AS (  -- день отметки по времени дома и была ли она по задаче помощника
  SELECT h.id AS home, (t.completed_at AT TIME ZONE h.tz)::date AS day,
         (t.completed_at - h.created_at) AS since,
         EXISTS (SELECT 1 FROM memberships m WHERE m.organization_id = h.id AND m.user_id = t.assigned_to_user_id
                 AND m.role = 'helper') AS by_helper
  FROM homes h JOIN schedule_tasks t ON t.organization_id = h.id
  WHERE t.completed AND t.completed_at IS NOT NULL
),
per_home AS (
  SELECT h.id, h.created_at, h.with_helper,
         EXISTS (SELECT 1 FROM onboarding_plans p WHERE p.organization_id = h.id AND p.first_done_at IS NOT NULL
                 AND p.first_done_at <= p.created_at + interval '48 hours') AS early,
         (SELECT count(DISTINCT day) FROM marks k WHERE k.home = h.id AND k.since < interval '7 days' AND k.by_helper) AS helper_days_w1,
         (SELECT count(DISTINCT day) FROM marks k WHERE k.home = h.id AND k.since < interval '7 days') AS days_w1,
         (SELECT count(DISTINCT day) FROM marks k WHERE k.home = h.id AND k.since >= interval '7 days' AND k.since < interval '14 days') AS days_w2,
         (SELECT count(DISTINCT day) FROM marks k WHERE k.home = h.id AND k.since >= interval '21 days' AND k.since < interval '28 days') AS days_w4,
         (SELECT count(DISTINCT day) FROM marks k WHERE k.home = h.id AND k.since >= interval '49 days' AND k.since < interval '56 days') AS days_w8
  FROM homes h
)
SELECT to_char(date_trunc('week', created_at), 'YYYY-MM-DD') AS cohort,
       CASE WHEN with_helper THEN 'с помощником' ELSE 'соло' END AS kind,
       count(*) AS homes,
       count(*) FILTER (WHERE early) AS early_48h,
       count(*) FILTER (WHERE CASE WHEN with_helper THEN helper_days_w1 >= 2 ELSE days_w1 >= 3 END) AS activated,
       CASE WHEN max(created_at) < now() - interval '14 days' THEN count(*) FILTER (WHERE days_w2 >= 3)::text ELSE '…' END AS alive_w2,
       CASE WHEN max(created_at) < now() - interval '28 days' THEN count(*) FILTER (WHERE days_w4 >= 3)::text ELSE '…' END AS alive_w4,
       CASE WHEN max(created_at) < now() - interval '56 days' THEN count(*) FILTER (WHERE days_w8 >= 3)::text ELSE '…' END AS alive_w8
FROM per_home
GROUP BY 1, 2
ORDER BY 1 DESC, 2;

\echo '== 5. North Star: дома, живые на неделе (отметки в 3+ разных днях по времени дома) =='
WITH weeks AS (
  SELECT generate_series(date_trunc('week', now()) - interval '7 weeks', date_trunc('week', now()), interval '1 week') AS week
),
marks AS (
  SELECT o.id AS home, date_trunc('week', t.completed_at) AS week,
         (t.completed_at AT TIME ZONE COALESCE(NULLIF(o.timezone, ''), 'UTC'))::date AS day
  FROM organizations o
  JOIN users ow ON ow.id = o.owner_user_id AND NOT ow.is_internal
  JOIN schedule_tasks t ON t.organization_id = o.id
  WHERE t.completed AND t.completed_at >= date_trunc('week', now()) - interval '7 weeks'
),
alive AS (
  SELECT week, home FROM marks GROUP BY week, home HAVING count(DISTINCT day) >= 3
)
SELECT to_char(w.week, 'YYYY-MM-DD') AS week,
       count(a.home) AS alive_homes,
       count(a.home) FILTER (WHERE EXISTS (SELECT 1 FROM memberships m WHERE m.organization_id = a.home
                                           AND m.role = 'helper' AND m.status = 'active')) AS with_helper,
       count(a.home) FILTER (WHERE NOT EXISTS (SELECT 1 FROM memberships m WHERE m.organization_id = a.home
                                               AND m.role = 'helper' AND m.status = 'active')) AS solo
FROM weeks w LEFT JOIN alive a ON a.week = w.week
GROUP BY w.week
ORDER BY w.week DESC;

\echo '== 6. Приглашения по неделям: создано → принято =='
SELECT to_char(date_trunc('week', i.created_at), 'YYYY-MM-DD') AS week,
       i.role,
       count(*) AS created,
       count(*) FILTER (WHERE i.status = 'accepted') AS accepted,
       count(*) FILTER (WHERE i.status = 'expired' OR (i.status = 'pending' AND i.expires_at < now())) AS expired,
       count(*) FILTER (WHERE i.status = 'revoked') AS revoked
FROM invites i
JOIN organizations o ON o.id = i.organization_id
JOIN users ow ON ow.id = o.owner_user_id AND NOT ow.is_internal
WHERE i.created_at >= date_trunc('week', now()) - interval '7 weeks'
GROUP BY 1, 2
ORDER BY 1 DESC, 2;

\echo '== 7. Отток: помощники отключены по неделям =='
SELECT to_char(date_trunc('week', m.updated_at), 'YYYY-MM-DD') AS week, count(*) AS helpers_disabled
FROM memberships m
JOIN organizations o ON o.id = m.organization_id
JOIN users ow ON ow.id = o.owner_user_id AND NOT ow.is_internal
WHERE m.role = 'helper' AND m.status = 'disabled' AND m.updated_at >= date_trunc('week', now()) - interval '7 weeks'
GROUP BY 1
ORDER BY 1 DESC;
