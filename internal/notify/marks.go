package notify

import (
	"crypto/hmac"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"podlevskikh/awesomeProject/internal/auth"
	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/models"

	"gorm.io/gorm"
)

// Помощник отмечает сделанное (docs/отметка-задач/PRD.md, части В и Д).
//
// В — вечером, за 30 минут до итога дня нанимателю, помощнику: «Мария, спасибо за день! Отметьте, что успели: …»
// (KindMarkLeft). Включено по умолчанию, выключается переключателем «marks» (его показываем с 3 дней с отметками).
//
// Д — через 45 минут после времени задачи (или после end_time) помощнику: «Мария, уже сделали «Обед»?» с кнопкой
// «Да, готово» (KindTaskCheck). О важной спрашиваем всегда, об обычной — пока у человека меньше 3 дней с отметками
// или если он включил «checks». Не чаще раза в час: несколько задач сразу — один пуш без кнопки.
// Кнопка «Уже готово» — и в напоминании до задачи (KindReminder). Кнопка шлёт POST /notify/done с токеном из пуша.

// MarkedDaysEnough — с этого числа дней с отметками человек считается «отмечает сам»: подсказки стихают.
const MarkedDaysEnough = 3

const (
	checkAfterMin = 45  // через сколько минут после задачи спрашиваем «готово?»
	checkStaleMin = 180 // дольше не спрашиваем: поздно, скажет вечерний пуш
	checkEveryMin = 60  // не чаще одного «готово?» в час одному человеку
	eveningBefore = 30  // вечерний пуш — за столько минут до итога дня нанимателю
)

// MarkedDays — в скольких разных днях (по времени дома) человек отметил в этом доме хотя бы одну задачу; не больше 3.
func MarkedDays(db *gorm.DB, orgID, userID uint) int {
	tz := OrgLocation(db, orgID).String()
	if tz == "" || tz == "Local" {
		tz = "UTC"
	}
	var n int
	db.Raw(`SELECT count(*) FROM (SELECT DISTINCT (created_at AT TIME ZONE ?)::date FROM task_marks
		WHERE organization_id = ? AND user_id = ? AND done LIMIT ?) d`, tz, orgID, userID, MarkedDaysEnough).Scan(&n)
	return n
}

// realName — имя человека в доме для текста: данное админом или из аккаунта. Без части почты: лучше текст без имени.
func realName(db *gorm.DB, orgID, userID uint) string {
	if userID == 0 {
		return ""
	}
	var m models.Membership
	if db.Select("display_name").Where("user_id = ? AND organization_id = ?", userID, orgID).First(&m).Error == nil {
		if n := strings.TrimSpace(m.DisplayName); n != "" {
			return n
		}
	}
	var u models.User
	if db.Select("id", "name").First(&u, userID).Error == nil {
		return strings.TrimSpace(u.Name)
	}
	return ""
}

// bossName — «Анна» в «и Анна будет знать»: кто поставил задачу (если он ведёт дом), иначе основной админ.
// Не сам получатель и не помощник; имени нет — пусто, текст без имени.
func bossName(db *gorm.DB, t *models.ScheduleTask, to uint, employerIDs []uint) string {
	if t.CreatedBy != nil && *t.CreatedBy != to {
		for _, id := range employerIDs {
			if id == *t.CreatedBy {
				return realName(db, t.OrganizationID, id)
			}
		}
	}
	for _, m := range activeMembers(db, t.OrganizationID, models.RoleOwner) {
		if m.UserID != to {
			return realName(db, t.OrganizationID, m.UserID)
		}
	}
	return ""
}

// eveningAt — минуты дня, когда помощникам «отметьте, что успели»: за 30 минут до самого раннего итога дня
// нанимателей (у кого он включён; выключен у всех — до самого раннего вообще). -1 — некому или слишком рано.
func (w *Worker) eveningAt(orgID uint, employerIDs []uint) int {
	best, bestOn := -1, -1
	for _, eid := range employerIDs {
		p := LoadPrefs(w.DB, eid, orgID)
		m := minutesOf(p.DigestTime)
		if m < 0 {
			continue
		}
		if best < 0 || m < best {
			best = m
		}
		if p.Enabled(KindDigest) && (bestOn < 0 || m < bestOn) {
			bestOn = m
		}
	}
	if bestOn >= 0 {
		best = bestOn
	}
	if best < eveningBefore {
		return -1
	}
	return best - eveningBefore
}

// markEvening — В: помощнику, у которого остались неотмеченные задачи с прошедшим временем (или без времени).
func (w *Worker) markEvening(orgID uint, local time.Time, tasks []models.ScheduleTask, helperIDs, employerIDs []uint) {
	if len(helperIDs) == 0 || len(tasks) == 0 {
		return
	}
	at := w.eveningAt(orgID, employerIDs)
	now := local.Hour()*60 + local.Minute()
	if at < 0 || now < at || now >= at+10 {
		return
	}
	day := local.Format("2006-01-02")
	d, _ := time.Parse("2006-01-02", day)
	for _, uid := range helperIDs {
		var left []models.ScheduleTask
		for _, t := range tasksOf(tasks, uid) {
			if !t.Completed && (t.Time == "" || minutesOf(t.Time) <= now) {
				left = append(left, t)
			}
		}
		if len(left) == 0 {
			continue
		}
		p := LoadPrefs(w.DB, uid, orgID)
		if !p.Enabled(KindMarkLeft) || p.inQuiet(local) || !calendar.IsWorking(w.DB, orgID, uid, d) {
			continue
		}
		sortByTime(left)
		sort.SliceStable(left, func(i, j int) bool {
			return prioRank(EffectivePriority(w.DB, &left[i])) < prioRank(EffectivePriority(w.DB, &left[j]))
		})
		items, types, langs := taskItems(left)
		Enqueue(w.DB, Item{OrgID: orgID, UserID: uid, Kind: KindMarkLeft,
			DedupKey: fmt.Sprintf("mark-left:%d:%d:%s", orgID, uid, day),
			Params:   Params{Name: realName(w.DB, orgID, uid), Count: len(left), Items: items, ItemTypes: types, ItemLangs: langs},
			URL:      "/today"})
	}
}

// checkDue — минута дня, когда спросить «готово?» о задаче; -1 — не спрашиваем (нет времени).
func checkDue(t *models.ScheduleTask) int {
	if t.Time == "" {
		return -1
	}
	end := minutesOf(t.Time)
	if e := minutesOf(t.EndTime); t.EndTime != "" && e > end {
		end = e
	}
	if end < 0 {
		return -1
	}
	return end + checkAfterMin
}

func checkKey(taskID, uid uint, day string) string {
	return fmt.Sprintf("check:%d:%d:%s", taskID, uid, day)
}

// taskChecks — Д: «готово?» помощникам о задачах сегодняшнего дня, у которых прошло 45 минут.
func (w *Worker) taskChecks(orgID uint, local time.Time, tasks []models.ScheduleTask, helperIDs []uint) {
	if len(helperIDs) == 0 {
		return
	}
	day := local.Format("2006-01-02")
	now := local.Hour()*60 + local.Minute()
	due := map[uint][]*models.ScheduleTask{}
	for i := range tasks {
		t := &tasks[i]
		at := checkDue(t)
		if t.Completed || at < 0 || now < at || now >= at+checkStaleMin {
			continue
		}
		for _, uid := range helperIDs {
			if t.AssignedToUserID == nil || *t.AssignedToUserID == 0 || *t.AssignedToUserID == uid {
				due[uid] = append(due[uid], t)
			}
		}
	}
	if len(due) == 0 {
		return
	}
	employerIDs := employers(w.DB, orgID)
	d, _ := time.Parse("2006-01-02", day)
	for _, uid := range helperIDs {
		list := w.notAsked(due[uid], uid, day)
		if len(list) == 0 {
			continue
		}
		p := LoadPrefs(w.DB, uid, orgID)
		if p.inQuiet(local) || !calendar.IsWorking(w.DB, orgID, uid, d) {
			continue
		}
		all := p.OptedIn("checks") || MarkedDays(w.DB, orgID, uid) < MarkedDaysEnough
		var ask []*models.ScheduleTask
		for _, t := range list {
			if all || EffectivePriority(w.DB, t) == "high" {
				ask = append(ask, t)
			}
		}
		if len(ask) == 0 || w.checkedRecently(uid) {
			continue
		}
		name := realName(w.DB, orgID, uid)
		if len(ask) == 1 {
			t := ask[0]
			Enqueue(w.DB, Item{OrgID: orgID, UserID: uid, Kind: KindTaskCheck, DedupKey: checkKey(t.ID, uid, day),
				Params: Params{Name: name, Title: t.Title, TaskType: t.TaskType, Lang: models.LangStr(t.Lang), Important: EffectivePriority(w.DB, t) == "high",
					Actor: bossName(w.DB, t, uid, employerIDs), TaskID: t.ID, Date: day},
				URL: taskURL(t.ID, day)})
			continue
		}
		var items, types, langs []string
		for _, t := range ask {
			items, types, langs = append(items, t.Title), append(types, t.TaskType), append(langs, models.LangStr(t.Lang))
		}
		Enqueue(w.DB, Item{OrgID: orgID, UserID: uid, Kind: KindTaskCheck, DedupKey: checkKey(ask[0].ID, uid, day),
			Params: Params{Name: name, Count: len(ask), Items: items, ItemTypes: types, ItemLangs: langs}, URL: "/today"})
		for _, t := range ask[1:] { // о них уже спросили вместе с первой: отдельного «готово?» не будет
			w.DB.Create(&models.Notification{OrganizationID: orgID, UserID: uid, Kind: string(KindTaskCheck),
				DedupKey: checkKey(t.ID, uid, day), ScheduledFor: Now(), Status: models.NotificationSkipped, Error: "grouped"})
		}
	}
}

// notAsked — задачи, о которых этого человека сегодня ещё не спрашивали.
func (w *Worker) notAsked(list []*models.ScheduleTask, uid uint, day string) []*models.ScheduleTask {
	if len(list) == 0 {
		return nil
	}
	keys := make([]string, len(list))
	for i, t := range list {
		keys[i] = checkKey(t.ID, uid, day)
	}
	var seen []string
	w.DB.Model(&models.Notification{}).Where("dedup_key IN ?", keys).Pluck("dedup_key", &seen)
	asked := map[string]bool{}
	for _, k := range seen {
		asked[k] = true
	}
	var out []*models.ScheduleTask
	for i, t := range list {
		if !asked[keys[i]] {
			out = append(out, t)
		}
	}
	return out
}

// checkedRecently — человеку уже ушёл (или ждёт отправки) «готово?» за последний час.
func (w *Worker) checkedRecently(uid uint) bool {
	var n int64
	w.DB.Model(&models.Notification{}).Where("user_id = ? AND kind = ? AND status IN ? AND scheduled_for > ?",
		uid, string(KindTaskCheck), []string{models.NotificationQueued, models.NotificationSent}, Now().Add(-checkEveryMin*time.Minute)).Count(&n)
	return n > 0
}

// ── Тексты ──────────────────────────────────────────────────────────────────

// nameList — «Завтрак, Обед и ещё 6»: названия без кавычек, одинаковые один раз.
func nameList(items []string, max int, lang string) string { return nameListN(items, 0, max, lang) }

// nameListN — то же, и ещё extra скрытых (на чужом языке) — тоже в «ещё N».
func nameListN(items []string, extra, max int, lang string) string {
	var parts []string
	shown := map[string]bool{}
	covered := 0
	for _, it := range items {
		if shown[it] {
			covered++
			continue
		}
		if len(parts) == max {
			continue
		}
		shown[it] = true
		covered++
		parts = append(parts, clip(it, 30))
	}
	s := strings.Join(parts, listSep(lang))
	if rest := len(items) - covered + extra; rest > 0 {
		s += tr(lang, "and_more", "n", rest)
	}
	return s
}

// renderMarks — «отметьте, что успели» и «готово?». task — уже «Задача», если название на чужом языке (hide); vis —
// пункты на языке получателя, extra — сколько скрыто (texts_zz_hidden.go).
func renderMarks(kind Kind, l, locale, task string, hide bool, vis Params, extra int, p Params) (title, body string) {
	named := func(key string, kv ...any) string {
		if p.Name != "" {
			return tr(l, key+"_name", append([]any{"name", p.Name}, kv...)...)
		}
		return tr(l, key, kv...)
	}
	list := nameListN(itemTitles(vis, locale), extra, 2, l)
	if len(vis.Items) == 0 && extra > 0 {
		list = trN(l, "hidden.tasks", extra)
	}
	if kind == KindMarkLeft {
		title = named("mark_left.title")
		if len(p.Items) == 1 {
			return title, tr(l, "mark_left.one", "list", list)
		}
		return title, tr(l, "mark_left.many", "list", list)
	}
	if len(p.Items) > 1 { // несколько задач сразу: без кнопки, открывает «Сегодня»
		return named("check.group_title"), tr(l, "check.group_body", "list", list)
	}
	if hide { // «Анна, что уже готово?» — название на чужом языке, вопрос без него
		return named("check.group_title"), ""
	}
	title = named("check.title", "task", quote(l, task))
	if p.Actor != "" {
		body = tr(l, "check.body_by", "actor", p.Actor)
	} else {
		body = tr(l, "check.body")
	}
	if p.Important {
		body = tr(l, "check.important") + " " + body
	}
	return title, body
}

// ── Кнопка в уведомлении ────────────────────────────────────────────────────

// Кнопка «Да, готово» (task_check) и «Уже готово» (task_reminder): категория для приложения, кнопка для браузера
// и одноразовый токен отметки. Идентификатор действия у обеих — DoneAction.
const DoneAction = "done"

// doneAction — добавить кнопку к одиночному пушу о задаче. Групповой «готово?» — без кнопки.
func (w *Worker) doneAction(m *Message, kind Kind, n models.Notification, l string, orgID uint) {
	if kind != KindTaskCheck && kind != KindReminder {
		return
	}
	p := paramsOf(n)
	if p.TaskID == 0 || p.Date == "" || len(p.Items) > 0 {
		return
	}
	tok := DoneToken(w.DB, p.TaskID, n.UserID, p.Date, OrgLocation(w.DB, orgID))
	if tok == "" {
		return
	}
	label := "action.done"
	if kind == KindReminder {
		label = "action.already"
	}
	m.Data["done_token"] = tok
	m.Data["task_id"] = p.TaskID
	m.CategoryID = string(kind)
	m.Actions = []WebAction{{Action: DoneAction, Title: tr(l, label)}}
}

// ── Токен отметки ───────────────────────────────────────────────────────────

// Токен: d1.<задача>.<человек>.<день>.<до>.<подпись>. Подпись — auth.MAC (HMAC-SHA256 на секрете сервера) с версией
// токенов человека: смена пароля и «выйти везде» гасят и эти кнопки. Действует до конца следующего дня по времени
// дома; отмечает одну задачу одного человека и ничего больше. В базе не хранится.

var (
	ErrDoneTokenInvalid = errors.New("invalid done token")
	ErrDoneTokenExpired = errors.New("done token expired")
)

// DoneClaim — что разрешает токен.
type DoneClaim struct {
	TaskID uint
	UserID uint
	Day    string // YYYY-MM-DD — день задачи
	Exp    int64  // unix, до какого момента действует
}

var dayRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func doneMAC(c DoneClaim, tokenVersion int) string {
	return auth.MAC("notify-done", "d1", strconv.FormatUint(uint64(c.TaskID), 10), strconv.FormatUint(uint64(c.UserID), 10),
		c.Day, strconv.FormatInt(c.Exp, 10), strconv.Itoa(tokenVersion))
}

// DoneToken — токен отметки задачи taskID человеком userID за день day (время дома loc). "" — человека нет.
func DoneToken(db *gorm.DB, taskID, userID uint, day string, loc *time.Location) string {
	start, err := time.ParseInLocation("2006-01-02", day, loc)
	if err != nil {
		return ""
	}
	var u models.User
	if db.Select("id", "token_version").First(&u, userID).Error != nil {
		return ""
	}
	c := DoneClaim{TaskID: taskID, UserID: userID, Day: day, Exp: start.AddDate(0, 0, 2).Unix()}
	return fmt.Sprintf("d1.%d.%d.%s.%d.%s", c.TaskID, c.UserID, c.Day, c.Exp, doneMAC(c, u.TokenVersion))
}

// VerifyDoneToken — проверить подпись и срок. Неверный и чужой токен — ErrDoneTokenInvalid, истёкший — ErrDoneTokenExpired.
func VerifyDoneToken(db *gorm.DB, tok string, now time.Time) (DoneClaim, error) {
	var c DoneClaim
	if len(tok) > 200 {
		return c, ErrDoneTokenInvalid
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 6 || parts[0] != "d1" || !dayRe.MatchString(parts[3]) {
		return c, ErrDoneTokenInvalid
	}
	task, err1 := strconv.ParseUint(parts[1], 10, 32)
	user, err2 := strconv.ParseUint(parts[2], 10, 32)
	exp, err3 := strconv.ParseInt(parts[4], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || task == 0 || user == 0 {
		return c, ErrDoneTokenInvalid
	}
	c = DoneClaim{TaskID: uint(task), UserID: uint(user), Day: parts[3], Exp: exp}
	var u models.User
	if db.Select("id", "token_version").First(&u, c.UserID).Error != nil {
		return DoneClaim{}, ErrDoneTokenInvalid
	}
	if !hmac.Equal([]byte(doneMAC(c, u.TokenVersion)), []byte(parts[5])) {
		return DoneClaim{}, ErrDoneTokenInvalid
	}
	if now.Unix() >= c.Exp {
		return DoneClaim{}, ErrDoneTokenExpired
	}
	return c, nil
}
