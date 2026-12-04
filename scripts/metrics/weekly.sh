#!/usr/bin/env bash
# Еженедельный отчёт по метрикам (scripts/metrics/weekly.sql): только чтение, только сводки, без личных данных.
# Запуск (делает владелица, адрес базы агенту не показывать):
#   METRICS_DATABASE_URL='postgresql://…' ./scripts/metrics/weekly.sh > weekly-$(date +%F).txt
# Адрес — Railway → Postgres → Variables → DATABASE_PUBLIC_URL. Сеанс открывается только на чтение.
set -euo pipefail
cd "$(dirname "$0")"
: "${METRICS_DATABASE_URL:?задайте METRICS_DATABASE_URL (см. начало файла)}"
echo "Отчёт по метрикам Helper's Day, $(date -u +'%Y-%m-%d %H:%M UTC')"
PGOPTIONS='-c default_transaction_read_only=on -c statement_timeout=60s' \
  psql -X -q -v ON_ERROR_STOP=1 -P pager=off -d "$METRICS_DATABASE_URL" -f weekly.sql
