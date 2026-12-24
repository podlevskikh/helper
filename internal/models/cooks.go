package models

import (
	"encoding/json"
	"time"

	"gorm.io/gorm"
)

// Готовка — одно приготовление рецепта: где и когда готовят, сколько всего и что с ней сейчас. Куда она идёт — её
// части (Batch). PRD автоплана: словарь (4), 8.1 cooks, 8.2 batches.
//
// Готовка в еде кормит свою еду и до MaxCookParts частей (03, 04). Готовка дня заготовки (Prep, 07) своей еды не
// имеет: её задача — день заготовки, всё, что приготовили, — пакеты в запас и части в еды (models/prep.go).

// Состояния готовки.
const (
	CookPlanned   = "planned"   // задумана: готовку ещё не отметили
	CookCooked    = "cooked"    // приготовили
	CookPartial   = "partial"   // вышло меньше (07)
	CookCancelled = "cancelled" // отменили: частей не осталось
)

type Cook struct {
	ID             uint `gorm:"primaryKey" json:"id"`
	OrganizationID uint `gorm:"index;not null" json:"organization_id"`
	RecipeID       uint `gorm:"index;not null" json:"recipe_id"`
	// Название рецепта, когда задумали: рецепт могут переименовать или удалить, а приготовленное остаётся.
	RecipeName string `gorm:"type:varchar(255);not null;default:''" json:"recipe_name"`
	// Где и когда готовят. День хранится отдельно: задачу могут пересобрать, а еда уже приготовлена.
	TaskID uint `gorm:"index;not null" json:"task_id"`
	// Готовка дня заготовки (07): своей еды нет, «всего» — сумма пакетов и частей.
	Prep bool      `gorm:"not null;default:false" json:"prep,omitempty"`
	Date time.Time `gorm:"type:date;not null" json:"date"`
	// «Готово к» (ЧЧ:ММ) — самая ранняя еда частей; пусто — ко времени своей еды (04).
	ReadyBy string `gorm:"type:varchar(5);not null;default:''" json:"ready_by,omitempty"`
	// Сколько всего, в половинках: своя еда и части. До готовки следует за порциями, после — не меняется.
	Total Halves `gorm:"column:total_half;not null;default:0" json:"total"`
	State string `gorm:"type:varchar(12);index;not null" json:"state"`
	// Сколько вышло на самом деле (07); пусто — как задумали.
	Yield *Halves `gorm:"column:yield_half" json:"yield,omitempty"`
	// Сколько штук вышло (штучные блюда, recipes.pieces_per_serving); пусто — не считали.
	Pieces *int `json:"pieces,omitempty"`
	// Answered — готовку не отметили, но сказали «Да, разогреем».
	Answered bool       `gorm:"not null;default:false" json:"-"`
	CookedAt *time.Time `json:"cooked_at,omitempty"`
	// Последняя отметка «Осталось N» (NEW-03): id отметки клиента — повтор той же отметки ничего не меняет.
	LeftMark string `gorm:"type:varchar(64);not null;default:''" json:"-"`
	// Итог «Вышло больше» (CR-08): куда лишние (tomorrow | freezer | discard | none), сколько и в какую еду; пусто — не было.
	ExtraTo     string `gorm:"type:varchar(12);not null;default:''" json:"-"`
	Extra       Halves `gorm:"column:extra_half;not null;default:0" json:"-"`
	ExtraTaskID *uint  `json:"-"`
	// Как было до ответа «Вышло N» (JSON batches.yieldUndo): «Вернуть» по макету X1–X4.
	YieldUndo string `gorm:"type:text;not null;default:''" json:"-"`
	// «Не сделано» (NEW-08): когда отметили; пусто — план считает готовку сделанной. Отметку снимают, пока не выбрали
	// «Сварить в …» или «Подобрать другое».
	NotDoneAt *time.Time `json:"not_done_at,omitempty"`
	// Что выбрали, когда партия не вошла в посуду (two_pots, keep), и на чём (kitchen.Fit.Key): количество или эта
	// посуда изменились — выбор не действует.
	FitChoice string `gorm:"type:varchar(8);not null;default:''" json:"-"`
	FitKey    string `gorm:"type:varchar(48);not null;default:''" json:"-"`
	// Сколько заготовок задумали до того, как партию уменьшили под посуду; пусто — не уменьшали.
	IntendedPacks   *int      `json:"-"`
	WeekPlanID      *uint     `gorm:"index" json:"week_plan_id,omitempty"` // план недели (09)
	CreatedByUserID *uint     `json:"created_by_user_id,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// CooksOf — готовки частей: cook_id → готовка.
func CooksOf(db *gorm.DB, parts []Batch) (map[uint]Cook, error) {
	out := map[uint]Cook{}
	ids := []uint{}
	for _, b := range parts {
		if _, ok := out[b.CookID]; !ok {
			out[b.CookID] = Cook{}
			ids = append(ids, b.CookID)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	var list []Cook
	if err := db.Where("id IN ?", ids).Find(&list).Error; err != nil {
		return nil, err
	}
	for _, c := range list {
		out[c.ID] = c
	}
	return out, nil
}

// CookedIn — условие на части, чья готовка в одной из задач (args: задачи; колонка cook_id таблицы batches).
const CookedIn = "cook_id IN (SELECT id FROM cooks WHERE task_id IN ?)"

// PartState — часть или заготовка в снимке ответа «Вышло N» (Cook.YieldUndo).
type PartState struct {
	ID       uint   `json:"id"`
	Servings Halves `json:"servings"`
	State    string `json:"state"`
	Eat      uint   `json:"eat"`
}

// PartStateOf — как часть выглядит сейчас.
func PartStateOf(b Batch) PartState {
	state := b.State
	if state == BatchBase { // отложена для блюда — по-прежнему лежит: бронь ставит и снимает сверка
		state = BatchInStock
	}
	return PartState{ID: b.ID, Servings: b.Servings, State: state, Eat: b.EatTaskID}
}

// YieldUntouched — с ответа «Вышло N» части готовки не трогали: все (all — с отменёнными) такие же, как в снимке undo.
// Снимка нет — еда потеряла часть, вернуть нельзя.
func YieldUntouched(undo string, all []Batch) bool {
	var u struct {
		After []PartState `json:"after"`
	}
	if undo == "" || json.Unmarshal([]byte(undo), &u) != nil || len(u.After) != len(all) {
		return false
	}
	after := map[uint]PartState{}
	for _, p := range u.After {
		after[p.ID] = p
	}
	for _, b := range all {
		if after[b.ID] != PartStateOf(b) {
			return false
		}
	}
	return true
}
