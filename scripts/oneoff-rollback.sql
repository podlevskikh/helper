-- Откат «разовых в выходной» (если пришлось вернуть прежний сервер). Прежний код новые колонки и таблицу не читает,
-- поэтому схему не трогаем: возвращаем только задачи. Выполнять в одной транзакции, до или сразу после возврата сервера.
--   psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -1 -f scripts/oneoff-rollback.sql
-- 1. «Не делаем»: задача — снова в расписании, на своём помощнике (слепок лежит уже «на нём»). Занятый id — не трогаем.
INSERT INTO schedule_tasks
SELECT t.* FROM task_day_decisions d,
       json_populate_recordset(NULL::schedule_tasks, (d.kept::json)->'schedule_tasks') t
WHERE d.action = 'skip' AND d.kept <> '' AND t.id = d.task_id AND t.organization_id = d.organization_id
  AND EXISTS (SELECT 1 FROM daily_schedules s WHERE s.id = t.schedule_id AND s.organization_id = d.organization_id)
  AND NOT EXISTS (SELECT 1 FROM schedule_tasks x WHERE x.id = t.id)
  AND (t.task_category_id IS NULL OR EXISTS (SELECT 1 FROM task_categories c WHERE c.id = t.task_category_id));
-- 2. Перешедшие несделанные — назад помощникам, которые ещё в команде.
UPDATE schedule_tasks t SET assigned_to_user_id = t.rest_from_user_id, rest_from_user_id = NULL
WHERE t.rest_from_user_id IS NOT NULL AND NOT t.completed
  AND EXISTS (SELECT 1 FROM memberships m WHERE m.organization_id = t.organization_id AND m.user_id = t.rest_from_user_id AND m.status = 'active');
-- 3. Перенесённые остаются на новом дне (там они на помощнике). Решения больше не нужны.
DELETE FROM task_day_decisions;
