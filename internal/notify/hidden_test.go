package notify

import (
	"strings"
	"testing"
)

// LANG-54: вариант C — текст людей на другом языке, чем у получателя, в пуш не идёт: шаблон на его языке и
// «Открыть, чтобы прочитать по-…». Тот же язык или неизвестный (старые записи) — как раньше. Имена не скрываем.
func TestPushForeignTextHidden(t *testing.T) {
	type tc struct {
		name        string
		kind        Kind
		locale      string
		p           Params
		title, body string
	}
	ru := func(p Params) Params { p.Lang = "ru"; return p }
	cases := []tc{
		{"task_new чужой", KindTaskNew, "en", ru(Params{Actor: "Tatiana", Title: "Полить цветы", Time: "15:00", Day: "today"}),
			"Tatiana: new task for today", "15:00 · Open to read it in English"},
		{"task_new без времени", KindTaskNew, "en", ru(Params{Actor: "Tatiana", Title: "Полить цветы", Day: "tomorrow"}),
			"Tatiana: new task for tomorrow", "Open to read it in English"},
		{"task_new свой", KindTaskNew, "ru", ru(Params{Actor: "Татьяна", Title: "Полить цветы", Time: "15:00", Day: "today"}),
			"Татьяна: новая задача на сегодня", "Полить цветы · 15:00"},
		{"task_new неизвестный", KindTaskNew, "en", Params{Actor: "Tatiana", Title: "Полить цветы", Time: "15:00", Day: "today"},
			"Tatiana: new task for today", "Полить цветы · 15:00"},
		{"task_new регион языка", KindTaskNew, "ru-RU", Params{Actor: "Татьяна", Title: "Полить цветы", Day: "today", Lang: "ru"},
			"Татьяна: новая задача на сегодня", "Полить цветы"},
		{"reminder чужой", KindReminder, "en", ru(Params{Title: "Полить цветы", Time: "15:00", Lead: 15}),
			"In 15 min · Task", "15:00 · Open to read it in English"},
		{"reminder свой", KindReminder, "ru", ru(Params{Title: "Полить цветы", Time: "15:00", Lead: 15}),
			"Через 15 мин · Полить цветы", "15:00"},
		{"reminder важная чужая", KindReminder, "en", ru(Params{Title: "Полить цветы", Time: "15:00", Lead: 15, Important: true}),
			"In 15 min · Task", "15:00 · important task · Open to read it in English"},
		{"thaw чужой", KindReminder, "en", ru(Params{Title: "Достать из морозилки", Dish: "Голубцы", Meal: "Обед", Time: "20:00"}),
			"Take out a frozen meal", "Open to read it in English"},
		{"thaw смешанный", KindReminder, "ru", Params{Dish: "Голубцы", Meal: "Lunch", Lang: MixLang("ru", "en")},
			"Достаньте заготовку", "Откройте, чтобы прочитать по-русски"},
		{"thaw свой", KindReminder, "ru", Params{Dish: "Голубцы", Meal: "Обед", Lang: MixLang("ru", "")},
			"Достаньте заготовку", "«Голубцы», завтра на обед. Переложите в холодильник, размораживать на столе нельзя."},
		{"list_added чужие", KindListAdded, "en", Params{Actor: "Олег", Items: []string{"Молоко", "Хлеб"}, ItemLangs: []string{"ru", "ru"}},
			"Олег: added to the list", "+2 · Open to read it in English"},
		{"list_added частично", KindListAdded, "en", Params{Actor: "Oleg", Items: []string{"Молоко", "Feta"}, ItemLangs: []string{"ru", "en"}},
			"Oleg: added to the list", "+2: Feta and 1 more · Open to read it in English"},
		{"list_added свой и неизвестный", KindListAdded, "en", Params{Actor: "Oleg", Items: []string{"Milk", "Bread"}, ItemLangs: []string{"en", ""}},
			"Oleg: added to the list", "+2: Milk, Bread"},
		{"digest все чужие", KindDigest, "en", Params{Name: "Мария", Done: 1, Total: 4, Items: []string{"А", "Б", "В"}, ItemLangs: []string{"ru", "ru", "ru"}},
			"Мария: 1 of 4 done", "Not done: 3 tasks · Open to read it in English"},
		{"digest частично", KindDigest, "en", Params{Name: "Maria", Done: 1, Total: 4, Items: []string{"Ironing", "Глажка", "Окна"}, ItemLangs: []string{"en", "ru", "ru"}},
			"Maria: 1 of 4 done", "Not done: “Ironing” and 2 more · Open to read it in English"},
		{"digest свой", KindDigest, "ru", Params{Name: "Мария", Done: 1, Total: 3, Items: []string{"Глажка", "Окна"}, ItemLangs: []string{"ru", "ru"}},
			"Мария: сделано 1 из 3", "Не сделано: «Глажка», «Окна»"},
		{"уход за ребёнком — слово каталога", KindReminder, "en", ru(Params{Title: "Уход за ребёнком", TaskType: "childcare", Time: "15:00", Lead: 15}),
			"In 15 min · Childcare", "15:00"},
		{"имя не скрываем", KindMemberJoined, "en", Params{Name: "Мария", Lang: "ru"},
			"Мария accepted your invite", "You can start adding tasks for them"},
	}
	for _, c := range cases {
		title, body := Render(c.kind, c.locale, c.p)
		if title != c.title || body != c.body {
			t.Errorf("%s:\n got %q | %q\nwant %q | %q", c.name, title, body, c.title, c.body)
		}
	}
}

// Строка «Откройте…» и замены есть на всех языках пушей и называют язык получателя; каждый вид со скрытым текстом
// собирается без пустых подстановок.
func TestPushHiddenAllLangs(t *testing.T) {
	names := map[string]string{"en": "English", "ru": "по-русски", "uk": "українською", "es": "español", "el": "ελληνικά",
		"ar": "بالعربية", "id": "Indonesia", "fil": "Filipino", "ne": "नेपाली", "si": "සිංහල"}
	kinds := []Kind{KindMorning, KindReminder, KindTaskNew, KindTaskMoved, KindTaskCancelled, KindListSent, KindListAdded,
		KindDigest, KindDayOff, KindRestTask, KindImportantDone, KindLeft, KindMarkLeft, KindTaskCheck, KindMealTimeKept, KindPlanAuto}
	for l := range catalogs {
		open := catalogs[l]["hidden.open"]
		if open == "" || catalogs[l]["hidden.task"] == "" || catalogs[l]["hidden.tasks"] == "" || !strings.Contains(open, names[l]) {
			t.Errorf("%s: строки варианта C: %q", l, open)
		}
		other := "ru"
		if l == "ru" {
			other = "en"
		}
		for _, k := range kinds {
			for _, items := range [][]string{{"А", "Б", "В"}, {"А"}} {
				langs := make([]string, len(items))
				for i := range langs {
					langs[i] = other
				}
				p := Params{Actor: "Анна", Name: "Мария", Title: "Глажка", Meal: "Обед", Time: "13:00", Day: "today", Lead: 15,
					Done: 1, Total: 4, Count: len(items), Items: items, ItemLangs: langs, Lang: other, Reason: "vacation"}
				title, body := Render(k, l, p)
				line := SummaryLine(k, l, p)
				if title == "" || !strings.Contains(body, open) || strings.ContainsAny(title+body+line, "{}|") ||
					strings.Contains(title+body+line, "Глажка") || strings.Contains(title+body, "«А»") {
					t.Errorf("%s %s %d: %q | %q | %q", l, k, len(items), title, body, line)
				}
			}
		}
	}
}

// Сводка «Пока было тихо»: строка о задаче на чужом языке — без названия, в конце «Откройте…».
func TestQuietSummaryHidden(t *testing.T) {
	line, hidden := summaryLine(KindTaskNew, "en", Params{Title: "Полить цветы", Lang: "ru"})
	if line != "new task" || !hidden {
		t.Errorf("строка: %q %v", line, hidden)
	}
	line2, h2 := summaryLine(KindTaskMoved, "en", Params{Title: "Water", Time: "10:00", Lang: "en"})
	if line2 != "“Water” at 10:00" || h2 {
		t.Errorf("своя строка: %q %v", line2, h2)
	}
	_, body := Render(KindQuietSummary, "en", Params{Titles: []string{line, line2}, Hidden: true})
	if body != "New task; “Water” at 10:00 · Open to read it in English" {
		t.Errorf("сводка: %q", body)
	}
}

// Длинный текст обрезается до строки «Откройте…», а не вместе с ней.
func TestPushOpenLineKept(t *testing.T) {
	long := []string{strings.Repeat("а", 80), strings.Repeat("б", 80), strings.Repeat("в", 80)}
	_, body := Render(KindQuietSummary, "en", Params{Titles: long, Hidden: true})
	if !strings.HasSuffix(body, " · Open to read it in English") || len([]rune(body)) > 180 {
		t.Errorf("%d: %q", len([]rune(body)), body)
	}
}
