package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
)

const (
	soloSat = "2026-12-05"
	soloSun = "2026-12-06"
)

func soloHome(t *testing.T, tag string) *pushHome {
	h := newPushHome(t, newEnv(t, 1000), tag, "Анна")
	h.at(soloSat + "T05:00")
	// Выходной «воскресенье» в записи ведущего дом на пуши не влияет.
	h.e.db.Model(&models.Membership{}).Where("organization_id = ?", h.o.Org).Update("days_off", "7")
	return h
}

func (h *pushHome) edit(by acct, id float64, title, at string) {
	h.t.Helper()
	h.e.expect("изменить", h.e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/tasks/%.0f", id), token: by.Token, org: h.o.Org,
		body: map[string]any{"title": title, "time": at}}), 200)
}

func (h *pushHome) remove(by acct, id float64) {
	h.t.Helper()
	h.e.expect("убрать", h.e.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/custom-tasks/%.0f", id), token: by.Token, org: h.o.Org}), 200)
}

// NOTIF-31, 33, 35, 37: один основной админ, суббота и «выходное» воскресенье.
func TestSoloOne(t *testing.T) {
	h := soloHome(t, "solo1")
	food := h.task(h.o, soloSun, "Завтрак", "08:00", "high", h.o.UserID)
	h.task(h.o, soloSun, "Забрать посылку", "15:00", "normal", 0)
	iron := h.task(h.o, soloSun, "Погладить", "", "high", 0) // важная без времени: в «что осталось» — первой
	h.at(soloSun + "T06:00")
	h.edit(h.o, iron, "Погладить", "")
	h.expect("сам себе ничего")
	h.tick(soloSat + "T19:01")
	h.expect("накануне «выходного»: ни «завтра выходной», ни итога")

	h.tick(soloSun + "T07:31")
	h.tick(soloSun + "T07:32")
	h.expect("план", "morning_plan Анна /home | Доброе утро, Анна | Сегодня 3 задачи, 2 важные. Первая в 08:00: «Завтрак»")
	h.tick(soloSun + "T07:46")
	h.tick(soloSun + "T07:47")
	h.expect("своя", "task_reminder Анна /task | Через 15 мин · Завтрак | 08:00 · важная задача")
	h.tick(soloSun + "T14:46")
	h.expect("без исполнителя", "task_reminder Анна /task | Через 15 мин · Забрать посылку | 15:00")
	h.done(h.o, food)
	h.expect("сам отметил важную")
	h.tick(soloSun + "T19:01")
	h.tick(soloSun + "T19:02")
	h.expect("что осталось", "tasks_left Анна /home | На сегодня ещё 2 задачи | «Погладить», «Забрать посылку»")

	// Выключено — не шлём; в тихие часы — тоже.
	prefs := func(body map[string]any) {
		h.e.expect("настройки", h.e.do(req{method: "PUT", path: fmt.Sprintf("/orgs/%d/notification-prefs", h.o.Org), token: h.o.Token, org: h.o.Org, body: body}), 200)
	}
	prefs(map[string]any{"disabled": []string{"digest"}})
	h.tick(soloSun + "T19:03")
	h.expect("выключен «Итог дня»")
	prefs(map[string]any{"disabled": []string{}, "digest_time": "22:00"})
	h.tick(soloSun + "T22:01")
	h.expect("время вечера в тихих часах")

	// Уже стоявшее в очереди в тихие часы пропускается, а не откладывается на утро.
	prefs(map[string]any{"digest_time": "19:00"})
	h.tick(soloSun + "T19:04")
	h.at(soloSun + "T21:30")
	(&notify.Worker{DB: h.e.db, Sender: &recordSender{}}).SendDue()
	var n models.Notification
	h.e.db.Where("organization_id = ? AND kind = ?", h.o.Org, notify.KindLeft).First(&n)
	if n.Status != models.NotificationSkipped || n.Deferred {
		t.Errorf("тихие часы: %s %v", n.Status, n.Deferred)
	}
	h.clear()

	// Всё сделано — вечером тихо.
	for _, x := range h.e.dayTasks(h.o, soloSun) {
		h.done(h.o, x["id"].(float64))
	}
	h.tick(soloSun + "T19:05")
	h.expect("всё сделано")
}

// NOTIF-32, 36, 37: ведут двое и третий без задач.
func TestSoloTwo(t *testing.T) {
	h := soloHome(t, "solo2")
	boris := h.join("manager", "Борис")
	h.join("admin", "Вера") // на ней задач нет — ей ничего
	h.expect("вступили",
		"member_joined Анна /person | Приглашение принято | manager push уже в команде",
		"member_joined Анна /person | Приглашение принято | admin push уже в команде",
		"member_joined Борис /person | Приглашение принято | admin push уже в команде")
	h.task(h.o, soloSun, "Машина", "18:00", "normal", boris.UserID)
	h.expect("поставили другому", "task_new Борис /task | Анна: новая задача на завтра | Машина · 18:00")
	mine := h.task(h.o, soloSun, "Посылка", "15:00", "normal", 0)
	his := h.task(boris, soloSun, "Мастер", "17:00", "normal", 0)
	lost := h.task(h.o, soloSun, "Цветы", "", "normal", 0)
	left := h.task(h.o, soloSun, "Почта", "", "normal", 0)
	h.e.db.Model(&models.ScheduleTask{}).Where("id = ?", uint(lost)).Update("created_by", nil)
	h.e.db.Model(&models.ScheduleTask{}).Where("id = ?", uint(left)).Update("created_by", 999999999) // кто поставил, ушёл
	h.expect("без исполнителя — никому")

	h.tick(soloSun + "T07:31")
	h.expect("планы",
		"morning_plan Анна /home | Доброе утро, Анна | На вас сегодня 3 задачи. Первая в 15:00: «Посылка»",
		"morning_plan Борис /home | Доброе утро, Борис | На вас сегодня 2 задачи. Первая в 17:00: «Мастер»")
	h.tick(soloSun + "T14:46")
	h.expect("кто поставил", "task_reminder Анна /task | Через 15 мин · Посылка | 15:00")
	h.tick(soloSun + "T16:46")
	h.expect("поставил второй", "task_reminder Борис /task | Через 15 мин · Мастер | 17:00")

	h.at(soloSun + "T10:00")
	h.edit(h.o, mine, "Посылка", "15:30")
	h.expect("автор перенёс сам")
	h.edit(boris, mine, "Посылка", "16:00")
	h.expect("перенёс второй", "task_moved Анна /task | Посылка: теперь в 16:00 | Борис: новое время")
	h.remove(boris, mine)
	h.expect("отменил второй", "task_cancelled Анна /home | Задача отменена | Посылка: сегодня не нужно")
	h.remove(boris, his)
	h.expect("отменил сам")
	car := findTask(h.e.dayTasks(h.o, soloSun), "Машина")["id"].(float64)
	h.remove(h.o, car)
	h.expect("сняли с участника", "task_cancelled Борис /home | Задача отменена | Машина: сегодня не нужно")
}

// NOTIF-34: пришёл первый помощник днём, потом ушёл.
func TestSoloFirstHelper(t *testing.T) {
	h := soloHome(t, "solo3")
	h.task(h.o, soloSun, "Раз", "15:00", "normal", 0)
	h.task(h.o, soloSun, "Два", "16:00", "normal", 0)
	h.tick(soloSun + "T14:46")
	h.expect("без помощника", "task_reminder Анна /task | Через 15 мин · Раз | 15:00")
	mary := h.join("helper", "Мария")
	h.clear()
	h.tick(soloSun + "T15:46")
	h.expect("помощнику", "task_reminder Мария /task | Через 15 мин · Два | 16:00")
	h.tick(soloSun + "T19:01")
	h.expect("итог по помощнику", "day_digest Анна /home | Мария: сделано 0 из 2 | Не сделано: «Раз», «Два»")
	h.e.expect("убрать из команды", h.e.do(req{method: "DELETE", path: fmt.Sprintf("/orgs/%d/members/%d", h.o.Org, mary.UserID), token: h.o.Token, org: h.o.Org}), 204)
	h.clear()
	h.tick(soloSun + "T19:02")
	h.expect("снова без помощников", "tasks_left Анна /home | На сегодня ещё 2 задачи | «Раз», «Два»")
}

// NOTIF-38: «Достаньте из морозилки» без исполнителя — тому, кто оставил вторую часть.
func TestSoloThaw(t *testing.T) {
	h := soloHome(t, "solo4")
	boris := h.join("admin", "Борис")
	h.clear()
	id := h.task(h.o, soloSun, "Достать", "20:00", "normal", 0)
	r := models.Recipe{OrganizationID: h.o.Org, Name: "Суп"}
	h.e.db.Create(&r)
	d, _ := time.Parse("2006-01-02", soloSun)
	c := models.Cook{OrganizationID: h.o.Org, RecipeID: r.ID, RecipeName: r.Name, TaskID: uint(id), Date: d, State: models.CookCooked,
		CreatedByUserID: &boris.UserID}
	if err := h.e.db.Create(&c).Error; err != nil {
		t.Fatal(err)
	}
	b := models.Batch{OrganizationID: h.o.Org, CookID: c.ID, RecipeID: r.ID, EatDate: d.AddDate(0, 0, 1), EatTaskID: uint(id),
		Place: models.PlaceFreezer, State: models.BatchCooked, CreatedByUserID: &boris.UserID}
	if err := h.e.db.Create(&b).Error; err != nil {
		t.Fatal(err)
	}
	h.e.db.Model(&models.ScheduleTask{}).Where("id = ?", uint(id)).Update("thaw_batch_id", b.ID)
	h.tick(soloSun + "T20:01")
	got := h.lines()
	if len(got) != 1 || !strings.HasPrefix(got[0], "task_reminder Борис /task | Достаньте из морозилки | «Суп»") {
		t.Errorf("разморозка: %v", got)
	}
}

// NOTIF-39, 40: помощник в одном доме и админ без помощников в другом — два плана, каждый о своём.
func TestSoloAndHelperHomes(t *testing.T) {
	h := soloHome(t, "solo5")
	own := newPushHome(t, h.e, "solo6", "Борис")
	_, inv := h.e.invite(h.o, map[string]string{"role": "helper"})
	h.e.expect("вступить", h.e.do(req{method: "POST", path: fmt.Sprintf("/invites/%v/join", inv["token"]), token: own.o.Token}), 200)
	h.names[own.o.UserID] = "Борис"
	h.expect("вступил помощник", "member_joined Анна /person | Приглашение принято | Борис уже в команде, можно добавлять задачи")
	h.at(soloSat + "T05:00")
	h.task(h.o, soloSun, "У Анны", "10:00", "normal", 0)
	own.task(own.o, soloSun, "Своё", "11:00", "normal", 0)
	h.clear()
	own.clear()
	h.e.db.Model(&models.Membership{}).Where("organization_id = ?", h.o.Org).Update("days_off", "")
	h.tick(soloSun + "T07:31")
	h.expect("дом, где помогает", "morning_plan Борис /today | Доброе утро, Борис | Сегодня 1 задача. Первая в 10:00: «У Анны»")
	own.expect("свой дом", "morning_plan Борис /home | Доброе утро, Борис | Сегодня 1 задача. Первая в 11:00: «Своё»")
}

// NOTIF-41: без устройств день не собираем и ничего не ставим.
func TestSoloNoDevices(t *testing.T) {
	h := soloHome(t, "solo7")
	h.e.routine(h.o, map[string]any{"kind": "other", "title": "Цветы", "repeat_kind": "every_n", "every_n": 1, "time_mode": "any", "assigned_to_user_id": h.o.UserID})
	h.e.db.Where("user_id = ?", h.o.UserID).Delete(&models.PushDevice{})
	const far = "2026-12-29"
	days := func() (n int64) {
		h.e.db.Model(&models.DailySchedule{}).Where("organization_id = ? AND date >= ? AND date < ?", h.o.Org, far, "2026-12-30").Count(&n)
		return
	}
	h.tick(far + "T07:31")
	if h.expect("без телефона"); days() != 0 {
		t.Error("день собран без устройств")
	}
	h.add(h.o, "Анна")
	h.tick(far + "T07:32")
	h.expect("с телефоном", "morning_plan Анна /home | Доброе утро, Анна | Сегодня 1 задача. Первая: «Цветы»")
}

// NOTIF-42: переключатели экрана «Уведомления» по составу дома.
func TestPrefSwitches(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("sw")
	check := func(label string, a acct, noHelpers bool, want string) {
		t.Helper()
		w := e.do(req{method: "GET", path: fmt.Sprintf("/orgs/%d/notification-prefs", o.Org), token: a.Token, org: o.Org})
		e.expect(label, w, 200)
		m := e.json(w)
		if got := fmt.Sprint(m["switches"]); got != want || m["no_helpers"] != noHelpers {
			t.Errorf("%s: %s %v, ждали %s %v", label, got, m["no_helpers"], want, noHelpers)
		}
	}
	check("один", o, true, "[morning remind digest]")
	e.invite(o, map[string]string{"role": "helper"}) // непринятое приглашение не в счёт
	check("приглашение не принято", o, true, "[morning remind digest]")
	admin := e.member(o, "admin", "sw")
	check("двое", o, true, "[morning remind changes digest important]")
	h := e.member(o, "helper", "sw")
	check("с помощником", o, false, "[digest important]")
	check("админ с помощником", admin, false, "[digest important]")
	check("помощник", h, false, "[morning remind changes bought]")
}
