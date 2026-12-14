package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/routines"
)

// Онбординг, волна 1: день, собранный до аккаунта, сохраняется в дом одним запросом (PRD §7 фронта,
// docs/work/onboarding/PRD.md). Каждая задача — регулярная задача «Ритма дома» на том, кто сохраняет;
// задача для человека, которого ещё нет, — с его меткой: вступит по приглашению с той же меткой — заберёт (joinHome).
// Анкета helperday.app/tool (docs/work/rules-tool/PRD.md фронта) шлёт тот же запрос и сверх него: комментарий к задаче
// (договорённости), повтор «раз в N дней» (уборка раз в 2 недели) и разовые задачи первой недели (one_offs) на том,
// кто сохраняет.

var (
	draftIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	// Ключ человека и задачи из плана, метка приглашения: «nanny», «clean_kitchen».
	planKeyRe = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
)

const (
	maxPlanPeople = 12
	maxPlanTasks  = 40
	maxPlanLabel  = 40
	maxPlanOneOff = 10
	maxPlanDesc   = 2000
)

type planPerson struct {
	Key   string `json:"key"`
	Role  string `json:"role"`
	Label string `json:"label"`
}

type planTask struct {
	Key       string   `json:"key"`
	Title     string   `json:"title"`
	Kind      string   `json:"kind"`
	TimeMode  string   `json:"time_mode"`
	Times     []string `json:"times"`
	Weekdays  []int    `json:"weekdays"`
	StartDate string   `json:"start_date"`
	PersonKey *string  `json:"person_key"`
	// Комментарий к задаче (анкета: договорённости), до 2000 знаков. Пусто — нет.
	Description string `json:"description"`
	// 2…60 — «каждые N дней» от start_date, weekdays тогда не нужны; 0 — по дням недели.
	EveryN int `json:"every_n"`
}

// planOneOff — разовая задача на день (первая неделя из анкеты), на том, кто сохраняет.
type planOneOff struct {
	Date        string `json:"date"`
	Title       string `json:"title"`
	Description string `json:"description"`
}

type planRequest struct {
	DraftID string       `json:"draft_id"`
	People  []planPerson `json:"people"`
	Tasks   []planTask   `json:"tasks"`
	OneOffs []planOneOff `json:"one_offs"`
}

type planOneOffView struct {
	ID    uint   `json:"id"`
	Date  string `json:"date"`
	Title string `json:"title"`
}

type planRoutineView struct {
	ID               uint   `json:"id"`
	Key              string `json:"key"`
	Title            string `json:"title"`
	AssignedToUserID uint   `json:"assigned_to_user_id"`
	AssigneeKey      string `json:"assignee_key"`
	AssigneeLabel    string `json:"assignee_label"`
}

type planDishTypeView struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

type planResult struct {
	DraftID   string             `json:"draft_id"`
	Created   bool               `json:"created"`
	Routines  []planRoutineView  `json:"routines"`
	DishTypes []planDishTypeView `json:"dish_types"`
	People    []planPerson       `json:"people"`
	OneOffs   []planOneOffView   `json:"one_offs"`
}

// mealTypeNames — типы блюд для еды из заготовки, на языке интерфейса (как «Breakfast», «Lunch», «Dinner» в словарях фронта).
var mealTypeNames = map[string]map[string]string{
	"en":  {"breakfast": "Breakfast", "lunch": "Lunch", "dinner": "Dinner"},
	"ru":  {"breakfast": "Завтрак", "lunch": "Обед", "dinner": "Ужин"},
	"es":  {"breakfast": "Desayuno", "lunch": "Almuerzo", "dinner": "Cena"},
	"fil": {"breakfast": "Almusal", "lunch": "Tanghalian", "dinner": "Hapunan"},
	"id":  {"breakfast": "Sarapan", "lunch": "Makan siang", "dinner": "Makan malam"},
	"el":  {"breakfast": "Πρωινό", "lunch": "Μεσημεριανό", "dinner": "Βραδινό"},
	"uk":  {"breakfast": "Сніданок", "lunch": "Обід", "dinner": "Вечеря"},
	"ne":  {"breakfast": "बिहानको नास्ता", "lunch": "दिउँसोको खाना", "dinner": "बेलुकीको खाना"},
	"si":  {"breakfast": "උදේ කෑම", "lunch": "දවල් කෑම", "dinner": "රෑ කෑම"},
	"ar":  {"breakfast": "الفطور", "lunch": "الغداء", "dinner": "العشاء"},
}

// mealTypeName — тип блюда для еды из заготовки: завтрак, обед, ужин — на языке человека; другая еда — по названию задачи.
func mealTypeName(locale, key, title string) string {
	if n, ok := mealTypeNames[pickLocale(locale)][key]; ok {
		return n
	}
	if r := []rune(title); len(r) > 40 {
		return strings.TrimSpace(string(r[:40]))
	}
	return title
}

// validPlanTask — задача плана → регулярная задача (без дома, автора и блюд). Пишет 400 и возвращает false.
func validPlanTask(c *gin.Context, t planTask, today time.Time, labels map[string]string, r *models.Routine) bool {
	if !planKeyRe.MatchString(t.Key) {
		bad(c, "bad_task", "task key: [a-z0-9_-]{1,32}")
		return false
	}
	switch t.Kind {
	case models.RoutineFood, models.RoutineClean, models.RoutineKid, models.RoutinePet, models.RoutineOther:
	default:
		bad(c, "bad_kind", "kind must be food|clean|kid|pet|other")
		return false
	}
	title := strings.Join(strings.Fields(t.Title), " ")
	if title == "" || utf8.RuneCountInString(title) > 120 || !utf8.ValidString(title) {
		bad(c, "bad_title", "title is required, up to 120 characters")
		return false
	}
	desc := strings.TrimSpace(t.Description)
	if utf8.RuneCountInString(desc) > maxPlanDesc || !utf8.ValidString(desc) {
		bad(c, "bad_description", "description: up to 2000 characters")
		return false
	}
	repeat, days, everyN := models.RepeatWeekdays, "", 1
	if t.EveryN != 0 {
		if t.EveryN < 2 || t.EveryN > 60 {
			bad(c, "bad_every_n", "every_n: 2..60, or 0 for weekdays")
			return false
		}
		repeat, everyN = models.RepeatEveryN, t.EveryN
	} else {
		days = routines.SortedWeekdays(t.Weekdays)
		if days == "" {
			bad(c, "bad_weekdays", "choose at least one weekday (1 = Mon … 7 = Sun)")
			return false
		}
		for _, d := range t.Weekdays {
			if d < 1 || d > 7 {
				bad(c, "bad_weekdays", "weekdays: 1 = Mon … 7 = Sun")
				return false
			}
		}
	}
	d, err := time.Parse("2006-01-02", t.StartDate)
	start := clock.Day(d)
	// Телефон считает «завтра» по своему поясу, дом — по своему: день в запасе в обе стороны.
	if err != nil || start.Before(today.AddDate(0, 0, -1)) || start.After(today.AddDate(0, 0, 31)) {
		bad(c, "bad_start_date", "start_date: YYYY-MM-DD, from yesterday to a month ahead")
		return false
	}
	times := []string{}
	for _, tm := range t.Times {
		if tm = strings.TrimSpace(tm); tm == "" {
			continue
		}
		if !hhmm.MatchString(tm) {
			bad(c, "bad_time", "times: HH:MM")
			return false
		}
		times = append(times, tm)
	}
	mode := t.TimeMode
	switch mode {
	case models.TimeExact:
		if len(times) < 1 || len(times) > 6 {
			bad(c, "bad_times", "exact time: 1..6 times")
			return false
		}
		sort.Strings(times)
	case models.TimeSpan:
		if len(times) != 2 || times[0] >= times[1] {
			bad(c, "bad_times", "time span: from < to")
			return false
		}
	case models.TimeAny, "":
		mode, times = models.TimeAny, []string{}
	default:
		bad(c, "bad_time_mode", "time_mode must be exact|span|any")
		return false
	}
	raw, _ := json.Marshal(times)
	key, label := "", ""
	if t.PersonKey != nil {
		l, ok := labels[*t.PersonKey]
		if !ok {
			bad(c, "bad_person_key", "person_key: a key from people, or null")
			return false
		}
		key, label = *t.PersonKey, l
	}
	*r = models.Routine{
		Kind: t.Kind, Title: title, Description: desc, Active: true,
		RepeatKind: repeat, Weekdays: days, EveryN: everyN, StartDate: start, AnchorDate: start,
		TimeMode: mode, Times: string(raw), AssigneeKey: key, AssigneeLabel: label,
	}
	return true
}

// errPlanSaved — этот черновик в доме уже сохранили (повтор после потерянного ответа).
var errPlanSaved = errors.New("plan already saved")

// SavePlan — POST /orgs/:orgId/plan (основной админ и админ): день из онбординга. 201 — создано; 200 — этот draft_id
// в доме уже сохраняли: ничего не создаём, отвечаем тем же. Контракт — onboarding-backend.md в заметках сессий
// и docs/work/onboarding/PRD.md фронта.
func (h *AdminHandler) SavePlan(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	var req planRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		bad(c, "bad_json", "invalid body (up to 64 KB)")
		return
	}
	if !draftIDRe.MatchString(req.DraftID) {
		bad(c, "bad_draft_id", "draft_id: [A-Za-z0-9_-]{1,64}")
		return
	}
	m := middleware.MustMembership(c)
	orgID := m.OrganizationID

	// Повтор — до проверки тела: прежний ответ, даже если черновик на телефоне с тех пор поменяли.
	if saved, ok := h.savedPlan(orgID, req.DraftID); ok {
		c.Data(http.StatusOK, "application/json; charset=utf-8", []byte(saved))
		return
	}

	if len(req.People) > maxPlanPeople {
		bad(c, "bad_person", "up to 12 people")
		return
	}
	labels := map[string]string{}
	people := make([]planPerson, 0, len(req.People))
	for _, p := range req.People {
		label := strings.Join(strings.Fields(p.Label), " ")
		ok := planKeyRe.MatchString(p.Key) && label != "" && utf8.ValidString(label) && utf8.RuneCountInString(label) <= maxPlanLabel
		switch p.Role {
		case string(models.RoleAdmin), string(models.RoleHelper), "none":
		default:
			ok = false
		}
		if _, dup := labels[p.Key]; !ok || dup {
			bad(c, "bad_person", "people: key [a-z0-9_-]{1,32}, role admin|helper|none, label 1..40 characters")
			return
		}
		labels[p.Key] = label
		people = append(people, planPerson{Key: p.Key, Role: p.Role, Label: label})
	}
	// Без повторяющихся задач можно, если есть разовые (анкета: человек снял всё, кроме первой недели).
	if len(req.Tasks) > maxPlanTasks || (len(req.Tasks) < 1 && len(req.OneOffs) < 1) {
		bad(c, "bad_tasks", "tasks: 1..40")
		return
	}
	if len(req.OneOffs) > maxPlanOneOff {
		bad(c, "bad_one_offs", "one_offs: up to 10")
		return
	}
	today := clock.OrgToday(h.db, orgID)
	oneOffs := make([]models.ScheduleTask, len(req.OneOffs))
	oneOffDays := make([]time.Time, len(req.OneOffs))
	for i, o := range req.OneOffs {
		title := strings.Join(strings.Fields(o.Title), " ")
		desc := strings.TrimSpace(o.Description)
		d, err := time.Parse("2006-01-02", o.Date)
		day := clock.Day(d)
		switch {
		case title == "" || utf8.RuneCountInString(title) > 120 || !utf8.ValidString(title):
			bad(c, "bad_title", "one_offs: title is required, up to 120 characters")
			return
		case utf8.RuneCountInString(desc) > maxPlanDesc || !utf8.ValidString(desc):
			bad(c, "bad_description", "one_offs: description up to 2000 characters")
			return
		case err != nil || day.Before(today.AddDate(0, 0, -1)) || day.After(today.AddDate(0, 0, 60)):
			bad(c, "bad_date", "one_offs: date YYYY-MM-DD, from yesterday to two months ahead")
			return
		}
		author := m.UserID
		oneOffs[i] = models.ScheduleTask{OrganizationID: orgID, TaskType: "custom", Title: title, Description: desc,
			AssignedToUserID: &author, CreatedBy: &author}
		oneOffDays[i] = day
	}
	built := make([]models.Routine, len(req.Tasks))
	for i, t := range req.Tasks {
		if !validPlanTask(c, t, today, labels, &built[i]) {
			return
		}
		built[i].OrganizationID, built[i].AssignedToUserID, built[i].CreatedBy = orgID, m.UserID, m.UserID
	}
	var user models.User
	if err := h.db.Select("id", "locale").First(&user, m.UserID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	// Задачи анкеты написаны на языке интерфейса того, кто её прошёл.
	lang := models.LangOf(user.Locale)
	for i := range built {
		built[i].Lang = lang
	}
	for i := range oneOffs {
		oneOffs[i].Lang = lang
	}

	res := planResult{DraftID: req.DraftID, Created: true, Routines: []planRoutineView{}, DishTypes: []planDishTypeView{}, People: people,
		OneOffs: []planOneOffView{}}
	err := h.db.Transaction(func(tx *gorm.DB) error {
		if err := lockHome(tx, orgID); err != nil {
			return err
		}
		// Тот же черновик мог прийти дважды подряд: второй ждал замок и видит первый.
		var n int64
		if err := tx.Model(&models.OnboardingPlan{}).Where("organization_id = ? AND draft_id = ?", orgID, req.DraftID).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return errPlanSaved
		}
		types := map[string]uint{} // название (без регистра) → тип блюда
		for i := range built {
			r := &built[i]
			var dishes []models.RoutineDish
			if r.Kind == models.RoutineFood {
				id, err := h.ensureDishType(tx, orgID, mealTypeName(user.Locale, req.Tasks[i].Key, r.Title), lang, types, &res)
				if err != nil {
					return err
				}
				dishes = []models.RoutineDish{{Position: 1, DishTypeID: id, Servings: models.DefaultMealServings}}
			}
			if err := tx.Omit("Dishes", "Checklist").Create(r).Error; err != nil {
				return err
			}
			if err := saveParts(tx, r.ID, dishes, nil); err != nil {
				return err
			}
			res.Routines = append(res.Routines, planRoutineView{ID: r.ID, Key: req.Tasks[i].Key, Title: r.Title,
				AssignedToUserID: r.AssignedToUserID, AssigneeKey: r.AssigneeKey, AssigneeLabel: r.AssigneeLabel})
		}
		for i := range oneOffs {
			day, err := models.EnsureDailySchedule(tx, orgID, oneOffDays[i], false)
			if err != nil {
				return err
			}
			oneOffs[i].ScheduleID = day.ID
			if err := tx.Create(&oneOffs[i]).Error; err != nil {
				return err
			}
			res.OneOffs = append(res.OneOffs, planOneOffView{ID: oneOffs[i].ID, Date: oneOffDays[i].Format("2006-01-02"), Title: oneOffs[i].Title})
		}
		saved, _ := json.Marshal(planResult{DraftID: res.DraftID, Created: false, Routines: res.Routines, DishTypes: res.DishTypes,
			People: res.People, OneOffs: res.OneOffs})
		return tx.Create(&models.OnboardingPlan{OrganizationID: orgID, DraftID: req.DraftID, Result: string(saved)}).Error
	})
	if errors.Is(err, errPlanSaved) {
		if saved, ok := h.savedPlan(orgID, req.DraftID); ok {
			c.Data(http.StatusOK, "application/json; charset=utf-8", []byte(saved))
			return
		}
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to save the plan"})
		return
	}
	routines.EnsureDays(h.db, orgID, routines.Days)
	c.JSON(http.StatusCreated, res)
}

func (h *AdminHandler) savedPlan(orgID uint, draftID string) (string, bool) {
	var p models.OnboardingPlan
	if h.db.Where("organization_id = ? AND draft_id = ?", orgID, draftID).First(&p).Error != nil {
		return "", false
	}
	return p.Result, true
}

// ensureDishType — тип блюда с этим названием (без учёта регистра): есть — берём, нет — заводим последним.
func (h *AdminHandler) ensureDishType(tx *gorm.DB, orgID uint, name string, lang *string, seen map[string]uint, res *planResult) (uint, error) {
	low := strings.ToLower(name)
	if id, ok := seen[low]; ok {
		return id, nil
	}
	var dt models.DishType
	err := tx.Where("organization_id = ? AND LOWER(name) = LOWER(?)", orgID, name).Order("id").First(&dt).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		var last int
		if err := tx.Model(&models.DishType{}).Where("organization_id = ?", orgID).Select("COALESCE(MAX(position), 0)").Scan(&last).Error; err != nil {
			return 0, err
		}
		dt = models.DishType{OrganizationID: orgID, Name: name, Position: last + 1, Lang: lang}
		err = tx.Create(&dt).Error
	}
	if err != nil {
		return 0, err
	}
	seen[low] = dt.ID
	res.DishTypes = append(res.DishTypes, planDishTypeView{ID: dt.ID, Name: dt.Name})
	return dt.ID, nil
}

// takeLabelledTasks — человек вступил по приглашению с меткой key: регулярные задачи дома с этой меткой теперь его,
// метка снята; их несделанные задачи дня с сегодняшнего дня — тоже (в его выходной — по обычным правилам, тому,
// кто ставил). Сделанные и прошлые остаются как были. Вызывать внутри транзакции joinHome.
func takeLabelledTasks(tx *gorm.DB, orgID uint, key string, userID uint) error {
	if key == "" {
		return nil
	}
	var ids []uint
	if err := tx.Model(&models.Routine{}).Where("organization_id = ? AND assignee_key = ?", orgID, key).Pluck("id", &ids).Error; err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	if err := tx.Model(&models.Routine{}).Where("id IN ?", ids).
		Updates(map[string]any{"assigned_to_user_id": userID, "assignee_key": "", "assignee_label": ""}).Error; err != nil {
		return err
	}
	today := clock.OrgToday(tx, orgID)
	days := tx.Model(&models.DailySchedule{}).Select("id").Where("organization_id = ? AND date >= ?", orgID, today)
	// Только те, что лежали по метке на том, кто собирал день: отданные на день кому-то ещё не трогаем.
	if err := tx.Model(&models.ScheduleTask{}).
		Where("organization_id = ? AND routine_id IN ? AND completed = ? AND assignee_label <> '' AND schedule_id IN (?)", orgID, ids, false, days).
		Updates(map[string]any{"assigned_to_user_id": userID, "assignee_label": ""}).Error; err != nil {
		return err
	}
	routines.Reassign(tx, orgID, today, today.AddDate(0, 0, routines.Days-1))
	return nil
}
