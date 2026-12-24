package notify

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Params — данные для текста уведомления. Текст собирается при отправке,
// на языке получателя (users.locale), поэтому в очереди лежат только факты.
type Params struct {
	Actor     string   `json:"actor,omitempty"`      // кто сделал (имя)
	Name      string   `json:"name,omitempty"`       // имя получателя / нового участника / помощника в итоге дня
	Title     string   `json:"title,omitempty"`      // задача
	TaskType  string   `json:"task_type,omitempty"`  // meal|cleaning|childcare|custom — для перевода служебных названий
	Time      string   `json:"time,omitempty"`       // HH:MM задачи
	StartAt   string   `json:"start_at,omitempty"`   // «начать готовить примерно в»
	Day       string   `json:"day,omitempty"`        // today | tomorrow
	Lead      int      `json:"lead,omitempty"`       // за сколько минут напоминание
	Important bool     `json:"important,omitempty"`  // ★ высокая важность
	Count     int      `json:"count,omitempty"`      // задач / пунктов
	HighCount int      `json:"high_count,omitempty"` // важных задач
	FirstTime string   `json:"first_time,omitempty"`
	Items     []string `json:"items,omitempty"`      // пункты списка / несделанные задачи
	ItemTypes []string `json:"item_types,omitempty"` // типы задач для Items (итог дня)
	Done      int      `json:"done,omitempty"`
	Total     int      `json:"total,omitempty"`
	Left      int      `json:"left,omitempty"`
	At        string   `json:"at,omitempty"` // время отметки HH:MM
	Titles    []string `json:"titles,omitempty"`
	Dish      string   `json:"dish,omitempty"`      // что достать из морозилки
	ThawLink  bool     `json:"thaw_link,omitempty"` // дом пачки «еда без лишнего»: «Достаньте заготовку» (CR-07)
	Meal      string   `json:"meal,omitempty"`      // для какой еды
	Reason    string   `json:"reason,omitempty"`    // почему помощник отдыхает: weekly | holiday | vacation | day_off
	Own       bool     `json:"own,omitempty"`       // план: дом ведут несколько, это задачи получателя («На вас сегодня…»)
	Leads     bool     `json:"leads,omitempty"`     // вступил тот, кто ведёт дом (админ, участник), а не помощник
	// Итог черновика недели (задача 10 автоплана): дней заготовки, готовок в днях, минут в обычный день, предупреждений.
	PrepDays int `json:"prep_days,omitempty"`
	Cooks    int `json:"cooks,omitempty"`
	DayMin   int `json:"day_min,omitempty"`
	Warnings int `json:"warnings,omitempty"`
	// Вход на сайт по QR: браузер и система из User-Agent сайта.
	Browser string `json:"browser,omitempty"`
	OS      string `json:"os,omitempty"`
	// Отметка из уведомления (task_check, task_reminder): какая задача и её день — из них при отправке собирается
	// одноразовый токен кнопки «Да, готово» / «Уже готово». Сам токен в очереди не лежит.
	TaskID uint   `json:"task_id,omitempty"`
	Date   string `json:"date,omitempty"`
	// Язык текста людей (вариант C автоперевода, 14.12.2026; models/lang.go): Lang — у Title, Dish и Meal, ItemLangs —
	// у каждого из Items. Текст на другом языке, чем у получателя, в пуш не идёт (hidden.go). Пусто — неизвестен: как раньше.
	Lang      string   `json:"lang,omitempty"`
	ItemLangs []string `json:"item_langs,omitempty"`
	// Hidden — в сводке «Пока было тихо» что-то скрыто (её не кладут в очередь: собирает Worker.message).
	Hidden bool `json:"hidden,omitempty"`
}

const maxTitle = 60

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

// quoteList — «А», «Б» и ещё N. Одинаковые названия показываем один раз,
// «ещё N» считает все оставшиеся задачи.
func quoteList(items []string, max int, lang string) string { return quoteListN(items, 0, max, lang) }

// quoteListN — то же, и ещё extra скрытых (на чужом языке) — тоже в «ещё N».
func quoteListN(items []string, extra, max int, lang string) string {
	var parts []string
	shown := map[string]bool{}
	covered := 0
	for _, it := range items {
		if shown[it] {
			covered++
			continue
		}
		if len(parts) == max {
			continue
		}
		shown[it] = true
		covered++
		parts = append(parts, quote(lang, clip(it, 30)))
	}
	s := strings.Join(parts, listSep(lang))
	if rest := len(items) - covered + extra; rest > 0 {
		s += tr(lang, "and_more", "n", rest)
	}
	return s
}

// listSep — запятая перечисления: в арабском «، ».
func listSep(lang string) string {
	if lang == "ar" {
		return "، "
	}
	return ", "
}

func plainList(items []string, max int, lang string) string { return plainListN(items, 0, max, lang) }

// plainListN — то же; extra скрытых (на чужом языке) — «и ещё N».
func plainListN(items []string, extra, max int, lang string) string {
	var parts []string
	for i, it := range items {
		if i == max {
			break
		}
		parts = append(parts, clip(it, 30))
	}
	s := strings.Join(parts, listSep(lang))
	if len(items) > max {
		s += "…"
	}
	if extra > 0 {
		s += tr(lang, "and_more", "n", extra)
	}
	return s
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	return strings.ToUpper(string(r[:1])) + string(r[1:])
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	return strings.ToLower(string(r[:1])) + string(r[1:])
}

// ThawTitle и ThawNote — задача «Достать из морозилки» словами, для приложений, которые ещё не умеют показать её сами.
// link — дом пачки «еда без лишнего» (CR-07: «Достать заготовку», на столе не размораживать, съесть за сутки).
func ThawTitle(locale string, link bool) string { return tr(Lang(locale), thawKey("title", link)) }

// thawKey — ключ текста разморозки: thaw.<name> или, в доме пачки, thaw.link.<name>.
func thawKey(name string, link bool) string {
	if link {
		return "thaw.link." + name
	}
	return "thaw." + name
}

// oldThawTitles — прежние названия задачи «Достать из морозилки» (до CR-07, 17.12.2026): такие задачи сверка
// переименовывает в новое название.
var oldThawTitles = map[string]bool{"Take out of the freezer": true, "Достать из морозилки": true, "Дістати з морозилки": true,
	"Sacar del congelador": true, "Βγάλτε από την κατάψυξη": true, "Ilabas sa freezer": true, "Keluarkan dari freezer": true,
	"फ्रिजरबाट निकाल्ने": true, "ෆ්‍රීසර් එකෙන් එළියට ගන්න": true, "إخراج من المجمّد": true}

// IsThawTitle — название задачи «Достать» — наше (нынешнее на любом языке или прежнее), а не своё человека.
func IsThawTitle(t string) bool {
	if oldThawTitles[t] {
		return true
	}
	for _, c := range catalogs {
		if c["thaw.title"] == t || c["thaw.link.title"] == t {
			return true
		}
	}
	return false
}

// halves — порции в половинках (models.Halves): «2½ порции».
func ThawNote(locale, dish string, halves int, link bool) string {
	l := Lang(locale)
	return trHalves(l, thawKey("note", link), halves, "dish", quote(l, dish))
}

// Render собирает заголовок и текст пуша на языке получателя (см. Lang; незнакомый язык — английский).
// Текст людей на другом языке не показываем (hidden.go): вместо него — «Откройте, чтобы прочитать по-…».
func Render(kind Kind, locale string, p Params) (title, body string) {
	l := Lang(locale)
	title, body, hidden := render(kind, l, locale, p)
	if hidden {
		return clip(title, 90), withOpen(l, body, 180)
	}
	return clip(title, 90), clip(body, 180)
}

// render — заголовок и текст без обрезки; hidden — что-то из текста людей скрыто.
func render(kind Kind, l, locale string, p Params) (title, body string, hidden bool) {
	hide := foreign(p.Lang, l) && peopleTitle(p.TaskType)
	task := clip(TaskTitle(p.TaskType, p.Title, locale), maxTitle)
	if hide && task != "" {
		task, hidden = tr(l, "hidden.task"), true
	}
	vis, extra := p.shown(l) // пункты списка на языке получателя (или неизвестном) и сколько скрыто
	hidden = hidden || extra > 0
	tomorrow := p.Day == "tomorrow"
	if t, b, ok := renderSchedule(kind, l, vis, extra); ok {
		return t, b, hidden
	}
	switch kind {
	case KindMorning:
		title = tr(l, "morning.title", "name", p.Name)
		count := "morning.count"
		if p.Own {
			count = "morning.count_own"
		}
		body = trN(l, count, p.Count)
		if p.HighCount > 0 {
			body += trN(l, "morning.high", p.HighCount)
		}
		if task != "" && !hide { // первая задача на чужом языке — без неё
			if p.FirstTime != "" {
				body += tr(l, "morning.first_timed", "task", quote(l, task), "time", p.FirstTime)
			} else {
				body += tr(l, "morning.first", "task", quote(l, task))
			}
		}
	case KindReminder:
		if p.Dish != "" {
			title = tr(l, thawKey("push_title", p.ThawLink))
			if hide { // что достать и к какой еде — на чужом языке
				hidden = true
			} else {
				body = tr(l, thawKey("push_body", p.ThawLink), "dish", quote(l, clip(p.Dish, maxTitle)), "meal", lowerFirst(p.Meal))
			}
		} else if p.StartAt != "" {
			title = tr(l, "reminder.cook_title", "task", task, "time", p.StartAt)
			body = tr(l, "reminder.cook_body", "time", p.Time)
		} else {
			title = tr(l, "reminder.title", "n", p.Lead, "task", task)
			body = p.Time
		}
		if p.Important {
			body += tr(l, "reminder.important")
		}
	case KindTaskNew:
		// Имя не склоняем («от Анны» не собрать из любого имени) — «Анна: новая задача».
		key := "task_new.today"
		if tomorrow {
			key = "task_new.tomorrow"
		}
		if p.Actor != "" {
			title = tr(l, key+"_by", "actor", p.Actor)
		} else {
			title = tr(l, key)
		}
		body = task
		if hide { // «Анна: новая задача на сегодня» · «15:00 · Откройте…»
			body = ""
		}
		if p.Time != "" {
			body = joinDot(body, p.Time)
		}
	case KindTaskMoved:
		switch {
		case p.Time == "":
			title = tr(l, "task_moved.any", "task", task)
		case tomorrow:
			title = tr(l, "task_moved.tomorrow", "task", task, "time", p.Time)
		default:
			title = tr(l, "task_moved.now", "task", task, "time", p.Time)
		}
		body = tr(l, "task_moved.body", "actor", p.Actor)
	case KindTaskCancelled:
		title = tr(l, "task_cancelled.title")
		if tomorrow {
			body = tr(l, "task_cancelled.tomorrow", "task", task)
		} else {
			body = tr(l, "task_cancelled.today", "task", task)
		}
	case KindListClosed:
		title = tr(l, "list_closed.title")
		body = tr(l, "list_closed.body", "done", p.Done, "total", p.Total)
		if p.Left > 0 {
			body += tr(l, "list_closed.left", "n", p.Left)
		}
	case KindListSent:
		title = tr(l, "list_sent.title", "actor", p.Actor)
		body = trN(l, "list_sent.count", p.Count)
		if len(vis.Items) > 0 {
			body += ": " + plainListN(vis.Items, extra, 4, l)
		}
	case KindListAdded:
		title = tr(l, "list_added.title", "actor", p.Actor)
		body = fmt.Sprintf("+%d", len(p.Items))
		if len(vis.Items) > 0 {
			body += ": " + plainListN(vis.Items, extra, 5, l)
		}
	case KindDigest:
		if p.Done >= p.Total {
			title = tr(l, "digest.all_title", "name", p.Name)
			body = tr(l, "digest.all_body", "done", p.Done, "total", p.Total)
		} else {
			title = tr(l, "digest.title", "name", p.Name, "done", p.Done, "total", p.Total)
			body = tr(l, "digest.not_done", "list", taskList(vis, extra, l, locale))
		}
	case KindLeft:
		title = trN(l, "left.title", p.Count)
		if len(vis.Items) > 0 {
			body = quoteListN(itemTitles(vis, locale), extra, 2, l)
		}
	case KindImportantDone:
		title = tr(l, "important_done.title", "task", task)
		body = tr(l, "important_done.body", "actor", p.Actor, "time", p.At)
	case KindDayOff:
		reason := "weekly"
		switch p.Reason {
		case "holiday", "vacation", "day_off":
			reason = p.Reason
		}
		title = tr(l, "day_off.title", "name", p.Name, "reason", tr(l, "reason."+reason))
		if len(vis.Items) > 0 || extra == 0 {
			body = trN(l, "day_off.body", p.Count, "list", plainListN(vis.Items, extra, 3, l))
		}
	case KindRestTask:
		reason := "weekly"
		switch p.Reason {
		case "holiday", "vacation", "day_off":
			reason = p.Reason
		}
		key := "rest_task.today"
		if tomorrow {
			key = "day_off.title"
		}
		title = tr(l, key, "name", p.Name, "reason", tr(l, "reason."+reason))
		body = task
		if p.Time != "" {
			body += " · " + p.Time
		}
		body = tr(l, "rest_task.body", "task", body)
	case KindMemberJoined:
		if p.Leads { // задачи из формы ставят помощникам: «можно добавлять задачи» ему не про то
			title = tr(l, "team_joined.title", "name", p.Name)
			body = tr(l, "team_joined.body", "name", p.Name)
		} else {
			title = tr(l, "member_joined.title", "name", p.Name)
			body = tr(l, "member_joined.body", "name", p.Name)
		}
	case KindPlanRebuild:
		title, body = tr(l, "plan_rebuild.title"), tr(l, "plan_rebuild.body")
	case KindPrepMissed:
		title, body = tr(l, "prep_missed.title"), tr(l, "prep_missed.body")
	case KindMealTimeKept:
		meal := clip(p.Meal, maxTitle)
		if hide {
			meal, hidden = tr(l, "hidden.task"), true
		}
		title = tr(l, "meal_time.title", "meal", meal, "time", p.Time)
		body = tr(l, "meal_time.body")
	case KindAppConnected:
		title = tr(l, "connected.title")
		body = tr(l, "connected.body", "name", p.Name, "app", p.Title)
	case KindQuietSummary:
		title = tr(l, "quiet.title")
		body = upperFirst(strings.Join(p.Titles, "; "))
		hidden = hidden || p.Hidden
	case KindSupportReply:
		title, body = supportReplyText(l, p)
	case KindQRLogin:
		title, body = tr(l, "qr_login.title"), qrLoginBody(l, p)
	case KindMarkLeft, KindTaskCheck:
		title, body = renderMarks(kind, l, locale, task, hide, vis, extra, p)
	case KindTest:
		title = tr(l, "test.title")
		body = tr(l, "test.body")
	}
	return title, body, hidden
}

// itemTitles — названия задач из Items словами получателя.
func itemTitles(p Params, locale string) []string {
	items := make([]string, len(p.Items))
	for i, it := range p.Items {
		tt := ""
		if i < len(p.ItemTypes) {
			tt = p.ItemTypes[i]
		}
		items[i] = TaskTitle(tt, it, locale)
	}
	return items
}

// SummaryLine — строка для сводки «Пока вы отдыхали»: коротко и с названием задачи.
func SummaryLine(kind Kind, locale string, p Params) string {
	line, _ := summaryLine(kind, locale, p)
	return line
}

// summaryLine — то же; hidden — название на чужом языке скрыто (сводке — строка «Откройте, чтобы прочитать…»).
func summaryLine(kind Kind, locale string, p Params) (string, bool) {
	l := Lang(locale)
	task := quote(l, clip(TaskTitle(p.TaskType, p.Title, locale), 40))
	hide := foreign(p.Lang, l) && p.Title != "" && peopleTitle(p.TaskType)
	if hide {
		task = lowerFirst(tr(l, "hidden.task"))
	}
	switch kind {
	case KindTaskNew:
		if hide { // «новая задача» без названия
			return strings.Trim(tr(l, "summary.task_new", "task", ""), " :"), true
		}
		return tr(l, "summary.task_new", "task", task), false
	case KindTaskCancelled:
		return tr(l, "summary.cancelled", "task", task), hide
	case KindTaskMoved:
		return tr(l, "summary.moved", "task", task, "time", p.Time), hide
	case KindListClosed:
		return tr(l, "summary.list_closed"), false
	case KindListSent:
		return tr(l, "summary.list_sent", "actor", p.Actor), false
	}
	t, b, hidden := render(kind, l, locale, p)
	if kind == KindMemberJoined && !strings.Contains(t, p.Name) {
		return clip(b, 180), hidden // имя только в тексте («Приглашение принято» без имени в сводке ничего не говорит)
	}
	return clip(t, 90), hidden
}

// TaskTitle — название задачи для пуша: у системных задач (еда, уборка, ребёнок)
// заголовок в базе служебный, его переводим.
func TaskTitle(taskType, title, locale string) string {
	l := Lang(locale)
	switch taskType {
	case "meal":
		if i := strings.Index(title, " - "); i > 0 {
			return title[:i]
		}
	case "cleaning":
		zone := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(title, "Уборка"), ":"))
		return tr(l, "task_title.cleaning", "zone", zone)
	case "childcare":
		return tr(l, "task_title.childcare")
	}
	return title
}
