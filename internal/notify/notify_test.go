package notify

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
)

func TestRenderRuEn(t *testing.T) {
	cases := []struct {
		kind   Kind
		locale string
		p      Params
		title  string
		body   string
	}{
		{KindMorning, "ru", Params{Name: "Мария", Count: 7, HighCount: 2, Title: "Завтрак - all", TaskType: "meal", FirstTime: "08:00"},
			"Доброе утро, Мария", "Сегодня 7 задач, 2 важные. Первая в 08:00: «Завтрак»"},
		{KindMorning, "en", Params{Name: "Maria", Count: 1, Title: "Breakfast", FirstTime: "08:00"},
			"Good morning, Maria", "You have 1 task today. “Breakfast” is first, at 08:00"},
		{KindReminder, "ru", Params{Title: "Забрать Соню", Time: "13:00", Lead: 15, Important: true},
			"Через 15 мин · Забрать Соню", "13:00 · важная задача"},
		{KindReminder, "en", Params{Title: "Lunch - all", TaskType: "meal", Time: "13:00", StartAt: "12:15", Lead: 15},
			"Lunch: start cooking at 12:15", "Serve at 13:00"},
		{KindTaskNew, "ru", Params{Title: "Забрать химчистку", Actor: "Анна", Day: "today"},
			"Анна: новая задача на сегодня", "Забрать химчистку"},
		{KindTaskNew, "en", Params{Title: "Dry cleaning", Time: "11:00", Day: "tomorrow"},
			"New task for tomorrow", "Dry cleaning · 11:00"},
		{KindTaskMoved, "en", Params{Title: "Lunch", Time: "14:00", Actor: "Anna", Day: "tomorrow"},
			"Lunch: tomorrow at 14:00", "New time from Anna"},
		{KindTaskCancelled, "ru", Params{Title: "Полить цветы", Day: "today"},
			"Задача отменена", "Полить цветы: сегодня не нужно"},
		{KindListClosed, "ru", Params{Done: 12, Total: 14, Left: 2},
			"Покупки привезли", "Куплено 12 из 14. Ещё 2 в новом списке"},
		{KindListSent, "ru", Params{Actor: "Мария", Count: 5, Items: []string{"молоко", "яйца", "творог", "хлеб", "сыр"}},
			"Мария: список покупок", "5 пунктов: молоко, яйца, творог, хлеб…"},
		{KindListAdded, "en", Params{Actor: "Maria", Items: []string{"bread", "bananas"}},
			"Maria: added to the list", "+2: bread, bananas"},
		{KindDigest, "ru", Params{Name: "Мария", Done: 6, Total: 8, Items: []string{"Ванная", "Полить цветы"}, ItemTypes: []string{"cleaning", "custom"}},
			"Мария: сделано 6 из 8", "Не сделано: «Уборка: Ванная», «Полить цветы»"},
		{KindDigest, "ru", Params{Name: "Лан", Done: 0, Total: 5, Items: []string{"Childcare", "Childcare", "Обед - all", "Ужин - all", "Childcare"}, ItemTypes: []string{"childcare", "childcare", "meal", "meal", "childcare"}},
			"Лан: сделано 0 из 5", "Не сделано: «Уход за ребёнком», «Обед» и ещё 1"},
		{KindDigest, "en", Params{Name: "Maria", Done: 8, Total: 8},
			"Maria: all done", "8 of 8"},
		{KindImportantDone, "ru", Params{Actor: "Мария", Title: "Забрать Соню из школы", At: "15:40"},
			"Сделано: Забрать Соню из школы", "Мария, 15:40"},
		{KindMemberJoined, "en", Params{Name: "Maria"}, "Maria accepted your invite", "You can start adding tasks for them"},
		{KindMemberJoined, "ru", Params{Name: "Мария"}, "Приглашение принято", "Мария уже в команде, можно добавлять задачи"},
		// Имя не склоняем: «Мария: завтра выходной», не «Завтра у Мария».
		{KindRestTask, "ru", Params{Name: "Анна", Reason: "day_off", Title: "Встретить мастера", TaskType: "custom", Time: "15:00", Day: "today"}, "Анна: сегодня отгул", "На вас: Встретить мастера · 15:00"},
		{KindRestTask, "en", Params{Name: "Anna", Reason: "vacation", Title: "Plumber", TaskType: "custom", Day: "tomorrow"}, "Anna is off tomorrow", "Yours now: Plumber"},
		{KindDayOff, "ru", Params{Name: "Мария", Reason: "weekly", Count: 1, Items: []string{"Полить цветы"}}, "Мария: завтра выходной", "На вас 1 задача: Полить цветы"},
		{KindDayOff, "ru", Params{Name: "Мария", Reason: "vacation", Count: 5, Items: []string{"А", "Б", "В", "Г", "Д"}}, "Мария: завтра отпуск", "На вас 5 задач: А, Б, В…"},
		// Причина в английский заголовок не входит: «Tomorrow Maria is a day off» — не по-английски.
		{KindDayOff, "en", Params{Name: "Maria", Reason: "weekly", Count: 2, Items: []string{"Walk", "Iron"}}, "Maria is off tomorrow", "You're covering 2 tasks: Walk, Iron"},
		// NOTIF-45: дом без помощников.
		{KindMorning, "ru", Params{Name: "Анна", Count: 3, HighCount: 1, Title: "Завтрак - all", TaskType: "meal", FirstTime: "08:00", Own: true},
			"Доброе утро, Анна", "На вас сегодня 3 задачи, 1 важная. Первая в 08:00: «Завтрак»"},
		{KindLeft, "ru", Params{Count: 2, Items: []string{"Полить цветы", "Погладить бельё"}}, "На сегодня ещё 2 задачи", "«Полить цветы», «Погладить бельё»"},
		{KindLeft, "en", Params{Count: 2, Items: []string{"Walk", "Iron"}}, "2 tasks left today", "“Walk”, “Iron”"},
		{KindMemberJoined, "en", Params{Name: "Boris", Leads: true}, "Invite accepted", "Boris is on your team now"},
		{KindMemberJoined, "ru", Params{Name: "Борис", Leads: true}, "Приглашение принято", "Борис уже в команде"},
		// Первая задача без времени; украинский — как русский (без тире, NOTIF-47).
		{KindMorning, "en", Params{Name: "Maria", Count: 2, Title: "Iron"}, "Good morning, Maria", "You have 2 tasks today. First: “Iron”"},
		{KindMorning, "uk", Params{Name: "Марія", Count: 1, Title: "Сніданок", FirstTime: "08:00"}, "Доброго ранку, Марія", "Сьогодні 1 завдання. Перше о 08:00: «Сніданок»"},
		{KindTaskMoved, "ru", Params{Title: "Обед", Actor: "Анна", Day: "today"}, "Обед: в течение дня", "Анна: новое время"},
		{KindTaskMoved, "ru", Params{Title: "Обед", Time: "14:00", Actor: "Анна", Day: "today"}, "Обед: теперь в 14:00", "Анна: новое время"},
	}
	for _, c := range cases {
		title, body := Render(c.kind, c.locale, c.p)
		if title != c.title || body != c.body {
			t.Errorf("%s/%s:\n got  %q | %q\n want %q | %q", c.kind, c.locale, title, body, c.title, c.body)
		}
	}
}

func TestQuietSummary(t *testing.T) {
	lines := []string{
		SummaryLine(KindTaskNew, "ru", Params{Title: "Полить цветы", Actor: "Анна"}),
		SummaryLine(KindListClosed, "ru", Params{}),
		SummaryLine(KindTaskCancelled, "ru", Params{Title: "Ванная", TaskType: "cleaning"}),
	}
	title, body := Render(KindQuietSummary, "ru", Params{Titles: lines})
	if title != "Пока было тихо" || body != "Новая задача «Полить цветы»; покупки привезли; отменена «Уборка: Ванная»" {
		t.Errorf("got %q | %q", title, body)
	}
	// В русском имя нового человека только в тексте пуша — в сводке оно всё равно есть.
	for _, l := range []string{"ru", "en", "uk"} {
		if s := SummaryLine(KindMemberJoined, l, Params{Name: "Мария"}) + SummaryLine(KindMemberJoined, l, Params{Name: "Борис", Leads: true}); !strings.Contains(s, "Мария") || !strings.Contains(s, "Борис") {
			t.Errorf("%s: сводка без имени: %q", l, s)
		}
	}
}

// LANG-20: каждый пуш на каждом языке — все подстановки заполнены, заголовок и текст не пустые.
func TestPushesFilled(t *testing.T) {
	base := Params{Actor: "Анна", Name: "Мария", Title: "Обед", Time: "13:00", Day: "today", Lead: 15, Important: true, HighCount: 1, FirstTime: "08:00",
		Items: []string{"А", "Б", "В", "Г", "Д", "Е"}, Done: 1, Total: 3, Left: 2, At: "15:40", Titles: []string{"х", "у"}, Reason: "vacation"}
	kinds := []Kind{KindMorning, KindReminder, KindTaskNew, KindTaskMoved, KindTaskCancelled, KindListClosed, KindListSent, KindListAdded,
		KindDigest, KindDayOff, KindImportantDone, KindMemberJoined, KindQuietSummary, KindTest, KindLeft}
	for l := range catalogs {
		for _, n := range []int{0, 1, 2, 5, 11, 21, 100} {
			for _, k := range kinds {
				for _, p := range []Params{base, {Actor: "Анна", Name: "Мария", Title: "Обед", Day: "tomorrow", Titles: []string{"х"}, Done: 1, Total: 1}} {
					p.Count = n
					if k == KindLeft { // «что осталось» без задач не бывает
						p.Items = base.Items
					}
					// Те же виды в доме без помощников: «на вас» и «вступил не помощник».
					p.Own, p.Leads = n%2 == 1, n%2 == 0
					title, body := Render(k, l, p)
					if title == "" || body == "" && k != KindReminder || strings.ContainsAny(title+body+SummaryLine(k, l, p), "{}|") {
						t.Errorf("%s %s n=%d: %q | %q", l, k, n, title, body)
					}
				}
			}
		}
	}
}

// NOTIF-45: тексты дома без помощников на всех языках — без длинного тире, с формами числа языка.
func TestSoloTextsNoDash(t *testing.T) {
	for l, cat := range catalogs {
		for _, k := range []string{"morning.count_own", "left.title", "team_joined.title", "team_joined.body"} {
			if v := cat[k]; v == "" || strings.Contains(v, "—") {
				t.Errorf("%s %s: %q", l, k, v)
			}
		}
		for _, n := range []int{1, 2, 3, 11, 100} {
			if title, _ := Render(KindLeft, l, Params{Count: n, Items: []string{"А"}}); !strings.Contains(title, fmt.Sprint(n)) && l != "ar" {
				t.Errorf("%s n=%d: %q", l, n, title)
			}
		}
	}
	if title, _ := Render(KindLeft, "ar", Params{Count: 2, Items: []string{"А"}}); title != "بقيت مهمتان لليوم" {
		t.Errorf("ar двойственное: %q", title)
	}
}

func TestPluralIndex(t *testing.T) {
	for n, want := range map[int]int{1: 0, 2: 1, 5: 2, 11: 2, 21: 0, 22: 1, 14: 2} {
		if got := pluralIndex("ru", n); got != want {
			t.Errorf("ru %d: got %d want %d", n, got, want)
		}
	}
	for n, want := range map[int]int{0: 0, 1: 1, 2: 2, 3: 3, 10: 3, 11: 4, 99: 4, 100: 5, 102: 5, 103: 3} {
		if got := pluralIndex("ar", n); got != want {
			t.Errorf("ar %d: got %d want %d", n, got, want)
		}
	}
	if pluralIndex("id", 5) != 0 || pluralIndex("si", 0) != 0 || pluralIndex("es", 0) != 1 || pluralIndex("en", 1) != 0 {
		t.Error("правила числа для id/si/es/en")
	}
}

// LANG-04: у каждого языка пушей — все ключи английского, параметры только из английской строки,
// у форм по числу — столько форм, сколько у языка (ru, uk — 3; id — 1; остальные — 2).
func TestCatalogsComplete(t *testing.T) {
	params := func(s string) map[string]bool {
		m := map[string]bool{}
		for _, p := range strings.Split(s, "{")[1:] {
			if i := strings.Index(p, "}"); i > 0 {
				m[p[:i]] = true
			}
		}
		return m
	}
	// Подстановки, которые есть не во всех языках: их заполняет Render (TestPushesFilled).
	extra := map[string]string{"day_off.title": "reason", "rest_task.today": "reason", "member_joined.body": "name"}
	forms := map[string]int{"ru": 3, "uk": 3, "id": 1, "ar": 6}
	for lang, cat := range catalogs {
		if lang == "en" {
			continue
		}
		for key, en := range catalogEn {
			v, ok := cat[key]
			if !ok {
				t.Errorf("%s: нет ключа %q", lang, key)
				continue
			}
			want := params(en)
			for p := range params(v) {
				if !want[p] && extra[key] != p {
					t.Errorf("%s %q: параметр {%s} не из английской строки", lang, key, p)
				}
			}
			if strings.Contains(en, "|") {
				n := forms[lang]
				if n == 0 {
					n = 2
				}
				if got := len(strings.Split(v, "|")); got != n {
					t.Errorf("%s %q: %d форм вместо %d", lang, key, got, n)
				}
			}
		}
		for key := range cat {
			if _, ok := catalogEn[key]; !ok {
				t.Errorf("%s: лишний ключ %q", lang, key)
			}
		}
	}
}

func TestArabicListSeparator(t *testing.T) {
	_, body := Render(KindListSent, "ar", Params{Actor: "Maria", Count: 2, Items: []string{"milk", "eggs"}})
	if !strings.Contains(body, "milk، eggs") {
		t.Errorf("арабская запятая: %q", body)
	}
}

func TestLang(t *testing.T) {
	for in, want := range map[string]string{"ru": "ru", "uk-UA": "uk", "tl": "fil", "in_ID": "id", "fil": "fil", "de": "en", "": "en", "be": "ru"} {
		if got := Lang(in); got != want {
			t.Errorf("Lang(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestQuietHours(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Nicosia")
	p := DefaultPrefs() // 21:00–07:00
	at := func(h, m int) time.Time { return time.Date(2026, 11, 18, h, m, 0, 0, loc) }
	for _, c := range []struct {
		t     time.Time
		quiet bool
	}{{at(20, 59), false}, {at(21, 0), true}, {at(23, 30), true}, {at(3, 0), true}, {at(6, 59), true}, {at(7, 0), false}, {at(12, 0), false}} {
		if got := p.inQuiet(c.t); got != c.quiet {
			t.Errorf("%s: inQuiet=%v want %v", c.t.Format("15:04"), got, c.quiet)
		}
	}
	if end := p.quietEnd(at(23, 30)); !end.Equal(time.Date(2026, 11, 19, 7, 0, 0, 0, loc)) {
		t.Errorf("quietEnd after 23:30 = %v", end)
	}
	if end := p.quietEnd(at(3, 0)); !end.Equal(at(7, 0)) {
		t.Errorf("quietEnd after 03:00 = %v", end)
	}
	p.QuietEnabled = false
	if p.inQuiet(at(23, 0)) {
		t.Error("quiet hours off but inQuiet")
	}
	day := Prefs{QuietEnabled: true, QuietFrom: "13:00", QuietTo: "15:00"}
	if !day.inQuiet(at(14, 0)) || day.inQuiet(at(15, 0)) {
		t.Error("daytime quiet window")
	}
}

func TestPrefsValidateAndEnabled(t *testing.T) {
	p := DefaultPrefs()
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	p.Disabled = []string{"digest"}
	if p.Enabled(KindDigest) || !p.Enabled(KindListSent) || !p.Enabled(KindMemberJoined) {
		t.Error("Enabled mismatch")
	}
	p.Disabled = []string{"nope"}
	if p.Validate() == nil {
		t.Error("unknown kind accepted")
	}
	p = DefaultPrefs()
	p.MorningTime = "7:30"
	if p.Validate() == nil {
		t.Error("bad time accepted")
	}
	p = DefaultPrefs()
	p.ReminderLeadMin = 7
	if p.Validate() == nil {
		t.Error("bad lead accepted")
	}
}

func TestStartAtAndWithin(t *testing.T) {
	meal := &models.ScheduleTask{TaskType: "meal", Time: "13:00", Recipes: []models.Recipe{{PrepTime: 15, CookTime: 30}, {PrepTime: 10, CookTime: 10}}}
	if got := StartAt(meal); got != "12:15" {
		t.Errorf("StartAt = %q", got)
	}
	if got := StartAt(&models.ScheduleTask{TaskType: "custom", Time: "13:00"}); got != "" {
		t.Errorf("custom StartAt = %q", got)
	}
	loc := time.UTC
	if !within(time.Date(2026, 1, 1, 7, 30, 0, 0, loc), "07:30", 10) || !within(time.Date(2026, 1, 1, 7, 39, 0, 0, loc), "07:30", 10) || within(time.Date(2026, 1, 1, 7, 40, 0, 0, loc), "07:30", 10) {
		t.Error("within window")
	}
}

func TestCalendarDay(t *testing.T) {
	nic, _ := time.LoadLocation("Europe/Nicosia")
	ny, _ := time.LoadLocation("America/New_York")
	for _, d := range []time.Time{
		time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 11, 18, 0, 0, 0, 0, nic),
		time.Date(2026, 11, 18, 0, 0, 0, 0, ny),
	} {
		if got := CalendarDay(d); got != "2026-11-18" {
			t.Errorf("CalendarDay(%v) = %s", d, got)
		}
	}
}

func TestExpoClientRetriesAndAuth(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&calls, 1)
		if r.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("no auth header")
		}
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var msgs []Message
		_ = json.NewDecoder(r.Body).Decode(&msgs)
		out := make([]Ticket, len(msgs))
		for i, m := range msgs {
			if strings.Contains(m.To, "dead") {
				out[i] = Ticket{Status: "error", Message: "not registered"}
				out[i].Details.Error = "DeviceNotRegistered"
			} else {
				out[i] = Ticket{Status: "ok", ID: "t-" + m.To}
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": out})
	}))
	defer srv.Close()
	c := &ExpoClient{BaseURL: srv.URL, AccessToken: "secret", HTTP: srv.Client()}
	tickets, err := c.Send([]Message{{To: "ExponentPushToken[a]"}, {To: "ExponentPushToken[dead]"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(tickets) != 2 || tickets[0].Status != "ok" || tickets[1].Details.Error != "DeviceNotRegistered" {
		t.Errorf("tickets = %+v", tickets)
	}
	if calls != 2 {
		t.Errorf("calls = %d, want retry after 503", calls)
	}
}

func TestExpoClientChunksBy100(t *testing.T) {
	var sizes []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msgs []Message
		_ = json.NewDecoder(r.Body).Decode(&msgs)
		sizes = append(sizes, len(msgs))
		out := make([]Ticket, len(msgs))
		for i := range out {
			out[i] = Ticket{Status: "ok"}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": out})
	}))
	defer srv.Close()
	c := &ExpoClient{BaseURL: srv.URL, HTTP: srv.Client()}
	msgs := make([]Message, 230)
	tickets, err := c.Send(msgs)
	if err != nil || len(tickets) != 230 {
		t.Fatalf("err=%v n=%d", err, len(tickets))
	}
	if len(sizes) != 3 || sizes[0] != 100 || sizes[2] != 30 {
		t.Errorf("chunks = %v", sizes)
	}
}

// TWICE-08: готовое начинают за 20 минут; «Достаньте из морозилки» — своим текстом на всех языках.
func TestStartAtReady(t *testing.T) {
	meal := &models.ScheduleTask{TaskType: "meal", Time: "19:00",
		Recipes: []models.Recipe{{ID: 1, PrepTime: 10, CookTime: 80}, {ID: 2, CookTime: 15}}}
	if got := StartAt(meal); got != "17:30" {
		t.Errorf("готовим: %s", got)
	}
	meal.Batches = []models.BatchView{{Role: models.BatchEat, RecipeID: 1}}
	if got := StartAt(meal); got != "18:40" {
		t.Errorf("греем: %s", got)
	}
	meal.Batches = []models.BatchView{{Role: models.BatchCook, RecipeID: 1}}
	if got := StartAt(meal); got != "17:30" {
		t.Errorf("готовим на два раза: %s", got)
	}
	title, body := Render(KindReminder, "ru", Params{Title: "Достать из морозилки", Time: "20:00", Dish: "Тушёная говядина", Meal: "Ужин"})
	if title != "Достаньте из морозилки" || body != "«Тушёная говядина», завтра на ужин. Переложите в холодильник." {
		t.Errorf("%q %q", title, body)
	}
	for l := range catalogs {
		for _, k := range []string{"thaw.title", "thaw.note", "thaw.push_title", "thaw.push_body"} {
			if catalogs[l][k] == "" || strings.Contains(catalogs[l][k], "—") {
				t.Errorf("%s %s: %q", l, k, catalogs[l][k])
			}
		}
	}
}

// WP-05: часть готовки нужна раньше в тот же день — «начать готовить» от «готово к»; часть «сразу» не греют.
func TestStartAtReadyBy(t *testing.T) {
	dinner := &models.ScheduleTask{TaskType: "meal", Time: "18:30", ReadyBy: "17:30",
		Recipes: []models.Recipe{{ID: 1, PrepTime: 15, CookTime: 45}}}
	if got := StartAt(dinner); got != "16:30" {
		t.Errorf("готово к 17:30: %s", got)
	}
	dinner.ReadyBy = ""
	if got := StartAt(dinner); got != "17:30" {
		t.Errorf("ко времени еды: %s", got)
	}
	kid := &models.ScheduleTask{TaskType: "meal", Time: "17:30", Recipes: []models.Recipe{{ID: 1, PrepTime: 15, CookTime: 45}},
		Batches: []models.BatchView{{Role: models.BatchEat, RecipeID: 1, Place: models.PlaceNow}}}
	if got := StartAt(kid); got != "" {
		t.Errorf("часть «сразу»: %s", got)
	}
	// WP-16: часть ждала готовку дольше двух часов — её убрали в холодильник, греют за 20 минут.
	supper := &models.ScheduleTask{TaskType: "meal", Time: "19:00", Recipes: []models.Recipe{{ID: 1, PrepTime: 15, CookTime: 45}},
		Batches: []models.BatchView{{Role: models.BatchEat, RecipeID: 1, Place: models.PlaceNow, CookTime: "13:00", EatTime: "19:00"}}}
	if got := StartAt(supper); got != "18:40" {
		t.Errorf("часть ждала 6 часов: %s", got)
	}
	supper.Batches[0].CookTime = "17:00" // ровно два часа — горячее
	if got := StartAt(supper); got != "" {
		t.Errorf("часть ждала 2 часа: %s", got)
	}
}

// NOTIF-47: ни в одном пуше ни на одном языке нет длинного тире (голос бренда, docs/brand/voice.md фронта).
// Регрессия 05.12.2026: «{task} — завтра в {time}» и другие в 8 языках.
func TestPushTextsNoLongDash(t *testing.T) {
	for l, cat := range catalogs {
		for k, v := range cat {
			if strings.Contains(v, "—") {
				t.Errorf("%s %s: длинное тире: %q", l, k, v)
			}
		}
	}
}

// WP-01: «Достать из морозилки» с половинками: «2½ порции», «½ serving».
func TestThawNoteHalves(t *testing.T) {
	for _, c := range []struct {
		locale string
		halves int
		want   string
	}{
		{"ru", 4, "«Суп» на завтра, 2 порции."},
		{"ru", 5, "«Суп» на завтра, 2½ порции."},
		{"ru", 1, "«Суп» на завтра, ½ порции."},
		{"ru", 10, "«Суп» на завтра, 5 порций."},
		{"en", 1, "“Суп” for tomorrow, ½ servings."},
		{"en", 2, "“Суп” for tomorrow, 1 serving."},
		{"en", 7, "“Суп” for tomorrow, 3½ servings."},
	} {
		if got := ThawNote(c.locale, "Суп", c.halves, false); !strings.HasPrefix(got, c.want) {
			t.Errorf("ThawNote(%s, %d) = %q, want prefix %q", c.locale, c.halves, got, c.want)
		}
	}
}

// TWICE-09, PRD автоплана 6.6: время еды сменили, готовку «на два раза» оставили — пуш на всех языках.
func TestMealTimeKeptText(t *testing.T) {
	title, body := Render(KindMealTimeKept, "ru", Params{Meal: "Ужин", Time: "20:30", Count: 2})
	if title != "Ужин теперь в 20:30" || body != "Блюда «на несколько раз» остались как были. Проверьте, что готовка успевает." {
		t.Errorf("%q %q", title, body)
	}
	for l := range catalogs {
		for _, k := range []string{"meal_time.title", "meal_time.body"} {
			if catalogs[l][k] == "" || strings.Contains(catalogs[l][k], "—") {
				t.Errorf("%s %s: %q", l, k, catalogs[l][k])
			}
		}
	}
	if prefKey(KindMealTimeKept) != "" || channel(KindMealTimeKept) != "tasks" {
		t.Error("вид пуша: не выключается, канал задач")
	}
}

// WP-28, WP-28a, WP-28b (задача 10 автоплана): «План готов», «Встал сам, изменилось», накануне дня заготовки, гости —
// на всех языках, без длинного тире; не выключаются, канал задач.
func TestWeekPlanScheduleTexts(t *testing.T) {
	for _, c := range []struct {
		kind        Kind
		p           Params
		title, body string
	}{
		{KindPlanReady, Params{PrepDays: 2, Cooks: 6, DayMin: 40, Warnings: 1}, "План недели готов",
			"Дней заготовки: 2 · готовок в днях: 6 · ~40 мин в обычный день · предупреждений: 1. Посмотрите. Если ничего не делать, план встанет сам."},
		{KindPlanReady, Params{Cooks: 5}, "План недели готов",
			"Дней заготовки: 0 · готовок в днях: 5. Посмотрите. Если ничего не делать, план встанет сам."},
		{KindPlanAuto, Params{Count: 3, Items: []string{"Суп", "Плов", "Рагу"}}, "План на неделю встал сам",
			"Изменилось с черновика: «Суп», «Плов» и ещё 1."},
		{KindPlanAuto, Params{Count: 2}, "План на неделю встал сам", "Изменилось блюд с черновика: 2."},
		{KindPlanAuto, Params{}, "План на неделю встал сам", "С черновика ничего не изменилось."},
		{KindPrepEve, Params{Day: "tomorrow"}, "Завтра день заготовки", "Проверьте покупки к нему: «Взять из меню» покажет, что купить."},
		{KindPrepEve, Params{Day: "tomorrow", Count: 3, DayMin: 75}, "Завтра готовка впрок", "Позиций: 3, ~75 мин."}, // PL-B62, дом пачки
		{KindPlanGuests, Params{}, "Порций стало больше", "Список покупок сам не меняется. Добавьте продукты через «Взять из меню»."},
	} {
		title, body := Render(c.kind, "ru", c.p)
		if title != c.title || body != c.body {
			t.Errorf("%s: %q %q", c.kind, title, body)
		}
		if prefKey(c.kind) != "" || channel(c.kind) != "tasks" {
			t.Errorf("%s: вид пуша — не выключается, канал задач", c.kind)
		}
		for l := range catalogs {
			title, body := Render(c.kind, l, c.p)
			if title == "" || body == "" || strings.Contains(title+body, "—") || strings.Contains(title+body, "{") {
				t.Errorf("%s %s: %q %q", c.kind, l, title, body)
			}
		}
	}
	for l := range catalogs {
		for _, k := range []string{"plan.menu", "plan_ready.title", "plan_auto.same", "prep_eve.body", "plan_guests.body"} {
			if _, ok := catalogs[l][k]; !ok {
				t.Errorf("%s: нет %s", l, k)
			}
		}
	}
}

// PL-B44 (CR-07): тексты «Достать заготовку» — только дому пачки; без флага прежние.
func TestThawLinkTexts(t *testing.T) {
	if got := ThawTitle("ru", true); got != "Достать заготовку" {
		t.Errorf("с флагом: %q", got)
	}
	if got := ThawTitle("ru", false); got != "Достать из морозилки" {
		t.Errorf("без флага: %q", got)
	}
	if got := ThawNote("ru", "Суп", 2, true); got != "«Суп» на завтра, 1 порция. Переложите в холодильник, размораживать на столе нельзя. Съесть в течение суток." {
		t.Errorf("текст с флагом: %q", got)
	}
	title, body := Render(KindReminder, "ru", Params{Dish: "Суп", Meal: "Обед", ThawLink: true})
	if title != "Достаньте заготовку" || body != "«Суп», завтра на обед. Переложите в холодильник, размораживать на столе нельзя." {
		t.Errorf("пуш с флагом: %q %q", title, body)
	}
	if !IsThawTitle("Достать заготовку") || !IsThawTitle("Достать из морозилки") || IsThawTitle("Своё") {
		t.Error("IsThawTitle")
	}
	for l, c := range catalogs {
		for _, k := range []string{"thaw.link.title", "thaw.link.note", "thaw.link.push_title", "thaw.link.push_body"} {
			if c[k] == "" {
				t.Errorf("%s: нет %s", l, k)
			}
		}
	}
}
