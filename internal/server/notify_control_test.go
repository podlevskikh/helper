package server

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/handlers"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
)

// pushHome — дом для проверки пушей по времени: пояс UTC, у всех телефоны, люди названы по-русски.
type pushHome struct {
	e     *env
	t     *testing.T
	o     acct
	names map[uint]string
}

func newPushHome(t *testing.T, e *env, tag, name string) *pushHome {
	h := &pushHome{e: e, t: t, o: e.owner(tag), names: map[uint]string{}}
	e.db.Model(&models.Organization{}).Where("id = ?", h.o.Org).Update("timezone", "UTC")
	h.add(h.o, name)
	return h
}

// add — человеку имя и телефон.
func (h *pushHome) add(a acct, name string) acct {
	h.names[a.UserID] = name
	h.e.db.Model(&models.User{}).Where("id = ?", a.UserID).Updates(map[string]any{"name": name, "locale": "ru"})
	h.e.db.Model(&models.Membership{}).Where("user_id = ? AND organization_id = ?", a.UserID, h.o.Org).Update("display_name", "")
	h.e.db.Create(&models.PushDevice{UserID: a.UserID, Token: "ExponentPushToken[" + uniq() + "]", Platform: "ios", LastSeenAt: time.Now()})
	return a
}

func (h *pushHome) join(role, name string) acct { return h.add(h.e.member(h.o, role, "push"), name) }

// at — «сейчас» для сервера и отправщика.
func (h *pushHome) at(ts string) {
	h.t.Helper()
	n := withNow(h.t, ts+":00Z")
	was := notify.Now
	notify.Now = func() time.Time { return n }
	h.t.Cleanup(func() { notify.Now = was })
}

func (h *pushHome) tick(ts string) {
	h.t.Helper()
	h.at(ts)
	(&notify.Worker{DB: h.e.db, EnsureDay: handlers.EnsureDay(h.e.db)}).ScheduleTimed()
}

func (h *pushHome) task(by acct, date, title, at, priority string, to uint) float64 {
	h.t.Helper()
	body := map[string]any{"date": date, "title": title, "time": at, "priority": priority}
	if to != 0 {
		body["assigned_to_user_id"] = to
	}
	w := h.e.do(req{method: "POST", path: "/admin/api/custom-tasks", token: by.Token, org: h.o.Org, body: body})
	h.e.expect("задача "+title, w, 201)
	return h.e.json(w)["id"].(float64)
}

func (h *pushHome) done(by acct, id float64) {
	h.t.Helper()
	h.e.expect("отметка", h.e.do(req{method: "POST", path: fmt.Sprintf("/helper/api/tasks/%.0f/complete", id), token: by.Token, org: h.o.Org}), 200)
}

func (h *pushHome) clear() {
	h.e.db.Where("organization_id = ?", h.o.Org).Delete(&models.Notification{})
}

// lines — очередь дома строками «вид кому адрес | заголовок | текст», по алфавиту.
func (h *pushHome) lines() []string {
	var ns []models.Notification
	// «grouped» — служебные строки «об этой задаче уже спросили вместе с другими» (notify/marks.go), не пуши.
	h.e.db.Where("organization_id = ? AND error IS DISTINCT FROM 'grouped'", h.o.Org).Find(&ns)
	return h.render(ns)
}

// render — уведомления строками «вид кому адрес | заголовок | текст», по алфавиту.
func (h *pushHome) render(ns []models.Notification) []string {
	out := []string{}
	for _, n := range ns {
		var p notify.Params
		_ = json.Unmarshal([]byte(n.Params), &p)
		if p.At != "" { // время отметки — настоящее, не из теста
			p.At = "ЧЧ:ММ"
		}
		title, body := notify.Render(notify.Kind(n.Kind), "ru", p)
		url := n.URL
		if i := strings.IndexByte(url, '?'); i >= 0 {
			url = url[:i]
		}
		if strings.HasPrefix(url, "/task/") {
			url = "/task"
		}
		out = append(out, fmt.Sprintf("%s %s %s | %s | %s", n.Kind, h.names[n.UserID], url, title, body))
	}
	slices.Sort(out)
	return out
}

// expect — в очереди ровно эти строки; после проверки очищаем.
func (h *pushHome) expect(label string, want ...string) {
	h.t.Helper()
	got := h.lines()
	slices.Sort(want)
	if !slices.Equal(got, want) {
		h.t.Errorf("%s:\n got  %s\n want %s", label, strings.Join(got, "\n      "), strings.Join(want, "\n      "))
	}
	h.clear()
}

// NOTIF-30: контроль — в доме с помощником очередь та же, что до уведомлений в доме без помощников.
// Тест использует только то, что было раньше: его можно прогнать и на прежнем коде.
func TestPushHomeWithHelperUnchanged(t *testing.T) {
	const sat = "2026-12-05"
	e := newEnv(t, 1000)
	h := newPushHome(t, e, "ctl", "Анна")
	h.at(sat + "T05:00")
	mary := h.join("helper", "Мария")
	e.db.Model(&models.Membership{}).Where("organization_id = ?", h.o.Org).Update("days_off", "7")
	h.clear()
	food := h.task(h.o, sat, "Завтрак", "08:00", "high", mary.UserID)
	h.task(h.o, sat, "Забрать посылку", "15:00", "normal", 0)
	h.task(h.o, sat, "Счета", "16:00", "normal", h.o.UserID)
	gone := h.task(h.o, sat, "Лишнее", "", "normal", 0)
	h.e.routine(h.o, map[string]any{"kind": "other", "title": "Цветы", "repeat_kind": "every_n", "every_n": 1, "time_mode": "any", "assigned_to_user_id": mary.UserID})
	h.expect("поставили",
		"task_new Мария /task | Анна: новая задача на сегодня | Завтрак · 08:00",
		"task_new Мария /task | Анна: новая задача на сегодня | Забрать посылку · 15:00",
		"task_new Мария /task | Анна: новая задача на сегодня | Лишнее")
	e.expect("убрали", e.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/custom-tasks/%.0f", gone), token: h.o.Token, org: h.o.Org}), 200)
	h.expect("убрали", "task_cancelled Мария /today | Задача отменена | Лишнее: сегодня не нужно")

	h.tick(sat + "T07:31")
	h.expect("план", "morning_plan Мария /today | Доброе утро, Мария | Сегодня 3 задачи, 1 важная. Первая в 08:00: «Завтрак»")
	h.tick(sat + "T07:46")
	h.expect("напоминание помощнику", "task_reminder Мария /task | Через 15 мин · Завтрак | 08:00 · важная задача")
	h.tick(sat + "T14:46")
	h.expect("без исполнителя", "task_reminder Мария /task | Через 15 мин · Забрать посылку | 15:00")
	h.tick(sat + "T15:46")
	h.expect("своя админа", "task_reminder Анна /task | Через 15 мин · Счета | 16:00",
		// С 12.12.2026 (отметка задач, Д): через 45 минут после «Забрать посылку» помощнику — «готово?».
		"task_check Мария /task | Мария, уже сделали «Забрать посылку»? | Нажмите «Да, готово», и Анна будет знать.")
	h.done(mary, food)
	h.expect("важная", "important_done Анна /task | Сделано: Завтрак | Мария, ЧЧ:ММ")
	h.tick(sat + "T19:01")
	h.expect("итог и выходной",
		"day_digest Анна /home | Мария: сделано 1 из 3 | Не сделано: «Забрать посылку», «Цветы»",
		"day_off_tomorrow Анна /day-off | Мария: завтра выходной | На вас 1 задача: Цветы")
	h.join("helper", "Петя")
	h.expect("вступил помощник", "member_joined Анна /person | Приглашение принято | helper push уже в команде, можно добавлять задачи")
}
