package models

import (
	"strings"
	"time"

	"gorm.io/gorm"
)

// Часть готовки (Cook): доля для одной еды. «На два раза»: блюдо готовят в одной еде (готовка), вторую часть
// откладывают на другой день и ставят там вместо обычного блюда (EatTaskID). Одна строка — один отложенный пакет.
// Правила — helper/docs/work/meal-prep/step-1-twice.md; модель — PRD автоплана 8.2.
//
// Таблица batches ещё хранит прежние колонки готовки (cook_task_id, cook_date, cooked_at, answered) для сервера прошлой
// версии: их держит триггер (database/migrate_cooks.go), модель о них не знает.

// Где лежит вторая часть.
const (
	PlaceFridge  = "fridge"
	PlaceFreezer = "freezer"
)

// Состояния партии.
const (
	BatchPlanned   = "planned"   // задумана: готовку ещё не отметили
	BatchCooked    = "cooked"    // приготовлено, вторая часть лежит
	BatchDone      = "done"      // вторую часть съели или её день прошёл
	BatchCancelled = "cancelled" // отменили: на втором дне снова обычное блюдо
	// Пакет запаса (06): лежит без еды; съели или выбросили — отметили на экране «Запас».
	BatchInStock   = "in_stock"
	BatchEaten     = "eaten"
	BatchDiscarded = "discarded"
)

// ReheatMinutes — за сколько до еды начинать, если блюдо только разогреть.
const ReheatMinutes = 20

// FridgeDays — столько дней вторая часть лежит в холодильнике, дальше — морозилка. Один: при двух завтрак понедельника
// лежал бы до ужина среды 59 часов, а надёжный срок — 48 (helper/docs/work/meal-prep/food-safety.md).
const FridgeDays = 1

type Batch struct {
	ID             uint `gorm:"primaryKey" json:"id"`
	OrganizationID uint `gorm:"index;not null" json:"organization_id"`
	// Готовка, из которой эта часть; рецепт — её же.
	CookID   uint `gorm:"index" json:"cook_id"`
	RecipeID uint `gorm:"index;not null" json:"recipe_id"`
	// Название, когда отложили: подпись пакета (06).
	Label string `gorm:"type:varchar(255);not null;default:''" json:"label"`
	// Для какой еды отложено и вместо чего. EatAdded — блюда с таким номером там не было, добавили.
	// 0 — пакет лежит в запасе без еды (в базе NULL: default:null не пишет ноль при создании).
	// EatDate у такого пакета — день, когда его положили.
	EatTaskID    uint      `gorm:"index;default:null" json:"eat_task_id"`
	EatDate      time.Time `gorm:"type:date;not null" json:"eat_date"`
	PrevRecipeID *uint     `json:"prev_recipe_id,omitempty"`
	EatAdded     bool      `gorm:"default:false" json:"eat_added"`
	// Номер блюда в той еде (как task_dishes.position, с 1); пусто — у старых партий без блюда «Распорядка».
	Position *int `json:"position,omitempty"`
	// Сколько порций отложено; до готовки — сколько нужно второй еде, после — не меняется.
	Servings Halves `gorm:"column:servings_half" json:"servings"` // в половинках
	Place    string `gorm:"type:varchar(8);not null" json:"place"`
	State    string `gorm:"type:varchar(12);index;not null" json:"state"`
	// Пакет запаса (06, PRD 8.2): есть «съесть до» — это пакет. Он кормит одну еду целиком; снятый с еды
	// возвращается в запас, удаление рецепта его не удаляет (название — в Label). Части «на два раза» без срока.
	BestBefore *time.Time `gorm:"type:date" json:"best_before,omitempty"`
	BeforeSalt bool       `gorm:"not null;default:false" json:"before_salt"` // отложен до соли и специй: можно малышу
	Manual     bool       `gorm:"not null;default:false" json:"manual"`      // положили руками (+ Пакет), а не из готовки
	// Когда достали из морозилки (отметили «Достать»): дальше он в холодильнике и съесть его — за 24 часа.
	ThawedAt *time.Time `json:"thawed_at,omitempty"`
	// Задача «Достать из морозилки» накануне и кому мы её дали (поменяли руками — не трогаем).
	ThawTaskID      *uint     `json:"thaw_task_id,omitempty"`
	ThawUserID      *uint     `json:"-"`
	CreatedByUserID *uint     `json:"created_by_user_id,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// BatchView — партия в ответе задачи. Role: cook — здесь готовим на два раза, eat — здесь готовое.
type BatchView struct {
	ID       uint   `json:"id"`
	Role     string `json:"role"`
	RecipeID uint   `json:"recipe_id"`
	Place    string `json:"place"`
	State    string `json:"state"`
	// Сколько готовим всего, из них сразу и на второй раз.
	Total        Halves `json:"total"`
	CookServings Halves `json:"cook_servings"`
	EatServings  Halves `json:"eat_servings"`
	CookTaskID   uint   `json:"cook_task_id"`
	CookDate     string `json:"cook_date"`
	EatTaskID    uint   `json:"eat_task_id"`
	EatDate      string `json:"eat_date"`
	EatMeal      string `json:"eat_meal"`
	// Пакет из запаса (06): «съесть до» и «до соли».
	Pack       bool   `json:"pack,omitempty"`
	BestBefore string `json:"best_before,omitempty"`
	BeforeSalt bool   `json:"before_salt,omitempty"`
}

// IsPack — пакет запаса, а не часть «на два раза».
func (b Batch) IsPack() bool { return b.BestBefore != nil }

// Роли партии в задаче.
const (
	BatchCook = "cook"
	BatchEat  = "eat"
)

// ThawView — «Достать из морозилки»: что, сколько и для какой еды.
type ThawView struct {
	BatchID  uint   `json:"batch_id"`
	Recipe   string `json:"recipe"`
	Servings Halves `json:"servings"`
	EatDate  string `json:"eat_date"`
	EatMeal  string `json:"eat_meal"`
}

// MealTitle: «Обед - all» → «Обед».
func MealTitle(title string) string {
	if i := strings.Index(title, " - "); i > 0 {
		return strings.TrimSpace(title[:i])
	}
	return strings.TrimSpace(title)
}

// PlaceFor — где хранить вторую часть: до двух дней в холодильнике, дольше в морозилке.
func PlaceFor(cook, eat time.Time) string {
	if int(eat.Sub(cook).Hours()/24) <= FridgeDays {
		return PlaceFridge
	}
	return PlaceFreezer
}

// DishServings — порции блюд задач: task_id → recipe_id → порции (нет строки — порции задачи).
func DishServings(db *gorm.DB, taskIDs []uint) map[uint]map[uint]Halves {
	out := map[uint]map[uint]Halves{}
	if len(taskIDs) == 0 {
		return out
	}
	var rows []TaskDish
	db.Where("task_id IN ? AND servings_half > 0 AND recipe_id IS NOT NULL", taskIDs).Find(&rows)
	for _, r := range rows {
		if out[r.TaskID] == nil {
			out[r.TaskID] = map[uint]Halves{}
		}
		out[r.TaskID][*r.RecipeID] = r.Servings
	}
	return out
}

// servingsIn — порции блюда в задаче: свои у блюда, иначе задачи, иначе обычные.
func servingsIn(t ScheduleTask, own map[uint]Halves, recipeID uint) Halves {
	if v := own[recipeID]; v > 0 {
		return v
	}
	if t.Servings > 0 {
		return t.Servings
	}
	return DefaultMealServings
}

// BatchViews — партии задач (кроме отменённых): task_id → партии, в которых задача участвует.
func BatchViews(db *gorm.DB, taskIDs []uint) map[uint][]BatchView {
	out := map[uint][]BatchView{}
	if len(taskIDs) == 0 {
		return out
	}
	var list []Batch
	if db.Where("state <> ? AND ("+CookedIn+" OR eat_task_id IN ?)", BatchCancelled, taskIDs, taskIDs).
		Order("id").Find(&list).Error != nil || len(list) == 0 {
		return out
	}
	cooks, err := CooksOf(db, list)
	if err != nil {
		return out
	}
	asked := map[uint]bool{}
	for _, id := range taskIDs {
		asked[id] = true
	}
	ids := []uint{}
	for _, b := range list {
		ids = append(ids, cooks[b.CookID].TaskID, b.EatTaskID)
	}
	var tasks []ScheduleTask
	db.Select("id", "title", "servings_half").Where("id IN ?", ids).Find(&tasks)
	byID := map[uint]ScheduleTask{}
	for _, t := range tasks {
		byID[t.ID] = t
	}
	own := DishServings(db, ids)
	for _, b := range list {
		eat, cook := byID[b.EatTaskID], cooks[b.CookID]
		v := BatchView{ID: b.ID, RecipeID: b.RecipeID, Place: b.Place, State: b.State,
			CookTaskID: cook.TaskID, CookDate: cook.Date.Format("2006-01-02"),
			EatTaskID: b.EatTaskID, EatDate: b.EatDate.Format("2006-01-02"), EatMeal: MealTitle(eat.Title),
			CookServings: servingsIn(byID[cook.TaskID], own[cook.TaskID], b.RecipeID),
			EatServings:  b.Servings}
		if b.IsPack() {
			v.Pack, v.BestBefore, v.BeforeSalt, v.CookServings = true, b.BestBefore.Format("2006-01-02"), b.BeforeSalt, 0
		}
		if b.State == BatchPlanned { // до готовки — сколько нужно второй еде сейчас
			v.EatServings = servingsIn(eat, own[b.EatTaskID], b.RecipeID)
		}
		v.Total = v.CookServings + v.EatServings
		if asked[cook.TaskID] && byID[cook.TaskID].ID != 0 {
			v.Role = BatchCook
			out[cook.TaskID] = append(out[cook.TaskID], v)
		}
		if asked[b.EatTaskID] {
			v.Role = BatchEat
			out[b.EatTaskID] = append(out[b.EatTaskID], v)
		}
	}
	return out
}

// FillBatches дописывает задачам партии и «Достать из морозилки» (только в ответе и для пушей).
func FillBatches(db *gorm.DB, tasks []ScheduleTask) {
	meals, others := []uint{}, []uint{}
	for _, t := range tasks {
		if t.TaskType == "meal" {
			meals = append(meals, t.ID)
		} else if t.ThawBatchID != nil {
			others = append(others, *t.ThawBatchID)
		}
	}
	views := BatchViews(db, meals)
	for i := range tasks {
		if v := views[tasks[i].ID]; len(v) > 0 && tasks[i].TaskType == "meal" {
			tasks[i].Batches = v
		}
	}
	if len(others) == 0 {
		return
	}
	var list []Batch
	db.Where("id IN ?", others).Find(&list)
	for _, b := range list {
		var eat ScheduleTask
		var rec Recipe
		if db.Select("id", "title").First(&eat, b.EatTaskID).Error != nil || db.Select("id", "name").First(&rec, b.RecipeID).Error != nil {
			continue
		}
		v := &ThawView{BatchID: b.ID, Recipe: rec.Name, Servings: b.Servings, EatDate: b.EatDate.Format("2006-01-02"), EatMeal: MealTitle(eat.Title)}
		for i := range tasks {
			if tasks[i].ThawBatchID != nil && *tasks[i].ThawBatchID == b.ID {
				tasks[i].Thaw = v
			}
		}
	}
}

// ReadyRecipes — блюда задачи, которые только разогреть (нужен FillBatches).
func (t *ScheduleTask) ReadyRecipes() map[uint]bool {
	out := map[uint]bool{}
	for _, b := range t.Batches {
		if b.Role == BatchEat {
			out[b.RecipeID] = true
		}
	}
	return out
}
