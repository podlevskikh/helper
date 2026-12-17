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

// Где лежит часть до своей еды.
const (
	PlaceNow     = "now" // в тот же день: раньше или позже своей еды готовки (задача 04)
	PlaceFridge  = "fridge"
	PlaceFreezer = "freezer"
)

// MaxCookParts — готовка в еде кормит не больше трёх еды, включая свою (PRD автоплана H7, «максимум три»).
const MaxCookParts = 2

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
	BeforeSalt bool       `gorm:"not null;default:false" json:"before_salt"` // отложен до соли и специй: пакет можно малышу, часть идёт в детскую еду (H4)
	Manual     bool       `gorm:"not null;default:false" json:"manual"`      // положили руками (+ Пакет), а не из готовки
	// «Добавить готовую еду» (NEW-06): тип блюда, чтобы план поставил в меню (у рецепта — тип рецепта), и роль в еде:
	// whole — целое блюдо, needs_side — нужен гарнир; пусто — не сказали (у рецепта — по рецепту).
	DishTypeID *uint  `json:"dish_type_id,omitempty"`
	MealRole   string `gorm:"type:varchar(12);not null;default:''" json:"meal_role,omitempty"`
	// Когда достали из морозилки (отметили «Достать»): дальше он в холодильнике и съесть его — за 24 часа.
	ThawedAt *time.Time `json:"thawed_at,omitempty"`
	// Когда выбросили (state discarded): «Вернуть» — только в первые сутки (ReopenWindow в batches).
	DiscardedAt *time.Time `json:"discarded_at,omitempty"`
	// Задача «Достать из морозилки» накануне и кому мы её дали (поменяли руками — не трогаем).
	ThawTaskID      *uint `json:"thaw_task_id,omitempty"`
	ThawUserID      *uint `json:"-"`
	CreatedByUserID *uint `json:"created_by_user_id,omitempty"`
	// Lang — язык, на котором написано название (Label) (models/lang.go); nil — неизвестен.
	Lang      *string   `gorm:"type:varchar(8)" json:"lang,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// BatchView — часть готовки в ответе задачи. Role: cook — здесь готовим (на два раза или на три), eat — здесь готовое.
// У готовки бывает до MaxCookParts частей: у еды готовки — по строке на каждую.
type BatchView struct {
	ID       uint   `json:"id"`
	CookID   uint   `json:"cook_id"`
	Role     string `json:"role"`
	RecipeID uint   `json:"recipe_id"`
	Place    string `json:"place"`
	State    string `json:"state"`
	// Сколько готовим всего (своя еда и все части), из них в своей еде и в этой части.
	Total        Halves `json:"total"`
	CookServings Halves `json:"cook_servings"`
	EatServings  Halves `json:"eat_servings"`
	CookTaskID   uint   `json:"cook_task_id"`
	CookDate     string `json:"cook_date"`
	CookTime     string `json:"cook_time,omitempty"`
	CookMeal     string `json:"cook_meal,omitempty"`
	EatTaskID    uint   `json:"eat_task_id"`
	EatDate      string `json:"eat_date"`
	EatTime      string `json:"eat_time,omitempty"`
	EatMeal      string `json:"eat_meal"`
	// Пакет из запаса (06): «съесть до». До соли — пакет или детская часть готовки.
	Pack       bool   `json:"pack,omitempty"`
	Label      string `json:"label,omitempty"` // название пакета (у пакета без рецепта — единственное)
	BestBefore string `json:"best_before,omitempty"`
	BeforeSalt bool   `json:"before_salt,omitempty"`
	LabelLang  string `json:"label_lang,omitempty"` // язык Label (lang.go); нет — неизвестен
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
	// Языки текстов (lang.go): Recipe — рецепта (пакет без рецепта — подписи), EatMeal — задачи еды. Пусто — неизвестен.
	RecipeLang  string `json:"recipe_lang,omitempty"`
	EatMealLang string `json:"eat_meal_lang,omitempty"`
	// CR-07: время еды и «съесть до» (ГГГГ-ММ-ДДTЧЧ:ММ, время дома) — сутки после задачи «Достать» (ThawHours).
	EatTime string `json:"eat_time,omitempty"`
	EatBy   string `json:"eat_by,omitempty"`
}

// MealTitle: «Обед - all» → «Обед».
func MealTitle(title string) string {
	if i := strings.Index(title, " - "); i > 0 {
		return strings.TrimSpace(title[:i])
	}
	return strings.TrimSpace(title)
}

// PlaceFor — где часть ждёт своей еды: в тот же день — нигде («сразу»), назавтра в холодильнике, дольше в морозилке.
func PlaceFor(cook, eat time.Time) string {
	if !eat.After(cook) {
		return PlaceNow
	}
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

// BatchViews — части задач (кроме отменённых): task_id → части, в которых задача участвует.
func BatchViews(db *gorm.DB, taskIDs []uint) map[uint][]BatchView {
	out := map[uint][]BatchView{}
	if len(taskIDs) == 0 {
		return out
	}
	var mine []Batch
	if db.Where("state <> ? AND ("+CookedIn+" OR eat_task_id IN ?)", BatchCancelled, taskIDs, taskIDs).
		Order("id").Find(&mine).Error != nil || len(mine) == 0 {
		return out
	}
	// «Всего» — по всем частям готовки, и тех еды, о которых не спрашивали.
	cookIDs := []uint{}
	for _, b := range mine {
		cookIDs = append(cookIDs, b.CookID)
	}
	var list []Batch
	if db.Where("state <> ? AND cook_id IN ?", BatchCancelled, cookIDs).Order("id").Find(&list).Error != nil {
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
	db.Select("id", "title", "time", "servings_half").Where("id IN ?", ids).Find(&tasks)
	byID := map[uint]ScheduleTask{}
	for _, t := range tasks {
		byID[t.ID] = t
	}
	own := DishServings(db, ids)
	views := make([]BatchView, 0, len(list))
	total := map[uint]Halves{}
	for _, b := range list {
		eat, cook := byID[b.EatTaskID], cooks[b.CookID]
		ct := byID[cook.TaskID]
		v := BatchView{ID: b.ID, CookID: b.CookID, RecipeID: b.RecipeID, Place: b.Place, State: b.State, BeforeSalt: b.BeforeSalt,
			CookTaskID: cook.TaskID, CookDate: cook.Date.Format("2006-01-02"), CookTime: ct.Time, CookMeal: MealTitle(ct.Title),
			EatTaskID: b.EatTaskID, EatDate: b.EatDate.Format("2006-01-02"), EatTime: eat.Time, EatMeal: MealTitle(eat.Title),
			CookServings: servingsIn(ct, own[cook.TaskID], b.RecipeID),
			EatServings:  b.Servings}
		if b.IsPack() {
			v.Pack, v.Label, v.BestBefore, v.BeforeSalt, v.CookServings = true, b.Label, b.BestBefore.Format("2006-01-02"), b.BeforeSalt, 0
			v.LabelLang = LangStr(b.Lang)
		}
		if cook.Prep { // у дня заготовки своей еды нет
			v.CookServings = 0
		}
		if b.State == BatchPlanned && b.EatTaskID != 0 { // до готовки — сколько нужно второй еде сейчас
			v.EatServings = servingsIn(eat, own[b.EatTaskID], b.RecipeID)
		}
		if total[b.CookID] == 0 {
			total[b.CookID] = v.CookServings
		}
		total[b.CookID] += v.EatServings
		views = append(views, v)
	}
	for _, v := range views {
		v.Total = total[v.CookID]
		if asked[v.CookTaskID] && byID[v.CookTaskID].ID != 0 {
			v.Role = BatchCook
			out[v.CookTaskID] = append(out[v.CookTaskID], v)
		}
		if asked[v.EatTaskID] {
			v.Role = BatchEat
			out[v.EatTaskID] = append(out[v.EatTaskID], v)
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
	FillCooks(db, tasks)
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
	zones := map[uint]*time.Location{}
	for _, b := range list {
		var eat ScheduleTask
		var rec Recipe
		if db.Select("id", "title", "lang", "time").First(&eat, b.EatTaskID).Error != nil {
			continue
		}
		if b.RecipeID == 0 { // пакет без рецепта — по названию
			rec.Name, rec.Lang = b.Label, b.Lang
		} else if db.Select("id", "name", "lang").First(&rec, b.RecipeID).Error != nil {
			continue
		}
		v := &ThawView{BatchID: b.ID, Recipe: rec.Name, Servings: b.Servings, EatDate: b.EatDate.Format("2006-01-02"), EatMeal: MealTitle(eat.Title),
			RecipeLang: LangStr(rec.Lang), EatMealLang: LangStr(eat.Lang), EatTime: eat.Time}
		if b.ThawedAt != nil {
			loc, ok := zones[b.OrganizationID] // часовой пояс дома — один раз на запрос
			if !ok {
				loc = time.UTC
				var o Organization
				if db.Select("id", "timezone").First(&o, b.OrganizationID).Error == nil {
					if l, err := time.LoadLocation(o.Timezone); err == nil {
						loc = l
					}
				}
				zones[b.OrganizationID] = loc
			}
			v.EatBy = b.ThawedAt.In(loc).Add(ThawHours * time.Hour).Format("2006-01-02T15:04")
		} else {
			v.EatBy = b.EatDate.Format("2006-01-02") + "T" + ThawAt(eat.Time) // «Достать» накануне в ThawAt + сутки
		}
		for i := range tasks {
			if tasks[i].ThawBatchID != nil && *tasks[i].ThawBatchID == b.ID {
				tasks[i].Thaw = v
			}
		}
	}
}

// HotMaxMinutes — сколько готовое стоит без холодильника (правило двух часов, food-safety.md фронта).
const HotMaxMinutes = 120

// Waits — часть «сразу» ждала готовку дольше двух часов (CookTime → EatTime): её убирают в холодильник и перед
// едой греют (решение владелицы 10.12.2026, WP-16).
func (v BatchView) Waits() bool {
	c, okc := hhmm(v.CookTime)
	e, oke := hhmm(v.EatTime)
	return okc && oke && e-c > HotMaxMinutes
}

// hhmm — «ЧЧ:ММ» в минуты от полуночи.
func hhmm(s string) (int, bool) {
	if len(s) != 5 || s[2] != ':' {
		return 0, false
	}
	h, m := int(s[0]-'0')*10+int(s[1]-'0'), int(s[3]-'0')*10+int(s[4]-'0')
	return h*60 + m, h >= 0 && h < 24 && m >= 0 && m < 60
}
