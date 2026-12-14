package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
)

// Автоперевод (решение владелицы 14.12.2026): язык автора у текстов людей, языки дома, вариант C пушей, метрики.

func setLocale(e *env, a acct, l string) {
	e.t.Helper()
	if err := e.db.Model(&models.User{}).Where("id = ?", a.UserID).Update("locale", l).Error; err != nil {
		e.t.Fatal(err)
	}
}

// langOf — "lang" из ответа: нет ключа — "<none>".
func langOf(m map[string]any) string {
	if v, ok := m["lang"]; ok {
		return fmt.Sprint(v)
	}
	return "<none>"
}

// LANG-50: язык автора ставится при создании и при правке текста (задача, покупка, рецепт, тип блюда, категория,
// регулярная задача); правка времени, количества или ккал его не меняет; неизвестный — ключа "lang" нет.
func TestAuthorLangOnWrites(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("lang-write") // locale ru
	h := e.member(o, "helper", "lang-write")
	setLocale(e, h, "fil")
	date := time.Now().UTC().Format("2006-01-02")

	// Задача: создала — ru; правка только времени — ru; правка названия с английским интерфейсом — en.
	w := e.do(req{method: "POST", path: "/admin/api/custom-tasks", token: o.Token, org: o.Org,
		body: map[string]any{"date": date, "title": "Полить цветы", "time": "10:00"}})
	e.expect("задача", w, 201)
	task := e.json(w)
	if langOf(task) != "ru" {
		t.Errorf("задача: lang %s, ждали ru", langOf(task))
	}
	id := task["id"].(float64)
	put := func(title, at string) map[string]any {
		w := e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/tasks/%.0f", id), token: o.Token, org: o.Org,
			body: map[string]any{"title": title, "time": at, "description": ""}})
		e.expect("правка задачи", w, 200)
		return e.json(w)
	}
	if got := langOf(put("Полить цветы", "11:00")); got != "ru" {
		t.Errorf("правка времени: lang %s, ждали ru", got)
	}
	setLocale(e, o, "en")
	if got := langOf(put("Water the plants", "11:00")); got != "en" {
		t.Errorf("правка названия: lang %s, ждали en", got)
	}
	setLocale(e, o, "ru")

	// Неизвестный язык (записано до этой версии) — ключа нет.
	e.db.Model(&models.ScheduleTask{}).Where("id = ?", uint(id)).Update("lang", nil)
	w = e.do(req{method: "GET", path: fmt.Sprintf("/admin/api/tasks/%.0f", id), token: o.Token, org: o.Org})
	e.expect("задача без языка", w, 200)
	if strings.Contains(w.Body.String(), `"lang"`) {
		t.Errorf("lang null попал в JSON: %.300s", w.Body.String())
	}

	// Покупка: помощник (fil) вписал — fil; количество — fil; переименовала владелица (ru) — ru.
	w = e.do(req{method: "POST", path: "/helper/api/shopping/items", token: h.Token, org: o.Org,
		body: map[string]any{"client_id": uniq(), "item": "Feta", "quantity": "200 г"}})
	e.expect("покупка", w, 201)
	item := e.json(w)
	if langOf(item) != "fil" {
		t.Errorf("покупка: lang %s, ждали fil", langOf(item))
	}
	patch := func(by acct, body map[string]any) map[string]any {
		w := e.do(req{method: "PATCH", path: fmt.Sprintf("/helper/api/shopping/items/%.0f", item["id"].(float64)), token: by.Token, org: o.Org, body: body})
		e.expect("правка покупки", w, 200)
		return e.json(w)
	}
	if got := langOf(patch(o, map[string]any{"quantity": "300 г"})); got != "fil" {
		t.Errorf("покупка, количество: lang %s, ждали fil", got)
	}
	if got := langOf(patch(o, map[string]any{"item": "Брынза"})); got != "ru" {
		t.Errorf("покупка, название: lang %s, ждали ru", got)
	}
	w = e.do(req{method: "GET", path: "/helper/api/shopping", token: h.Token, org: o.Org})
	if !strings.Contains(w.Body.String(), `"lang":"ru"`) {
		t.Errorf("список покупок без lang: %.300s", w.Body.String())
	}

	// Рецепт: создала — ru; ккал — ru; текст поправил помощник (fil) — fil.
	w = e.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org,
		body: map[string]any{"name": "Сырники", "ingredients": "Творог — 200 г", "lang": "es"}})
	e.expect("рецепт", w, 201)
	rec := e.json(w)
	if langOf(rec) != "ru" {
		t.Errorf("рецепт: lang %s, ждали ru (язык из тела не берём)", langOf(rec))
	}
	upd := func(by acct, body map[string]any) map[string]any {
		w := e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/recipes/%.0f", rec["id"].(float64)), token: by.Token, org: o.Org, body: body})
		e.expect("правка рецепта", w, 200)
		return e.json(w)
	}
	if got := langOf(upd(o, map[string]any{"name": "Сырники", "ingredients": "Творог — 200 г", "kcal": 300})); got != "ru" {
		t.Errorf("рецепт, ккал: lang %s, ждали ru", got)
	}
	if got := langOf(upd(h, map[string]any{"name": "Sirniki", "ingredients": "Tvorog — 200 g"})); got != "fil" {
		t.Errorf("рецепт, текст: lang %s, ждали fil", got)
	}

	// Тип блюда и категория: создала — ru; переименовала с английским — en.
	w = e.do(req{method: "POST", path: "/admin/api/dish-types", token: o.Token, org: o.Org, body: map[string]any{"name": "Запеканки"}})
	e.expect("тип блюда", w, 201)
	dt := e.json(w)
	if langOf(dt) != "ru" {
		t.Errorf("тип блюда: lang %s", langOf(dt))
	}
	setLocale(e, o, "en")
	w = e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/dish-types/%.0f", dt["id"].(float64)), token: o.Token, org: o.Org, body: map[string]any{"name": "Bakes"}})
	e.expect("тип блюда, имя", w, 200)
	if got := langOf(e.json(w)); got != "en" {
		t.Errorf("тип блюда, имя: lang %s", got)
	}
	w = e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/task-categories", o.Org), token: o.Token, org: o.Org, body: map[string]any{"name": "Garden"}})
	e.expect("категория", w, 201)
	if got := langOf(e.json(w)); got != "en" {
		t.Errorf("категория: lang %s", got)
	}

	// Регулярная задача: создала с английским — en; комментарий с русским — ru, и задачи дня берут его.
	w = e.do(req{method: "POST", path: "/admin/api/routines", token: o.Token, org: o.Org, body: map[string]any{
		"kind": "clean", "title": "Kitchen", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7}, "start_date": date,
		"time_mode": "any", "assigned_to_user_id": h.UserID}})
	e.expect("регулярная", w, 201)
	rt := e.json(w)
	if langOf(rt) != "en" {
		t.Errorf("регулярная: lang %s", langOf(rt))
	}
	rtID := uint(rt["id"].(float64))
	var dayTask models.ScheduleTask
	if e.db.Where("routine_id = ?", rtID).First(&dayTask).Error != nil || models.LangStr(dayTask.Lang) != "en" {
		t.Errorf("задача дня регулярной: lang %q", models.LangStr(dayTask.Lang))
	}
	setLocale(e, o, "ru")
	body := map[string]any{"kind": "clean", "title": "Kitchen", "description": "Плита и раковина", "repeat_kind": "weekdays",
		"weekdays": []int{1, 2, 3, 4, 5, 6, 7}, "start_date": date, "time_mode": "any", "assigned_to_user_id": h.UserID}
	w = e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/routines/%d", rtID), token: o.Token, org: o.Org, body: body})
	e.expect("регулярная, комментарий", w, 200)
	if got := langOf(e.json(w)); got != "ru" {
		t.Errorf("регулярная, комментарий: lang %s", got)
	}
}

// LANG-51: языки людей дома — в /members у каждого (locale) и в настройках дома для всех (member_langs).
func TestHomeMemberLangs(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("lang-home") // ru
	h := e.member(o, "helper", "lang-home")
	setLocale(e, h, "ne")
	w := e.do(req{method: "GET", path: fmt.Sprintf("/orgs/%d/members", o.Org), token: o.Token, org: o.Org})
	e.expect("команда", w, 200)
	got := map[uint]string{}
	for _, m := range e.jsonList(w) {
		got[uint(m["user_id"].(float64))] = fmt.Sprint(m["locale"])
	}
	if got[o.UserID] != "ru" || got[h.UserID] != "ne" {
		t.Errorf("locale в команде: %v", got)
	}
	w = e.do(req{method: "GET", path: fmt.Sprintf("/orgs/%d/settings", o.Org), token: h.Token, org: o.Org})
	e.expect("настройки дома помощнику", w, 200)
	var s struct {
		MemberLangs []string `json:"member_langs"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	if strings.Join(s.MemberLangs, ",") != "ne,ru" {
		t.Errorf("member_langs: %v", s.MemberLangs)
	}
}

// LANG-52: задача на русском у помощника с английским интерфейсом — пуш без её названия, со строкой «Open to read
// it in English»; у помощника с русским — с названием. Язык задачи едет в очереди (params.lang).
func TestPushHidesForeignTask(t *testing.T) {
	e := newEnv(t, 1000)
	ph := newPushHome(t, e, "lang-push", "Татьяна")
	en := ph.join("helper", "Mary")
	setLocale(e, en, "en")
	ru := ph.join("helper", "Оля")
	ph.clear()
	ph.task(ph.o, time.Now().UTC().Format("2006-01-02"), "Полить цветы", "15:00", "", 0)
	var ns []models.Notification
	e.db.Where("organization_id = ? AND kind = ?", ph.o.Org, notify.KindTaskNew).Find(&ns)
	seen := 0
	for _, n := range ns {
		var p notify.Params
		_ = json.Unmarshal([]byte(n.Params), &p)
		if p.Lang != "ru" {
			t.Errorf("params.lang: %q", p.Lang)
		}
		var u models.User
		e.db.First(&u, n.UserID)
		title, body := notify.Render(notify.KindTaskNew, u.Locale, p)
		switch n.UserID {
		case en.UserID:
			seen++
			if title != "Татьяна: new task for today" || body != "15:00 · Open to read it in English" {
				t.Errorf("en: %q | %q", title, body)
			}
		case ru.UserID:
			seen++
			if !strings.Contains(body, "Полить цветы") {
				t.Errorf("ru: %q | %q", title, body)
			}
		}
	}
	if seen != 2 {
		t.Errorf("пушей task_new помощникам: %d из 2", seen)
	}
}

// LANG-53: новые события и счётчики автоперевода проходят белый список; «Показать оригинал» с неизвестным местом —
// без места.
func TestTranslateEventsWhitelist(t *testing.T) {
	e := newEnv(t, 1000)
	sink := withSink(t)
	o := e.owner("lang-events")
	send := func(evs ...map[string]any) {
		e.expect("события", e.do(req{method: "POST", path: "/events", token: o.Token, org: o.Org, body: map[string]any{"events": evs}}), 204)
	}
	send(map[string]any{"name": "translate_original", "place": "dayoff"})
	if ev, ok := sink.find("translate_original", byUser(o.UserID)); !ok || ev.Props["place"] != "dayoff" {
		t.Errorf("translate_original: %v %v", ok, ev.Props)
	}
	send(map[string]any{"name": "translate_original", "place": "Мой день"},
		map[string]any{"name": "translate_used", "place": "stock", "method": "google", "result": "ok"},
		map[string]any{"name": "usage_summary", "days": 1, "translated_auto": 12, "translate_failed": 2, "translate_unavailable": 1})
	if ev, _ := sink.find("translate_original", byUser(o.UserID)); ev.Props["place"] != nil {
		t.Errorf("translate_original не из списка: %v", ev.Props)
	}
	if ev, _ := sink.find("translate_used", byUser(o.UserID)); ev.Props["place"] != "stock" {
		t.Errorf("translate_used.place: %v", ev.Props)
	}
	ev, _ := sink.find("usage_summary", byUser(o.UserID))
	if ev.Props["translated_auto"] != 12 || ev.Props["translate_failed"] != 2 || ev.Props["translate_unavailable"] != 1 {
		t.Errorf("usage_summary: %v", ev.Props)
	}
}
