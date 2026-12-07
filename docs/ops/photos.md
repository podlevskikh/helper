# Фото рецептов (бакет)

Выключено, пока нет бакета. Спецификация — `docs/work/recipe-photos/PRD.md` во фронте, код — `internal/photostore`,
`internal/handlers/recipe_photos.go`, уборка — `internal/handlers/recipe_photos_sweep.go`.

Как устроено: телефон или браузер кладёт уменьшенное фото (JPEG ≈ 250 КБ) и миниатюру прямо в закрытый бакет по
временным ссылкам на запись (10 минут, подписаны тип `image/jpeg` и точный размер); сервер проверяет файлы и пишет
строку `recipe_photos`. Показываем по временным ссылкам на чтение (1 час). Публичных ссылок нет. Байты фото через
сервер не идут.

| Переменная | Значение | Секрет |
|---|---|---|
| `PHOTOS_BUCKET` | имя бакета для S3 API (у Railway — `BUCKET`, не `RAILWAY_BUCKET_NAME`) | нет |
| `PHOTOS_ENDPOINT` | `https://t3.storageapi.dev` (у Railway — `ENDPOINT`) | нет |
| `PHOTOS_REGION` | `auto` (по умолчанию; у Railway — `REGION`) | нет |
| `PHOTOS_ACCESS_KEY_ID` | ключ (у Railway — `ACCESS_KEY_ID`) | **да** |
| `PHOTOS_SECRET_ACCESS_KEY` | секрет (у Railway — `SECRET_ACCESS_KEY`) | **да** |
| `PHOTOS_PATH_STYLE` | `1` — адрес `endpoint/bucket/key`; пусто — `bucket.endpoint/key` (так у новых бакетов Railway, см. вкладку Credentials бакета) | нет |
| `PHOTOS_CORS_ORIGINS` | откуда веб-версия кладёт фото, через запятую; по умолчанию `https://helperday.app,https://www.helperday.app` | нет |

## Подключить (делает владелица, в Railway)

1. Бакет уже создан (07.12.2026, US East, как сервер). Новый — Create → Bucket на холсте проекта.
2. Сервис бэкенда → Variables → New Variable — ссылками на переменные бакета (`<бакет>` — его имя на холсте):
   ```
   PHOTOS_BUCKET=${{<бакет>.BUCKET}}
   PHOTOS_ENDPOINT=${{<бакет>.ENDPOINT}}
   PHOTOS_REGION=${{<бакет>.REGION}}
   PHOTOS_ACCESS_KEY_ID=${{<бакет>.ACCESS_KEY_ID}}
   PHOTOS_SECRET_ACCESS_KEY=${{<бакет>.SECRET_ACCESS_KEY}}
   ```
   Ключи не копировать руками: ни в чат, ни в репозиторий, ни в `.env`. Ссылка сама обновится, если ключи сменят.
3. Деплой. В журнале сервера — `photos: бакет подключён`, затем `photos: CORS бакета: https://helperday.app, https://www.helperday.app`
   (сервер ставит CORS бакета сам при старте ведущего: PUT/GET/HEAD с этих адресов, заголовок `Content-Type`).
4. Проверка: `python3 scripts/smoke.py <локальный сервер с бакетом>` — `PHOTO-02` отвечает 200 со ссылками; в приложении
   «Редактировать рецепт → Фото и видео → + Добавить фото».

Если в журнале `photos: CORS бакета не настроен: …` — веб-версия не сможет загружать фото (приложение на iPhone — сможет:
CORS нужен только браузеру). Тогда CORS ставят вручную с компьютера владелицы (ключи — в своём терминале, не в чате):
```
AWS_ACCESS_KEY_ID=… AWS_SECRET_ACCESS_KEY=… aws s3api put-bucket-cors --endpoint-url https://t3.storageapi.dev \
  --bucket <BUCKET> --cors-configuration '{"CORSRules":[{"AllowedOrigins":["https://helperday.app","https://www.helperday.app"],
  "AllowedMethods":["PUT","GET","HEAD"],"AllowedHeaders":["Content-Type"],"ExposeHeaders":["ETag"],"MaxAgeSeconds":3600}]}'
```

## Лимиты и коды

- До 3 фото на рецепт (`409 recipe_full`), до 300 на дом (`409 home_full`), файл ≤ 5 МБ, миниатюра ≤ 1 МБ, только
  JPEG (`413 too_big`). Начать загрузку — 60 раз в час на человека.
- Бакета нет — `503 photos_off`, рецепты отдаются с `"photos": []`.

## Уборка

Раз в сутки на ведущем сервере (после выкатки — сразу): начатые и не подтверждённые за сутки загрузки (строки и файлы);
фото рецептов, которых больше нет (рецепт удалили карточкой, через ИИ, отменой загрузки, с домом или аккаунтом);
файлы под `org/` без строки старше суток. В журнале — только числа:
`photo sweep: загрузки N, фото без рецепта N, лишние файлы N, не удалось удалить файлов N`.

Выключить фото — убрать переменные `PHOTOS_*`: файлы и строки остаются, рецепты отдаются без фото, уборка не идёт.
