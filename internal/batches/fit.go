package batches

import (
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

// Куда встанет готовое (П-2 PRD «еда без лишнего»): тот же тип блюда, та же аудитория, еда в будущем больше чем на
// 2 часа, не отмечена, в окне порции, не закреплена человеком; ближайшая. Нужна «Вышло больше» (CR-08), замене
// готового (CR-05) и «Осталось» (CR-09, NEW-03).

// Pinned — слот еды закреплён человеком в утверждённом плане недели (WeekPlanSlot.Pinned): туда готовое не ставим.
// Ставит internal/plans (batches не импортирует plans); nil — закреплённых нет.
var Pinned func(db *gorm.DB, org, taskID uint) bool

// FitAheadHours — еда для готового — не раньше чем через столько часов (П-2).
const FitAheadHours = 2

// Fit — еда, куда можно поставить порцию.
type Fit struct {
	TaskID   uint   `json:"task_id"`
	Date     string `json:"date"`
	Time     string `json:"time"`
	Meal     string `json:"meal"`
	Replaces string `json:"replaces,omitempty"` // вместо какого блюда; пусто — добавится
	Kid      bool   `json:"kid,omitempty"`
}

// fitQuery — что ищем.
type fitQuery struct {
	rec    models.Recipe
	kid    bool
	first  time.Time     // первый день (нуль — сегодня)
	last   time.Time     // последний день окна (включительно)
	skip   map[uint]bool // еды, где эта готовка уже стоит
	from   time.Time     // не раньше этого момента (+ FitAheadHours); нуль — сейчас
	max    int           // сколько вариантов нужно (0 — один)
	pack   *models.Batch // порция-пакет: проверить и правила хранения (fits)
	noSame bool          // не предлагать еды, где это блюдо уже стоит
}

// fitMeals — подходящие еды по П-2, ближайшие первыми.
func fitMeals(tx *gorm.DB, org uint, q fitQuery) ([]Fit, error) {
	if q.rec.IsBase() { // соус сам в меню не встаёт: из него собирают другое блюдо
		return nil, nil
	}
	if q.max == 0 {
		q.max = 1
	}
	today := clock.OrgToday(tx, org)
	last := clock.Day(time.Date(q.last.Year(), q.last.Month(), q.last.Day(), 0, 0, 0, 0, time.UTC))
	if last.Before(today) {
		return nil, nil
	}
	first := today
	if !q.first.IsZero() && q.first.After(today) {
		first = clock.Day(q.first)
	}
	from := q.from
	if from.IsZero() {
		from = clock.Now()
	}
	from = from.Add(FitAheadHours * time.Hour)
	loc := clock.OrgLocation(tx, org)
	var tasks []models.ScheduleTask
	if err := tx.Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND schedule_tasks.task_type = 'meal' AND schedule_tasks.completed = false AND ds.date >= ? AND ds.date <= ?",
			org, first, last).
		Preload("Recipes").Preload("Recipe").Order("ds.date, schedule_tasks.time, schedule_tasks.id").Find(&tasks).Error; err != nil {
		return nil, err
	}
	out := []Fit{}
	for i := range tasks {
		t := &tasks[i]
		if q.skip[t.ID] {
			continue
		}
		day, err := dateOf(tx, t.ScheduleID)
		if err != nil {
			return nil, err
		}
		if !(models.PackMeal{Date: day, Time: t.Time, Loc: loc}).At().After(from) {
			continue
		}
		kid, err := forKid(tx, t)
		if err != nil {
			return nil, err
		}
		if kid != q.kid || (Pinned != nil && Pinned(tx, org, t.ID)) {
			continue
		}
		if q.rec.DishTypeID != nil && !hasType(tx, t, *q.rec.DishTypeID) {
			continue
		}
		if q.pack != nil && fits(tx, org, q.pack, t, day) != nil {
			continue
		}
		s, err := packSlot(tx, t, q.rec.ID, 0)
		if err != nil {
			continue // там готовое
		}
		if q.noSame && q.rec.ID != 0 && has(t, q.rec.ID) {
			continue
		}
		f := Fit{TaskID: t.ID, Date: day.Format(dateFormat), Time: t.Time, Meal: models.MealTitle(t.Title), Kid: kid}
		if q.rec.ID == 0 && q.rec.DishTypeID != nil { // покупное (NEW-06): встанет вместо блюда того же типа
			s.recipe = sameTypeDish(tx, t, *q.rec.DishTypeID)
		}
		if s.recipe != 0 && s.recipe != q.rec.ID {
			var r models.Recipe
			if tx.Select("id", "name").First(&r, s.recipe).Error == nil {
				f.Replaces = r.Name
			}
		}
		out = append(out, f)
		if len(out) >= q.max {
			break
		}
	}
	return out, nil
}

// hasType — в еде есть место блюда этого типа: строка «Распорядка» или блюдо того же типа.
func hasType(tx *gorm.DB, t *models.ScheduleTask, typ uint) bool {
	list, err := slots(tx, t)
	if err != nil {
		return false
	}
	for _, s := range list {
		if s.row != nil && s.row.DishTypeID != nil && *s.row.DishTypeID == typ {
			return true
		}
		if s.recipe != 0 {
			var r models.Recipe
			if tx.Select("id", "dish_type_id").First(&r, s.recipe).Error == nil && r.DishTypeID != nil && *r.DishTypeID == typ {
				return true
			}
		}
	}
	return false
}
