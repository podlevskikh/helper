package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/mail"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/social"
)

// Онбординг, волна 1 — сервер (PRD §7 фронта, docs/qa/test-cases.md фронта, область ONB).

const nanny = "nanny"

func planDates(e *env, o acct) (today, tomorrow string) {
	t := clock.OrgToday(e.db, o.Org)
	return t.Format("2006-01-02"), t.AddDate(0, 0, 1).Format("2006-01-02")
}

func planBody(draft, today, tomorrow string) map[string]any {
	every := []int{1, 2, 3, 4, 5, 6, 7}
	return map[string]any{
		"draft_id": draft,
		"people": []map[string]any{
			{"key": nanny, "role": "helper", "label": "няня"},
			{"key": "kids", "role": "none", "label": "дети"},
		},
		"tasks": []map[string]any{
			{"key": "breakfast", "title": "Завтрак", "kind": "food", "time_mode": "exact", "times": []string{"08:30"}, "weekdays": every, "start_date": tomorrow, "person_key": nanny},
			{"key": "lunch", "title": "Обед", "kind": "food", "time_mode": "exact", "times": []string{"13:00"}, "weekdays": every, "start_date": tomorrow, "person_key": nil},
			{"key": "walk", "title": "Прогулка", "kind": "kid", "time_mode": "any", "times": []string{}, "weekdays": every, "start_date": today, "person_key": nanny},
			{"key": "room", "title": "Убрать комнату", "kind": "kid", "time_mode": "any", "weekdays": every, "start_date": tomorrow, "person_key": "kids"},
		},
	}
}

func (e *env) postPlan(o acct, body any) (int, map[string]any) {
	w := e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/plan", o.Org), token: o.Token, org: o.Org, body: body})
	return w.Code, e.json(w)
}

func uintOf(v any) uint { f, _ := v.(float64); return uint(f) }

// ONB-50…52, 56: план сохраняется один раз, еда получает типы блюд, задачи начинаются с start_date, метки на вызывающем.
func TestOnboardingPlan(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("plan")
	today, tomorrow := planDates(e, o)
	draft := "d-" + uniq()

	code, res := e.postPlan(o, planBody(draft, today, tomorrow))
	if code != 201 || res["created"] != true {
		t.Fatalf("план: %d %v", code, res)
	}
	rs, _ := res["routines"].([]any)
	if len(rs) != 4 {
		t.Fatalf("регулярных задач %d: %v", len(rs), res)
	}
	byKey := map[string]map[string]any{}
	for _, x := range rs {
		r := x.(map[string]any)
		byKey[r["key"].(string)] = r
		if uintOf(r["assigned_to_user_id"]) != o.UserID {
			t.Errorf("%v: не на вызывающем", r)
		}
	}
	if byKey["breakfast"]["assignee_label"] != "няня" || byKey["breakfast"]["assignee_key"] != nanny || byKey["lunch"]["assignee_label"] != "" ||
		byKey["room"]["assignee_label"] != "дети" {
		t.Errorf("метки: %v", byKey)
	}
	// Типы блюд «Завтрак» и «Обед» на языке человека (ru), уже существующий не задваивается.
	var types []models.DishType
	e.db.Where("organization_id = ?", o.Org).Order("id").Find(&types)
	if len(types) != 2 || types[0].Name != "Завтрак" || types[1].Name != "Обед" {
		t.Errorf("типы блюд: %+v", types)
	}
	var dishes int64
	e.db.Model(&models.RoutineDish{}).Where("routine_id = ? AND dish_type_id = ?", uintOf(byKey["breakfast"]["id"]), types[0].ID).Count(&dishes)
	if dishes != 1 {
		t.Errorf("у завтрака нет блюда «Завтрак»")
	}

	// Повтор с тем же draft_id (потерялся ответ) — ничего нового, тот же ответ.
	code, again := e.postPlan(o, planBody(draft, today, tomorrow))
	if code != 200 || again["created"] != false || len(again["routines"].([]any)) != 4 {
		t.Errorf("повтор: %d %v", code, again)
	}
	var n int64
	e.db.Model(&models.Routine{}).Where("organization_id = ?", o.Org).Count(&n)
	if n != 4 {
		t.Errorf("после повтора регулярных задач %d", n)
	}

	// Задачи — с start_date: сегодня только прогулка, завтра все четыре; метка видна в задаче дня.
	if ts := e.dayTasks(o, today); len(ts) != 1 || ts[0]["title"] != "Прогулка" || ts[0]["assignee_label"] != "няня" {
		t.Errorf("сегодня: %v", ts)
	}
	ts := e.dayTasks(o, tomorrow)
	if len(ts) != 4 {
		t.Fatalf("завтра: %v", ts)
	}
	if b := findTask(ts, "Завтрак"); b == nil || b["assignee_label"] != "няня" || uintOf(b["assigned_to_user_id"]) != o.UserID {
		t.Errorf("завтрак завтра: %v", b)
	}
	if l := findTask(ts, "Обед"); l == nil || l["assignee_label"] != nil {
		t.Errorf("обед без метки: %v", l)
	}

	// Отказы ничего не создают.
	bad := func(name string, mut func(b map[string]any), wantCode string) {
		t.Helper()
		b := planBody("d-"+uniq(), today, tomorrow)
		mut(b)
		code, m := e.postPlan(o, b)
		if code != 400 || m["code"] != wantCode {
			t.Errorf("%s: %d %v, ждали %s", name, code, m, wantCode)
		}
	}
	task0 := func(b map[string]any) map[string]any { return b["tasks"].([]map[string]any)[0] }
	bad("draft_id", func(b map[string]any) { b["draft_id"] = "a b" }, "bad_draft_id")
	bad("без задач", func(b map[string]any) { b["tasks"] = []map[string]any{} }, "bad_tasks")
	bad("чужая метка", func(b map[string]any) { task0(b)["person_key"] = "driver" }, "bad_person_key")
	bad("роль", func(b map[string]any) { b["people"].([]map[string]any)[0]["role"] = "owner" }, "bad_person")
	bad("дата в прошлом", func(b map[string]any) { task0(b)["start_date"] = "2020-01-01" }, "bad_start_date")
	bad("время", func(b map[string]any) { task0(b)["times"] = []string{"25:00"} }, "bad_time")
	bad("дни", func(b map[string]any) { task0(b)["weekdays"] = []int{0} }, "bad_weekdays")
	bad("вид", func(b map[string]any) { task0(b)["kind"] = "x" }, "bad_kind")
	e.db.Model(&models.Routine{}).Where("organization_id = ?", o.Org).Count(&n)
	if n != 4 {
		t.Errorf("после отказов регулярных задач %d", n)
	}

	// Модератор и помощник план не сохраняют.
	for _, role := range []string{"manager", "helper"} {
		m := e.member(o, role, "plan")
		if code, _ := e.postPlan(m, planBody("d-"+uniq(), today, tomorrow)); code != 403 {
			t.Errorf("%s: %d", role, code)
		}
	}
}

// ONB-53…56: приглашение с меткой и выходными; вступил — несделанные задачи метки его, сделанные остаются.
// Имя позвавшего — только у живой ссылки. Будущее не отметить никому.
func TestOnboardingInviteTakesLabelledTasks(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("label")
	today, tomorrow := planDates(e, o)
	if code, res := e.postPlan(o, planBody("d-"+uniq(), today, tomorrow)); code != 201 {
		t.Fatalf("план: %d %v", code, res)
	}

	// Сегодняшнюю прогулку няни админ уже сделал сам; завтрашнюю отметить нельзя.
	walk := findTask(e.dayTasks(o, today), "Прогулка")
	e.expect("сегодня можно", e.do(req{method: "POST", path: fmt.Sprintf("/helper/api/tasks/%d/complete", uintOf(walk["id"])), token: o.Token, org: o.Org}), 200)
	breakfast := findTask(e.dayTasks(o, tomorrow), "Завтрак")
	w := e.do(req{method: "POST", path: fmt.Sprintf("/helper/api/tasks/%d/complete", uintOf(breakfast["id"])), token: o.Token, org: o.Org})
	if w.Code != 409 || e.json(w)["code"] != "task_in_future" {
		t.Errorf("завтра админу: %d %s", w.Code, w.Body.String())
	}
	var plan models.OnboardingPlan
	e.db.Where("organization_id = ?", o.Org).First(&plan)
	if plan.FirstDoneAt == nil {
		t.Error("первая отметка после плана не записана")
	}

	// Неверные метка и выходные.
	inv := func(body map[string]any) *httpResp {
		w := e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/invites", o.Org), token: o.Token, org: o.Org, body: body})
		return &httpResp{w.Code, e.json(w)}
	}
	if r := inv(map[string]any{"role": "helper", "name": "Мария", "label": "Няня!"}); r.code != 400 || r.body["code"] != "bad_label" {
		t.Errorf("метка: %+v", r)
	}
	for _, d := range [][]int{{8}, {1, 1}, {1, 2, 3, 4, 5, 6, 7}} {
		if r := inv(map[string]any{"role": "helper", "name": "Мария", "days_off": d}); r.code != 400 || r.body["code"] != "bad_days_off" {
			t.Errorf("выходные %v: %+v", d, r)
		}
	}
	r := inv(map[string]any{"role": "helper", "name": "Мария", "label": nanny, "days_off": []int{}})
	if r.code != 201 || r.body["label"] != nanny || fmt.Sprint(r.body["days_off"]) != "[]" {
		t.Fatalf("приглашение: %+v", r)
	}
	token := r.body["token"].(string)
	// То же имя и роль — та же ссылка, выходные обновились.
	if r2 := inv(map[string]any{"role": "helper", "name": "Мария", "label": nanny, "days_off": []int{7}}); r2.code != 200 || r2.body["token"] != token ||
		fmt.Sprint(r2.body["days_off"]) != "[7]" {
		t.Errorf("повтор приглашения: %+v", r2)
	}
	r = inv(map[string]any{"role": "helper", "name": "Мария", "label": nanny, "days_off": []int{}})
	list := e.jsonList(e.do(req{method: "GET", path: fmt.Sprintf("/orgs/%d/invites", o.Org), token: o.Token, org: o.Org}))
	if len(list) != 1 || list[0]["label"] != nanny {
		t.Errorf("список: %v", list)
	}

	// Ссылка: имя позвавшего.
	w = e.do(req{method: "GET", path: "/invites/" + token})
	want := strings.SplitN(o.Email, "@", 2)[0]
	if w.Code != 200 || e.json(w)["inviter_name"] != want {
		t.Errorf("inviter_name: %d %s, ждали %q", w.Code, w.Body.String(), want)
	}

	// Вступила.
	email := "nanny-" + uniq() + "@test.local"
	w = e.do(req{method: "POST", path: "/invites/" + token + "/accept", body: map[string]string{"name": "Мария", "password": "nanny-pass-" + uniq(), "email": email}})
	e.expect("вступила", w, 200)
	h := authAcct(e, e.json(w), email, "")
	h.Org = o.Org

	var mb models.Membership
	e.db.Where("organization_id = ? AND user_id = ?", o.Org, h.UserID).First(&mb)
	if mb.DaysOff != "" {
		t.Errorf("выходные из приглашения: %q", mb.DaysOff)
	}
	var rs []models.Routine
	e.db.Where("organization_id = ?", o.Org).Find(&rs)
	for _, r := range rs {
		switch r.Title {
		case "Завтрак", "Прогулка":
			if r.AssignedToUserID != h.UserID || r.AssigneeKey != "" || r.AssigneeLabel != "" {
				t.Errorf("%s: %+v", r.Title, r)
			}
		case "Убрать комнату":
			if r.AssignedToUserID != o.UserID || r.AssigneeLabel != "дети" {
				t.Errorf("дети: %+v", r)
			}
		default:
			if r.AssignedToUserID != o.UserID {
				t.Errorf("%s: %+v", r.Title, r)
			}
		}
	}
	// Праздники страны не мешают проверке: без них все дни рабочие.
	e.expect("без праздников", e.do(req{method: "PATCH", path: fmt.Sprintf("/orgs/%d/members/%d/schedule-settings", o.Org, h.UserID),
		token: o.Token, org: o.Org, body: map[string]any{"holiday_country": "-"}}), 200)
	if b := findTask(e.dayTasks(h, tomorrow), "Завтрак"); b == nil || uintOf(b["assigned_to_user_id"]) != h.UserID || b["assignee_label"] != nil {
		t.Errorf("завтрак у няни: %v", b)
	}
	// Сделанная сегодня прогулка осталась за админом.
	if w := findTask(e.dayTasks(o, today), "Прогулка"); w == nil || uintOf(w["assigned_to_user_id"]) != o.UserID || w["completed"] != true {
		t.Errorf("сделанная прогулка: %v", w)
	}
	// Помощнику будущее тоже не отметить.
	b := findTask(e.dayTasks(h, tomorrow), "Завтрак")
	w = e.do(req{method: "POST", path: fmt.Sprintf("/helper/api/tasks/%d/complete", uintOf(b["id"])), token: h.Token, org: h.Org})
	if w.Code != 409 || e.json(w)["code"] != "task_in_future" {
		t.Errorf("завтра помощнику: %d %s", w.Code, w.Body.String())
	}
	// Мёртвая ссылка: 410 и без имени.
	w = e.do(req{method: "GET", path: "/invites/" + token})
	if w.Code != 410 || strings.Contains(w.Body.String(), "inviter_name") {
		t.Errorf("мёртвая ссылка: %d %s", w.Code, w.Body.String())
	}
}

type httpResp struct {
	code int
	body map[string]any
}

// ONB-54: вошедший присоединяется по ссылке с меткой (POST /invites/:token/join) — задачи тоже его.
func TestOnboardingJoinSignedIn(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("join")
	today, tomorrow := planDates(e, o)
	if code, _ := e.postPlan(o, planBody("d-"+uniq(), today, tomorrow)); code != 201 {
		t.Fatal("план")
	}
	other := e.owner("other")
	w := e.do(req{method: "POST", path: fmt.Sprintf("/orgs/%d/invites", o.Org), token: o.Token, org: o.Org,
		body: map[string]any{"role": "helper", "label": nanny}})
	e.expect("приглашение", w, 201)
	e.expect("присоединилась", e.do(req{method: "POST", path: "/invites/" + e.json(w)["token"].(string) + "/join", token: other.Token}), 200)
	var n int64
	e.db.Model(&models.Routine{}).Where("organization_id = ? AND assigned_to_user_id = ?", o.Org, other.UserID).Count(&n)
	if n != 2 {
		t.Errorf("задач няни у вступившей: %d", n)
	}
	e.db.Model(&models.ScheduleTask{}).Where("organization_id = ? AND assignee_label = ?", o.Org, "няня").Count(&n)
	if n != 0 {
		t.Errorf("несделанных задач с меткой «няня»: %d", n)
	}
}

// ONB-57: Apple, Google, код без названия дома — «Наш дом» на языке человека.
func TestOnboardingSignupOurHome(t *testing.T) {
	s := newSocialEnv(t, 1000)
	for locale, want := range map[string]string{"ru": "Наш дом", "es": "Nuestra casa", "xx": "Our home"} {
		m, st := s.social(social.Google, "sub-"+uniq(), gmail("our"), nil, nil)
		if st != "signup" {
			t.Fatalf("ждали signup: %v", m)
		}
		w := s.post("/auth/ticket/signup", M{"ticket": m["ticket"], "name": "", "locale": locale}, "")
		s.expect("регистрация "+locale, w, 200)
		a := authAcct(s.env, s.json(w), "", "")
		var name string
		s.db.Raw("SELECT name FROM organizations WHERE id = ?", a.Org).Scan(&name)
		if name != want {
			t.Errorf("%s: дом %q", locale, name)
		}
	}
}

// ONB-58, 59: события — только из списка, поля без личных данных; «Чего не хватило?» — своя тема письма.
func TestOnboardingEventsAndFeedback(t *testing.T) {
	t.Setenv("MAIL_DEV_LOG", "1")
	var mu sync.Mutex
	var sent []mail.Message
	mail.TestHook = func(m mail.Message) { mu.Lock(); sent = append(sent, m); mu.Unlock() }
	t.Cleanup(func() { mail.TestHook = nil })

	e := newEnv(t, 1000)
	o := e.owner("events")
	tag := uniq()
	w := e.do(req{method: "POST", path: "/events", token: o.Token, body: map[string]any{"platform": "ios", "events": []map[string]any{
		{"name": "people_answered", "count": 2, "roles": []string{"nanny", "Мария Иванова", "husband"}, "email": "a@b.c"},
		{"name": "heard_from", "answer": "anna_petrova_1985"}, // не из списка — выброшено
		{"name": "push_offer", "place": "evening_" + tag[:6], "answer": "yes"},
		{"name": "worries_answered", "main": nil, "count": 1.5},
		{"name": "first_done", "hours_from_save": 1}, // только сервер
		{"name": "drop table"},
	}}})
	e.expect("события", w, 204)
	var rows []models.AppEvent
	e.db.Where("name = ? AND props LIKE ?", "push_offer", "%"+tag[:6]+"%").Find(&rows)
	if len(rows) != 1 || rows[0].Platform != "ios" || rows[0].CreatedAt.Minute() != 0 {
		t.Errorf("push_offer: %+v", rows)
	}
	var leaked int64
	e.db.Model(&models.AppEvent{}).Where("props LIKE ?", "%anna_petrova%").Count(&leaked)
	if leaked != 0 {
		t.Error("ответ не из списка сохранился")
	}
	var people models.AppEvent
	e.db.Where("name = ?", "people_answered").Order("id DESC").First(&people)
	var props map[string]any
	_ = json.Unmarshal([]byte(people.Props), &props)
	if fmt.Sprint(props["roles"]) != "[nanny husband]" || props["count"] != 2.0 || props["email"] != nil {
		t.Errorf("people_answered: %s", people.Props)
	}
	var worries models.AppEvent
	e.db.Where("name = ?", "worries_answered").Order("id DESC").First(&worries)
	var wp map[string]any
	_ = json.Unmarshal([]byte(worries.Props), &wp)
	if main, ok := wp["main"]; !ok || main != nil || wp["count"] != nil || wp["v"] != 3.0 {
		t.Errorf("worries_answered: %s", worries.Props) // дробное число выброшено, общие свойства добавлены (ANL-01)
	}
	e.expect("не JSON", e.do(req{method: "POST", path: "/events", token: o.Token, body: "x"}), 400)
	e.expect("без входа", e.do(req{method: "POST", path: "/events", body: map[string]any{"events": []any{}}}), 401)

	e.expect("чего не хватило", e.do(req{method: "POST", path: "/me/feedback", token: o.Token,
		body: map[string]any{"text": "Не хватило напоминаний", "reply": true, "kind": "week7", "platform": "web", "app_version": "1.0.0"}}), 204)
	mu.Lock()
	m := sent[len(sent)-1]
	mu.Unlock()
	if m.Subject != "Чего не хватило: web 1.0.0" || m.ReplyTo != o.Email || !strings.Contains(m.Text, "Чего не хватило, со слов человека:\nНе хватило напоминаний") {
		t.Errorf("письмо: %q %q %s", m.Subject, m.ReplyTo, m.Text)
	}
}

// TOOL-20…22: анкета helperday.app/tool — комментарий к задаче, «раз в 2 недели», разовые задачи первой недели на том,
// кто сохраняет; без повторяющихся задач план с разовыми тоже сохраняется; неверные значения — 400.
func TestOnboardingPlanFromTool(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("tool")
	today, tomorrow := planDates(e, o)
	body := planBody("d-"+uniq(), today, tomorrow)
	tasks := body["tasks"].([]map[string]any)
	tasks[1]["description"] = "  У нас в семье аллергия на орехи. Пожалуйста, проверяйте состав продуктов.  "
	tasks = append(tasks, map[string]any{"key": "zone_fridge", "title": "Холодильник", "kind": "clean", "time_mode": "any",
		"every_n": 14, "start_date": tomorrow, "person_key": nanny})
	body["tasks"] = tasks
	body["one_offs"] = []map[string]any{
		{"date": tomorrow, "title": "Как у нас заведено", "description": "Мы бережём личное друг друга."},
		{"date": tomorrow, "title": "Знакомство с домом: где что лежит."},
	}
	code, res := e.postPlan(o, body)
	if code != 201 {
		t.Fatalf("план: %d %v", code, res)
	}
	if offs, _ := res["one_offs"].([]any); len(offs) != 2 {
		t.Errorf("разовые в ответе: %v", res["one_offs"])
	}
	var lunch, fridge models.Routine
	e.db.Where("organization_id = ? AND title = ?", o.Org, "Обед").First(&lunch)
	e.db.Where("organization_id = ? AND title = ?", o.Org, "Холодильник").First(&fridge)
	if lunch.Description != "У нас в семье аллергия на орехи. Пожалуйста, проверяйте состав продуктов." {
		t.Errorf("комментарий: %q", lunch.Description)
	}
	if fridge.RepeatKind != models.RepeatEveryN || fridge.EveryN != 14 || fridge.Weekdays != "" || fridge.AssigneeKey != nanny {
		t.Errorf("раз в 2 недели: %+v", fridge)
	}
	ts := e.dayTasks(o, tomorrow)
	rules := findTask(ts, "Как у нас заведено")
	if rules == nil || rules["description"] != "Мы бережём личное друг друга." || uintOf(rules["assigned_to_user_id"]) != o.UserID {
		t.Errorf("разовая задача: %v", rules)
	}
	if findTask(ts, "Холодильник") == nil || findTask(e.dayTasks(o, today), "Холодильник") != nil {
		t.Errorf("холодильник должен начаться завтра")
	}

	// Только разовые — тоже план.
	only := map[string]any{"draft_id": "d-" + uniq(), "people": []any{}, "tasks": []any{},
		"one_offs": []map[string]any{{"date": today, "title": "Обсудить договорённости"}}}
	if code, res := e.postPlan(o, only); code != 201 {
		t.Errorf("только разовые: %d %v", code, res)
	}

	bad := func(name string, mut func(b map[string]any), want string) {
		t.Helper()
		b := planBody("d-"+uniq(), today, tomorrow)
		mut(b)
		if code, m := e.postPlan(o, b); code != 400 || m["code"] != want {
			t.Errorf("%s: %d %v, ждали %s", name, code, m, want)
		}
	}
	task0 := func(b map[string]any) map[string]any { return b["tasks"].([]map[string]any)[0] }
	bad("every_n 1", func(b map[string]any) { task0(b)["every_n"] = 1 }, "bad_every_n")
	bad("every_n 61", func(b map[string]any) { task0(b)["every_n"] = 61 }, "bad_every_n")
	bad("длинный комментарий", func(b map[string]any) { task0(b)["description"] = strings.Repeat("я", 2001) }, "bad_description")
	bad("разовая без названия", func(b map[string]any) { b["one_offs"] = []map[string]any{{"date": today, "title": " "}} }, "bad_title")
	bad("разовая в прошлом", func(b map[string]any) { b["one_offs"] = []map[string]any{{"date": "2020-01-01", "title": "x"}} }, "bad_date")
	bad("разовых больше 10", func(b map[string]any) {
		var many []map[string]any
		for i := 0; i < 11; i++ {
			many = append(many, map[string]any{"date": today, "title": "x"})
		}
		b["one_offs"] = many
	}, "bad_one_offs")
}
