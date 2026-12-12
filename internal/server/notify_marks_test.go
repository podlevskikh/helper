package server

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
)

// Помощник отмечает сделанное (docs/отметка-задач/PRD.md): В — вечерняя просьба отметить, Д — «готово?» после задачи
// и кнопка в уведомлении (POST /notify/done).

const markSat = "2026-12-05" // суббота: рабочий день (выходной у всех — воскресенье)

func markHome(t *testing.T, tag string) (*pushHome, acct) {
	h := newPushHome(t, newEnv(t, 1000), tag, "Анна")
	h.at(markSat + "T05:00")
	mary := h.join("helper", "Мария")
	h.e.db.Model(&models.Membership{}).Where("organization_id = ?", h.o.Org).Update("days_off", "7")
	return h, mary
}

func (h *pushHome) prefs(a acct, body map[string]any) map[string]any {
	h.t.Helper()
	w := h.e.do(req{method: "PUT", path: fmt.Sprintf("/orgs/%d/notification-prefs", h.o.Org), token: a.Token, org: h.o.Org, body: body})
	h.e.expect("настройки", w, 200)
	return h.e.json(w)
}

// watch — проверка очереди без очистки: «готово?» помнит, о чём уже спрашивал и когда.
type watch struct {
	h    *pushHome
	last uint
}

func (w *watch) expect(label string, want ...string) {
	w.h.t.Helper()
	var ns []models.Notification
	w.h.e.db.Where("organization_id = ? AND id > ? AND error IS DISTINCT FROM 'grouped'", w.h.o.Org, w.last).Order("id").Find(&ns)
	if len(ns) > 0 {
		w.last = ns[len(ns)-1].ID
	}
	got := w.h.render(ns)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		w.h.t.Errorf("%s:\n got  %s\n want %s", label, strings.Join(got, "\n      "), strings.Join(want, "\n      "))
	}
}

func (h *pushHome) watch() *watch {
	var last uint
	h.e.db.Model(&models.Notification{}).Select("COALESCE(max(id), 0)").Scan(&last)
	return &watch{h: h, last: last}
}

// markedOn — у человека отметки в эти дни (полдень по UTC: дом в UTC).
func (h *pushHome) markedOn(a acct, days ...string) {
	for _, d := range days {
		at, _ := time.Parse(time.RFC3339, d+"T12:00:00Z")
		h.e.db.Create(&models.TaskMark{OrganizationID: h.o.Org, TaskID: 1, UserID: a.UserID, Role: "helper", Source: "app", Done: true, CreatedAt: at})
	}
}

// MARK-01 (PRD §7): вечером помощнику — что из его задач с прошедшим временем не отмечено; за 30 минут до итога дня.
func TestMarkEveningHelper(t *testing.T) {
	h, mary := markHome(t, "eve")
	food := h.task(h.o, markSat, "Завтрак", "08:00", "normal", mary.UserID)
	h.task(h.o, markSat, "Обед", "13:00", "normal", mary.UserID)
	h.task(h.o, markSat, "Ужин", "19:30", "normal", mary.UserID) // ещё не время
	h.task(h.o, markSat, "Цветы", "", "high", 0)                 // без времени и без исполнителя — тоже её
	h.task(h.o, markSat, "Счета", "10:00", "normal", h.o.UserID) // не её
	h.at(markSat + "T09:00")
	h.done(mary, food)
	h.clear()

	h.tick(markSat + "T18:29")
	h.expect("рано")
	h.tick(markSat + "T18:31")
	h.tick(markSat + "T18:32")
	h.expect("помощнику, один раз", "tasks_left_helper Мария /today | Мария, спасибо за день! | Отметьте, что успели: Цветы, Обед.")
	h.tick(markSat + "T19:01")
	h.expect("итог нанимателю — как раньше, ведущему дом своего «что осталось» нет",
		"day_digest Анна /home | Мария: сделано 1 из 4 | Не сделано: «Цветы», «Обед» и ещё 1")
}

// MARK-02: не приходит, если всё отмечено, в тихие часы и когда выключено.
func TestMarkEveningSkips(t *testing.T) {
	h, mary := markHome(t, "eve2")
	lunch := h.task(h.o, markSat, "Обед", "13:00", "normal", mary.UserID)
	h.clear()

	// Выключила «marks» — не шлём (переключатель виден с 3 дней с отметками).
	h.prefs(mary, map[string]any{"disabled": []string{"marks"}})
	h.tick(markSat + "T18:31")
	h.expect("выключено")
	h.prefs(mary, map[string]any{"disabled": []string{}})

	// Итог нанимателю в 22:00 — просьба в 21:30, в тихих часах помощника.
	h.prefs(h.o, map[string]any{"digest_time": "22:00"})
	h.tick(markSat + "T21:31")
	h.expect("тихие часы")
	h.prefs(h.o, map[string]any{"digest_time": "19:00"})

	// Всё отмечено.
	h.at(markSat + "T14:00")
	h.done(mary, lunch)
	h.clear()
	h.tick(markSat + "T18:34")
	h.expect("всё отмечено")
}

// MARK-03: в выходной помощника вечерней просьбы нет, даже о задачах без исполнителя.
func TestMarkEveningDayOff(t *testing.T) {
	h, mary := markHome(t, "eve3")
	h.task(h.o, markSat, "Цветы", "", "normal", 0)
	h.e.db.Model(&models.Membership{}).Where("user_id = ? AND organization_id = ?", mary.UserID, h.o.Org).Update("days_off", "6")
	h.clear()
	h.tick(markSat + "T18:31")
	h.expect("выходной")
	h.tick(markSat + "T13:00")
	h.clear()
	h.tick(markSat + "T13:46")
	h.expect("и «готово?» в выходной нет")
}

// MARK-04: «готово?» через 45 минут после времени задачи (или её конца); не чаще раза в час, несколько — одним пушем.
func TestTaskCheckTiming(t *testing.T) {
	h, mary := markHome(t, "chk")
	h.task(h.o, markSat, "Завтрак", "10:00", "normal", mary.UserID)
	h.task(h.o, markSat, "Перекус", "10:10", "normal", 0)
	clean := h.task(h.o, markSat, "Уборка", "12:00", "normal", mary.UserID)
	h.e.db.Model(&models.ScheduleTask{}).Where("id = ?", uint(clean)).Update("end_time", "14:00")
	h.task(h.o, markSat, "Полдник", "16:00", "normal", mary.UserID)
	h.task(h.o, markSat, "Прогулка", "16:00", "high", mary.UserID)
	h.task(h.o, markSat, "Без времени", "", "normal", mary.UserID)
	h.task(h.o, markSat, "Позже вечером", "20:30", "normal", mary.UserID) // спросили бы в 21:15 — тихие часы
	h.clear()

	w := h.watch()
	h.tick(markSat + "T10:44")
	w.expect("ещё 44 минуты")
	h.tick(markSat + "T10:45")
	w.expect("через 45 минут", "task_check Мария /task | Мария, уже сделали «Завтрак»? | Нажмите «Да, готово», и Анна будет знать.")
	h.tick(markSat + "T10:55")
	h.tick(markSat + "T11:40")
	w.expect("«Перекус» ждёт: час ещё не прошёл")
	h.tick(markSat + "T11:46")
	w.expect("через час — следующая", "task_check Мария /task | Мария, уже сделали «Перекус»? | Нажмите «Да, готово», и Анна будет знать.",
		"task_reminder Мария /task | Через 15 мин · Уборка | 12:00")
	h.tick(markSat + "T12:46")
	w.expect("«Уборка» до 14:00 — спросим после конца")
	h.tick(markSat + "T14:45")
	w.expect("после end_time", "task_check Мария /task | Мария, уже сделали «Уборка»? | Нажмите «Да, готово», и Анна будет знать.")
	h.tick(markSat + "T16:45")
	w.expect("две сразу — одним пушем без кнопки",
		"task_check Мария /today | Мария, что уже готово? | Полдник, Прогулка. Откройте день и отметьте, что успели.")
	h.tick(markSat + "T17:46")
	h.tick(markSat + "T18:00")
	w.expect("о сгруппированных второй раз не спрашиваем")
	h.tick(markSat + "T21:15")
	w.expect("тихие часы")
}

// MARK-05: правило трёх дней — потом только важные; «checks» включает обычные снова. Отметки отдают marked_days.
func TestTaskCheckThreeDays(t *testing.T) {
	h, mary := markHome(t, "chk3")
	h.task(h.o, markSat, "Обед", "13:00", "normal", mary.UserID)
	h.task(h.o, markSat, "Лекарство", "13:00", "high", mary.UserID)
	h.task(h.o, markSat, "Ужин", "17:00", "normal", mary.UserID)
	h.clear()

	get := func() map[string]any {
		w := h.e.do(req{method: "GET", path: fmt.Sprintf("/orgs/%d/notification-prefs", h.o.Org), token: mary.Token, org: h.o.Org})
		h.e.expect("настройки", w, 200)
		return h.e.json(w)
	}
	switches := func(m map[string]any) []string {
		var out []string
		for _, s := range m["switches"].([]any) {
			out = append(out, s.(string))
		}
		return out
	}
	h.markedOn(mary, "2026-12-01", "2026-12-01", "2026-12-02")
	if p := get(); p["marked_days"] != float64(2) || slices.Contains(switches(p), "checks") {
		t.Fatalf("2 дня: %v", p)
	}
	h.markedOn(mary, "2026-12-03", "2026-12-04")
	p := get()
	if p["marked_days"] != float64(3) || !slices.Contains(switches(p), "marks") || !slices.Contains(switches(p), "checks") {
		t.Fatalf("3 дня и больше: marked_days 3 и переключатели marks, checks; got %v", p)
	}

	h.tick(markSat + "T13:45")
	h.expect("отмечает сама — только важная",
		"task_check Мария /task | Мария, уже сделали «Лекарство»? | Это важная задача. Нажмите «Да, готово», и Анна будет знать.")
	h.prefs(mary, map[string]any{"enabled": []string{"checks"}})
	h.tick(markSat + "T17:45")
	h.expect("включила «готово?» обо всех", "task_check Мария /task | Мария, уже сделали «Ужин»? | Нажмите «Да, готово», и Анна будет знать.")

	w := h.e.do(req{method: "PUT", path: fmt.Sprintf("/orgs/%d/notification-prefs", h.o.Org), token: mary.Token, org: h.o.Org,
		body: map[string]any{"enabled": []string{"morning"}}})
	h.e.expect("enabled — только переключатели «по умолчанию выключено»", w, 400)
}

// MARK-06: «готово?» — только помощникам; о задачах тех, кто ведёт дом, и в доме без помощников не спрашиваем.
func TestTaskCheckRecipients(t *testing.T) {
	h, mary := markHome(t, "chkr")
	h.task(h.o, markSat, "Счета", "10:00", "normal", h.o.UserID)
	h.task(h.o, markSat, "Обед", "13:00", "normal", mary.UserID)
	h.tick(markSat + "T10:00")
	h.clear()
	h.tick(markSat + "T10:45")
	h.expect("задача ведущего дом — не спрашиваем")
}

func TestTaskCheckSolo(t *testing.T) {
	solo := soloHome(t, "chksolo")
	solo.task(solo.o, soloSat, "Обед", "13:00", "normal", solo.o.UserID)
	solo.tick(soloSat + "T13:00")
	solo.clear()
	solo.tick(soloSat + "T13:45")
	solo.expect("дом без помощников")
}

// MARK-07: кнопка в уведомлении — категория, кнопка для браузера и токен; у напоминания — «Уже готово».
func TestDoneActionPayload(t *testing.T) {
	h, mary := markHome(t, "pay")
	h.task(h.o, markSat, "Обед", "13:00", "normal", mary.UserID)
	h.clear()
	h.tick(markSat + "T12:46")
	h.tick(markSat + "T13:45")
	rec := &recordSender{}
	(&notify.Worker{DB: h.e.db, Sender: rec}).SendDue()
	var mine []notify.Message // база общая с другими тестами: только этот дом
	for _, m := range rec.msgs {
		if fmt.Sprint(m.Data["org_id"]) == fmt.Sprint(h.o.Org) {
			mine = append(mine, m)
		}
	}
	if len(mine) != 2 {
		t.Fatalf("ждали напоминание и «готово?», ушло %d", len(mine))
	}
	for _, m := range mine {
		kind := m.Data["kind"].(string)
		tok, _ := m.Data["done_token"].(string)
		if m.CategoryID != kind || tok == "" || len(m.Actions) != 1 || m.Actions[0].Action != notify.DoneAction {
			t.Errorf("%s: категория %q, токен %q, кнопки %v", kind, m.CategoryID, tok, m.Actions)
		}
		want := map[string]string{"task_check": "Да, готово", "task_reminder": "Уже готово"}[kind]
		if m.Actions[0].Title != want {
			t.Errorf("%s: кнопка %q, ждали %q", kind, m.Actions[0].Title, want)
		}
		if strings.Contains(fmt.Sprint(m.Data), "Обед") {
			t.Errorf("в данных пуша лишнее: %v", m.Data)
		}
	}
}

// MARK-08: POST /notify/done — отметка как в приложении, один раз; чужой, испорченный, истёкший токен и завтрашний день — нет.
func TestDoneFromPush(t *testing.T) {
	h, mary := markHome(t, "done")
	pete := h.join("helper", "Петя")
	h.e.db.Model(&models.Membership{}).Where("organization_id = ?", h.o.Org).Update("days_off", "7")
	lunch := h.task(h.o, markSat, "Обед", "13:00", "high", mary.UserID)
	next := h.task(h.o, "2026-12-07", "Обед завтра", "13:00", "normal", mary.UserID) // понедельник
	h.at(markSat + "T14:00")
	h.clear()
	tok := func(task float64, a acct, day string) string {
		return notify.DoneToken(h.e.db, uint(task), a.UserID, day, time.UTC)
	}
	post := func(token string) (int, map[string]any) {
		w := h.e.do(req{method: "POST", path: "/notify/done", body: map[string]any{"token": token}})
		return w.Code, h.e.json(w)
	}
	check := func(label string, token string, code int, errCode string) {
		t.Helper()
		got, js := post(token)
		if got != code || (errCode != "" && js["code"] != errCode) {
			t.Errorf("%s: %d %v, ждали %d %s", label, got, js, code, errCode)
		}
	}

	good := tok(lunch, mary, markSat)
	check("пусто", "", 400, "bad_token")
	check("мусор", "d1.1.2.2026-12-05.9999999999.abc", 400, "bad_token")
	check("испорчена подпись", good[:len(good)-1]+map[bool]string{true: "0", false: "1"}[good[len(good)-1] != '0'], 400, "bad_token")
	check("подменён человек", strings.Replace(good, fmt.Sprintf(".%d.", mary.UserID), fmt.Sprintf(".%d.", pete.UserID), 1), 400, "bad_token")
	check("чужая задача (токен Пети на задачу Марии)", tok(lunch, pete, markSat), 404, "task_not_found")
	check("день не тот", tok(lunch, mary, "2026-12-04"), 404, "task_not_found")
	check("завтрашний день", tok(next, mary, "2026-12-07"), 409, "task_in_future")
	h.at("2026-12-07T00:00")
	check("истёк в конце следующего дня", good, 410, "token_expired")
	h.at(markSat + "T14:00")

	// Смена пароля гасит выданные кнопки.
	h.e.db.Model(&models.User{}).Where("id = ?", mary.UserID).Update("token_version", 5)
	check("после смены пароля", good, 400, "bad_token")
	h.e.db.Model(&models.User{}).Where("id = ?", mary.UserID).Update("token_version", 0)

	code, js := post(good)
	if code != 200 || js["already"] != false {
		t.Fatalf("отметка: %d %v", code, js)
	}
	var task models.ScheduleTask
	h.e.db.First(&task, uint(lunch))
	if !task.Completed || task.CompletedAt == nil {
		t.Fatalf("задача не отмечена: %+v", task)
	}
	h.expect("важная — нанимателю, как при отметке в приложении", "important_done Анна /task | Сделано: Обед | Мария, ЧЧ:ММ")
	code, js = post(good)
	if code != 200 || js["already"] != true {
		t.Fatalf("повтор: %d %v", code, js)
	}
	h.expect("повтор без последствий")
	h.done(mary, lunch) // и в приложении следом: уже отмечена — без второй строки журнала и второго пуша
	h.expect("отметка в приложении после кнопки")
	var marks []models.TaskMark
	h.e.db.Where("task_id = ?", uint(lunch)).Find(&marks)
	if len(marks) != 1 || marks[0].Source != "push" || marks[0].UserID != mary.UserID || marks[0].Role != "helper" {
		t.Fatalf("журнал отметок: %+v", marks)
	}

	// Помощника убрали из дома — кнопка не работает.
	other := h.task(h.o, markSat, "Ужин", "18:00", "normal", mary.UserID)
	h.e.db.Model(&models.Membership{}).Where("user_id = ? AND organization_id = ?", mary.UserID, h.o.Org).Update("status", models.MembershipDisabled)
	check("не в доме", tok(other, mary, markSat), 404, "task_not_found")
}
