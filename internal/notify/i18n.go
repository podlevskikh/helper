package notify

import (
	"fmt"
	"strings"
)

// Тексты пушей на языках интерфейса. Английский и русский — здесь, остальные — texts_<код>.go
// (регистрируются в init). Ключи у всех языков одни и те же; нет перевода — берём английский.
// Параметры в {фигурных} скобках подставляет tr; формы по числу — через «|» (см. pluralIndex).
// Словарь бренда — docs/brand/voice.md фронта: «помощник», «ведёт дом», на «вы».

var catalogs = map[string]map[string]string{"en": catalogEn, "ru": catalogRu}

// Коды языка устройства, которые означают язык приложения: tl — филиппинский, in — индонезийский, be — русский.
var langAliases = map[string]string{"tl": "fil", "in": "id", "be": "ru"}

// Lang — код языка пушей по users.locale («ru», «uk-UA», «fil»); незнакомый — английский.
func Lang(locale string) string {
	base := strings.ToLower(locale)
	if i := strings.IndexAny(base, "-_"); i >= 0 {
		base = base[:i]
	}
	if a, ok := langAliases[base]; ok {
		base = a
	}
	if _, ok := catalogs[base]; ok {
		return base
	}
	return "en"
}

// pluralIndex — номер формы по числу, как в приложении (src/i18n/index.ts):
// ru, uk — 1 / 2–4 / 5+; id — одна форма; si — 0 и 1 / остальное; ar — 6 форм; остальные — 1 / остальное.
func pluralIndex(lang string, n int) int {
	if n < 0 {
		n = -n
	}
	switch lang {
	case "ru", "uk":
		n10, n100 := n%10, n%100
		switch {
		case n10 == 1 && n100 != 11:
			return 0
		case n10 >= 2 && n10 <= 4 && (n100 < 12 || n100 > 14):
			return 1
		default:
			return 2
		}
	case "id":
		return 0
	case "si":
		if n <= 1 {
			return 0
		}
		return 1
	case "ar":
		// CLDR: 0 | 1 | 2 | 3–10 | 11–99 | 100, 101, 102…
		m100 := n % 100
		switch {
		case n == 0:
			return 0
		case n == 1:
			return 1
		case n == 2:
			return 2
		case m100 >= 3 && m100 <= 10:
			return 3
		case m100 >= 11:
			return 4
		}
		return 5
	}
	if n == 1 {
		return 0
	}
	return 1
}

func raw(lang, key string) string {
	if s, ok := catalogs[lang][key]; ok {
		return s
	}
	return catalogEn[key]
}

func fill(s string, kv []any) string {
	for i := 0; i+1 < len(kv); i += 2 {
		s = strings.ReplaceAll(s, "{"+fmt.Sprint(kv[i])+"}", fmt.Sprint(kv[i+1]))
	}
	return s
}

// tr — строка по ключу на языке lang; kv — пары «параметр, значение».
func tr(lang, key string, kv ...any) string { return fill(raw(lang, key), kv) }

// trN — строка с формами по числу n (подставляется в {n}).
func trN(lang, key string, n int, kv ...any) string {
	forms := strings.Split(raw(lang, key), "|")
	i := pluralIndex(lang, n)
	if i >= len(forms) {
		i = len(forms) - 1
	}
	return fill(forms[i], append([]any{"n", n}, kv...))
}

// trHalves — как trN, число в половинках (models.Halves): «2½», «½». Дробное — форма CLDR other, как в приложении
// (src/i18n/index.ts, pluralHalves): ru, uk — «2½ порции»; ar — последняя форма; id — единственная; остальные — «servings».
func trHalves(lang, key string, halves int, kv ...any) string {
	if halves%2 == 0 {
		return trN(lang, key, halves/2, kv...)
	}
	forms := strings.Split(raw(lang, key), "|")
	i := 1
	switch lang {
	case "id":
		i = 0
	case "ar":
		i = 5
	}
	if i >= len(forms) {
		i = len(forms) - 1
	}
	n := "½"
	if halves > 1 {
		n = fmt.Sprint(halves/2) + n
	}
	return fill(forms[i], append([]any{"n", n}, kv...))
}

// quote — название в кавычках, принятых в языке.
func quote(lang, s string) string { return fill(raw(lang, "quote"), []any{"x", s}) }

var catalogEn = map[string]string{
	"quote":                   "“{x}”",
	"and_more":                " and {n} more",
	"reason.weekly":           "a day off",
	"reason.holiday":          "a holiday",
	"reason.vacation":         "on vacation",
	"reason.day_off":          "a day off",
	"morning.title":           "Good morning, {name}",
	"morning.count":           "You have {n} task today|You have {n} tasks today",
	"morning.count_own":       "You have {n} task today|You have {n} tasks today",
	"left.title":              "{n} task left today|{n} tasks left today",
	"team_joined.title":       "Invite accepted",
	"team_joined.body":        "{name} is on your team now",
	"morning.high":            ", {n} important|, {n} important",
	"morning.first":           ". First: {task}",
	"morning.first_timed":     ". {task} is first, at {time}",
	"reminder.cook_title":     "{task}: start cooking at {time}",
	"reminder.cook_body":      "Serve at {time}",
	"reminder.title":          "In {n} min · {task}",
	"reminder.important":      " · important task",
	"task_new.today":          "New task for today",
	"task_new.tomorrow":       "New task for tomorrow",
	"task_new.today_by":       "{actor}: new task for today",
	"task_new.tomorrow_by":    "{actor}: new task for tomorrow",
	"task_moved.any":          "{task}: any time",
	"task_moved.tomorrow":     "{task}: tomorrow at {time}",
	"task_moved.now":          "{task}: now at {time}",
	"task_moved.body":         "New time from {actor}",
	"task_cancelled.title":    "Task cancelled",
	"task_cancelled.today":    "{task}: not needed today",
	"task_cancelled.tomorrow": "{task}: not needed tomorrow",
	"list_closed.title":       "Groceries are in",
	"list_closed.body":        "{done} of {total} bought",
	"list_closed.left":        ". {n} moved to a new list",
	"list_sent.title":         "{actor}: shopping list",
	"list_sent.count":         "{n} item|{n} items",
	"list_added.title":        "{actor}: added to the list",
	"digest.all_title":        "{name}: all done",
	"digest.all_body":         "{done} of {total}",
	"digest.title":            "{name}: {done} of {total} done",
	"digest.not_done":         "Not done: {list}",
	"important_done.title":    "Done: {task}",
	"important_done.body":     "{actor}, {time}",
	"day_off.title":           "{name} is off tomorrow",
	"day_off.body":            "You're covering {n} task: {list}|You're covering {n} tasks: {list}",
	"rest_task.today":         "{name} is off today",
	"rest_task.body":          "Yours now: {task}",
	"member_joined.title":     "{name} accepted your invite",
	"member_joined.body":      "You can start adding tasks for them",
	"quiet.title":             "While it was quiet",
	"test.title":              "Test notification",
	"test.body":               "If you can see this, it works",
	"summary.task_new":        "new task {task}",
	"summary.cancelled":       "cancelled {task}",
	"summary.moved":           "{task} at {time}",
	"summary.list_closed":     "groceries are in",
	"summary.list_sent":       "shopping list from {actor}",
	"task_title.cleaning":     "Cleaning: {zone}",
	"task_title.childcare":    "Childcare",
	"thaw.title":              "Take out of the freezer",
	"thaw.link.title":         "Take out a frozen meal",
	"thaw.note":               "{dish} for tomorrow, {n} serving. Move it to the fridge.|{dish} for tomorrow, {n} servings. Move it to the fridge.",
	"thaw.link.note":          "{dish} for tomorrow, {n} serving. Move it to the fridge, do not thaw it on the counter. Eat it within a day.|{dish} for tomorrow, {n} servings. Move it to the fridge, do not thaw it on the counter. Eat it within a day.",
	"thaw.push_title":         "Take it out of the freezer",
	"thaw.link.push_title":    "Take out a frozen meal",
	"thaw.push_body":          "{dish}, for {meal} tomorrow. Move it to the fridge.",
	"thaw.link.push_body":     "{dish}, for {meal} tomorrow. Move it to the fridge, do not thaw it on the counter.",
}

var catalogRu = map[string]string{
	"quote":                   "«{x}»",
	"and_more":                " и ещё {n}",
	"reason.weekly":           "выходной",
	"reason.holiday":          "праздник",
	"reason.vacation":         "отпуск",
	"reason.day_off":          "отгул",
	"morning.title":           "Доброе утро, {name}",
	"morning.count":           "Сегодня {n} задача|Сегодня {n} задачи|Сегодня {n} задач",
	"morning.count_own":       "На вас сегодня {n} задача|На вас сегодня {n} задачи|На вас сегодня {n} задач",
	"left.title":              "На сегодня ещё {n} задача|На сегодня ещё {n} задачи|На сегодня ещё {n} задач",
	"team_joined.title":       "Приглашение принято",
	"team_joined.body":        "{name} уже в команде",
	"morning.high":            ", {n} важная|, {n} важные|, {n} важных",
	"morning.first":           ". Первая: {task}",
	"morning.first_timed":     ". Первая в {time}: {task}",
	"reminder.cook_title":     "{task}: начать готовить в {time}",
	"reminder.cook_body":      "Подать к {time}",
	"reminder.title":          "Через {n} мин · {task}",
	"reminder.important":      " · важная задача",
	"task_new.today":          "Новая задача на сегодня",
	"task_new.tomorrow":       "Новая задача на завтра",
	"task_new.today_by":       "{actor}: новая задача на сегодня",
	"task_new.tomorrow_by":    "{actor}: новая задача на завтра",
	"task_moved.any":          "{task}: в течение дня",
	"task_moved.tomorrow":     "{task}: завтра в {time}",
	"task_moved.now":          "{task}: теперь в {time}",
	"task_moved.body":         "{actor}: новое время",
	"task_cancelled.title":    "Задача отменена",
	"task_cancelled.today":    "{task}: сегодня не нужно",
	"task_cancelled.tomorrow": "{task}: завтра не нужно",
	"list_closed.title":       "Покупки привезли",
	"list_closed.body":        "Куплено {done} из {total}",
	"list_closed.left":        ". Ещё {n} в новом списке",
	"list_sent.title":         "{actor}: список покупок",
	"list_sent.count":         "{n} пункт|{n} пункта|{n} пунктов",
	"list_added.title":        "{actor}: дописано в список",
	"digest.all_title":        "{name}: всё сделано",
	"digest.all_body":         "{done} из {total}",
	"digest.title":            "{name}: сделано {done} из {total}",
	"digest.not_done":         "Не сделано: {list}",
	"important_done.title":    "Сделано: {task}",
	"important_done.body":     "{actor}, {time}",
	"day_off.title":           "{name}: завтра {reason}",
	"day_off.body":            "На вас {n} задача: {list}|На вас {n} задачи: {list}|На вас {n} задач: {list}",
	"rest_task.today":         "{name}: сегодня {reason}",
	"rest_task.body":          "На вас: {task}",
	"member_joined.title":     "Приглашение принято",
	"member_joined.body":      "{name} уже в команде, можно добавлять задачи",
	"quiet.title":             "Пока было тихо",
	"test.title":              "Проверка уведомлений",
	"test.body":               "Если вы это видите, всё работает",
	"summary.task_new":        "новая задача {task}",
	"summary.cancelled":       "отменена {task}",
	"summary.moved":           "{task} в {time}",
	"summary.list_closed":     "покупки привезли",
	"summary.list_sent":       "список покупок ({actor})",
	"task_title.cleaning":     "Уборка: {zone}",
	"task_title.childcare":    "Уход за ребёнком",
	"thaw.title":              "Достать из морозилки",
	"thaw.link.title":         "Достать заготовку",
	"thaw.note":               "{dish} на завтра, {n} порция. Переложить в холодильник.|{dish} на завтра, {n} порции. Переложить в холодильник.|{dish} на завтра, {n} порций. Переложить в холодильник.",
	"thaw.link.note":          "{dish} на завтра, {n} порция. Переложите в холодильник, размораживать на столе нельзя. Съесть в течение суток.|{dish} на завтра, {n} порции. Переложите в холодильник, размораживать на столе нельзя. Съесть в течение суток.|{dish} на завтра, {n} порций. Переложите в холодильник, размораживать на столе нельзя. Съесть в течение суток.",
	"thaw.push_title":         "Достаньте из морозилки",
	"thaw.link.push_title":    "Достаньте заготовку",
	"thaw.push_body":          "{dish}, завтра на {meal}. Переложите в холодильник.",
	"thaw.link.push_body":     "{dish}, завтра на {meal}. Переложите в холодильник, размораживать на столе нельзя.",
}
