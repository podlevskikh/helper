package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"podlevskikh/awesomeProject/internal/features"
	"sort"
	"strings"
	"time"
	"unicode"

	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/routines"

	"gorm.io/gorm"
)

// Worker — фоновый отправщик: раз в 15 с доставляет очередь, раз в минуту
// ставит пуши по времени (план дня, напоминания, итог дня), раз в 15 мин
// проверяет квитанции Expo.
type Worker struct {
	DB     *gorm.DB
	Sender Sender
	// Web — браузеры; nil — ключа VAPID нет, строк браузеров для сервера как будто нет.
	Web      WebSender
	webTries map[uint]int
	// EnsureDay достраивает день дома (повторяющиеся задачи), прежде чем считать план и напоминания.
	EnsureDay func(orgID uint, day time.Time)
}

func (w *Worker) Run(ctx context.Context) {
	// Журнал базы не подменяем: он и так пишет только медленные запросы и ошибки, но без значений (тут тексты людей).
	send := time.NewTicker(15 * time.Second)
	timed := time.NewTicker(time.Minute)
	receipts := time.NewTicker(15 * time.Minute)
	defer send.Stop()
	defer timed.Stop()
	defer receipts.Stop()
	safe := func(name string, f func()) {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("notify: %s panic: %v", name, r)
			}
		}()
		f()
	}
	safe("timed", w.ScheduleTimed)
	safe("send", w.SendDue)
	for {
		select {
		case <-ctx.Done():
			return
		case <-send.C:
			safe("send", w.SendDue)
		case <-timed.C:
			safe("timed", w.ScheduleTimed)
		case <-receipts.C:
			safe("receipts", w.CheckReceipts)
		}
	}
}

// ── Доставка ────────────────────────────────────────────────────────────────

type outgoing struct {
	notifs []models.Notification
	device models.PushDevice
	msg    Message
}

// ActiveDevices — устройства, на которые этот сервер умеет слать: включённые телефоны и, если есть ключ, браузеры.
func ActiveDevices(db *gorm.DB, web bool, users ...uint) *gorm.DB {
	q := db.Model(&models.PushDevice{}).Where("user_id IN ?", users)
	if web {
		return q.Where("disabled_at IS NULL OR platform = ?", PlatformWeb)
	}
	return q.Where("disabled_at IS NULL AND platform IS DISTINCT FROM ?", PlatformWeb)
}

func mark(db *gorm.DB, ids []uint, status, errText string) {
	if len(ids) == 0 {
		return
	}
	upd := map[string]any{"status": status, "error": errText}
	if status != models.NotificationQueued {
		upd["params"] = "" // текст ушёл или уже не уйдёт: имена и названия задач в журнале не храним
	}
	if status == models.NotificationSent {
		upd["sent_at"] = Now()
	}
	db.Model(&models.Notification{}).Where("id IN ?", ids).Updates(upd)
}

func idsOf(ns []models.Notification) []uint {
	out := make([]uint, len(ns))
	for i, n := range ns {
		out[i] = n.ID
	}
	return out
}

func paramsOf(n models.Notification) Params {
	var p Params
	_ = json.Unmarshal([]byte(n.Params), &p)
	return p
}

// SendDue доставляет всё, чему пришло время: с учётом выключенных видов и тихих часов.
func (w *Worker) SendDue() {
	now := Now()
	var due []models.Notification
	w.DB.Where("status = ? AND scheduled_for <= ?", models.NotificationQueued, now).
		Order("id ASC").Limit(500).Find(&due)
	if len(due) == 0 {
		return
	}
	type key struct{ user, org uint }
	groups := map[key][]models.Notification{}
	var order []key
	for _, n := range due {
		k := key{n.UserID, n.OrganizationID}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], n)
	}

	var out []outgoing
	for _, k := range order {
		list := groups[k]
		prefs := LoadPrefs(w.DB, k.user, k.org)
		local := now.In(OrgLocation(w.DB, k.org))

		var ready, off []models.Notification
		for _, n := range list {
			if prefs.Enabled(Kind(n.Kind)) {
				ready = append(ready, n)
			} else {
				off = append(off, n)
			}
		}
		mark(w.DB, idsOf(off), models.NotificationSkipped, "disabled")

		if prefs.inQuiet(local) {
			end := prefs.quietEnd(local)
			for _, n := range ready {
				switch Kind(n.Kind) {
				case KindTest, KindQRLogin: // проверка и предупреждение о входе — сразу
					continue
				case KindReminder, KindLeft, KindMarkLeft, KindTaskCheck: // «ещё N на сегодня», «готово?» утром уже неправда
					mark(w.DB, []uint{n.ID}, models.NotificationSkipped, "quiet hours")
				default:
					w.DB.Model(&n).Updates(map[string]any{"scheduled_for": end, "deferred": true})
				}
			}
			var tests []models.Notification
			for _, n := range ready {
				if k := Kind(n.Kind); k == KindTest || k == KindQRLogin {
					tests = append(tests, n)
				}
			}
			ready = tests
			if len(ready) == 0 {
				continue
			}
		}

		var devices []models.PushDevice
		ActiveDevices(w.DB, w.Web != nil, k.user).Find(&devices)
		if len(devices) == 0 {
			mark(w.DB, idsOf(ready), models.NotificationSkipped, "no devices")
			continue
		}
		var user models.User
		w.DB.Select("id", "locale").First(&user, k.user)
		home := homeLabel(w.DB, k.user, k.org)

		// Накопленное за тихие часы — одним пушем.
		var deferred, single []models.Notification
		for _, n := range ready {
			if n.Deferred && Kind(n.Kind) != KindSupportReply { // ответ поддержки не прячем в сводку
				deferred = append(deferred, n)
			} else {
				single = append(single, n)
			}
		}
		if len(deferred) == 1 {
			single = append(single, deferred...)
			deferred = nil
		}
		units := [][]models.Notification{}
		for _, n := range single {
			units = append(units, []models.Notification{n})
		}
		if len(deferred) > 0 {
			units = append(units, deferred)
		}

		for _, unit := range units {
			msg := w.message(unit, user.Locale, k.org)
			if msg.Title == "" { // вид, которого больше нет (например, account_deleted до 12.12.2026): пустой пуш не шлём
				mark(w.DB, idsOf(unit), models.NotificationSkipped, "retired kind")
				continue
			}
			if home != "" && Kind(unit[0].Kind) != KindSupportReply {
				msg.Title = home + " · " + msg.Title
			}
			queued := false
			for _, d := range devices {
				if skip := unit[0].SkipSession; len(unit) == 1 && skip != "" && d.SessionID == skip {
					continue // вход по QR подтвердили на этом телефоне: он знает
				}
				m := msg
				m.To = d.Token
				out = append(out, outgoing{notifs: unit, device: d, msg: m})
				queued = true
			}
			if !queued {
				mark(w.DB, idsOf(unit), models.NotificationSkipped, "no devices")
			}
		}
	}
	if len(out) == 0 {
		return
	}

	out, web := splitWeb(out)
	msgs := make([]Message, len(out))
	for i, o := range out {
		msgs[i] = o.msg
	}
	var tickets []Ticket
	if len(msgs) > 0 {
		var err error
		if tickets, err = w.Sender.Send(msgs); err != nil {
			log.Printf("notify: send: %v", err)
		}
	}
	okByNotif := map[uint]bool{}
	errByNotif := map[uint]string{}
	unanswered := map[uint]bool{}
	for i, o := range out {
		if i >= len(tickets) { // запрос не прошёл — останутся в очереди до следующей попытки
			for _, n := range o.notifs {
				unanswered[n.ID] = true
			}
			continue
		}
		t := tickets[i]
		for _, n := range o.notifs {
			if t.Status == "ok" {
				okByNotif[n.ID] = true
			} else {
				errByNotif[n.ID] = strings.TrimSpace(t.Details.Error + " " + t.Message)
			}
		}
		if t.Status == "ok" && t.ID != "" {
			w.DB.Create(&models.PushTicket{TicketID: t.ID, NotificationID: o.notifs[0].ID, DeviceID: o.device.ID})
		}
		if t.Details.Error == "DeviceNotRegistered" {
			w.disableDevice(o.device.ID)
		}
	}
	w.sendWeb(web, okByNotif, errByNotif, unanswered)
	var sent, failed []uint
	for id := range okByNotif {
		sent = append(sent, id)
	}
	for id, e := range errByNotif {
		if !okByNotif[id] {
			failed = append(failed, id)
			mark(w.DB, []uint{id}, models.NotificationFailed, e)
		}
	}
	mark(w.DB, sent, models.NotificationSent, "")
	// Не ушедшее из-за сети спустя 6 часов уже не актуально.
	w.DB.Model(&models.Notification{}).
		Where("status = ? AND scheduled_for < ?", models.NotificationQueued, now.Add(-6*time.Hour)).
		Updates(map[string]any{"status": models.NotificationFailed, "error": "expired", "params": ""})
}

func (w *Worker) disableDevice(id uint) {
	now := Now()
	w.DB.Model(&models.PushDevice{}).Where("id = ?", id).Update("disabled_at", &now)
}

// homeLabel — название дома в начале заголовка, если у человека домов несколько: иначе не понять, где эта задача.
// Название — чужой текст любого направления: отделяем его (FSI…PDI), чтобы остаток заголовка не переставлялся.
func homeLabel(db *gorm.DB, userID, orgID uint) string {
	if orgID == 0 { // уведомление человеку, а не дому (вход по QR)
		return ""
	}
	var homes int64
	db.Model(&models.Membership{}).Where("user_id = ? AND status = ?", userID, models.MembershipActive).Count(&homes)
	if homes < 2 {
		return ""
	}
	var org models.Organization
	if db.Select("id", "name").First(&org, orgID).Error != nil || org.Name == "" {
		return ""
	}
	// Название, записанное до проверки, могло содержать переводы строк и свою смену направления.
	name := strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) && r != '\u200d' && r != '\u200c' {
			return -1
		}
		return r
	}, org.Name)), " ")
	if name == "" {
		return ""
	}
	return "\u2068" + clip(name, 24) + "\u2069"
}

// message собирает текст на языке получателя и данные для перехода по тапу.
func (w *Worker) message(unit []models.Notification, locale string, orgID uint) Message {
	n := unit[0]
	kind := Kind(n.Kind)
	var title, body, url string
	if len(unit) > 1 {
		kind = KindQuietSummary
		var titles []string
		hidden := false
		for _, x := range unit {
			line, h := summaryLine(Kind(x.Kind), locale, paramsOf(x))
			if line != "" {
				titles = append(titles, line)
				hidden = hidden || h
			}
		}
		if len(titles) == 0 {
			return Message{}
		}
		title, body = Render(KindQuietSummary, locale, Params{Titles: titles, Hidden: hidden})
		url = ""
	} else {
		title, body = Render(kind, locale, paramsOf(n))
		url = n.URL
	}
	data := map[string]any{"kind": string(kind), "notification_id": n.ID}
	if orgID != 0 && kind != KindSupportReply { // чат — у человека, дом в приложении не переключаем
		data["org_id"] = orgID
	}
	if url != "" {
		data["url"] = url
	}
	if inv := invalidate(kind); len(inv) > 0 {
		data["invalidate"] = inv
	}
	ch := channel(kind)
	m := Message{Title: title, Body: body, Data: data, Sound: "default", ChannelID: ch, ThreadID: ch, Priority: "default"}
	if len(unit) == 1 {
		w.doneAction(&m, kind, n, Lang(locale), orgID)
	}
	if kind == KindSupportReply {
		m.Badge = unreadReplies(w.DB, n.UserID)
	}
	if ch == "tasks" {
		m.Priority = "high"
	}
	if n.GroupKey != "" && len(unit) == 1 {
		m.CollapseID = n.GroupKey
		m.Tag = n.GroupKey
	}
	return m
}

// CheckReceipts — квитанции Expo старше 15 минут: недоступные устройства отключаем.
func (w *Worker) CheckReceipts() {
	now := Now()
	var ts []models.PushTicket
	w.DB.Where("checked_at IS NULL AND created_at < ? AND created_at > ?", now.Add(-15*time.Minute), now.Add(-24*time.Hour)).
		Limit(1000).Find(&ts)
	if len(ts) == 0 {
		return
	}
	ids := make([]string, len(ts))
	for i, t := range ts {
		ids[i] = t.TicketID
	}
	rs, err := w.Sender.Receipts(ids)
	if err != nil {
		log.Printf("notify: receipts: %v", err)
		return
	}
	for _, t := range ts {
		r, ok := rs[t.TicketID]
		if !ok {
			continue
		}
		if r.Status == "error" {
			log.Printf("notify: receipt %s: %s %s", t.TicketID, r.Details.Error, r.Message)
			if r.Details.Error == "DeviceNotRegistered" {
				w.disableDevice(t.DeviceID)
			}
		}
		w.DB.Model(&models.PushTicket{}).Where("id = ?", t.ID).Update("checked_at", now)
	}
}

// ── Пуши по времени ─────────────────────────────────────────────────────────

// within — местное время в окне [hhmm, hhmm+width). Окно, а не точная минута:
// тик может опоздать, а повтор отсекает DedupKey.
func within(local time.Time, hhmm string, width int) bool {
	t := minutesOf(hhmm)
	m := local.Hour()*60 + local.Minute()
	return t >= 0 && m >= t && m < t+width
}

func dayTasks(db *gorm.DB, orgID uint, day string) []models.ScheduleTask {
	from, to := dayWindow(day)
	var s models.DailySchedule
	if db.Where("organization_id = ? AND date >= ? AND date < ?", orgID, from, to).First(&s).Error != nil {
		return nil
	}
	var tasks []models.ScheduleTask
	// Порядок постановки: без него Postgres после правок отдаёт строки как придётся, и списки в пушах
	// (итог дня, «что осталось») при равной важности и времени меняли порядок от раза к разу.
	db.Preload("Recipes").Preload("TaskCategory").Where("schedule_id = ?", s.ID).Order("id").Find(&tasks)
	tasks = models.DropEmptyPrep(db, tasks) // пустую готовку впрок в пушах не называем (CR-17)
	models.FillBatches(db, tasks)
	return tasks
}

// tasksOf — задачи помощника: его и без исполнителя.
func tasksOf(tasks []models.ScheduleTask, uid uint) []models.ScheduleTask {
	var out []models.ScheduleTask
	for _, t := range tasks {
		if t.AssignedToUserID == nil || *t.AssignedToUserID == uid {
			out = append(out, t)
		}
	}
	return out
}

func sortByTime(ts []models.ScheduleTask) {
	sort.SliceStable(ts, func(i, j int) bool {
		a, b := ts[i].Time, ts[j].Time
		if (a == "") != (b == "") {
			return a != ""
		}
		return a < b
	})
}

// StartAt — «начать готовить примерно в»: «готово к» (часть готовки нужна раньше в тот же день, иначе время еды) минус
// самое долгое приготовление. Готовое разогреть — ReheatMinutes; часть «сразу» берут из готовки горячей, своего
// времени нет, а если она ждала дольше двух часов (в холодильнике) — тоже разогреть.
func StartAt(t *models.ScheduleTask) string {
	if t.TaskType != "meal" || t.Time == "" || t.EndTime != "" {
		return ""
	}
	at := t.Time
	if t.ReadyBy != "" && t.ReadyBy < at {
		at = t.ReadyBy
	}
	prep := 0
	eat := map[uint]models.BatchView{}
	for _, b := range t.Batches {
		if b.Role == models.BatchEat {
			eat[b.RecipeID] = b
		}
	}
	for _, r := range t.Recipes {
		v := r.PrepTime + r.CookTime
		if b, ok := eat[r.ID]; ok {
			v = models.ReheatMinutes
			if b.Place == models.PlaceNow && !b.Waits() { // горячее из готовки; ждала дольше двух часов — греют
				v = 0
			}
		}
		if v > prep {
			prep = v
		}
	}
	if prep == 0 {
		return ""
	}
	m := minutesOf(at) - prep
	if m < 0 {
		return ""
	}
	return fmt.Sprintf("%02d:%02d", m/60, m%60)
}

func (w *Worker) ScheduleTimed() {
	var orgs []models.Organization
	w.DB.Find(&orgs)
	for _, org := range orgs {
		w.timedForOrg(org.ID)
	}
}

func (w *Worker) timedForOrg(orgID uint) {
	loc := OrgLocation(w.DB, orgID)
	local := Now().In(loc)
	day := local.Format("2006-01-02")
	helperIDs := helpers(w.DB, orgID)
	employerIDs := employers(w.DB, orgID)
	var devCount int64
	ActiveDevices(w.DB, w.Web != nil, append(append([]uint{}, helperIDs...), employerIDs...)...).Count(&devCount)
	if devCount == 0 {
		return // в доме никто не поставил приложение — считать нечего
	}
	if w.EnsureDay != nil {
		d, _ := time.Parse("2006-01-02", day)
		w.EnsureDay(orgID, d)
	}
	tasks := dayTasks(w.DB, orgID, day)
	if len(helperIDs) == 0 {
		w.timedSolo(orgID, local, tasks)
		return
	}

	// П1 — план на день.
	d, _ := time.Parse("2006-01-02", day)
	for _, uid := range helperIDs {
		p := LoadPrefs(w.DB, uid, orgID)
		// у отдыхающего (выходной, праздник, отпуск) утреннего плана нет
		if !calendar.IsWorking(w.DB, orgID, uid, d) || !p.Enabled(KindMorning) || !within(local, p.MorningTime, 10) {
			continue
		}
		if mine := tasksOf(tasks, uid); len(mine) > 0 {
			w.morning(orgID, uid, day, mine, false, "/today")
		}
	}

	// П2 — напоминания о задачах со временем.
	w.reminders(orgID, local, tasks, func(t *models.ScheduleTask) []uint { return taskAssignees(w.DB, t) })

	// Д — «готово?» через 45 минут после задачи; В — вечером «отметьте, что успели» (marks.go).
	w.taskChecks(orgID, local, tasks, helperIDs)
	w.markEvening(orgID, local, tasks, helperIDs, employerIDs)

	// Н3 — итог дня по каждому помощнику.
	for _, eid := range employerIDs {
		p := LoadPrefs(w.DB, eid, orgID)
		if !p.Enabled(KindDigest) || !within(local, p.DigestTime, 10) {
			continue
		}
		w.dayOffTomorrow(orgID, eid, local)
		for _, hid := range helperIDs {
			if hid == eid {
				continue
			}
			mine := tasksOf(tasks, hid)
			if len(mine) == 0 {
				continue
			}
			done := 0
			var notDone, notDoneTypes, notDoneLangs []string
			sort.SliceStable(mine, func(i, j int) bool {
				return prioRank(EffectivePriority(w.DB, &mine[i])) < prioRank(EffectivePriority(w.DB, &mine[j]))
			})
			for _, t := range mine {
				if t.Completed {
					done++
				} else {
					notDone = append(notDone, t.Title)
					notDoneTypes = append(notDoneTypes, t.TaskType)
					notDoneLangs = append(notDoneLangs, models.LangStr(t.Lang))
				}
			}
			Enqueue(w.DB, Item{OrgID: orgID, UserID: eid, Kind: KindDigest,
				DedupKey: fmt.Sprintf("digest:%d:%d:%d:%s", orgID, eid, hid, day),
				Params: Params{Name: MemberName(w.DB, orgID, hid), Done: done, Total: len(mine), Items: notDone, ItemTypes: notDoneTypes,
					ItemLangs: notDoneLangs},
				URL: "/home"})
		}
	}
}

// morning — план на день одному человеку по его задачам (mine не пустой). own — «на вас»: «Дом» показывает задачи всех.
func (w *Worker) morning(orgID, uid uint, day string, mine []models.ScheduleTask, own bool, url string) {
	sortByTime(mine)
	high := 0
	for i := range mine {
		if EffectivePriority(w.DB, &mine[i]) == "high" {
			high++
		}
	}
	first := mine[0]
	Enqueue(w.DB, Item{OrgID: orgID, UserID: uid, Kind: KindMorning,
		DedupKey: fmt.Sprintf("morning:%d:%d:%s", orgID, uid, day),
		Params: Params{Name: UserName(w.DB, uid), Count: len(mine), HighCount: high,
			Title: first.Title, TaskType: first.TaskType, FirstTime: first.Time, Own: own, Lang: models.LangStr(first.Lang)},
		URL: url})
}

// reminders — напоминания о задачах со временем; to — кому относится задача.
func (w *Worker) reminders(orgID uint, local time.Time, tasks []models.ScheduleTask, to func(*models.ScheduleTask) []uint) {
	day := local.Format("2006-01-02")
	now := local.Hour()*60 + local.Minute()
	for i := range tasks {
		t := &tasks[i]
		if t.Completed || t.Time == "" {
			continue
		}
		start := StartAt(t)
		base := t.Time
		if start != "" {
			base = start
		}
		for _, uid := range to(t) {
			p := LoadPrefs(w.DB, uid, orgID)
			if !p.Enabled(KindReminder) {
				continue
			}
			fire := minutesOf(base) - p.ReminderLeadMin
			last := minutesOf(base)
			if t.Thaw != nil { // «Достаньте из морозилки» — в само время задачи
				fire, last = minutesOf(base), minutesOf(base)+5
			}
			if now < fire || now >= fire+5 || now >= last {
				continue
			}
			params := Params{Title: t.Title, TaskType: t.TaskType, Time: t.Time, StartAt: start,
				Lead: p.ReminderLeadMin, Important: EffectivePriority(w.DB, t) == "high", TaskID: t.ID, Date: day, Lang: models.LangStr(t.Lang)}
			if t.Thaw != nil { // в тексте — блюдо и еда, а не название задачи
				params.Dish, params.Meal, params.ThawLink = t.Thaw.Recipe, t.Thaw.EatMeal, features.PrepLink(orgID)
				params.Lang = MixLang(t.Thaw.RecipeLang, t.Thaw.EatMealLang)
			}
			Enqueue(w.DB, Item{OrgID: orgID, UserID: uid, Kind: KindReminder,
				DedupKey: fmt.Sprintf("remind:%d:%d:%s:%s", t.ID, uid, day, base),
				Params:   params,
				URL:      taskURL(t.ID, day)})
		}
	}
}

// timedSolo — дом без помощников: задачи делают те, кто ведёт дом. Каждому — план, напоминания и вечером
// «что осталось» о своих; одна задача — один получатель, друг за другом не следим. Выходные ведущих дом не в счёт.
func (w *Worker) timedSolo(orgID uint, local time.Time, tasks []models.ScheduleTask) {
	day := local.Format("2006-01-02")
	team := activeMembers(w.DB, orgID, employerRoles...)
	own := map[uint]uint{} // задача → на ком
	for i := range tasks {
		own[tasks[i].ID] = soloOwner(w.DB, &tasks[i], team)
	}
	for _, m := range team {
		uid := m.UserID
		var left []models.ScheduleTask
		for _, t := range tasks {
			if !t.Completed && own[t.ID] == uid {
				left = append(left, t)
			}
		}
		if len(left) == 0 {
			continue
		}
		p := LoadPrefs(w.DB, uid, orgID)
		if p.Enabled(KindMorning) && within(local, p.MorningTime, 10) {
			w.morning(orgID, uid, day, left, len(team) > 1, "/home")
		}
		if p.Enabled(KindLeft) && within(local, p.DigestTime, 10) && !p.inQuiet(local) {
			sortByTime(left)
			sort.SliceStable(left, func(i, j int) bool {
				return prioRank(EffectivePriority(w.DB, &left[i])) < prioRank(EffectivePriority(w.DB, &left[j]))
			})
			items, types, langs := taskItems(left)
			Enqueue(w.DB, Item{OrgID: orgID, UserID: uid, Kind: KindLeft,
				DedupKey: fmt.Sprintf("left:%d:%d:%s", orgID, uid, day),
				Params:   Params{Count: len(left), Items: items, ItemTypes: types, ItemLangs: langs}, URL: "/home"})
		}
	}
	w.reminders(orgID, local, tasks, func(t *models.ScheduleTask) []uint {
		if uid := own[t.ID]; uid != 0 {
			return []uint{uid}
		}
		return nil
	})
}

// dayOffTomorrow — вместе с итогом дня: завтра помощник отдыхает, его регулярные задачи перейдут
// к тому, кто их поставил. Одно уведомление на помощника; переданные и отменённые не считаем.
func (w *Worker) dayOffTomorrow(orgID, eid uint, local time.Time) {
	tomorrow := clock.Day(local).AddDate(0, 0, 1)
	var list []models.Routine
	w.DB.Where("organization_id = ? AND active = ? AND start_date <= ?", orgID, true, tomorrow).Order("id").Find(&list)
	type acc struct {
		reason       string
		items, langs []string
	}
	by := map[uint]*acc{}
	var order []uint
	for _, r := range list {
		if !routines.DueByRule(r, tomorrow) || routines.Owner(w.DB, r) != eid || r.AssignedToUserID == eid {
			continue
		}
		st, _ := calendar.StatusOn(w.DB, orgID, r.AssignedToUserID, tomorrow)
		if st.Working {
			continue
		}
		var dec models.RoutineDayDecision
		if w.DB.Where("routine_id = ? AND date = ?", r.ID, tomorrow).First(&dec).Error == nil && dec.Action != models.DecisionMe {
			continue
		}
		a := by[r.AssignedToUserID]
		if a == nil {
			a = &acc{reason: st.Reason}
			by[r.AssignedToUserID] = a
			order = append(order, r.AssignedToUserID)
		}
		a.items, a.langs = append(a.items, r.Title), append(a.langs, models.LangStr(r.Lang))
	}
	// Разовые, которые перейдут завтра (или уже перешли), — тоже.
	routines.SyncTasks(w.DB, orgID, tomorrow, tomorrow)
	tasks, err := routines.PlanTasks(w.DB, orgID, tomorrow)
	if err != nil {
		log.Printf("notify: day off tasks of org %d: %v", orgID, err)
	}
	for _, t := range tasks {
		if t.Kept || t.Action != models.DecisionMe || t.Owner != eid {
			continue
		}
		a := by[t.From]
		if a == nil {
			st, _ := calendar.StatusOn(w.DB, orgID, t.From, tomorrow)
			a = &acc{reason: st.Reason}
			by[t.From] = a
			order = append(order, t.From)
		}
		a.items, a.langs = append(a.items, t.Task.Title), append(a.langs, models.LangStr(t.Task.Lang))
	}
	day := tomorrow.Format("2006-01-02")
	for _, hid := range order {
		a := by[hid]
		Enqueue(w.DB, Item{OrgID: orgID, UserID: eid, Kind: KindDayOff,
			DedupKey: fmt.Sprintf("dayoff:%d:%d:%d:%s", orgID, eid, hid, day),
			Params:   Params{Name: MemberName(w.DB, orgID, hid), Reason: a.reason, Count: len(a.items), Items: a.items, ItemLangs: a.langs},
			URL:      "/day-off?date=" + day})
	}
}

// taskItems — названия, типы и языки задач для списков в пушах.
func taskItems(list []models.ScheduleTask) (items, types, langs []string) {
	for _, t := range list {
		items, types, langs = append(items, t.Title), append(types, t.TaskType), append(langs, models.LangStr(t.Lang))
	}
	return items, types, langs
}

func prioRank(p string) int {
	switch p {
	case "high":
		return 0
	case "mid":
		return 1
	}
	return 2
}
