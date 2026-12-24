package models

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/kitchen"
)

// «Ритм дома»: регулярная задача (Routine) — то, что повторяется в доме: обед, уборка кухни,
// лоток кота. Из неё каждый день собирается задача дня (ScheduleTask.RoutineID).
// Требования: helper/docs/work/routines/PRD.md.

// DishType — тип блюда дома («Обед», «Суп»…). Свой у каждого дома, заводит тот, кто ведёт дом.
type DishType struct {
	ID             uint   `gorm:"primaryKey" json:"id"`
	OrganizationID uint   `gorm:"not null;uniqueIndex:idx_dish_type_org_name" json:"organization_id"`
	Name           string `gorm:"not null;uniqueIndex:idx_dish_type_org_name" json:"name"`
	Position       int    `gorm:"default:0" json:"position"`
	// Lang — язык, на котором написано название (models/lang.go); nil — неизвестен.
	Lang      *string   `gorm:"type:varchar(8)" json:"lang,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Виды повторения.
const (
	RepeatWeekdays = "weekdays" // по дням недели (Weekdays: «1,3,5», ISO 1 = Пн)
	RepeatEveryN   = "every_n"  // каждые N дней от AnchorDate
)

// Как задача привязана ко времени — как у обычной задачи.
const (
	TimeExact = "exact" // Times: ["10:00","16:00"] — каждое время своя задача
	TimeSpan  = "span"  // Times: ["09:30","11:00"] — с и по
	TimeAny   = "any"   // когда удобно
)

// Категории «Ритма дома» — какие поля у задачи видны.
const (
	RoutineFood  = "food"
	RoutineClean = "clean"
	RoutineKid   = "kid"
	RoutinePet   = "pet"
	RoutineOther = "other"
	// День заготовки (PRD автоплана 4, 8.2; задача 07): без блюд и порций, с длительностью DurationMin. В нём несколько
	// готовок (Cook с TaskID задачи дня) — пакеты в запас и части в еды. Меню, покупки по меню (кроме его готовок) и
	// «начать готовить» его едой не считают: тип задачи дня — TaskPrep, а не "meal".
	RoutinePrep = "prep"
)

// TaskPrep — тип задачи дня заготовки (ScheduleTask.TaskType).
const TaskPrep = "prep"

// Длительность дня заготовки, минуты: по умолчанию, пределы; из неё PrepCleanupMin — на уборку (H6).
const (
	DefaultPrepMin = 60
	MinPrepMin     = 15
	MaxPrepMin     = 300
	PrepCleanupMin = 30
)

// MaxRoutineDishes — сколько блюд может быть в приёме пищи.
const MaxRoutineDishes = 5

// MaxDishTypes — сколько совместимых типов у одного блюда (вместе с основным).
const MaxDishTypes = 5

// «Как кормим» (Routine.FeedMode).
const (
	FeedCook     = "cook"      // готовить
	FeedStock    = "stock"     // из запаса
	FeedFromMeal = "from_meal" // часть другой еды (FeedFromRoutineID)
	FeedNoCook   = "nocook"    // без готовки и без покупок
)

// ValidFeedMode — известный способ «как кормим».
func ValidFeedMode(m string) bool {
	switch m {
	case FeedCook, FeedStock, FeedFromMeal, FeedNoCook:
		return true
	}
	return false
}

type Routine struct {
	ID             uint   `gorm:"primaryKey" json:"id"`
	OrganizationID uint   `gorm:"index;not null" json:"organization_id"`
	Kind           string `gorm:"type:varchar(16);not null" json:"kind"` // food | clean | kid | pet | other
	Title          string `gorm:"not null" json:"title"`
	Description    string `gorm:"type:text" json:"description"` // комментарий
	TaskCategoryID *uint  `gorm:"index" json:"task_category_id,omitempty"`
	Priority       string `json:"priority,omitempty"` // high | normal
	Active         bool   `gorm:"default:true" json:"active"`

	RepeatKind string    `gorm:"type:varchar(16);not null" json:"repeat_kind"`
	Weekdays   string    `json:"weekdays"`
	EveryN     int       `gorm:"default:1" json:"every_n"`
	StartDate  time.Time `gorm:"type:date;not null" json:"start_date"`
	// От какой даты считаются «каждые N дней»; после переноса на другой день — от него.
	AnchorDate time.Time `gorm:"type:date;not null" json:"anchor_date"`

	TimeMode string `gorm:"type:varchar(8);not null;default:'any'" json:"time_mode"`
	Times    string `gorm:"type:text" json:"times"` // JSON []string
	// «Другие дни» (только «по дням недели»): в эти дни недели своё время и свои порции блюд.
	// Weekdays — все дни задачи, вместе с этими; остальные дни идут по Times и порциям блюд.
	DayGroups DayGroups `gorm:"type:text" json:"day_groups"`

	// Еда «для малыша» (PRD автоплана, раздел 4): порции детские, по умолчанию ½. Не путать с Kind = kid
	// (распорядок ребёнка: купание, сон).
	ForKid bool `gorm:"not null;default:false" json:"for_kid"`
	// «Как кормим» (FeedCook…): пока только хранится и правится в форме, поведение — в задачах 04, 06, 09.
	FeedMode string `gorm:"type:varchar(12);not null;default:'cook'" json:"feed_mode"`
	// Для FeedFromMeal — еда этого дома, частью которой кормим (детский ужин из семейного). Иначе nil.
	FeedFromRoutineID *uint `gorm:"index" json:"feed_from_routine_id"`
	// Сколько длится день заготовки, минуты (только у RoutinePrep; у остальных 0).
	DurationMin int `gorm:"not null;default:0" json:"duration_min,omitempty"`

	AssignedToUserID uint `gorm:"index;not null" json:"assigned_to_user_id"`
	// Задача из онбординга для человека, которого ещё нет в доме: стоит на том, кто собирал день, с меткой.
	// AssigneeKey — ключ человека из плана («nanny»), с ним же приглашение (Invite.Label); вступил — задача его,
	// метка снимается (joinHome). AssigneeLabel — подпись на языке интерфейса («няня»). Пусто — метки нет.
	AssigneeKey   string `gorm:"type:varchar(32);not null;default:''" json:"assignee_key"`
	AssigneeLabel string `gorm:"type:varchar(40);not null;default:''" json:"assignee_label"`
	CreatedBy     uint   `gorm:"not null" json:"created_by"`
	// Lang — язык, на котором написаны название, комментарий и «Что входит» (models/lang.go); nil — неизвестен.
	Lang      *string   `gorm:"type:varchar(8)" json:"lang,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	Dishes    []RoutineDish          `gorm:"foreignKey:RoutineID" json:"dishes"`
	Checklist []RoutineChecklistItem `gorm:"foreignKey:RoutineID" json:"checklist"`
}

// TimeList — времена задачи из JSON.
func (r Routine) TimeList() []string {
	var out []string
	if r.Times != "" {
		_ = json.Unmarshal([]byte(r.Times), &out)
	}
	return out
}

// DayGroup — «другие дни» задачи: дни недели (ISO, 1 = Пн), их время (как Times при том же TimeMode)
// и порции блюд по номерам в половинках (только у еды; 0 — как у блюда). В базе — DayGroups.
type DayGroup struct {
	Weekdays []int    `json:"weekdays"`
	Times    []string `json:"times"`
	Servings []Halves `json:"servings,omitempty"`
	// Во входе пришли servings (старое приложение), а не servings_half: см. KeepHalves.
	legacyInput bool
}

// KeepHalves — «другие дни» от старого приложения: целое, равное округлённому текущему (2½ показали как 3), — не правка,
// ½ остаётся (models.ServingsIn). Текущая группа — с теми же днями недели.
func (g *DayGroup) KeepHalves(current []DayGroup) {
	if !g.legacyInput {
		return
	}
	for _, c := range current {
		if !sameDays(c.Weekdays, g.Weekdays) {
			continue
		}
		for i := range g.Servings {
			if i < len(c.Servings) {
				sent := g.Servings[i]
				g.Servings[i], _ = ServingsIn{Servings: &sent}.Resolve(c.Servings[i])
			}
		}
	}
}

func sameDays(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	set := map[int]bool{}
	for _, d := range a {
		set[d] = true
	}
	for _, d := range b {
		if !set[d] {
			return false
		}
	}
	return true
}

// isoWeekday — день недели по ISO: 1 = Пн … 7 = Вс.
func isoWeekday(date time.Time) int {
	if wd := int(date.Weekday()); wd != 0 {
		return wd
	}
	return 7
}

// GroupOn — «другие дни», в которые попадает эта дата; nil — обычный день задачи.
func (r Routine) GroupOn(date time.Time) *DayGroup {
	if r.RepeatKind != RepeatWeekdays {
		return nil
	}
	wd := isoWeekday(date)
	for i := range r.DayGroups {
		for _, d := range r.DayGroups[i].Weekdays {
			if d == wd {
				return &r.DayGroups[i]
			}
		}
	}
	return nil
}

// TimesOn — время задачи в эту дату: у «других дней» своё.
func (r Routine) TimesOn(date time.Time) []string {
	if g := r.GroupOn(date); g != nil && r.TimeMode != TimeAny {
		return append([]string{}, g.Times...)
	}
	return r.TimeList()
}

// DishesOn — блюда задачи с порциями этой даты: у «других дней» свои.
func (r Routine) DishesOn(dishes []RoutineDish, date time.Time) []RoutineDish {
	g := r.GroupOn(date)
	if g == nil {
		return dishes
	}
	out := make([]RoutineDish, len(dishes))
	copy(out, dishes)
	for i := range out {
		if p := out[i].Position - 1; p >= 0 && p < len(g.Servings) && g.Servings[p] > 0 {
			out[i].Servings = g.Servings[p]
		}
	}
	return out
}

// RoutineDish — блюдо приёма пищи: номер, тип, порции.
type RoutineDish struct {
	ID         uint   `gorm:"primaryKey" json:"id"`
	RoutineID  uint   `gorm:"index;not null" json:"routine_id"`
	Position   int    `gorm:"not null" json:"position"` // 1..5
	DishTypeID uint   `gorm:"not null" json:"dish_type_id"`
	Servings   Halves `gorm:"column:servings_half" json:"servings"` // в половинках
	// Совместимые типы кроме основного (детский завтрак: «Завтрак» или «Перекус»): рецепт подбирается среди
	// всех. В API — DishTypes() полем dish_types, основной первым.
	ExtraDishTypes IDList `gorm:"type:jsonb" json:"-"`
}

// DishTypes — все типы блюда: основной и совместимые.
func (d RoutineDish) DishTypes() []uint {
	out := []uint{d.DishTypeID}
	for _, id := range d.ExtraDishTypes {
		if id != d.DishTypeID {
			out = append(out, id)
		}
	}
	return out
}

// MarshalJSON — блюдо в API с dish_types.
func (d RoutineDish) MarshalJSON() ([]byte, error) {
	type plain RoutineDish
	return json.Marshal(struct {
		plain
		DishTypes []uint `json:"dish_types"`
	}{plain(d), d.DishTypes()})
}

// UnmarshalJSON — блюдо из ответа API (MCP читает ответ обработчика): dish_types → ExtraDishTypes.
func (d *RoutineDish) UnmarshalJSON(b []byte) error {
	type plain RoutineDish
	var in struct {
		plain
		DishTypes []uint `json:"dish_types"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	*d = RoutineDish(in.plain)
	d.ExtraDishTypes = nil
	for _, id := range in.DishTypes {
		if id != d.DishTypeID {
			d.ExtraDishTypes = append(d.ExtraDishTypes, id)
		}
	}
	return nil
}

// IDList — список id в колонке jsonb ([3,7]); пусто — NULL.
type IDList []uint

// Scan — из jsonb.
func (l *IDList) Scan(v any) error {
	*l = nil
	var b []byte
	switch x := v.(type) {
	case nil:
		return nil
	case []byte:
		b = x
	case string:
		b = []byte(x)
	default:
		return fmt.Errorf("IDList: unexpected %T", v)
	}
	if len(b) == 0 {
		return nil
	}
	return json.Unmarshal(b, (*[]uint)(l))
}

// Value — в jsonb.
func (l IDList) Value() (driver.Value, error) {
	if len(l) == 0 {
		return nil, nil
	}
	b, err := json.Marshal([]uint(l))
	return string(b), err
}

// RoutineChecklistItem — пункт «Что входит».
type RoutineChecklistItem struct {
	ID        uint   `gorm:"primaryKey" json:"id"`
	RoutineID uint   `gorm:"index;not null" json:"routine_id"`
	Position  int    `gorm:"not null" json:"position"`
	Text      string `gorm:"not null" json:"text"`
}

// RoutineSkip — задачу дня удалили вручную: в эту дату больше не ставим.
type RoutineSkip struct {
	ID        uint      `gorm:"primaryKey"`
	RoutineID uint      `gorm:"uniqueIndex:idx_routine_skip"`
	Date      time.Time `gorm:"type:date;uniqueIndex:idx_routine_skip"`
}

// Решения на день, когда исполнитель отдыхает.
const (
	DecisionMe   = "me"   // тому, кто поставил (по умолчанию)
	DecisionUser = "user" // другому работающему помощнику
	DecisionMove = "move" // на следующий рабочий день исполнителя (не еда)
	DecisionSkip = "skip" // не делать
	DecisionTime = "time" // в тот же день, но в другое время (TargetTime)
)

// RoutineDayDecision — что делать с регулярной задачей в день, когда исполнитель отдыхает.
type RoutineDayDecision struct {
	ID         uint       `gorm:"primaryKey" json:"id"`
	RoutineID  uint       `gorm:"uniqueIndex:idx_routine_decision;not null" json:"routine_id"`
	Date       time.Time  `gorm:"type:date;uniqueIndex:idx_routine_decision;not null" json:"date"`
	Action     string     `gorm:"type:varchar(8);not null" json:"action"`
	UserID     *uint      `json:"user_id,omitempty"`
	TargetDate *time.Time `gorm:"type:date;index" json:"target_date,omitempty"`                     // для move
	TargetTime string     `gorm:"type:varchar(5);not null;default:''" json:"target_time,omitempty"` // ЧЧ:ММ; пусто — время из распорядка
	DecidedBy  uint       `json:"decided_by"`
	// «Каждые N дней» до переноса: передумали — отсчёт возвращается.
	PrevAnchor *time.Time `gorm:"type:date" json:"-"`
	// Задача дня, какой она была до «не делать» и переноса (блюда, порции, отметки): передумали — возвращается она же.
	// JSON строк таблиц, см. routines.Stash.
	Kept      string    `gorm:"type:text" json:"-"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TaskDish — блюдо задачи-приёма пищи на день: номер и тип из регулярной задачи, выбранный рецепт и
// свои порции (0 — как у задачи). Нужно, когда у блюд разные порции (суп ×1 при остальных ×2).
type TaskDish struct {
	ID         uint   `gorm:"primaryKey" json:"id"`
	TaskID     uint   `gorm:"index;not null" json:"task_id"`
	Position   int    `gorm:"not null" json:"position"`
	RecipeID   *uint  `gorm:"index" json:"recipe_id,omitempty"`
	DishTypeID *uint  `json:"dish_type_id,omitempty"`
	Servings   Halves `gorm:"column:servings_half" json:"servings"` // в половинках
	// Откуда еда: nil — готовим, иначе пакет (Batch), который только разогреть.
	BatchID *uint `gorm:"index" json:"batch_id,omitempty"`
}

// TaskDishView — блюдо задачи в ответе API.
type TaskDishView struct {
	Position   int    `json:"position"`
	RecipeID   *uint  `json:"recipe_id,omitempty"`
	DishTypeID *uint  `json:"dish_type_id,omitempty"`
	DishType   string `json:"dish_type,omitempty"`
	Servings   Halves `json:"servings"` // уже с учётом задачи: 0 у блюда → порции задачи
	BatchID    *uint  `json:"batch_id,omitempty"`
	// Missing — чего в доме нет для этого блюда (kitchen.Missing); нет поля — всё есть или неизвестно.
	Missing kitchen.Needs `json:"missing,omitempty"`
}

// ChecklistEntry — пункт «Что входит» в задаче дня.
type ChecklistEntry struct {
	Text string `json:"text"`
	Done bool   `json:"done"`
}

// StandardServings — «стандартное» число порций приёма пищи: самое частое у блюд (при равенстве — большее).
func StandardServings(dishes []RoutineDish) Halves {
	cnt := map[Halves]int{}
	best, bestN := DefaultMealServings, 0
	for _, d := range dishes {
		cnt[d.Servings]++
	}
	for s, n := range cnt {
		if n > bestN || (n == bestN && s > best) {
			best, bestN = s, n
		}
	}
	return best
}

// fillRoutineDishes — у задач еды из «Ритма дома»: обычные порции — из регулярной задачи,
// блюда по номерам с типом и порциями.
func fillRoutineDishes(db *gorm.DB, tasks []ScheduleTask, ids []uint, idx map[uint]int) {
	routineIDs := []uint{}
	for _, id := range ids {
		if t := tasks[idx[id]]; t.RoutineID != nil {
			routineIDs = append(routineIDs, *t.RoutineID)
		}
	}
	if len(routineIDs) > 0 {
		var rd []RoutineDish
		db.Where("routine_id IN ?", routineIDs).Order("position").Find(&rd)
		by := map[uint][]RoutineDish{}
		for _, d := range rd {
			by[d.RoutineID] = append(by[d.RoutineID], d)
		}
		var kids []uint
		db.Model(&Routine{}).Where("id IN ? AND for_kid = ?", routineIDs, true).Pluck("id", &kids)
		kid := map[uint]bool{}
		for _, id := range kids {
			kid[id] = true
		}
		kidTasks := []uint{}
		for _, id := range ids {
			if t := &tasks[idx[id]]; t.RoutineID != nil {
				t.ForKid = kid[*t.RoutineID]
				if t.ForKid {
					kidTasks = append(kidTasks, t.ID)
				}
			}
		}
		if len(kidTasks) > 0 {
			var refs []KidRefusal
			// Ответ API дополняется по возможности, как замены в FillMealInfo: не прочли — задача без «не ела».
			if db.Select("task_id", "recipe_id").Where("task_id IN ?", kidTasks).Order("id").Find(&refs).Error != nil {
				refs = nil
			}
			for _, r := range refs {
				if i, ok := idx[r.TaskID]; ok {
					tasks[i].Refused = append(tasks[i].Refused, r.RecipeID)
				}
			}
		}
		// У «других дней» свои порции: «обычно» — по дню недели задачи дня.
		var rs []Routine
		db.Select("id", "repeat_kind", "day_groups").Where("id IN ? AND day_groups IS NOT NULL AND day_groups NOT IN ('', 'null', '[]')", routineIDs).Find(&rs)
		grouped := map[uint]Routine{}
		dates := map[uint]time.Time{}
		if len(rs) > 0 {
			for _, r := range rs {
				grouped[r.ID] = r
			}
			sids := []uint{}
			for _, id := range ids {
				sids = append(sids, tasks[idx[id]].ScheduleID)
			}
			var ds []DailySchedule
			db.Select("id", "date").Where("id IN ?", sids).Find(&ds)
			for _, d := range ds {
				dates[d.ID] = d.Date
			}
		}
		for _, id := range ids {
			t := &tasks[idx[id]]
			if t.RoutineID == nil || len(by[*t.RoutineID]) == 0 {
				continue
			}
			dishes := by[*t.RoutineID]
			if r, ok := grouped[*t.RoutineID]; ok {
				if d, ok := dates[t.ScheduleID]; ok {
					dishes = r.DishesOn(dishes, d)
				}
			}
			t.UsualServings = StandardServings(dishes)
		}
	}
	var dishes []TaskDish
	db.Where("task_id IN ?", ids).Order("position").Find(&dishes)
	if len(dishes) == 0 {
		return
	}
	typeIDs := []uint{}
	for _, d := range dishes {
		if d.DishTypeID != nil {
			typeIDs = append(typeIDs, *d.DishTypeID)
		}
	}
	names := map[uint]string{}
	if len(typeIDs) > 0 {
		var types []DishType
		db.Where("id IN ?", typeIDs).Find(&types)
		for _, t := range types {
			names[t.ID] = t.Name
		}
	}
	for _, d := range dishes {
		t := &tasks[idx[d.TaskID]]
		sv := d.Servings
		if sv <= 0 {
			sv = t.Servings
			if sv <= 0 {
				sv = t.UsualServings
			}
		}
		v := TaskDishView{Position: d.Position, RecipeID: d.RecipeID, DishTypeID: d.DishTypeID, Servings: sv, BatchID: d.BatchID}
		if d.DishTypeID != nil {
			v.DishType = names[*d.DishTypeID]
		}
		t.Dishes = append(t.Dishes, v)
	}
}

// RecipeImport — одна загрузка рецептов списком (docs/work/recipes-import/PRD.md во фронте).
// Рецепты, созданные ею, помечены recipes.import_id; «Отменить загрузку» — в течение суток.
type RecipeImport struct {
	ID             uint       `gorm:"primaryKey" json:"id"`
	OrganizationID uint       `gorm:"index;not null" json:"organization_id"`
	UserID         uint       `json:"user_id"`
	UserName       string     `json:"user_name"`
	Source         string     `gorm:"default:text" json:"source"` // text; потом mcp, base
	Created        int        `json:"created"`
	Replaced       int        `json:"replaced"`
	Skipped        int        `json:"skipped"`
	UndoneAt       *time.Time `json:"undone_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
}

// ReassignOrphanRoutinesSQL — регулярные задачи, чей исполнитель не в команде, — тому, кто поставил,
// или основному админу. Идемпотентно: трогает только задачи с исполнителем вне команды.
const ReassignOrphanRoutinesSQL = `
UPDATE routines r SET assigned_to_user_id = n.to_id
FROM (
  SELECT r2.id, COALESCE(
    (SELECT m.user_id FROM memberships m WHERE m.organization_id = r2.organization_id
       AND m.user_id = r2.created_by AND m.status = 'active'),
    (SELECT m.user_id FROM memberships m WHERE m.organization_id = r2.organization_id
       AND m.role = 'owner' AND m.status = 'active' ORDER BY m.id LIMIT 1)) AS to_id
  FROM routines r2
  WHERE NOT EXISTS (SELECT 1 FROM memberships m WHERE m.organization_id = r2.organization_id
       AND m.user_id = r2.assigned_to_user_id AND m.status = 'active')
) n
WHERE r.id = n.id AND n.to_id IS NOT NULL`

// TaskDayDecision — разовую задачу отдыхающего помощника «не делаем» или перенесли на его рабочий день
// («я» и «другой» видны по самой задаче: RestFromUserID и исполнитель). Строка задачи при «не делаем» удалена,
// её слепок — в Kept (как у RoutineDayDecision): передумали — возвращается она же, с тем же id.
type TaskDayDecision struct {
	ID              uint       `gorm:"primaryKey" json:"id"`
	OrganizationID  uint       `gorm:"index;not null" json:"organization_id"`
	TaskID          uint       `gorm:"uniqueIndex;not null" json:"task_id"`
	RecurringTaskID *uint      `gorm:"index" json:"recurring_task_id,omitempty"` // старая повторяющаяся: второй раз в этот день не ставим
	FromUserID      uint       `gorm:"index;not null" json:"from_user_id"`
	FromDate        time.Time  `gorm:"type:date;index;not null" json:"from_date"`
	Action          string     `gorm:"type:varchar(8);not null" json:"action"` // move | skip
	TargetDate      *time.Time `gorm:"type:date" json:"target_date,omitempty"`
	Kept            string     `gorm:"type:text" json:"-"`
	DecidedBy       uint       `json:"decided_by"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}
