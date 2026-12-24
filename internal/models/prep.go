package models

import (
	"sort"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/kitchen"
)

// День заготовки (PRD автоплана: словарь «День заготовки», С1, H1, H6, 10; задача 07). Задача дня вида TaskPrep; в ней
// несколько готовок (Cook.Prep, Cook.TaskID — эта задача). Готовка раскладывается на пакеты в запас (часть без еды,
// EatTaskID = 0) и части в конкретные еды (как «на два раза»). Пакеты получают «съесть до», когда готовку отметили.

// MaxPrepCooks — сколько готовок в одном дне заготовки (H6 для автоплана — 3; руками можно чуть больше).
const MaxPrepCooks = 6

// MaxPrepParts — пакетов и частей у одной готовки дня заготовки.
const MaxPrepParts = 12

// Виды частей готовки дня заготовки в ответе.
const (
	PrepPartPack = "pack" // пакет в запас
	PrepPartMeal = "meal" // часть в конкретную еду
)

// PrepView — день заготовки в ответе: сколько длится, сколько активных минут у готовок и сами готовки.
type PrepView struct {
	DurationMin int `json:"duration_min"`
	// Σ активных минут готовок (PrepActiveMin); Estimated — у кого-то минуты оценочные.
	Minutes   int  `json:"minutes"`
	Estimated bool `json:"estimated"`
	// Не успеть: минут больше, чем длительность без уборки (H6); у готовки без времени в доме пачки — никогда.
	Over  bool           `json:"over"`
	Cooks []PrepCookView `json:"cooks"`
	// MoveDate — куда «Перенести на завтра» (ближайший рабочий день исполнителя); только тому, кто ведёт расписание.
	MoveDate string `json:"move_date,omitempty"`
	// «Успеть до ЧЧ:ММ» (CR-17): что-то из готовки впрок идёт в еду этого же дня; пусто — нет.
	ReadyBy string `json:"ready_by,omitempty"`
	// Ответ на правку количества: из-за неё блюдо осталось без основы, и его продукты ждут «Взять из меню».
	ShoppingGrowth bool `json:"shopping_growth,omitempty"`
}

// PrepCookView — готовка дня заготовки.
type PrepCookView struct {
	ID         uint   `json:"id"`
	RecipeID   uint   `json:"recipe_id"`
	RecipeName string `json:"recipe_name"`
	Total      Halves `json:"total"`
	State      string `json:"state"`
	// Вышло меньше: сколько вышло.
	Yield       *Halves        `json:"yield,omitempty"`
	ActiveMin   int            `json:"active_min"`
	ActiveKnown bool           `json:"active_known"`
	Parts       []PrepPartView `json:"parts"`
	// Дома пачки: куда лишние после «Вышло больше».
	ExtraTo string `json:"extra_to,omitempty"`
	Extra   Halves `json:"extra,omitempty"`
	// Можно ли снять отметку (PrepCanUndo); у задуманной готовки поля нет.
	CanUndo *bool `json:"can_undo,omitempty"`
	NotDone bool  `json:"not_done,omitempty"` // «Не сделано» (NEW-08)
	// Заготовки в запас, без частей на еду (PrepAmount).
	Packs        int    `json:"packs"`
	PackServings Halves `json:"pack_servings"`
	Place        string `json:"place"`
	// Рецепт: что нужно и данные о партии; null — не знаем.
	Needs kitchen.Needs  `json:"needs"`
	Batch *kitchen.Batch `json:"batch"`
	// Чего нет на кухне и войдёт ли партия — пока готовить: у прошедших и отмеченных полей нет (fit — null).
	Missing kitchen.Needs `json:"missing,omitzero"`
	Fit     *kitchen.Fit  `json:"fit"`
}

// PrepPartView — пакет в запас или часть в еду. Для этикетки: название, порции, день готовки, «съесть до», «до соли».
type PrepPartView struct {
	ID         uint   `json:"id"`
	Kind       string `json:"kind"` // pack | meal
	Servings   Halves `json:"servings"`
	Place      string `json:"place"`
	State      string `json:"state"`
	BeforeSalt bool   `json:"before_salt,omitempty"`
	// Пакет: «съесть до» (до отметки — каким он будет, если приготовить в день заготовки).
	BestBefore string `json:"best_before,omitempty"`
	EatTaskID  uint   `json:"eat_task_id,omitempty"`
	EatDate    string `json:"eat_date,omitempty"`
	EatTime    string `json:"eat_time,omitempty"`
	EatMeal    string `json:"eat_meal,omitempty"`
	Kid        bool   `json:"kid,omitempty"`
}

// PrepEnd — когда кончается день заготовки (день, «ЧЧ:ММ» начала, минуты), в поясе loc. Без времени — конец дня.
func PrepEnd(date time.Time, at string, minutes int, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	start := time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, loc)
	if t, err := time.Parse("15:04", at); err == nil {
		return start.Add(time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute()+minutes)*time.Minute)
	}
	return start.AddDate(0, 0, 1)
}

// AfterPrep — еда (день, «ЧЧ:ММ») после конца дня заготовки (H1: части — только на еду после сессии). Еда без времени
// в тот же день — нет: когда она, не знаем.
func AfterPrep(end time.Time, eatDate time.Time, eatAt string, loc *time.Location) bool {
	if loc == nil {
		loc = time.UTC
	}
	day := time.Date(eatDate.Year(), eatDate.Month(), eatDate.Day(), 0, 0, 0, 0, loc)
	t, err := time.Parse("15:04", eatAt)
	if err != nil {
		return !day.Before(time.Date(end.Year(), end.Month(), end.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, 1))
	}
	return !day.Add(time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute).Before(end)
}

// PrepDuration — длительность дня заготовки задачи (0 — по умолчанию).
func PrepDuration(t ScheduleTask) int {
	if t.Duration > 0 {
		return t.Duration
	}
	return DefaultPrepMin
}

// PrepActiveMin — минуты у плиты на total порций: по данным о партии, а без них — как у рецепта, на любое количество.
func PrepActiveMin(r Recipe, total Halves) (minutes int, known bool) {
	if m := r.Batch.ActiveFor(kitchen.Halves(total)); m != nil {
		return *m, true
	}
	return r.PlanActiveMin()
}

// PrepAmount — сколько готовят впрок: заготовки в запас и части на еду.
type PrepAmount struct {
	Packs     int    // заготовок
	Stock     Halves // порций в них
	Size      Halves // порций в заготовке: самый частый размер; заготовок нет — как в рецепте
	Place     string
	MealParts int
	Meals     Halves // порций на еду
}

// PrepAmountOf — количество по частям готовки (отменённые не в счёт).
func PrepAmountOf(r Recipe, parts []Batch) PrepAmount {
	a := PrepAmount{Size: Halves(r.Batch.Pack()), Place: PlaceFreezer}
	sizes := map[Halves]int{}
	for _, b := range parts {
		switch {
		case b.State == BatchCancelled:
		case b.EatTaskID != 0:
			a.MealParts++
			a.Meals += b.Servings
		default:
			if a.Packs == 0 {
				a.Place = b.Place
			}
			a.Packs++
			a.Stock += b.Servings
			sizes[b.Servings]++
		}
	}
	best := 0
	for _, b := range parts { // по порядку: поровну — размер первой
		if b.State != BatchCancelled && b.EatTaskID == 0 && sizes[b.Servings] > best {
			a.Size, best = b.Servings, sizes[b.Servings]
		}
	}
	return a
}

// Fit — войдёт ли столько в посуду дома; nil — сказать нечего.
func (a PrepAmount) Fit(k kitchen.Kitchen, r Recipe) *kitchen.Fit {
	return k.Fit(kitchen.Portion{Batch: r.Batch, Needs: r.Needs, Total: kitchen.Halves(a.Stock + a.Meals),
		Meals: kitchen.Halves(a.Meals), PackServings: kitchen.Halves(a.Size)})
}

// PrepLies — всё приготовленное на месте: заготовки в запасе, части ждут своих еды. parts — без отменённых.
func PrepLies(parts []Batch) bool {
	for _, b := range parts {
		want := BatchInStock
		if b.EatTaskID != 0 {
			want = BatchCooked
		}
		if PartStateOf(b).State != want || b.ThawedAt != nil || (b.EatTaskID != 0 && b.IsPack()) {
			return false
		}
	}
	return true
}

// PrepCanUndo — можно ли снять отметку готовки c: заготовки лежат, ни одна еда не потеряла часть. «Вышло N» — если с
// ответа ничего не трогали. all — все части, с отменёнными.
func PrepCanUndo(c Cook, all []Batch) bool {
	if c.State != CookCooked && c.State != CookPartial {
		return false
	}
	if c.State == CookPartial || (c.Yield != nil && c.YieldUndo != "") {
		if !YieldUntouched(c.YieldUndo, all) {
			return false
		}
	}
	live := []Batch{}
	for _, b := range all {
		if b.State != BatchCancelled {
			live = append(live, b)
		}
	}
	return PrepLies(live)
}

// kitchens — посуда домов, каждую читаем один раз и только если понадобилась.
func kitchens(db *gorm.DB) func(org uint) kitchen.Kitchen {
	seen := map[uint]kitchen.Kitchen{}
	return func(org uint) kitchen.Kitchen {
		k, ok := seen[org]
		if !ok {
			k = LoadKitchen(db, org)
			seen[org] = k
		}
		return k
	}
}

// FillPrep дописывает задачам дня заготовки их готовки (только в ответе).
func FillPrep(db *gorm.DB, tasks []ScheduleTask) {
	of := kitchens(db)
	for i := range tasks {
		if tasks[i].TaskType == TaskPrep {
			v, err := prepViewOf(db, tasks[i], of)
			if err == nil {
				tasks[i].Prep = v
			}
		}
	}
}

// PrepViewOf — день заготовки задачи t: готовки (кроме отменённых) по порядку, части — пакеты, потом еды по времени.
// Отменённые части видны только у готовки, где «вышло меньше»: это еды, которые потеряли источник.
func PrepViewOf(db *gorm.DB, t ScheduleTask) (*PrepView, error) {
	return prepViewOf(db, t, kitchens(db))
}

func prepViewOf(db *gorm.DB, t ScheduleTask, kitchenOf func(org uint) kitchen.Kitchen) (*PrepView, error) {
	v := &PrepView{DurationMin: PrepDuration(t), Cooks: []PrepCookView{}}
	var cooks []Cook
	if err := db.Where("task_id = ? AND prep = ? AND state <> ?", t.ID, true, CookCancelled).Order("id").Find(&cooks).Error; err != nil {
		return nil, err
	}
	if len(cooks) == 0 {
		return v, nil
	}
	ids, recipeIDs := []uint{}, []uint{}
	for _, c := range cooks {
		ids, recipeIDs = append(ids, c.ID), append(recipeIDs, c.RecipeID)
	}
	var parts []Batch
	if err := db.Where("cook_id IN ?", ids).Order("id").Find(&parts).Error; err != nil {
		return nil, err
	}
	var recipes []Recipe
	if err := db.Where("id IN ?", recipeIDs).Find(&recipes).Error; err != nil {
		return nil, err
	}
	rec := map[uint]Recipe{}
	for _, r := range recipes {
		rec[r.ID] = r
	}
	eats := []uint{}
	for _, b := range parts {
		if b.EatTaskID != 0 {
			eats = append(eats, b.EatTaskID)
		}
	}
	meals := map[uint]ScheduleTask{}
	kids := map[uint]bool{}
	if len(eats) > 0 {
		var ts []ScheduleTask
		if err := db.Select("id", "title", "time", "routine_id").Where("id IN ?", eats).Find(&ts).Error; err != nil {
			return nil, err
		}
		var kidIDs []uint
		db.Model(&ScheduleTask{}).Joins("JOIN routines r ON r.id = schedule_tasks.routine_id").
			Where("schedule_tasks.id IN ? AND r.for_kid = ?", eats, true).Pluck("schedule_tasks.id", &kidIDs)
		for _, id := range kidIDs {
			kids[id] = true
		}
		for _, x := range ts {
			meals[x.ID] = x
		}
	}
	k := kitchenOf(t.OrganizationID)
	open := !t.Completed && (OrgToday == nil || !cooks[0].Date.Before(OrgToday(db, t.OrganizationID)))
	byCook := map[uint][]PrepPartView{}
	all := map[uint][]Batch{}
	for _, b := range parts {
		c := cookOf(cooks, b.CookID)
		all[c.ID] = append(all[c.ID], b)
		// Пустая отменённая заготовка — убрали сами, когда меняли количество: рассказывать не о чем.
		if b.State == BatchCancelled && (c.State != CookPartial || b.EatTaskID == 0 && b.Servings == 0) {
			continue
		}
		p := PrepPartView{ID: b.ID, Kind: PrepPartPack, Servings: b.Servings, Place: b.Place, State: b.State, BeforeSalt: b.BeforeSalt}
		if b.EatTaskID != 0 {
			m := meals[b.EatTaskID]
			p.Kind, p.EatTaskID, p.EatDate, p.EatTime, p.EatMeal, p.Kid = PrepPartMeal, b.EatTaskID, b.EatDate.Format("2006-01-02"),
				m.Time, MealTitle(m.Title), kids[b.EatTaskID]
		} else if b.BestBefore != nil {
			p.BestBefore = b.BestBefore.Format("2006-01-02")
		} else if b.State == BatchPlanned {
			p.BestBefore = PackLimit(b.Place, c.Date, rec[b.RecipeID].InVacuum(k.HasVacuum()), b.BeforeSalt).Format("2006-01-02")
		}
		byCook[b.CookID] = append(byCook[b.CookID], p)
	}
	for _, c := range cooks {
		r, ok := rec[c.RecipeID]
		mins, known := UnknownActiveMin, false
		if ok {
			mins, known = PrepActiveMin(r, c.Total)
		}
		list := byCook[c.ID]
		sort.SliceStable(list, func(i, j int) bool {
			a, b := list[i], list[j]
			if a.Kind != b.Kind {
				return a.Kind == PrepPartPack
			}
			if a.EatDate != b.EatDate {
				return a.EatDate < b.EatDate
			}
			return a.EatTime < b.EatTime
		})
		if list == nil {
			list = []PrepPartView{}
		}
		amount := PrepAmountOf(r, all[c.ID])
		view := PrepCookView{ID: c.ID, RecipeID: c.RecipeID, RecipeName: c.RecipeName, Total: c.Total, State: c.State,
			Yield: c.Yield, ActiveMin: mins, ActiveKnown: known, Parts: list, ExtraTo: c.ExtraTo, Extra: c.Extra,
			NotDone: c.NotDoneAt != nil, Packs: amount.Packs, PackServings: amount.Size, Place: amount.Place,
			Needs: r.Needs, Batch: r.Batch}
		switch {
		case c.State != CookPlanned:
			can := PrepCanUndo(c, all[c.ID])
			view.CanUndo = &can
		case open && c.NotDoneAt == nil:
			view.Missing = k.Missing(r.Needs)
			if view.Fit = amount.Fit(k, r); view.Fit != nil {
				view.Fit.Choose(c.FitChoice, c.FitKey)
				MarkInShopping(db, t.OrganizationID, view.Fit)
			}
		}
		v.Cooks = append(v.Cooks, view)
		v.Minutes += mins
		v.Estimated = v.Estimated || !known
	}
	// «В течение дня» (без времени, CR-17, дома пачки): длительность не показываем — и «Не успеть» не с чем сравнить.
	v.Over = v.Minutes > v.DurationMin-PrepCleanupMin && !(t.Time == "" && features.PrepLink(t.OrganizationID))
	// «Успеть до 13:00» (CR-17): часть идёт в еду этого же дня — к самой ранней такой еде. Дата — у готовок (день задачи).
	day := cooks[0].Date.Format("2006-01-02")
	for _, c := range v.Cooks {
		for _, x := range c.Parts {
			if x.Kind == "meal" && x.EatDate == day && x.EatTime != "" && x.State != BatchCancelled && (v.ReadyBy == "" || x.EatTime < v.ReadyBy) {
				v.ReadyBy = x.EatTime
			}
		}
	}
	return v, nil
}

func cookOf(list []Cook, id uint) Cook {
	for _, c := range list {
		if c.ID == id {
			return c
		}
	}
	return Cook{}
}
