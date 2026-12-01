-- Откат «разовых в выходной» (если пришлось вернуть прежний сервер). Прежний код новые колонки и таблицу не читает,
-- поэтому схему не трогаем: возвращаем только сегодняшние и будущие задачи. Одной транзакцией:
--   psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -1 -f scripts/oneoff-rollback.sql
-- Повторный накат: разметка «намеренно» второй раз сама не пройдёт (строка 2026-12-oneoff-rest-kept в schema_migrations) —
-- удалить эту строку, если за время отката ставили задачи на выходные.

-- 0. Копии того, что меняем: вернуть можно и после отката. Копии прошлого отката уже есть — скрипт остановится и ничего
--    не тронет: сначала сохранить или удалить их. После проверки копии удалить (в них названия задач и номера людей):
--      DROP TABLE rollback_task_day_decisions, rollback_rest_tasks;
CREATE TABLE rollback_task_day_decisions AS SELECT * FROM task_day_decisions;
CREATE TABLE rollback_rest_tasks AS
  SELECT id, assigned_to_user_id, rest_from_user_id FROM schedule_tasks WHERE rest_from_user_id IS NOT NULL;

-- 1. «Не делаем»: задача — снова в расписании, на своём помощнике (слепок лежит уже «на нём»).
--    Исчезнувшие рецепт, зона, категория — пусто; день удалён или id занят — задача остаётся в копии.
INSERT INTO schedule_tasks
SELECT (json_populate_record(t, json_build_object(
         'recipe_id', (SELECT r.id FROM recipes r WHERE r.id = t.recipe_id),
         'zone_id', (SELECT z.id FROM cleaning_zones z WHERE z.id = t.zone_id),
         'task_category_id', (SELECT c.id FROM task_categories c WHERE c.id = t.task_category_id)))).*
FROM task_day_decisions d,
     json_populate_recordset(NULL::schedule_tasks, CASE WHEN d.kept ~ '^[{]"' THEN (d.kept::json)->'schedule_tasks' END) t
WHERE d.action = 'skip' AND d.kept <> '' AND d.from_date >= current_date - 1
  AND t.id = d.task_id AND t.organization_id = d.organization_id
  AND EXISTS (SELECT 1 FROM daily_schedules s WHERE s.id = t.schedule_id AND s.organization_id = d.organization_id)
  AND NOT EXISTS (SELECT 1 FROM schedule_tasks x WHERE x.id = t.id);

-- 2. Перешедшие несделанные — назад помощникам, которые ещё в команде.
UPDATE schedule_tasks t SET assigned_to_user_id = t.rest_from_user_id, rest_from_user_id = NULL
FROM daily_schedules s
WHERE s.id = t.schedule_id AND s.date >= current_date - 1 AND t.rest_from_user_id IS NOT NULL AND NOT t.completed
  AND EXISTS (SELECT 1 FROM memberships m WHERE m.organization_id = t.organization_id AND m.user_id = t.rest_from_user_id AND m.status = 'active');

-- 3. Перенесённые остаются на новом дне (там они на помощнике). Решения прежнему серверу не нужны, копия — в п. 0.
DELETE FROM task_day_decisions;
