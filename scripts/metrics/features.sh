#!/usr/bin/env bash
# Чем пользуются в приложении (scripts/metrics/features.sql): только чтение, только сводки, без личных данных.
# Запуск (делает владелица, адрес базы агенту не показывать):
#   METRICS_DATABASE_URL='postgresql://…' ./scripts/metrics/features.sh > features-$(date +%F).txt
# Адрес — Railway → Postgres → Variables → DATABASE_PUBLIC_URL. Сеанс открывается только на чтение.
set -euo pipefail
cd "$(dirname "$0")"
: "${METRICS_DATABASE_URL:?задайте METRICS_DATABASE_URL (см. начало файла)}"
echo "Чем пользуются в Helper's Day, $(date -u +'%Y-%m-%d %H:%M UTC')"
PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=60s' \
  psql -X -q -P pager=off -d "$METRICS_DATABASE_URL" -f features.sql 2>&1
