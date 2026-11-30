# Бэкап базы прода и учебное восстановление

База — **Postgres 18 в Railway**. Своих копий у неё нет: вкладка **Backups** создаёт копии только на тарифе Pro (проверено 30.11.2026). Даже с Pro они не спасают от удаления проекта или аккаунта, поэтому нужен свой ночной дамп вне Railway.

Каждую ночь (01:30 UTC; GitHub часто запускает с опозданием на несколько часов) GitHub Actions (`.github/workflows/backup.yml`):
1. делает `pg_dump` под ролью **только для чтения** (у неё нет прав менять таблицы);
2. шифрует дамп ключом [age](https://age-encryption.org) — **публичным**; расшифровать может только тот, у кого закрытый ключ;
3. хранит файл 30 дней как артефакт прогона.

Репозиторий публичный, поэтому в GitHub лежит только зашифрованный файл и публичный ключ. Закрытый ключ в GitHub, Railway и репозиторий **не кладём никогда**.

**Пока секретов нет**, ночной прогон не падает и писем не шлёт: в нём предупреждение «Бэкап НЕ сделан», задача «Дамп базы» серая (пропущена). Зелёная галочка у такого прогона **не означает**, что бэкап есть. Красным прогон будет, если задан только один секрет, если запустить вручную без секретов или если с обоими секретами что-то сломалось. Если после настройки удалить **оба** секрета, ночные прогоны снова станут тихими.

## Настройка (один раз)

**Одним запуском:** `./scripts/backup-setup.sh` у себя в терминале. Нужен только адрес `DATABASE_PUBLIC_URL` (Railway → Postgres → Variables), он вводится скрыто. Скрипт создаёт ключ age, роль только для чтения, проверяет её и задаёт оба секрета GitHub. Нужны вход `gh` и право записи в репозиторий. Потом — «Проверка» ниже. Дальше те же шаги вручную.

### Татьяна: ключ шифрования (2 минуты)
```bash
brew install age
age-keygen -o ~/helper-backup-key.txt
```
Команда напечатает `Public key: age1…` — эту строку отдать мужу для секрета `BACKUP_AGE_RECIPIENT`.
Файл `~/helper-backup-key.txt` — закрытый ключ: сохранить в менеджер паролей (как заметку) и не пересылать.

### Тот, у кого доступ к Railway и репозиторию: роль и секреты (10 минут)

**1. Публичный адрес.** Railway → Postgres → **Settings → Networking**: если TCP Proxy нет — включить. GitHub ходит в базу снаружи, внутренний адрес `*.railway.internal` ему недоступен. Трафик через прокси Railway считает платным исходящим.

**2. Роль только для чтения.** Подключиться под тем же пользователем, что в `DATABASE_URL` сервиса `helper`: консоль запросов в Railway → Postgres, если она есть, или `psql` / любой клиент по адресу `DATABASE_PUBLIC_URL` из переменных сервиса Postgres. Пароль придумать длинный, из букв и цифр (`openssl rand -hex 24`): спецсимволы пришлось бы кодировать в адресе.
```sql
CREATE ROLE helper_backup LOGIN PASSWORD '<случайный пароль>';
ALTER ROLE helper_backup SET default_transaction_read_only = on;
DO $$ BEGIN EXECUTE format('GRANT CONNECT ON DATABASE %I TO helper_backup', current_database()); END $$;
GRANT USAGE ON SCHEMA public TO helper_backup;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO helper_backup;
GRANT SELECT ON ALL SEQUENCES IN SCHEMA public TO helper_backup;
-- новые таблицы (их создаёт сервер под пользователем из DATABASE_URL) — тоже читаемы:
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO helper_backup;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON SEQUENCES TO helper_backup;
```
`ALTER DEFAULT PRIVILEGES` действует только на объекты, которые создаст тот, кто выполнил команду, — отсюда требование про пользователя.

Там же два запроса, только на чтение:
```sql
SHOW server_version;
SELECT nspname FROM pg_namespace WHERE nspname NOT LIKE 'pg\_%' AND nspname <> 'information_schema';
```
Версия должна быть не новее 18 (иначе поднять версию образа в `backup.yml`). Схема должна быть одна — `public`: `pg_dump` читает все схемы и упадёт на той, к которой у роли нет доступа. Если схем больше — сначала разобраться, что в них.

**3. Секреты.** GitHub → `podlevskikh/helper` → **Settings → Secrets and variables → Actions → New repository secret** — задать оба за один раз:
- `PROD_DATABASE_URL_READONLY` — `postgresql://helper_backup:<пароль>@<хост TCP Proxy>:<порт>/<база>?sslmode=require`. Хост, порт и имя базы — из `DATABASE_PUBLIC_URL`, пользователя и пароль заменить на новую роль;
- `BACKUP_AGE_RECIPIENT` — строка `age1…`.

**4. Проверка.** **Actions → backup → Run workflow** (ветка `main`). Готово: задача «Дамп базы» зелёная (не серая) и у прогона есть артефакт `helper-<дата>.dump.age`.

## Учебное восстановление (раз в квартал, 10 минут)

Только на своём компьютере, в отдельную базу. Прод не трогаем. `pg_restore` и локальный Postgres — не старее 18, как `pg_dump` в `backup.yml`.
```bash
RUN=$(gh run list -R podlevskikh/helper -w backup -s success -L1 --json databaseId -q '.[0].databaseId')
gh run download $RUN -R podlevskikh/helper -D /tmp/helper-backup
age -d -i ~/helper-backup-key.txt /tmp/helper-backup/*/helper-*.dump.age > /tmp/helper.dump
createdb helper_restore_check
pg_restore --no-owner --no-privileges -d helper_restore_check /tmp/helper.dump
psql -d helper_restore_check -c "SELECT (SELECT count(*) FROM organizations) AS homes, (SELECT count(*) FROM users) AS users, (SELECT max(date) FROM daily_schedules) AS last_day"
```
Ожидание: числа как в приложении, `last_day` — не старше недели вперёд от даты бэкапа. Поднять на этой базе сервер и пройти смоук (`scripts/release-check.sh` с `PRODSIM_TEMPLATE=helper_restore_check`) — так заодно проверяется, что текущая версия стартует на свежих данных прода.
После: `dropdb helper_restore_check && rm -rf /tmp/helper.dump /tmp/helper-backup`. Строка в `docs/qa/runs.md` фронта: «учебное восстановление, бэкап от <даты>, ок».

## Восстановление прода (авария)

1. Если тариф Pro и в Railway → Postgres → **Backups** есть копия до сбоя — восстановить из неё (быстрее всего).
2. Иначе — из нашего дампа: расшифровать как выше, остановить сервис `helper` в Railway, затем `pg_restore --clean --if-exists --no-owner -d "<DATABASE_PUBLIC_URL владельца базы>" helper.dump`, запустить сервис и прогнать `smoke.py` на прод.
