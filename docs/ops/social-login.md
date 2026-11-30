# Вход через Apple, Google и код из письма

Выключено, пока нет переменных. Спецификация — `docs/work/social-login/PRD.md` во фронте.

| Переменная | Значение | Секрет |
|---|---|---|
| `AUTH_EMAIL_CODE` | `1` — коды из письма (нужна настроенная почта, `docs/ops/mail.md`) | нет |
| `GOOGLE_CLIENT_ID_IOS`, `GOOGLE_CLIENT_ID_WEB` | client id из Google Cloud | нет |
| `APPLE_BUNDLE_ID` | `app.helperday` — Apple на iPhone | нет |
| `APPLE_SERVICES_ID` | `app.helperday.web` — Apple на вебе | нет |
| `APPLE_SIGNIN_KEY_ID` | Key ID ключа Sign in with Apple | нет |
| `APPLE_SIGNIN_PRIVATE_KEY` | содержимое `.p8` (переносы строк — как есть или `\n`) | **да** — только Railway, в репозиторий не класть |

Без ключа Apple не включается: при удалении аккаунта мы обязаны отозвать доступ.

- Проверка: `curl -s https://www.helperday.app/auth/providers`.
- Выключить способ — убрать переменную. Кто остался без пароля, войдёт через «Забыли пароль?».
- Смена ключа Apple: сохранённые токены отзыва зашифрованы прежним ключом и больше не читаются; при следующем входе сохранятся новые. Неотозванное видно в Sentry: «доступ Apple не отозван».
- Очередь отзыва: `SELECT count(*), max(attempts) FROM apple_revocations;` — обычно пусто.
- В журнале: `social: токен отзыва Apple не получен` — не подходит ключ, Key ID или адрес возврата (вход при этом работает).
