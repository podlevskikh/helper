# Журнал рецептов

Почему у приёма пищи сменилось блюдо и кто поменял рецепт — таблица `recipe_changes` (RT-69, с 05.12.2026).

## Что пишется

Пишут триггеры базы (`internal/recipelog`), поэтому в журнал попадает любое изменение, даже по пути, который ещё не подписан:

- `meal_recipes` — блюдо встало в задачу дня (`added`), ушло (`removed`) или сменилось на другое в одной транзакции (`replaced`).
  Есть день и название задачи, повторяющаяся задача и тип блюда.
- `recipes` — рецепт в библиотеке заведён (`recipe_created`), изменён (`recipe_edited`, в `fields` — что поменяли: name,
  short_name, description, ingredients, instructions, servings, kcal, dish_type, cooking_now) или удалён (`recipe_deleted`). У таких
  строк `task_id = 0`.

Кто — `actor_kind`: `user` (человек в приложении, `actor_user_id`), `mcp` (ИИ-приложение от имени человека), `system`.

Что запустило — `cause`: `routine_create`, `routine_edit`, `routine_pause`, `routine_delete`, `day_off`, `day_build`
(день собрали: открыли расписание, планировщик, пуши), `recipe_edit`, `recipe_delete`, `menu`, `cook_twice`, `task`, `regenerate`.

Что сделали — `reason`: `auto_pick` (подбор по кругу), `carry_over` (задачу пересобрали — встал тот же рецепт), `fill_empty`,
`rebuild` (задачу убрали, чтобы собрать заново), `handover` (приём пищи убрали — его блюдо перешло задаче, что встала вместо
него), `stash` / `unstash` (убрали на день и вернули), `swap`, `swap_undo`, `dish_added`, `dish_removed`, `dishes_set`,
`recipe_deleted`, `cook_twice`, `cook_twice_cancelled`, `task_deleted`, `recipe_added`, `recipe_edited`, `import_undone`.

**`unknown` в `cause` или `reason` — путь, который меняет блюда без подписи.** Найти его и подписать (`recipelog.Tag`
в транзакции изменения). Тест `TestRecipeChangesLog` следит, чтобы в пройденных путях таких строк не было.

Хранится год (`handlers.RunRetention`), с домом удаляется весь; удалили аккаунт — `actor_user_id` обнуляется.

## Где смотреть

- **В приложении:** пока нет (экран «История» — после макета).
- **API** (владелица и админы дома, право `manage_routines`):
  `GET /admin/api/recipe-changes?from=YYYY-MM-DD&to=YYYY-MM-DD&date=YYYY-MM-DD&task_id=&recipe_id=&format=csv`.
  `from`/`to` — когда меняли (по умолчанию последние 7 дней), `date` — день задачи, `recipe_id` — был или стал этим рецептом.
  `format=csv` — файл для таблицы.
- **База** (Railway → Postgres → Query; только чтение, имена людей не выводим):

```sql
-- Что было с обедами дома в день 2026-12-05
SELECT created_at, task_title, action, old_name, new_name, actor_kind, actor_user_id, cause, reason
FROM recipe_changes
WHERE organization_id = :org AND task_date = '2026-12-05'
ORDER BY id;

-- Смены блюд, которые сделал не человек, за неделю (подбор новых дней не в счёт)
SELECT task_date, task_title, action, old_name, new_name, cause, reason, created_at
FROM recipe_changes
WHERE organization_id = :org AND created_at > now() - interval '7 days'
  AND actor_kind = 'system' AND action IN ('removed', 'replaced')
ORDER BY id DESC;

-- Неподписанные пути по всем домам (должно быть пусто)
SELECT cause, reason, action, count(*) FROM recipe_changes
WHERE created_at > now() - interval '7 days' AND (cause = 'unknown' OR reason = 'unknown')
GROUP BY 1, 2, 3;
```

## Правило «рецепт сам не меняется» (RT-68)

Правка, пауза и удаление повторяющейся задачи по-прежнему убирают её невыполненные дни с сегодняшнего и ставят заново,
но рецепты не выбираются заново: задача, вставшая на место убранной, берёт те же (`carry_over`, по журналу за последние
сутки). Если обед разделили на «в будни» и «в выходные» и новую задачу завели раньше, чем поправили старую, сегодняшнее
блюдо убранного обеда переходит к новому (`handover`). Пустое блюдо сегодняшнего дня, которое опустело не само (удалили
рецепт, убрали блюдо), наугад не заполняется — ждёт человека. Код — `internal/routines/keep.go`.
