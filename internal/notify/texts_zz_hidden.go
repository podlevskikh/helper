package notify

import (
	"strings"
	"unicode/utf8"
)

// Текст людей в пуше на чужом языке — вариант C автоперевода (решение владелицы 14.12.2026). Задачи, блюда, покупки
// пишут люди на своём языке (models/lang.go); на сервере переводчика нет. Если текст написан на другом языке, чем язык
// получателя, в пуш он не идёт: шаблон — на языке получателя, а в конце строка «Откройте, чтобы прочитать по-русски»
// (язык назван — свой, получателя), приложение переведёт на месте. Тот же язык или язык неизвестен (старые записи) —
// всё как раньше. Имена людей не скрываем никогда. Веб-пуш собирается тем же Render.

// baseLang — код языка текста: «uk-UA» → «uk», tl → fil. Незнакомый остаётся собой (в отличие от Lang, где он — en).
func baseLang(code string) string {
	base := strings.ToLower(code)
	if i := strings.IndexAny(base, "-_"); i >= 0 {
		base = base[:i]
	}
	if a, ok := langAliases[base]; ok {
		base = a
	}
	return base
}

// foreign — текст на языке text (пусто — неизвестен) не на языке получателя l.
func foreign(text, l string) bool { return text != "" && baseLang(text) != l }

// mixedLang — языки двух частей одного текста не совпали: такой текст чужой любому получателю.
const mixedLang = "mul"

// MixLang — язык текста из двух частей (блюдо и еда в «Достать из морозилки»): неизвестная часть не в счёт.
func MixLang(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "" || baseLang(a) == baseLang(b):
		return a
	}
	return mixedLang
}

// shown — Params только с пунктами (и их типами), которые можно показать получателю l; extra — сколько скрыто.
func (p Params) shown(l string) (Params, int) {
	if len(p.ItemLangs) == 0 {
		return p, 0
	}
	v := p
	v.Items, v.ItemTypes = nil, nil
	extra := 0
	for i, it := range p.Items {
		tt := ""
		if i < len(p.ItemTypes) {
			tt = p.ItemTypes[i]
		}
		if i < len(p.ItemLangs) && foreign(p.ItemLangs[i], l) && peopleTitle(tt) {
			extra++
			continue
		}
		v.Items, v.ItemTypes = append(v.Items, it), append(v.ItemTypes, tt)
	}
	return v, extra
}

// taskList — «А», «Б» и ещё N для итога дня; все пункты скрыты — «3 задачи».
func taskList(vis Params, extra int, l, locale string) string {
	if len(vis.Items) == 0 && extra > 0 {
		return trN(l, "hidden.tasks", extra)
	}
	return quoteListN(itemTitles(vis, locale), extra, 2, l)
}

// joinDot — «a · b»; пустая часть — без разделителя.
func joinDot(a, b string) string {
	a = strings.TrimSpace(strings.TrimPrefix(a, " · "))
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + " · " + b
}

// peopleTitle — в пуше название задачи этого типа от людей; у «Уход за ребёнком» — слово из каталога (TaskTitle),
// его скрывать незачем.
func peopleTitle(taskType string) bool { return taskType != "childcare" }

// withOpen — текст пуша и строка «Откройте, чтобы прочитать по-…» на языке получателя; обрезается текст, а не строка
// (длинная сводка «Пока было тихо» иначе теряла бы её).
func withOpen(l, body string, max int) string {
	open := tr(l, "hidden.open")
	if body = strings.TrimSpace(body); body != "" {
		body = clip(body, max-utf8.RuneCountInString(open)-len([]rune(" · ")))
	}
	return joinDot(body, open)
}

// Тексты на всех языках (файл texts_zz_*: init после texts_<язык>.go). «Откройте…» называет язык самого получателя. hidden.task — вместо названия задачи
// («Через 15 мин · Задача»), hidden.tasks — когда скрыт весь список.
func init() {
	for l, t := range map[string][3]string{
		"en":  {"Open to read it in English", "Task", "{n} task|{n} tasks"},
		"ru":  {"Откройте, чтобы прочитать по-русски", "Задача", "{n} задача|{n} задачи|{n} задач"},
		"uk":  {"Відкрийте, щоб прочитати українською", "Завдання", "{n} завдання|{n} завдання|{n} завдань"},
		"es":  {"Ábralo para leerlo en español", "Tarea", "{n} tarea|{n} tareas"},
		"el":  {"Ανοίξτε για να το διαβάσετε στα ελληνικά", "Εργασία", "{n} εργασία|{n} εργασίες"},
		"ar":  {"افتح التطبيق لقراءته بالعربية", "مهمة", "لا مهام|مهمة واحدة|مهمتان|{n} مهام|{n} مهمة|{n} مهمة"},
		"id":  {"Buka untuk membacanya dalam bahasa Indonesia", "Tugas", "{n} tugas"},
		"fil": {"Buksan para mabasa sa Filipino", "Gawain", "{n} gawain|{n} gawain"},
		"ne":  {"नेपालीमा पढ्न एप खोल्नुहोस्", "काम", "{n} काम|{n} काम"},
		"si":  {"සිංහලෙන් කියවීමට ඇප් එක විවෘත කරන්න", "වැඩක්", "වැඩ {n}ක්|වැඩ {n}ක්"},
	} {
		catalogs[l]["hidden.open"], catalogs[l]["hidden.task"], catalogs[l]["hidden.tasks"] = t[0], t[1], t[2]
	}
}
