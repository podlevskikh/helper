-- Еженедельный отчёт по метрикам (план: фронт, docs/work/analytics/plan.md, разделы 3 и 8). Только чтение, только сводки:
-- ни имён, ни почты, ни названий. Запуск — scripts/metrics/weekly.sh. Свои аккаунты (users.is_internal) не считаются:
-- дом считается своим, если свой — его основной админ (owner).
-- Считают функции analytics_* (internal/database/analytics_views.go): их пересоздаёт сервер при старте.
-- Недели — ISO, с понедельника, по UTC; «дни» отметок — по часовому поясу дома.
-- Отметки: с выкатки 11 — журнал task_marks (кто нажал, откуда: app | web | mcp); раньше — приближение по задачам.

\echo '== 1. Реклама → регистрация → активация (дашборд 1): по неделям и метке первого касания =='
SELECT * FROM analytics_ads_weekly(8);

\echo '== 2. «Откуда вы о нас узнали?» (самоотчёт) по неделям =='
SELECT * FROM analytics_heard_from(8);

\echo '== 3. Когорты домов (дашборд 2): создан → ранний сигнал → активирован → жив на 2/4/8-й неделе =='
SELECT * FROM analytics_cohorts(12);

\echo '== 4. North Star: дома, живые на неделе (отметки в 3+ разных днях по времени дома) =='
SELECT * FROM analytics_alive_weeks(8);

\echo '== 5. Помощник: приглашения создано → открыто → принято, и как открыли (ссылка или вставка) =='
SELECT * FROM analytics_invites_weekly(8);

\echo '== 6. Использование функций среди живых домов =='
SELECT * FROM analytics_features_weekly(8);

\echo '== 6а. Ключевые действия: сколько людей, домов и раз (сводка usage_summary и редкие события) =='
SELECT * FROM analytics_actions_weekly(4);

\echo '== 7. Отток: помощники отключены или ушли сами (события helper_removed) =='
SELECT to_char(date_trunc('week', created_at), 'YYYY-MM-DD') AS week, props::jsonb ->> 'reason' AS reason, count(*) AS helpers
FROM app_events
WHERE name = 'helper_removed' AND COALESCE((props::jsonb ->> 'internal')::boolean, false) = false
  AND created_at >= date_trunc('week', now()) - interval '7 weeks'
GROUP BY 1, 2 ORDER BY 1 DESC, 2;

\echo '== 8. Отметки по источникам (журнал task_marks): приложение, сайт, ИИ-приложение =='
SELECT to_char(date_trunc('week', k.created_at), 'YYYY-MM-DD') AS week, k.source, k.role,
       count(*) FILTER (WHERE k.done) AS marks, count(*) FILTER (WHERE NOT k.done) AS unmarks,
       count(*) FILTER (WHERE k.done AND k.backdated) AS backdated
FROM task_marks k
JOIN organizations o ON o.id = k.organization_id
JOIN users ow ON ow.id = o.owner_user_id AND NOT ow.is_internal
WHERE k.created_at >= date_trunc('week', now()) - interval '7 weeks'
GROUP BY 1, 2, 3 ORDER BY 1 DESC, 4 DESC;

\echo '== 9. Перевод: где и каким способом, получилось ли (translate_used) =='
SELECT to_char(date_trunc('week', created_at), 'YYYY-MM-DD') AS week, props::jsonb ->> 'place' AS place,
       props::jsonb ->> 'method' AS method, count(*) FILTER (WHERE props::jsonb ->> 'result' = 'ok') AS ok,
       count(*) FILTER (WHERE props::jsonb ->> 'result' = 'fail') AS fail
FROM app_events
WHERE name = 'translate_used' AND COALESCE((props::jsonb ->> 'internal')::boolean, false) = false
  AND created_at >= date_trunc('week', now()) - interval '7 weeks'
GROUP BY 1, 2, 3 ORDER BY 1 DESC, 4 DESC;

\echo '== 10. Качество данных: ночные сводки с нулём отметок по всем домам (сбой после выкатки?) =='
SELECT to_char(created_at, 'YYYY-MM-DD') AS day, count(*) AS homes,
       sum((props::jsonb ->> 'marks')::int) AS marks
FROM app_events
WHERE name = 'home_day_summary' AND created_at >= now() - interval '14 days'
GROUP BY 1 ORDER BY 1 DESC;

\echo '== 11. Заходы на лендинг по неделям и метке (люди, без роботов) =='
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

\echo '== 12. Анкета /tool: начали, PDF, печать, ссылка, в приложение (tool_clicked) =='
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
