# Бэкенд Helper Day — правила для агентов

**Пуш в `origin main` = выкатка на прод** (Railway собирает `Dockerfile`, примерно 1,5 минуты). Поэтому:

- **Пуш в `main` — только после ока владелицы на содержание релиза** (решение 03.12.2026): показать, что входит, что не входит и что проверено, и дождаться её «ок». Ок на прошлый релиз не переносится. Ночью — ок даётся заранее, но содержание смотрим вместе до её ухода. Срочная поломка — одна строка «катим <что> — ок?». Подробно — `AGENTS.md` фронта, «Релиз — только после ока владелицы».
- Перед пушем в `main`: `./scripts/release-check.sh` — одна команда:
  - `check.sh`: сборка, vet, все тесты на временной базе;
  - копия прод-подобной базы;
  - сервер;
  - полный смоук.

  Хук Claude (`.claude/settings.json`) запускает её сам и блокирует пуш, если она не прошла.
- GitHub Actions: `ci` (то же в UTC и UTC+14) на каждый пуш, `post-deploy` (смоук прода после выкатки), `monitor` (`/healthz` раз в 15 минут), `backup` (ночной зашифрованный дамп). Провал → issue `prod-smoke` / `prod-down`.
- Если `main` защищена (docs/ops/github-setup.md): сначала `git push origin HEAD:refs/heads/ci/<sha>`, дождаться зелёного `ci` (`gh run watch … --exit-status`), потом `git push origin HEAD:main`.
- После пуша: `python3 scripts/smoke.py https://www.helperday.app --expect-sha $(git rev-parse HEAD) --quiet` и то же для старого адреса `https://helper-production-12b0.up.railway.app`.
- Пароли на проде не вводим — ни в браузере, ни через API.
- Миграции данных — только в `internal/database/migrations.go`: новый шаг с id, выполняется один раз в транзакции.
  Колонки и таблицы не удаляем в том же релизе, где перестаём использовать (expand/contract).
- Изменения в `internal/auth`, `internal/middleware`, `internal/handlers/{auth,invites,password_reset,profile}.go`, правах в `router.go` и миграциях данных → перед пушем **независимая проверка безопасности** (отдельный агент или `/security-review` по диффу, не автор изменений); найденное — исправить или записать, почему оставлено.
- Новый маршрут → строка в матрице прав `internal/server/rbac_test.go` (тест падает без неё).
- Вход через Apple, Google и код — `docs/ops/social-login.md`.
- Почта — `docs/ops/mail.md` (переменные Railway; запасной путь — `scripts/seal-mail.sh`).
- Ошибки 5xx и паники — в Sentry, если задан `SENTRY_DSN` (`internal/observability`; без личных данных). Секреты без доступа к Railway — `scripts/seal-*.sh` → `secrets.sealed.json`.
- Расходы (Railway, бакет фото, база) выше порога — тревога в Telegram и на почту раз в час (`internal/costwatch`, `docs/ops/alerts.md`).
- Что настраивают люди (защита ветки, секреты, бэкап, UptimeRobot, Sentry) — `docs/ops/`.
- Веб-версию раздаёт этот сервер из `webapp/` (собирается во фронте `scripts/build-for-backend.sh`).

- Копия репозитория для задачи — только `.claude/worktrees/<задача>` внутри этой папки, не `../helper-backend-<задача>` в «Документах». Влито — `git worktree remove`, серверы проверки остановить.

## Скилы проекта (`.claude/skills/`, обновлять: `npx skills update -p`)

- Задача в одном домене → только его пакет в `internal/<домен>/` и его вызовы; не читать все `handlers/`.
- Баг, «сломалось», «тормозит» → `diagnosing-bugs`; новая логика или фикс с тестом → `tdd` + `golang-testing`.
- Ошибки и логи → `golang-error-handling`; запросы, транзакции, индексы → `golang-database` + `supabase-postgres-best-practices`;
  nil, гонки, срезы → `golang-safety`; вход, права, ввод извне → `golang-security`; переезд кода → `golang-refactoring`.
- Перед коммитом порции → `/code-review` (баги) и `standards-review` (правила репо + запахи кода + соответствие задаче).
- Раз в 2–3 недели или когда пакет «расползся» → `improve-codebase-architecture`, дизайн модулей → `codebase-design`.
- Обсудить план с владелицей → `/grill-with-docs`; длинная сессия → `/handoff` и новая сессия.

Регламент, реестр кейсов и журнал — во фронте: `docs/qa/release.md`, `docs/qa/test-cases.md`, `docs/qa/runs.md`.
Коммиты — **на английском** (решение владелицы 07.12.2026), `feat/fix/refactor(scope): …`.
