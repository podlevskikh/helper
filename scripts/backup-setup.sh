#!/bin/bash
# Настройка ночного бэкапа одним запуском: ключ age, роль только для чтения в базе прода, два секрета GitHub.
# Запускает человек у себя в терминале. Нужен один адрес: Railway → Postgres → Variables → DATABASE_PUBLIC_URL.
# Адрес вводится скрыто; ни он, ни пароль роли, ни закрытый ключ не печатаются и не сохраняются в репозитории.
# Данные и таблицы прода не меняются. Повторный запуск безопасен: меняет пароль роли и секреты.
set -euo pipefail
REPO="${BACKUP_REPO:-podlevskikh/helper}"
KEY="${BACKUP_KEY:-$HOME/helper-backup-key.txt}"
ROLE="${BACKUP_ROLE:-helper_backup}"
export PGSSLMODE="${PGSSLMODE:-require}" PGCONNECT_TIMEOUT=15
umask 077

die() { echo "✗ $*" >&2; exit 1; }
command -v psql >/dev/null || die "нет psql"
command -v gh >/dev/null && gh auth status >/dev/null 2>&1 || die "gh не вошёл: выполни gh auth login"
command -v age-keygen >/dev/null || { echo "Ставлю age…"; brew install -q age; }

echo "Railway → Postgres → Variables → DATABASE_PUBLIC_URL: скопируй значение и вставь сюда (на экране не появится)."
read -rs -p "Адрес базы: " URL; echo
# Разбираем адрес в переменные окружения: в аргументах команд (ps) пароля нет.
parsed="$(URL="$URL" python3 -I -c '
import os, shlex
from urllib.parse import urlsplit, unquote
try:
    u = urlsplit(os.environ["URL"].strip()); port = u.port or 5432
except ValueError:
    raise SystemExit(1)
if u.scheme not in ("postgres", "postgresql") or not (u.hostname and u.username and u.password and u.path.strip("/")):
    raise SystemExit(1)
v = dict(PGHOST=u.hostname, PGPORT=str(port), PGUSER=unquote(u.username), PGPASSWORD=unquote(u.password), PGDATABASE=unquote(u.path.strip("/")))
for k, x in v.items(): print(f"export {k}={shlex.quote(x)}")
')" || die "это не похоже на адрес базы (postgresql://…). Ничего не изменено."
unset URL; eval "$parsed"; unset parsed
case "$PGHOST" in *.railway.internal) die "это внутренний адрес; нужен DATABASE_PUBLIC_URL. Ничего не изменено." ;; esac

q() { psql -XqAt -v ON_ERROR_STOP=1 "$@" 2>&1; }
major="$(q -c 'SHOW server_version_num')" || die "не подключиться к базе. Ничего не изменено."
[ "$((major / 10000))" -le 18 ] || die "база новее 18: сначала поднять образ в backup.yml. Ничего не изменено."
extra="$(q -c "SELECT string_agg(nspname, ', ') FROM pg_namespace WHERE nspname NOT LIKE 'pg\\_%' AND nspname NOT IN ('information_schema','public')")"
[ -z "$extra" ] || die "кроме public есть схемы: $extra — покажи это агенту. Ничего не изменено."

if [ -s "$KEY" ]; then echo "Ключ уже есть: $KEY"; else age-keygen -o "$KEY" 2>/dev/null; echo "Создан ключ: $KEY"; fi
RECIPIENT="$(age-keygen -y "$KEY")"
PASS="$(openssl rand -hex 24)"
psql -XqAt -v ON_ERROR_STOP=1 >/dev/null <<SQL || die "роль не создана. Изменения отменены."
BEGIN;
SELECT set_config('log_statement', 'none', true) WHERE current_setting('is_superuser') = 'on';
DO \$\$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '$ROLE') THEN CREATE ROLE $ROLE; END IF;
END \$\$;
ALTER ROLE $ROLE WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE CONNECTION LIMIT 3 PASSWORD '$PASS';
ALTER ROLE $ROLE SET default_transaction_read_only = on;
DO \$\$ BEGIN EXECUTE format('GRANT CONNECT ON DATABASE %I TO $ROLE', current_database()); END \$\$;
GRANT USAGE ON SCHEMA public TO $ROLE;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO $ROLE;
GRANT SELECT ON ALL SEQUENCES IN SCHEMA public TO $ROLE;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO $ROLE;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON SEQUENCES TO $ROLE;
COMMIT;
SQL
export PGUSER="$ROLE" PGPASSWORD="$PASS"
q -c 'SELECT 1' >/dev/null || die "роль создана, но войти под ней не вышло"
missing="$(q -c "SELECT count(*) FROM pg_tables WHERE schemaname='public' AND NOT has_table_privilege(schemaname||'.'||quote_ident(tablename),'SELECT')")"
[ "$missing" = 0 ] || die "роль не видит таблиц: $missing. Покажи это агенту."
if q -c 'CREATE TABLE helper_backup_probe (id int)' >/dev/null; then die "роль может менять базу, так быть не должно"; fi
echo "✓ Роль $ROLE: читает все таблицы, менять не может"

printf 'postgresql://%s:%s@%s:%s/%s?sslmode=%s' "$ROLE" "$PASS" "$PGHOST" "$PGPORT" "$PGDATABASE" "$PGSSLMODE" \
  | gh secret set PROD_DATABASE_URL_READONLY -R "$REPO" >/dev/null || die "GitHub не принял секрет (нужны права владельца репозитория)"
printf '%s' "$RECIPIENT" | gh secret set BACKUP_AGE_RECIPIENT -R "$REPO" >/dev/null || die "GitHub не принял второй секрет"
unset PASS PGPASSWORD
echo "✓ Секреты GitHub заданы"
echo
echo "Осталось: сохрани файл $KEY в менеджер паролей (без него бэкап не открыть) и никому не пересылай."
