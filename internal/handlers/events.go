package handlers

import (
	"encoding/json"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/analytics"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
)

// События для метрик: план аналитики фронта (docs/work/analytics/plan.md, §4), список — docs/analytics/tracking-plan.md
// фронта; scripts/check-analytics.mjs фронта сверяет его с eventFields и serverEvents ниже.
// В app_events — имя из списка, числа, короткие ключи, общие свойства (os, client, pwa, app_version, lang, internal, v)
// и устройство (build, os_version, device_model, browser, tz, screen, device_lang); с 05.12.2026 — с номером человека,
// дома и ролью (решение владелицы: события нужно связывать). Свободного текста нет. Выключил человек «Помогать улучшать
// приложение» (users.analytics_off) — его событий нет. Наружу (PostHog, этап 3) — только если задан ключ, после коммита,
// с псевдонимами человека и дома (internal/analytics).

const maxEventsPerRequest = 20

// eventFields — какие поля у какого события: n — целое 0..1000, k — значение из списка eventValues (или null),
// ks — до 10 таких значений. Поле без списка — короткий ключ [a-z0-9_]{1,24} (место предложения в приложении).
var eventFields = map[string]map[string]string{
	"onboarding_started": {},
	"people_answered":    {"count": "n", "roles": "ks"},
	"worries_answered":   {"main": "k", "count": "n"},
	"day_saved":          {"tasks": "n", "method": "k", "lunch_out": "k", "prep_day": "k"},
	"invite_sent":        {"role": "k"},
	"push_offer":         {"place": "k", "answer": "k"},
	"heard_from":         {"answer": "k"},
	"week7":              {"answer": "k"},
	// Этап 2 (05.12.2026).
	"push_permission_result": {"answer": "k", "offer_source": "k"},
	"push_opened":            {"type": "k"},
	"translate_used":         {"place": "k", "method": "k", "result": "k"},
	// Автоперевод (14.12.2026): нажали «Показать оригинал» на переведённом экране. Ручная ссылка «Перевести» (где
	// переводчика на устройстве нет) — по-прежнему translate_used.
	"translate_original": {"place": "k"},
	// Ключевые действия (05.12.2026): редкие — поштучно, частые — сводкой usage_summary раз в день с устройства.
	"support_opened": {"place": "k"},
	// Открыли чат «Написать нам» (24.12.2026): откуда. support_opened — страница «Поддержка» на сайте.
	"support_chat_opened": {"place": "k"},
	"usage_summary": {"days": "n", "recipe_opened": "n", "recipe_from_task": "n", "menu_opened": "n",
		"shopping_opened": "n", "items_added": "n", "rated_in_day": "n", "rated_on_card": "n",
		// Нажали бледный кружок задачи будущего дня — пробуют отметить заранее (05.12.2026, ANL-19).
		"early_check_tapped": "n",
		// Дописали продукты в покупки из карточки рецепта (07.12.2026, SHOP-49, ANL-20); они же в items_added.
		"items_from_recipe": "n",
		// Открыли фото рецепта на весь экран (07.12.2026, recipe-photos).
		"recipe_photo_viewed": "n", "dept_changed": "n", "shopping_by_dept": "n",
		"parts_same_day": "n", "parts_kid": "n",
		// Автоплан (задача 11): открыли экран «Неделя», отметили «Не ела» у детской еды.
		"week_opened": "n", "kid_refused": "n",
		// Убранные рецепты и оценки (recipe-cleanup, релиз 20): оценили в вечерней карточке; убрали и вернули руками;
		// рецепт убрался сам оценкой 1–2; открыли и сохранили «Поправить». rated_in_day — старые версии приложения.
		"rated_in_evening": "n", "recipe_removed": "n", "recipe_restored": "n", "recipe_auto_removed": "n",
		"fix_opened": "n", "fix_saved": "n",
		// Открыли «Запас» и «Есть дома» (12.12.2026): действия там считает сервер, а сколько смотрят — только так.
		"stock_opened": "n", "pantry_opened": "n",
		// Автоперевод (14.12.2026): экранов переведено само; перевод не удался; переводчика для пары языков нет.
		"translated_auto": "n", "translate_failed": "n", "translate_unavailable": "n",
		// Блок «Блюда уже прошли» в покупках (21.12.2026, SHOP-60): «Ещё нужно» у пункта и «Убрать все».
		"past_kept": "n", "past_cleared": "n",
		// Экран еды и карточка «Как вам?» (24.12.2026): что открыли, куда дошли, что выбрали в «Ещё», где оценили.
		"meal_opened_one": "n", "meal_opened_many": "n", "recipe_steps_seen": "n", "recipe_note_opened": "n", "meal_replace": "n",
		"more_opened": "n", "more_edit_day": "n", "more_remove_day": "n", "more_edit_routine": "n", "more_edit_recipe": "n", "more_remove_recipe": "n",
		"rated_day_bottom": "n", "rated_yesterday": "n", "rated_past_day": "n", "rating_undone": "n",
		// Готовка впрок и посуда (24.12.2026, ANL-44): рецепт из готовки впрок, строка «Готовка впрок» в «Плане недели»,
		// в открытом дне было предупреждение о посуде, чип «Нет посуды».
		"recipe_from_prep": "n", "prep_from_week": "n", "prep_fit_warned": "n", "recipes_no_ware": "n"},
	// «Какая у вас посуда?» и «Пересчитать готовку впрок?» (24.12.2026, ANL-44).
	"kitchen_ware_ask": {"answer": "k"},
	"prep_recount":     {"answer": "k"},
	// Не получилось (12.12.2026, ANL-33): действие, вид сбоя, короткий код сервера (code — ключ без списка).
	// Приложение шлёт не больше 10 одинаковых в день с устройства.
	"action_failed": {"action": "k", "status": "k", "code": "k"},
	// Вечерняя карточка «Как вам сегодняшняя еда?»: крестик — «позже» (карточка уходит вниз «Моего дня»).
	"evening_card_later": {},
	// Автоплан (задача 11): действие владелицы на экранах «Неделя» и «Кухня» (редкое — поштучно). Сборку и
	// утверждение считает сервер (week_plan_built / week_plan_approved, задача 10).
	"week_plan_action": {"action": "k"},
	// «Как мы подбираем меню» (16.12.2026): откуда открыли шторку — карточка над «Неделей» или «Кухня».
	"pick_explainer_opened": {"from": "k"},
}

// serverEvents — события, которые пишет только сервер: клиент их прислать не может (в eventFields их нет).
var serverEvents = map[string]bool{
	"landing_viewed":     true, // заход на лендинг (attribution.go)
	"tool_clicked":       true, // анкета helperday.app/tool: start | pdf | print | send | plan | app, lang (tool.go)
	"signup_completed":   true, // новый аккаунт: path owner | invite, method password | code | apple | google
	"extra_home_created": true, // второй и следующие дома
	"invite_opened":      true, // приглашение открыли (первый раз): role, via
	"invite_joined":      true, // вступили по приглашению: role, join_method
	"first_done":         true, // первая отметка в доме после онбординга
	"home_day_summary":   true, // ночью: отметки дома за вчера по ролям и источникам
	"helper_removed":     true, // помощник отключён (disabled) или ушёл сам (left)
	"recipes_imported":   true, // импорт рецептов: count, kind text | csv | link, source app | web | mcp
	"recipe_link_parsed": true, // «Рецепт по ссылке»: kind shots | video | site, result ok | код отказа, count
	"recipe_needs_set":   true, // «Что нужно» записали: kind none | some, from form | hint | import | mcp, count — рецептов
	"mcp_connected":      true, // подключили ИИ-приложение: app claude | chatgpt | … | other
	"language_changed":   true, // сменили язык интерфейса: from, to
	"time_off_set":       true, // выходной, отпуск или рабочий день в команде: kind, days, self
	"recipe_photo_added": true, // добавили фото готового блюда: source camera | library | file (роль — в столбце role)
	// Запас (задача 06 автоплана): положили пакет руками, закрыли пакет, отдали пакет в еду.
	"stock_pack_added":   true, // place fridge | freezer; bought — без рецепта; dated — срок введён (у покупного — с упаковки)
	"stock_pack_closed":  true, // how eaten | discarded, place
	"stock_pack_to_meal": true, // source stock | meal
	"prep_cook_added":    true, // packs, meals — числа
	"prep_cook_done":     true, // how full | less
	// «Посуда и техника» сохранена: first yes | no — первый раз ли, from kitchen | prep | routine | recipe | mcp.
	"kitchen_ware_saved": true,
	// «Дома» (задача 13 автоплана): купленное стало записями, правки руками и через MCP, подсказка перед заменой.
	"pantry_from_trip":    true, // items — сколько записей «дома» дал поход
	"pantry_item_changed": true, // action added | use_soon | edited | closed, via app | mcp
	"pantry_swap_warned":  true, // days — сколько дней предложили для купленного блюда
	// План недели (задачи 09, 10 автоплана): собрали и утвердили — сами по расписанию или руками.
	"week_plan_built":    true, // how auto | manual
	"week_plan_approved": true, // how auto | manual; changes — сколько блюд встало не как в черновике (только auto)
	// Вход на сайт по QR (qr_login.go): воронка «отсканирован → подтверждён → вошёл», отказы. Без полей, кроме stage.
	"qr_login_scanned":   true, // приложение открыло код с экрана сайта
	"qr_login_approved":  true, // нажали «Войти» в приложении
	"qr_login_declined":  true, // stage pending | scanned | approved — на каком шаге отказались
	"qr_login_completed": true, // сайт получил вход (событие запроса сайта: client web, браузер)
	"qr_login_failed":    true, // stage scan | approve, reason invalid | expired | used | too_many | native_only | session_ended
	// Сбои (12.12.2026, ANL-34): 5xx запросов приложения, сайта и MCP (failures.go), неудачи инструментов MCP.
	"request_failed":  true, // route — метод и путь без номеров (post_week_plans_edit), status — 500 | 502 | 503 | 504 | 5xx
	"mcp_tool_failed": true, // tool — имя инструмента MCP, code — код отказа (server_error, version_conflict…)
	"mcp_summary":     true, // calls, writes, failed — вызовы инструментов MCP человека в доме за час
	// Чат поддержки: без текста. photos — сколько, kind chat | week7 | crash; hours — сколько ждал ответа.
	"support_message_sent": true,
	"support_reply_sent":   true, // hours, translated
	"support_reply_seen":   true, // count — сколько ответов увидел
	"problem_reported":     true, // отправили «Сообщить о проблеме» (kind problem | week7); без текста
	// Сроки хранения рецепта (PRD сроков, 4.1): поправили в приложении — was estimated | unknown | manual.
	"recipe_storage_edited": true,
	// «Еда без лишнего» (SVC-08): выбросили готовое. reason fridge_window — ночная проверка (NEW-02): у порций
	// холодильника без еды вчера кончилось окно (servings, packs); freezer_stale — заготовки без еды дольше 4 недель
	// (gauge: servings, packs); kid_window (детская порция после 2 дней) | more_discard («Вышло больше» → «Выбросить») |
	// orphan_discard (замена готового → «Выбросить») | manual. servings у всех причин — порции (½ = 0.5), как у
	// ночной проверки, чтобы сумму за неделю можно было складывать. Выбор в шторке «останется
	// без еды» — choice tomorrow | day_after | freezer | discard | fridge (старый клиент), via app | mcp;
	// «Вышло больше» — to tomorrow | freezer | discard | none («к столу»), extra.
	"ready_discarded":     true,
	"ready_orphan_choice": true,
	"cook_more_set":       true,
	// «Вернуть» (макет X1–X4, A5): what yield (ответ «Вышло N») | discard («Выбросить» порции).
	"ready_undo": true,
	// «Не сделано» у готовки (NEW-08): how mark | unmark | redo | other; плашка «уже куплены» (A3) — bought_redo
	// («Сварить в …») | bought_ok («Понятно»). Из ИИ-приложения — те же значения, client: mcp.
	"cook_not_done": true,
	// «Посуда и техника»: в собранном меню остались пустые места, потому что посуды нет ни для одного рецепта, — раз за сборку.
	"slot_empty_ware": true, // count
	// Готовка впрок и посуда (24.12.2026, ANL-41): prep_events.go. Повтор и правка без перемен события не дают.
	"prep_cook_changed":   true, // dir more | less | same (порций столько же, заготовки другие)
	"prep_day_changed":    true, // how day | time | cancel
	"prep_fit_choice":     true, // choice less | two_pots | buy | keep, ware pot | pan | tray | form
	"kitchen_ware_bought": true, // answer add | no — «Кастрюля теперь есть?»
	"missing_ware_placed": true, // where meal | week | prep — руками поставили блюдо, для которого нет вещи
	"base_meal_done":      true, // packs — сделали блюдо из основы, столько заготовок ушло
}

func set(v ...string) map[string]bool {
	m := map[string]bool{}
	for _, x := range v {
		m[x] = true
	}
	return m
}

// eventValues — что может стоять в поле (ключ «событие.поле»): свободный текст сюда не попадёт.
var eventValues = map[string]map[string]bool{
	"people_answered.roles":         set("husband", "wife", "kids", "grandparent", "nanny", "housekeeper", "cook", "driver", "other"),
	"worries_answered.main":         set("cook", "explain", "buy", "who", "done"),
	"day_saved.method":              set("apple", "google", "email", "code", "password", "retry"),
	"day_saved.lunch_out":           set("yes", "no"),
	"day_saved.prep_day":            set("1", "2", "3", "4", "5", "6", "7", "none"),
	"invite_sent.role":              set("admin", "manager", "helper"),
	"push_offer.answer":             set("yes", "no", "never"),
	"heard_from.answer":             set("friends", "instagram_facebook", "tiktok", "invited", "app_store", "web", "ai", "other", "skipped"), // skipped — закрыли крестиком (до 04.12.2026 это было other)
	"push_permission_result.answer": set("granted", "denied"),
	"translate_used.place":          set(translatePlaces...),
	"translate_original.place":      set(translatePlaces...),
	"translate_used.method":         set("device", "browser", "google"),
	"translate_used.result":         set("ok", "fail"),
	"support_opened.place":          set("settings", "auth", "mcp"),
	"support_chat_opened.place":     set("account", "week7", "push"),
	"week_plan_action.action": set("replace", "pin", "unpin", "prep_move", "prep_rebuild",
		"rules_saved", "autoplan_on", "autoplan_off", "kid_simple",
		"quick_swap", "review_open", "approve_all", "to_shopping", // проверка меню, задача 16
		"keep_approved"), // «Оставить как было» у черновика рядом с утверждённым (CR-20)
	"kitchen_ware_ask.answer": set("open", "later"),
	"prep_recount.answer":     set("yes", "no"),
	"week7.answer":            set("much", "little", "not_yet"),
	// «Как мы подбираем меню» (16.12.2026): карточка над «Неделей» или строка в «Кухне».
	"pick_explainer_opened.from": set("week_card", "kitchen"),
	// Не получилось (12.12.2026): список — FailAction в core/features/analytics/failures.ts приложения.
	"action_failed.action": set("plan_build", "plan_approve", "plan_swap", "plan_replace", "plan_pin", "plan_prep_missed", "plan_discard",
		"kitchen_rules", "task_mark", "task_save", "dish_swap", "servings", "batch", "kid_refused",
		"recipe_save", "recipe_rate", "recipe_remove", "recipe_fix", "recipe_import", "photo_upload",
		"stock_add", "stock_close", "stock_to_meal", "pantry_change", "pantry_take", "prep_cook", "prep_move", "kitchen_ware", "shop_menu", "shop_item",
		"shop_trip", "time_off", "invite", "member", "rhythm", "settings", "connection", "push_done", "qr_scan", "qr_approve"),
	"action_failed.status": set("network", "400", "403", "404", "409", "410", "413", "422", "426", "429", "5xx", "local", "other"),
}

// translatePlaces — экраны с переводом текста людей (автоперевод, 14.12.2026): задача, рецепт, покупки, карточки дня,
// меню недели, список рецептов, запас и «Дома», выходной, форма правки.
var translatePlaces = []string{"task", "recipe", "shopping", "day", "menu", "recipes", "stock", "dayoff", "edit"}

// invite_joined и first_done пишет сам сервер: в списке выше их нет, клиент их не пришлёт.

var eventKeyRe = regexp.MustCompile(`^[a-z0-9_]{1,24}$`)

// cleanEvent — поля события из белого списка; остальное и неверное выброшено. ok=false — такого события нет.
func cleanEvent(raw map[string]json.RawMessage) (string, map[string]any, bool) {
	var name string
	if json.Unmarshal(raw["name"], &name) != nil {
		return "", nil, false
	}
	fields, ok := eventFields[name]
	if !ok {
		return "", nil, false
	}
	props := map[string]any{}
	for f, kind := range fields {
		allowed := eventValues[name+"."+f]
		fits := func(s string) bool { return allowed[s] || allowed == nil && eventKeyRe.MatchString(s) }
		v, ok := raw[f]
		if !ok {
			continue
		}
		switch kind {
		case "n":
			var n float64
			if json.Unmarshal(v, &n) == nil && n >= 0 && n <= 1000 && n == float64(int(n)) {
				props[f] = int(n)
			}
		case "k":
			var s *string
			if json.Unmarshal(v, &s) == nil {
				if s == nil {
					props[f] = nil
				} else if fits(*s) {
					props[f] = *s
				}
			}
		case "ks":
			var list []string
			if json.Unmarshal(v, &list) == nil && len(list) <= 10 {
				keep := []string{}
				for _, s := range list {
					if fits(s) {
						keep = append(keep, s)
					}
				}
				props[f] = keep
			}
		}
	}
	return name, props, true
}

func eventPlatform(p string) string {
	switch p {
	case "ios", "android", "web":
		return p
	}
	return "other"
}

// eventTime — время события с точностью до часа: по секундам событие можно было бы сопоставить с записью дома.
func eventTime() time.Time { return time.Now().UTC().Truncate(time.Hour) }

var mobileUA = struct{ ios, android *regexp.Regexp }{regexp.MustCompile(`(?i)iphone|ipad|ipod`), regexp.MustCompile(`(?i)android`)}

// eventCommon — общие свойства из запроса (план, §4). c == nil — событие сервера без запроса (ночная сводка).
// userID — чей запрос (0 — без входа); свой ли аккаунт и язык берём из базы.
func eventCommon(c *gin.Context, db *gorm.DB, userID uint) analytics.Common {
	var com analytics.Common
	if c != nil {
		platform := strings.ToLower(strings.TrimSpace(c.GetHeader("X-App-Platform")))
		switch {
		case middleware.InternalCall(c.Request.Context()):
			com.Client = "mcp"
		case platform == "ios" || platform == "android":
			com.Client, com.OS = "app", platform
		default:
			com.Client = "web"
		}
		if com.OS == "" && com.Client == "web" {
			switch ua := c.GetHeader("User-Agent"); {
			case mobileUA.ios.MatchString(ua):
				com.OS = "ios"
			case mobileUA.android.MatchString(ua):
				com.OS = "android"
			default:
				com.OS = "desktop"
			}
		}
		com.PWA = c.GetHeader("X-App-PWA") == "1"
		eventDevice(&com, c.GetHeader("X-App-Device"), c.GetHeader("User-Agent"))
		if v := strings.TrimSpace(c.GetHeader("X-App-Version")); eventVersionRe.MatchString(v) {
			com.AppVersion = v
		}
	}
	if userID != 0 && db != nil {
		var u struct {
			IsInternal   bool
			Locale       string
			AnalyticsOff bool
		}
		if db.Model(&models.User{}).Select("is_internal", "locale", "analytics_off").Where("id = ?", userID).Take(&u).Error == nil {
			com.Internal, com.Lang, com.OptOut = u.IsInternal, u.Locale, u.AnalyticsOff
		}
	}
	return com
}

var eventVersionRe = regexp.MustCompile(`^[0-9]{1,3}(\.[0-9]{1,4}){0,3}$`)

// eventWho — кто и где: номер человека, дома и роль (в app_events — как есть, в PostHog — псевдонимы).
type eventWho struct {
	c      *gin.Context // запрос; nil — ночная задача
	user   uint         // 0 — из запроса (вошедший) или без человека
	home   uint
	role   string
	day    bool // время до дня, а не до часа: события сервера проще сопоставить с записью в базе
	common *analytics.Common
}

// trackEvent — записать событие сервера в app_events и отдать витринам. Вызывать ПОСЛЕ коммита транзакции.
// Ошибка метрики не мешает делу (только в журнал).
func trackEvent(db *gorm.DB, w eventWho, name string, props map[string]any) {
	if !serverEvents[name] {
		log.Printf("events: %s нет в serverEvents — не пишем", name)
		return
	}
	if w.user == 0 && w.c != nil {
		w.user = currentUserID(w.c)
	}
	com := analytics.Common{}
	if w.common != nil {
		com = *w.common
	} else {
		com = eventCommon(w.c, db, w.user)
	}
	if com.OptOut {
		return
	}
	if w.home == 0 && w.c != nil {
		w.home, w.role = eventHome(w.c, db, w.user)
	} else if w.home != 0 && w.role == "" && w.user != 0 {
		w.role = homeRole(db, w.home, w.user)
	}
	at := eventTime()
	if w.day {
		at = at.Truncate(24 * time.Hour)
	}
	storeEvent(db, models.AppEvent{Name: name, Platform: eventPlatformOf(com), UserID: optID(w.user),
		OrganizationID: optID(w.home), Role: w.role, CreatedAt: at}, props, com)
	analytics.Forward(analytics.Event{Name: name, Props: props, Common: com, UserID: w.user, HomeID: w.home, Role: w.role, Time: time.Now()})
}

// eventPlatformOf — прежний столбец platform (ios | android | web | ""), для старых отчётов.
func eventPlatformOf(com analytics.Common) string {
	switch {
	case com.Client == "app":
		return com.OS
	case com.Client == "web":
		return "web"
	}
	return ""
}

func storeEvent(db *gorm.DB, row models.AppEvent, props map[string]any, com analytics.Common) {
	all := com.Props()
	for k, v := range props {
		all[k] = v
	}
	raw, _ := json.Marshal(all)
	row.Props = string(raw)
	if err := db.Create(&row).Error; err != nil {
		log.Printf("events: %s: %v", row.Name, err)
	}
}

// optID — номер для необязательного столбца: 0 — NULL.
func optID(id uint) *uint {
	if id == 0 {
		return nil
	}
	return &id
}

// PostEvents — POST /events {events: [{name, ...}], platform} (вошедший). 204 — разобрали: неизвестные события
// и поля молча отброшены; 400 — не JSON или больше 16 КБ.
func PostEvents(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
		var req struct {
			Events   []map[string]json.RawMessage `json:"events"`
			Platform string                       `json:"platform"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid body (up to 16 KB)", "code": "invalid_body"})
			return
		}
		platform := eventPlatform(req.Platform)
		userID := currentUserID(c)
		com := eventCommon(c, db, userID)
		if com.OptOut {
			// «Помогать улучшать приложение» выключено: ответ тот же, событий нет.
			c.Status(http.StatusNoContent)
			return
		}
		home, role := eventHome(c, db, userID)
		rows := []models.AppEvent{}
		out := []analytics.Event{}
		for i, e := range req.Events {
			if i == maxEventsPerRequest {
				break
			}
			name, props, ok := cleanEvent(e)
			if !ok {
				continue
			}
			all := com.Props()
			for k, v := range props {
				all[k] = v
			}
			raw, _ := json.Marshal(all)
			rows = append(rows, models.AppEvent{Name: name, Props: string(raw), Platform: platform, UserID: optID(userID),
				OrganizationID: optID(home), Role: role, CreatedAt: eventTime()})
			out = append(out, analytics.Event{Name: name, Props: props, Common: com, UserID: userID, HomeID: home, Role: role, Time: time.Now()})
		}
		if len(rows) > 0 {
			if err := db.Create(&rows).Error; err != nil {
				log.Printf("events: %v", err)
				return
			}
			for _, e := range out {
				analytics.Forward(e)
			}
		}
		c.Status(http.StatusNoContent)
	}
}

// eventHome — дом и роль из X-Org-Id (маршрут /events не привязан к дому): только дом, где человек состоит.
func eventHome(c *gin.Context, db *gorm.DB, userID uint) (uint, string) {
	if c == nil || userID == 0 {
		return 0, ""
	}
	org, err := strconv.ParseUint(c.GetHeader("X-Org-Id"), 10, 32)
	if err != nil {
		return 0, ""
	}
	var m models.Membership
	if db.Select("organization_id", "role").Where("user_id = ? AND organization_id = ? AND status = ?",
		userID, uint(org), models.MembershipActive).Take(&m).Error != nil {
		return 0, ""
	}
	return m.OrganizationID, string(m.Role)
}

// firstDone — первая отметка задачи в доме после сохранения дня из онбординга: событие first_done, один раз на дом.
func firstDone(db *gorm.DB, orgID uint) {
	now := time.Now()
	var saved []time.Time
	// Условный UPDATE: две отметки подряд не дадут двух событий.
	res := db.Raw(`UPDATE onboarding_plans SET first_done_at = ? WHERE id = (
			SELECT id FROM onboarding_plans WHERE organization_id = ? ORDER BY id LIMIT 1) AND first_done_at IS NULL
		RETURNING created_at`, now, orgID).Scan(&saved)
	if res.Error != nil || len(saved) == 0 {
		return
	}
	trackEvent(db, eventWho{home: orgID, day: true}, "first_done", map[string]any{"hours_from_save": int(now.Sub(saved[0]).Hours())})
}

// signupCompleted — новый аккаунт (после коммита): path owner | invite, method password | code | apple | google.
// Метка рекламы приходит следом (POST /auth/attribution) и живёт в аккаунте: отчёт по рекламе берёт её из users.
func signupCompleted(c *gin.Context, db *gorm.DB, userID, homeID uint, path, method string) {
	role := string(models.RoleOwner)
	if path == "invite" {
		role = ""
	}
	trackEvent(db, eventWho{c: c, user: userID, home: homeID, role: role, day: true}, "signup_completed",
		map[string]any{"path": path, "method": method})
}

func signupMethod(provider string) string {
	switch provider {
	case "apple", "google":
		return provider
	case providerEmail:
		return "code"
	}
	return "password"
}

// joinMethod — как человек дошёл до приглашения (invites.opened_via): link — открыл ссылку, paste — вставил
// ссылку в приложение, manual — ввёл код. Пусто — не знаем (открыл до 05.12.2026 или старое приложение).
func joinMethod(via string) string {
	switch via {
	case "link", "paste", "manual":
		return via
	}
	return "unknown"
}

// recipesImported — загрузили рецепты списком или таблицей: count, kind (text | csv), source (app | web | mcp).
func recipesImported(c *gin.Context, db *gorm.DB, orgID uint, created int, kind string) {
	if created <= 0 {
		return
	}
	trackEvent(db, eventWho{c: c, home: orgID, role: memberRole(c), day: true}, "recipes_imported",
		map[string]any{"count": min(created, 1000), "kind": kind, "source": markSource(c)})
}

// recipeLinkParsed — попробовали «Рецепт по ссылке»: чем кончилось и сколько рецептов. Ни ссылки, ни сайта.
func recipeLinkParsed(c *gin.Context, db *gorm.DB, orgID uint, kind, result string, count int) {
	trackEvent(db, eventWho{c: c, home: orgID, role: memberRole(c), day: true}, "recipe_link_parsed",
		map[string]any{"kind": kind, "result": result, "count": count, "source": markSource(c)})
}

// helperRemoved — отток: помощника отключили (disabled) или он ушёл сам (left). Другие роли не считаем.
func helperRemoved(c *gin.Context, db *gorm.DB, m *models.Membership, reason string) {
	if m.Role != models.RoleHelper {
		return
	}
	trackEvent(db, eventWho{c: c, home: m.OrganizationID, role: memberRole(c), day: true}, "helper_removed",
		map[string]any{"reason": reason})
}

// MCPConnected — подключили ИИ-приложение (oauth.Connected): какое — по названию, только из известных.
func MCPConnected(db *gorm.DB) func(c *gin.Context, userID, orgID uint, clientName string) {
	return func(c *gin.Context, userID, orgID uint, clientName string) {
		trackEvent(db, eventWho{c: c, user: userID, home: orgID, day: true}, "mcp_connected", map[string]any{"app": mcpApp(clientName)})
	}
}

var mcpApps = regexp.MustCompile(`(?i)claude|chatgpt|openai|perplexity|grok|gemini|cursor`)

func mcpApp(name string) string {
	switch m := strings.ToLower(mcpApps.FindString(name)); m {
	case "":
		return "other"
	case "openai":
		return "chatgpt"
	default:
		return m
	}
}

func memberRole(c *gin.Context) string {
	if m, ok := c.Get(middleware.ContextKeyMembership); ok {
		if mb, ok := m.(*models.Membership); ok {
			return string(mb.Role)
		}
	}
	return ""
}

// languageChanged — сменили язык интерфейса (после записи).
func languageChanged(db *gorm.DB, c *gin.Context, userID uint, from, to string) {
	trackEvent(db, eventWho{c: c, user: userID}, "language_changed", map[string]any{"from": from, "to": to})
}

// timeOffSet — в команде поставили выходной, отпуск или рабочий день: kind, days (сколько дней), self — себе ли.
func timeOffSet(db *gorm.DB, c *gin.Context, home, actor, target uint, kind string, days int) {
	trackEvent(db, eventWho{c: c, user: actor, home: home}, "time_off_set",
		map[string]any{"kind": kind, "days": days, "self": actor == target})
}
