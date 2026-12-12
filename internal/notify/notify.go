// Package notify — пуш-уведомления: очередь (models.Notification), настройки,
// события из хендлеров, пуши по времени и доставка через Expo Push API.
//
// Хендлеры только кладут строки в очередь (Enqueue / события ниже); доставкой,
// тихими часами и склейкой занимается Worker.
package notify

import (
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"
	_ "time/tzdata" // часовые пояса домов и в контейнере без системной tzdata

	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Kind string

const (
	KindMorning       Kind = "morning_plan"     // П1 помощнику: план на день
	KindReminder      Kind = "task_reminder"    // П2 помощнику: напоминание о задаче со временем
	KindTaskNew       Kind = "task_new"         // П3 помощнику: новая задача на сегодня/завтра
	KindTaskMoved     Kind = "task_moved"       // П4 помощнику: задачу перенесли
	KindTaskCancelled Kind = "task_cancelled"   // П5 помощнику: задачу убрали
	KindListClosed    Kind = "list_closed"      // П6 помощнику: покупки привезли
	KindListSent      Kind = "list_sent"        // Н1 нанимателю: прислан список покупок
	KindListAdded     Kind = "list_added"       // Н2 нанимателю: дописано в список
	KindDigest        Kind = "day_digest"       // Н3 нанимателю: итог дня
	KindDayOff        Kind = "day_off_tomorrow" // вместе с итогом дня: завтра помощник отдыхает — его регулярные задачи на вас
	KindRestTask      Kind = "task_from_rest"   // помощнику дали выходной — его разовая на сегодня или завтра перешла к вам
	KindImportantDone Kind = "important_done"   // Н4 нанимателю: важная задача выполнена
	KindMemberJoined  Kind = "member_joined"    // Н5 нанимателю: новый человек в доме
	KindAccountGone   Kind = "account_deleted"  // админам: человек удалил аккаунт, его дни ещё месяц без имени
	KindQuietSummary  Kind = "quiet_summary"    // склейка накопленного за тихие часы
	KindTest          Kind = "test"
	KindLeft          Kind = "tasks_left" // дом без помощников, вечером: что из своих задач на сегодня ещё не сделано
	// Помощник отмечает сделанное (docs/отметка-задач/PRD.md): вечером «отметьте, что успели» (В) и через 45 минут
	// после задачи «готово?» с кнопкой (Д). См. marks.go.
	KindMarkLeft  Kind = "tasks_left_helper"
	KindTaskCheck Kind = "task_check"
)

// prefKey — какой переключатель в «Настройках → Уведомления» управляет видом.
// Пустая строка — не выключается.
func prefKey(k Kind) string {
	switch k {
	case KindMorning:
		return "morning"
	case KindReminder:
		return "remind"
	case KindTaskNew, KindTaskMoved, KindTaskCancelled:
		return "changes"
	case KindListClosed:
		return "bought"
	case KindListSent, KindListAdded:
		return "lists"
	case KindDigest, KindDayOff, KindRestTask, KindLeft:
		return "digest"
	case KindImportantDone:
		return "important"
	case KindMarkLeft:
		return "marks"
	}
	// KindTaskCheck решает сам планировщик (marks.go): о важной спрашиваем всегда, об обычной — пока человек
	// не отмечает сам или если он включил «checks».
	return ""
}

// PrefKeys — все ключи переключателей (для проверки ввода): включены, пока человек их не выключил.
var PrefKeys = []string{"morning", "remind", "changes", "bought", "lists", "digest", "important", "marks"}

// OptInKeys — переключатели, выключенные по умолчанию (prefs.enabled): «готово?» об обычных задачах, когда
// человек уже сам отмечает (3 дня с отметками и больше).
var OptInKeys = []string{"checks"}

// channel — канал Android (на iOS — группа в Центре уведомлений).
func channel(k Kind) string {
	switch k {
	case KindListSent, KindListAdded, KindListClosed:
		return "shopping"
	case KindDigest, KindQuietSummary, KindDayOff, KindLeft:
		return "digest"
	case KindMemberJoined, KindAccountGone, KindAppConnected, KindQRLogin:
		return "team"
	}
	return "tasks"
}

// invalidate — какие данные приложению стоит перечитать, если пуш пришёл при открытом экране.
func invalidate(k Kind) []string {
	switch k {
	case KindListSent, KindListAdded, KindListClosed:
		return []string{"shopping"}
	case KindMemberJoined, KindAccountGone:
		return []string{"members"}
	case KindTest, KindQuietSummary, KindAppConnected, KindQRLogin:
		return nil
	}
	return []string{"schedule"}
}

// Now — текущее время (подменяется в тестах).
var Now = time.Now

// Item — уведомление для постановки в очередь.
type Item struct {
	OrgID    uint
	UserID   uint
	Kind     Kind
	DedupKey string // повтор с тем же ключом игнорируется
	Params   Params
	URL      string
	At       time.Time // когда отправить; ноль — сразу
	// SkipSession — не слать на устройства этого входа.
	SkipSession string
}

// Enqueue кладёт уведомление в очередь. Повтор DedupKey молча пропускается.
func Enqueue(db *gorm.DB, it Item) {
	if it.UserID == 0 {
		return
	}
	at := it.At
	if at.IsZero() {
		at = Now()
	}
	key := it.DedupKey
	if key == "" {
		key = fmt.Sprintf("%s:%d:%d", it.Kind, it.UserID, Now().UnixNano())
	}
	raw, _ := json.Marshal(it.Params)
	n := models.Notification{
		OrganizationID: it.OrgID,
		UserID:         it.UserID,
		Kind:           string(it.Kind),
		DedupKey:       key,
		Params:         string(raw),
		URL:            it.URL,
		ScheduledFor:   at,
		Status:         models.NotificationQueued,
		SkipSession:    it.SkipSession,
	}
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&n).Error; err != nil {
		log.Printf("notify: enqueue %s for user %d: %v", it.Kind, it.UserID, err)
	}
}

// ── Кто получает ────────────────────────────────────────────────────────────

func activeMembers(db *gorm.DB, orgID uint, roles ...models.Role) []models.Membership {
	var ms []models.Membership
	db.Where("organization_id = ? AND status = ? AND role IN ?", orgID, models.MembershipActive, roles).Find(&ms)
	return ms
}

// employers — наниматели дома: owner, admin, manager.
func employers(db *gorm.DB, orgID uint) []uint {
	var ids []uint
	for _, m := range activeMembers(db, orgID, models.RoleOwner, models.RoleAdmin, models.RoleManager) {
		ids = append(ids, m.UserID)
	}
	return ids
}

func helpers(db *gorm.DB, orgID uint) []uint {
	var ids []uint
	for _, m := range activeMembers(db, orgID, models.RoleHelper) {
		ids = append(ids, m.UserID)
	}
	return ids
}

// taskAssignees — кому относится задача: исполнитель; без него — все помощники дома,
// а если помощников нет — один из тех, кто ведёт дом (см. soloOwner).
func taskAssignees(db *gorm.DB, t *models.ScheduleTask) []uint {
	if t.AssignedToUserID != nil && *t.AssignedToUserID != 0 {
		return []uint{*t.AssignedToUserID}
	}
	if ids := helpers(db, t.OrganizationID); len(ids) > 0 {
		return ids
	}
	if uid := soloOwner(db, t, activeMembers(db, t.OrganizationID, employerRoles...)); uid != 0 {
		return []uint{uid}
	}
	return nil
}

var employerRoles = []models.Role{models.RoleOwner, models.RoleAdmin, models.RoleManager}

// soloOwner — на ком задача в доме без помощников; ms — те, кто ведёт дом. Исполнитель; без него тот, кто её
// поставил (у «Достать из морозилки» — кто оставил вторую часть); он ушёл или не записан — основной админ.
// В базе задача остаётся без исполнителя: правило только для уведомлений.
func soloOwner(db *gorm.DB, t *models.ScheduleTask, ms []models.Membership) uint {
	in := func(id *uint) bool {
		for _, m := range ms {
			if id != nil && m.UserID == *id {
				return true
			}
		}
		return false
	}
	if in(t.AssignedToUserID) {
		return *t.AssignedToUserID
	}
	by := t.CreatedBy
	if t.ThawBatchID != nil {
		var b models.Batch
		if db.Select("id", "created_by_user_id").First(&b, *t.ThawBatchID).Error == nil {
			by = b.CreatedByUserID
		}
	}
	if in(by) {
		return *by
	}
	for _, m := range ms {
		if m.Role == models.RoleOwner {
			return m.UserID
		}
	}
	return 0
}

// cancelledURL — куда ведёт «Задача отменена»: помощника на его «Сегодня», тех, кто ведёт дом, — на «Дом».
func cancelledURL(db *gorm.DB, orgID, userID uint) string {
	for _, id := range employers(db, orgID) {
		if id == userID {
			return "/home"
		}
	}
	return "/today"
}

func without(ids []uint, actor uint) []uint {
	out := ids[:0:0]
	for _, id := range ids {
		if id != actor {
			out = append(out, id)
		}
	}
	return out
}

// UserName — имя для текста: имя пользователя или часть email до @.
func UserName(db *gorm.DB, id uint) string {
	var u models.User
	if id == 0 || db.First(&u, id).Error != nil {
		return ""
	}
	if n := strings.TrimSpace(u.Name); n != "" {
		return n
	}
	return strings.Split(u.Email, "@")[0]
}

// MemberName — как человека зовут в этом доме: имя, которое дал админ, иначе имя из аккаунта.
func MemberName(db *gorm.DB, orgID, userID uint) string {
	var m models.Membership
	if db.Select("display_name").Where("user_id = ? AND organization_id = ?", userID, orgID).First(&m).Error == nil {
		if n := strings.TrimSpace(m.DisplayName); n != "" {
			return n
		}
	}
	return UserName(db, userID)
}

// ── Время дома ──────────────────────────────────────────────────────────────

const defaultTZ = "Europe/Nicosia"

// OrgLocation — часовой пояс дома.
func OrgLocation(db *gorm.DB, orgID uint) *time.Location {
	return clock.OrgLocation(db, orgID)
}

// CalendarDay — календарная дата daily_schedules.date. В базе встречается и полночь UTC,
// и полночь пояса сервера; сдвиг на 12 часов приводит обе к одному дню.
func CalendarDay(t time.Time) string {
	return t.UTC().Add(12 * time.Hour).Format("2006-01-02")
}

// dayWindow — интервал поиска daily_schedules.date для календарного дня.
func dayWindow(day string) (time.Time, time.Time) {
	d, _ := time.Parse("2006-01-02", day)
	return d.Add(-12 * time.Hour), d.Add(12 * time.Hour)
}

// relativeDay — today | tomorrow | "" (другой день) в часовом поясе дома.
func relativeDay(day string, loc *time.Location) string {
	now := Now().In(loc)
	switch day {
	case now.Format("2006-01-02"):
		return "today"
	case now.AddDate(0, 0, 1).Format("2006-01-02"):
		return "tomorrow"
	}
	return ""
}

func taskDay(db *gorm.DB, t *models.ScheduleTask) string {
	var s models.DailySchedule
	if db.Select("id", "date").First(&s, t.ScheduleID).Error != nil {
		return ""
	}
	return CalendarDay(s.Date)
}

// EffectivePriority — важность задачи: своя или категории.
func EffectivePriority(db *gorm.DB, t *models.ScheduleTask) string {
	switch t.Priority {
	case "high", "mid", "normal":
		return t.Priority
	}
	if t.TaskCategory != nil {
		return t.TaskCategory.Priority
	}
	if t.TaskCategoryID != nil {
		var cat models.TaskCategory
		if db.Select("id", "priority").First(&cat, *t.TaskCategoryID).Error == nil {
			return cat.Priority
		}
	}
	return "normal"
}

// taskURL — экран задачи; дата нужна, чтобы найти задачу в расписании дня.
func taskURL(id uint, day string) string {
	if day == "" {
		return fmt.Sprintf("/task/%d", id)
	}
	return fmt.Sprintf("/task/%d?date=%s", id, day)
}

// ── События задач ───────────────────────────────────────────────────────────

// TaskCreated — наниматель поставил задачу (П3). Пуш — только если она на сегодня или завтра.
func TaskCreated(db *gorm.DB, actorID uint, t *models.ScheduleTask) {
	loc := OrgLocation(db, t.OrganizationID)
	day := taskDay(db, t)
	rel := relativeDay(day, loc)
	if rel == "" {
		return
	}
	actor := MemberName(db, t.OrganizationID, actorID)
	for _, uid := range without(taskAssignees(db, t), actorID) {
		Enqueue(db, Item{
			OrgID: t.OrganizationID, UserID: uid, Kind: KindTaskNew,
			DedupKey: fmt.Sprintf("task-new:%d:%d", t.ID, uid),
			Params:   Params{Actor: actor, Title: t.Title, TaskType: t.TaskType, Time: t.Time, Day: rel},
			URL:      taskURL(t.ID, day),
		})
	}
}

// TaskUpdated — наниматель изменил задачу (П4, а при смене исполнителя П3/П5).
// Правки текста пушем не присылаем.
func TaskUpdated(db *gorm.DB, actorID uint, before, after *models.ScheduleTask) {
	loc := OrgLocation(db, after.OrganizationID)
	day := taskDay(db, after)
	rel := relativeDay(day, loc)
	if rel == "" || after.Completed {
		return
	}
	actor := MemberName(db, after.OrganizationID, actorID)
	oldTo := without(taskAssignees(db, before), actorID)
	newTo := without(taskAssignees(db, after), actorID)
	stamp := Now().Unix()
	in := func(ids []uint, id uint) bool {
		for _, x := range ids {
			if x == id {
				return true
			}
		}
		return false
	}
	p := Params{Actor: actor, Title: after.Title, TaskType: after.TaskType, Time: after.Time, Day: rel}
	for _, uid := range newTo {
		if !in(oldTo, uid) {
			Enqueue(db, Item{OrgID: after.OrganizationID, UserID: uid, Kind: KindTaskNew,
				DedupKey: fmt.Sprintf("task-new:%d:%d:%d", after.ID, uid, stamp), Params: p, URL: taskURL(after.ID, day)})
		} else if before.Time != after.Time {
			Enqueue(db, Item{OrgID: after.OrganizationID, UserID: uid, Kind: KindTaskMoved,
				DedupKey: fmt.Sprintf("task-moved:%d:%d:%s", after.ID, uid, after.Time+"@"+fmt.Sprint(stamp)), Params: p, URL: taskURL(after.ID, day)})
		}
	}
	for _, uid := range oldTo {
		if !in(newTo, uid) {
			Enqueue(db, Item{OrgID: after.OrganizationID, UserID: uid, Kind: KindTaskCancelled,
				DedupKey: fmt.Sprintf("task-cancel:%d:%d:%d", after.ID, uid, stamp),
				Params:   Params{Title: before.Title, TaskType: before.TaskType, Day: rel}, URL: cancelledURL(db, after.OrganizationID, uid)})
		}
	}
}

// TaskHanded — разовую отдыхающего отдали, забрали или вернули. resting — чей это выходной: ему не пишем, пока он отдыхает.
func TaskHanded(db *gorm.DB, actorID uint, t *models.ScheduleTask, was, now, resting uint) {
	day := taskDay(db, t)
	rel := relativeDay(day, OrgLocation(db, t.OrganizationID))
	if rel == "" || t.Completed || was == now {
		return
	}
	stamp := Now().Unix()
	if now != 0 && now != actorID && now != resting {
		Enqueue(db, Item{OrgID: t.OrganizationID, UserID: now, Kind: KindTaskNew, DedupKey: fmt.Sprintf("task-new:%d:%d:%d", t.ID, now, stamp),
			Params: Params{Actor: MemberName(db, t.OrganizationID, actorID), Title: t.Title, TaskType: t.TaskType, Time: t.Time, Day: rel}, URL: taskURL(t.ID, day)})
	}
	if was != 0 && was != actorID && was != resting {
		Enqueue(db, Item{OrgID: t.OrganizationID, UserID: was, Kind: KindTaskCancelled, DedupKey: fmt.Sprintf("task-cancel:%d:%d:%d", t.ID, was, stamp),
			Params: Params{Title: t.Title, TaskType: t.TaskType, Day: rel}, URL: cancelledURL(db, t.OrganizationID, was)})
	}
}

// TaskFromRest — помощник from отдыхает, и его разовая на сегодня или завтра перешла к to (выходной поставил не он).
// onlyToday — о завтрашней скажет итог дня.
func TaskFromRest(db *gorm.DB, orgID uint, t *models.ScheduleTask, from, to uint, date time.Time, onlyToday bool) {
	day := CalendarDay(date)
	rel := relativeDay(day, OrgLocation(db, orgID))
	if rel == "" || to == 0 || (onlyToday && rel != "today") {
		return
	}
	st, _ := calendar.StatusOn(db, orgID, from, date)
	Enqueue(db, Item{OrgID: orgID, UserID: to, Kind: KindRestTask, // Две сверки подряд — одно сообщение; выходной отменили и поставили снова позже — новое.
		DedupKey: fmt.Sprintf("rest-task:%d:%d:%s:%d", t.ID, to, day, Now().Unix()/600),
		Params:   Params{Name: MemberName(db, orgID, from), Reason: st.Reason, Title: t.Title, TaskType: t.TaskType, Time: t.Time, Day: rel}, URL: taskURL(t.ID, day)})
}

// TaskDeleted — задачу убрали из дня (П5). Вызывать до удаления строки.
func TaskDeleted(db *gorm.DB, actorID uint, t *models.ScheduleTask) {
	if t.Completed {
		return
	}
	loc := OrgLocation(db, t.OrganizationID)
	rel := relativeDay(taskDay(db, t), loc)
	if rel == "" {
		return
	}
	for _, uid := range without(taskAssignees(db, t), actorID) {
		Enqueue(db, Item{OrgID: t.OrganizationID, UserID: uid, Kind: KindTaskCancelled,
			DedupKey: fmt.Sprintf("task-cancel:%d:%d", t.ID, uid),
			Params:   Params{Title: t.Title, TaskType: t.TaskType, Day: rel}, URL: cancelledURL(db, t.OrganizationID, uid)})
	}
}

// TaskCompleted — помощник отметил задачу (Н4, только ★ высокая важность).
func TaskCompleted(db *gorm.DB, actorID uint, t *models.ScheduleTask) {
	if EffectivePriority(db, t) != "high" {
		return
	}
	loc := OrgLocation(db, t.OrganizationID)
	at := Now().In(loc)
	if t.CompletedAt != nil {
		at = t.CompletedAt.In(loc)
	}
	actor := MemberName(db, t.OrganizationID, actorID)
	for _, uid := range without(employers(db, t.OrganizationID), actorID) {
		Enqueue(db, Item{OrgID: t.OrganizationID, UserID: uid, Kind: KindImportantDone,
			DedupKey: fmt.Sprintf("important-done:%d:%d:%s", t.ID, uid, CalendarDay(at)),
			Params:   Params{Actor: actor, Title: t.Title, TaskType: t.TaskType, At: at.Format("15:04")},
			URL:      taskURL(t.ID, taskDay(db, t))})
	}
}

// ── Покупки ─────────────────────────────────────────────────────────────────

// TripFinished — поход закончен: помощникам дома, кроме самого покупателя. Единственный пуш покупок.
func TripFinished(db *gorm.DB, orgID uint, buyer *uint, tripID uint, bought, total int) {
	to := helpers(db, orgID)
	if buyer != nil {
		to = without(to, *buyer)
	}
	for _, uid := range to {
		Enqueue(db, Item{OrgID: orgID, UserID: uid, Kind: KindListClosed,
			DedupKey: fmt.Sprintf("list-closed:%d:%d", tripID, uid),
			Params:   Params{Done: bought, Total: total}, URL: "/inbox"})
	}
}

// ── Команда ─────────────────────────────────────────────────────────────────

// MemberJoined — по приглашению вошёл новый человек (Н5).
func MemberJoined(db *gorm.DB, orgID, userID uint) {
	name := MemberName(db, orgID, userID)
	var m models.Membership
	leads := db.Select("role").Where("user_id = ? AND organization_id = ?", userID, orgID).First(&m).Error == nil && m.Role != models.RoleHelper
	for _, uid := range without(employers(db, orgID), userID) {
		Enqueue(db, Item{OrgID: orgID, UserID: uid, Kind: KindMemberJoined,
			DedupKey: fmt.Sprintf("joined:%d:%d:%d", orgID, userID, uid),
			Params:   Params{Name: name, Leads: leads}, URL: fmt.Sprintf("/person?id=%d", userID)}) // сразу его карточка: там «Настроить день»
	}
}

// AccountDeleted — человек удалил аккаунт: админы могут скачать его дни, пока не прошёл месяц. Без имени.
func AccountDeleted(db *gorm.DB, orgID, formerID, userID uint) {
	var admins []uint
	for _, m := range activeMembers(db, orgID, models.RoleOwner, models.RoleAdmin) {
		admins = append(admins, m.UserID)
	}
	for _, uid := range without(admins, userID) {
		Enqueue(db, Item{OrgID: orgID, UserID: uid, Kind: KindAccountGone,
			DedupKey: fmt.Sprintf("account-gone:%d:%d", formerID, uid),
			Params:   Params{Count: models.FormerDays}, URL: "/members"})
	}
}
