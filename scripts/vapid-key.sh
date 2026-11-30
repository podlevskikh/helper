#!/usr/bin/env bash
# Ключ для уведомлений в браузере (web push): создаёт новый и кладёт в буфер обмена, на экран не печатает.
# Вставить в Railway → сервис → Variables → WEB_PUSH_VAPID_PRIVATE_KEY. Подробности — docs/ops/web-push.md.
set -euo pipefail
KEY="$(openssl ecparam -name prime256v1 -genkey -noout -outform DER | tail -c +8 | head -c 32 | openssl base64 -A | tr '+/' '-_' | tr -d '=')"
[ "${#KEY}" -eq 43 ] || { echo "✗ openssl ответил не так, как ждали — ключ не создан" >&2; exit 1; }
if command -v pbcopy >/dev/null; then
  printf '%s' "$KEY" | pbcopy
  echo "Ключ в буфере обмена. Вставьте его в Railway: WEB_PUSH_VAPID_PRIVATE_KEY"
else
  printf '%s\n' "$KEY"
fi
