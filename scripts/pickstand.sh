#!/usr/bin/env bash
# Стенд сравнения подборов (cmd/pickstand): один и тот же набор снимков недель через подбор BASE и через текущий код.
#   scripts/pickstand.sh <папка со снимками> [BASE=main]
# Снимки: DATABASE_URL=… go run ./cmd/pickstand snap -from <понедельник> -weeks N -out <папка> (только чтение базы).
# BASE должна уже содержать cmd/pickstand. Печатает таблицу «было / стало / разница» по сумме недель.
set -euo pipefail
cd "$(dirname "$0")/.."
SNAPS="${1:?папка со снимками}"
BASE="${2:-main}"
WORK="$(mktemp -d)"
trap 'git worktree remove --force "$WORK/base" >/dev/null 2>&1 || true; rm -rf "$WORK"' EXIT
git worktree add --detach "$WORK/base" "$BASE" >/dev/null 2>&1
(cd "$WORK/base" && go build -o "$WORK/old" ./cmd/pickstand)
go build -o "$WORK/new" ./cmd/pickstand
"$WORK/old" run -in "$SNAPS" -json "$WORK/old.json" >/dev/null
"$WORK/new" run -in "$SNAPS" -json "$WORK/new.json" >/dev/null
"$WORK/new" diff "$WORK/old.json" "$WORK/new.json"
