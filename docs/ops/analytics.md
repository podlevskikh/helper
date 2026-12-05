# Аналитика: что включается переменными

План — фронт, `docs/work/analytics/plan.md`; события — фронт, `docs/analytics/tracking-plan.md`.
Код — `internal/analytics` (PostHog, Meta), `internal/handlers/events.go` (белый список, общие свойства),
`internal/handlers/task_marks.go` (отметки и ночная сводка), `internal/database/analytics_views.go` (функции отчёта).

**Сейчас всё внешнее выключено.** Политика (05.12.2026) описывает свою статистику использования, но не PostHog и не
передачу регистрации в Meta. Включать — только после ответа юриста и дополнения политики на 10 языках (TODO фронта,
п. 19–20; черновик — фронт, `docs/work/analytics/policy-draft.md`).

Всегда работает (решение владелицы 05.12.2026, политика от 05.12.2026): `app_events` с `user_id`, `organization_id`,
`role` и данными устройства (`X-App-Device`, User-Agent), `task_marks`, ночная сводка, функции `analytics_*` для
недельного отчёта. Удаление аккаунта стирает события человека, удаление дома — события дома.

**Отказ от статистики — письмом в поддержку** (переключатель в приложении убран 05.12.2026, решение владелицы; так
написано и в политике). Человек пишет с адреса аккаунта — в Railway → Postgres → Query:
`UPDATE users SET analytics_off = true WHERE lower(email) = lower('<адрес из письма>');`. После этого его событий нет:
сервер их не пишет, приложение после следующего входа или запуска не копит и не шлёт.

Посмотреть свои события: `SELECT name, role, props FROM app_events WHERE user_id = <id> ORDER BY id DESC LIMIT 20;`
Ключевые действия по неделям: `SELECT * FROM analytics_actions_weekly(4);`

## PostHog (этап 3)

| Переменная (Railway → сервис → Variables) | Что |
|---|---|
| `POSTHOG_API_KEY` | ключ проекта (Project API key, `phc_…`). Задан — события уходят; нет — ничего |
| `POSTHOG_HOST` | по умолчанию `https://eu.i.posthog.com` (Франкфурт) |
| `POSTHOG_ID_SALT` | соль псевдонимов человека и дома (любая длинная строка, не менять после включения) |
| `POSTHOG_PERSONAL_API_KEY`, `POSTHOG_PROJECT_ID` | удаление человека и его событий при удалении аккаунта. Без них — строка в журнале, удалить вручную |

Что уходит: события из `serverEvents` и белого списка `eventFields`, общие свойства (`os`, `client`, `pwa`, `app_version`,
`lang`, `v`), псевдоним человека (`u_…`, HMAC номера аккаунта) и дома (`home_id`: `h_…`), роль. Не уходит: почта, имена,
названия, адреса страниц, IP (GeoIP выключен), свои аккаунты (`users.is_internal`). События — в фоне, после коммита;
при остановке (SIGTERM) сервер досылает хвост до 8 секунд.

Перед включением проверить: адрес удаления `POST /api/projects/<id>/persons/bulk_delete/` (`distinct_ids`, `delete_events`)
по текущей документации PostHog; что бесплатный тариф делает при превышении 1 млн событий без карты.
В PostHog: Settings → Project → IP data capture — выключить; Session replay — выключить; Autocapture не нужен (SDK на
устройстве нет).

## Meta Conversions API (этап 4)

| Переменная | Что |
|---|---|
| `META_PIXEL_ID` | ID пикселя (набора данных) в Events Manager |
| `META_CAPI_TOKEN` | токен Conversions API (Events Manager → Settings → Generate access token) |
| `META_TEST_EVENT_CODE` | на время проверки: события видны в Events Manager → Test events |

Уходит только `CompleteRegistration` и только если приложение прислало `ads_consent: true` вместе с меткой рекламы
(`POST /auth/attribution`, аккаунт младше суток, метка пишется впервые). Согласие даёт баннер на сайте — его ещё нет
(этап 4: текст баннера ждёт юриста), поэтому даже с переменными сейчас ничего не уйдёт. Отдаём: SHA-256 почты, `fbc`
из `fbclid`, адрес `/app/` без строки запроса, User-Agent. Свои аккаунты — никогда.

## Проверить после включения

- `analytics: PostHog включён` в журнале Railway при старте.
- PostHog → Activity: `signup_completed`, `home_day_summary` после 3:00 по времени домов.
- Удалить тестовый аккаунт → человек пропал в PostHog → Persons.
