package models

import (
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/features"
)

// CookView — готовка в задаче еды (дома пачки): id для «Вышло меньше / больше» и «Вернуть», даже если частей нет.
type CookView struct {
	CookID   uint    `json:"cook_id"`
	RecipeID uint    `json:"recipe_id"`
	Total    Halves  `json:"total"`
	State    string  `json:"state"`
	Yield    *Halves `json:"yield,omitempty"`
	Pieces   *int    `json:"pieces,omitempty"`
	// Итог ответа «Вышло N» (есть только после ответа): «Вышло 10: 4 сейчас, 4 → обед чт, 2 в морозилку».
	Outcome *CookOutcome `json:"outcome,omitempty"`
	// Ответ можно «Вернуть» (с него ничего не трогали): иначе кнопки нет.
	CanUndo bool `json:"can_undo,omitempty"`
	// «Не сделано» отмечено (NEW-08): «Снять отметку».
	NotDone bool `json:"not_done,omitempty"`
}

// CookOutcome — куда ушла готовка после ответа.
type CookOutcome struct {
	Now   Halves        `json:"now"`   // в своей еде
	Parts []OutcomePart `json:"parts"` // части в другие еды и заготовки (кроме лишних)
	// Куда лишние: tomorrow | freezer | discard | none; пусто — не больше.
	To          string `json:"to,omitempty"`
	Extra       Halves `json:"extra,omitempty"`
	ExtraTaskID uint   `json:"extra_task_id,omitempty"`
	ExtraDate   string `json:"extra_date,omitempty"`
	ExtraMeal   string `json:"extra_meal,omitempty"`
}

// OutcomePart — часть или заготовка готовки.
type OutcomePart struct {
	BatchID  uint   `json:"batch_id"`
	Kind     string `json:"kind"` // meal | freezer | fridge
	Servings Halves `json:"servings"`
	TaskID   uint   `json:"task_id,omitempty"`
	Date     string `json:"date,omitempty"`
	Meal     string `json:"meal,omitempty"`
	Extra    bool   `json:"extra,omitempty"` // это лишние из ответа «Вышло больше»
}

// FillCooks — задачам еды домов пачки их готовки (только в ответе).
func FillCooks(db *gorm.DB, tasks []ScheduleTask) {
	ids := []uint{}
	for _, t := range tasks {
		if t.TaskType == "meal" && features.PrepLink(t.OrganizationID) {
			ids = append(ids, t.ID)
		}
	}
	if len(ids) == 0 {
		return
	}
	var cooks []Cook
	if db.Where("task_id IN ? AND prep = ? AND state <> ?", ids, false, CookCancelled).Order("id").Find(&cooks).Error != nil {
		return
	}
	by := map[uint][]CookView{}
	for _, c := range cooks {
		by[c.TaskID] = append(by[c.TaskID], CookViewOf(db, c))
	}
	for i := range tasks {
		if v := by[tasks[i].ID]; len(v) > 0 {
			tasks[i].Cooks = v
		}
	}
}

// CookViewOf — готовка с итогом ответа.
func CookViewOf(db *gorm.DB, c Cook) CookView {
	v := CookView{CookID: c.ID, RecipeID: c.RecipeID, Total: c.Total, State: c.State, Yield: c.Yield, Pieces: c.Pieces,
		CanUndo: c.Yield != nil && c.YieldUndo != "", NotDone: c.NotDoneAt != nil}
	if c.Yield != nil {
		v.Outcome = OutcomeOf(db, c)
	}
	return v
}

// OutcomeOf — куда ушли части готовки c после ответа «Вышло N».
func OutcomeOf(db *gorm.DB, c Cook) *CookOutcome {
	out := &CookOutcome{Parts: []OutcomePart{}, To: c.ExtraTo, Extra: c.Extra}
	if c.ExtraTaskID != nil {
		out.ExtraTaskID = *c.ExtraTaskID
	}
	var list []Batch
	db.Where("cook_id = ? AND state NOT IN ?", c.ID, []string{BatchCancelled}).Order("id").Find(&list)
	eats := []uint{}
	for _, b := range list {
		if b.EatTaskID != 0 {
			eats = append(eats, b.EatTaskID)
		}
	}
	type row struct {
		ID    uint
		Title string
		Date  string
	}
	var rows []row
	if len(eats) > 0 {
		db.Table("schedule_tasks").Select("schedule_tasks.id, schedule_tasks.title, to_char(ds.date, 'YYYY-MM-DD') AS date").
			Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").Where("schedule_tasks.id IN ?", eats).Scan(&rows)
	}
	meal := map[uint]row{}
	for _, r := range rows {
		meal[r.ID] = r
	}
	var used Halves
	own := false
	for _, b := range list {
		switch {
		case b.EatTaskID == c.TaskID && !c.Prep:
			out.Now, own = out.Now+b.Servings, true
			continue
		case b.EatTaskID != 0:
			r := meal[b.EatTaskID]
			p := OutcomePart{BatchID: b.ID, Kind: "meal", Servings: b.Servings, TaskID: b.EatTaskID, Date: r.Date, Meal: MealTitle(r.Title)}
			if out.ExtraTaskID != 0 && b.EatTaskID == out.ExtraTaskID {
				p.Extra = true
				out.ExtraDate, out.ExtraMeal = r.Date, p.Meal
			}
			out.Parts = append(out.Parts, p)
		case b.IsPack():
			p := OutcomePart{BatchID: b.ID, Kind: b.Place, Servings: b.Servings}
			p.Extra = c.ExtraTo == b.Place && b.Servings == c.Extra // «Вышло больше» в морозилку или в холодильник без еды
			out.Parts = append(out.Parts, p)
		default:
			continue
		}
		used += b.Servings
	}
	if !own && !c.Prep { // простая готовка без своей части: в своей еде — всё, что не ушло
		now := *c.Yield - used
		if c.ExtraTo == "discard" {
			now -= c.Extra
		}
		out.Now = max(now, 0)
	}
	return out
}

// PrepLinkOn — дом в пачке «еда без лишнего».
func PrepLinkOn(org uint) bool { return features.PrepLink(org) }
