package models

import "time"

// План недели (PRD автоплана 6.1, 8.1, задача 09): пока неделя не прошла, он — единственный источник правды о её меню.
// Задачи дней (блюда, готовки, части) — его проекция (internal/plans). Сам план — строки слотов и готовок; ядро
// internal/weekplan собирает его чистой функцией.

// Состояния плана недели.
const (
	PlanDraft      = "draft"      // собран, ещё не утверждён: в дни не идёт
	PlanApproved   = "approved"   // утверждён: дни недели — его проекция
	PlanSuperseded = "superseded" // был утверждён, его заменил новый
)

// WeekPlan — план одной недели дома (с понедельника). У недели не больше одного черновика и одного утверждённого.
type WeekPlan struct {
	ID             uint      `gorm:"primaryKey" json:"id"`
	OrganizationID uint      `gorm:"index;not null" json:"-"`
	Week           time.Time `gorm:"type:date;not null" json:"week"` // понедельник
	State          string    `gorm:"type:varchar(12);not null" json:"state"`
	// Version растёт с каждой записью плана: правка со старой версией получает 409 (PRD 6.5).
	Version int `gorm:"not null;default:1" json:"version"`
	// Seed — хеш (дом, неделя, версия): с ним сборка детерминирована. Хранится в пределах int64.
	Seed       int64      `gorm:"not null;default:0" json:"seed"`
	BuiltAt    time.Time  `json:"built_at"`
	ApprovedAt *time.Time `json:"approved_at,omitempty"`
	// Кто утвердил; пусто у утверждённого — утвердился сам (задача 10).
	ApprovedByUserID *uint `json:"-"`
	AutoApproved     bool  `gorm:"not null;default:false" json:"auto_approved"`
	// «Нужно пересобрать»: сверка нашла расхождение, которое сама не решает (PRD 6.1). Причины — JSON []weekplan.Reason.
	NeedsRebuild bool   `gorm:"not null;default:false" json:"needs_rebuild"`
	Rebuild      string `gorm:"type:text;not null;default:'[]'" json:"-"`
	// Минуты по дням и предупреждения сборки — JSON ядра ([]weekplan.DayMinutes, []weekplan.Reason).
	Minutes  string `gorm:"type:text;not null;default:'[]'" json:"-"`
	Warnings string `gorm:"type:text;not null;default:'[]'" json:"-"`
	// Ждут ответа владелицы (С5 «День заготовки не состоялся»): JSON []plans.Pending.
	Pending string `gorm:"type:text;not null;default:'[]'" json:"-"`
	// Дни готовки впрок, с которыми собран план (CR-17, дома пачки): «дата начало минуты кто» через «;». Сверка
	// видит, что их завели, убрали или сдвинули. Пусто — план собран до этого поля.
	PrepDays  string    `gorm:"type:text;not null;default:''" json:"-"`
	CreatedAt time.Time `json:"-"`
	UpdatedAt time.Time `json:"updated_at"`
}

// WeekPlanSlot — одно блюдо одной еды недели (рутина, дата, время, номер блюда) и его источник.
type WeekPlanSlot struct {
	ID         uint      `gorm:"primaryKey"`
	WeekPlanID uint      `gorm:"not null;uniqueIndex:idx_week_plan_slot"`
	RoutineID  uint      `gorm:"not null;uniqueIndex:idx_week_plan_slot"`
	Date       time.Time `gorm:"type:date;not null;uniqueIndex:idx_week_plan_slot"`
	Time       string    `gorm:"type:varchar(5);not null;uniqueIndex:idx_week_plan_slot"`
	Position   int       `gorm:"not null;uniqueIndex:idx_week_plan_slot"`
	Servings   Halves    `gorm:"column:servings_half;not null;default:0"`
	ForKid     bool      `gorm:"not null;default:false"`
	RecipeID   *uint
	// Source — cook | part | pack | nocook | none (weekplan.SourceKind).
	Source     string `gorm:"type:varchar(8);not null"`
	CookKey    string `gorm:"type:varchar(96);not null;default:''"` // готовка плана (WeekPlanCook.Key)
	PackID     *uint
	Place      string `gorm:"type:varchar(8);not null;default:''"`
	BeforeSalt bool   `gorm:"not null;default:false"`
	Fixed      bool   `gorm:"not null;default:false"`
	// Pinned — закреплён человеком: «Заменить», «Оставить», ручная правка дня (PRD 6.1, 6.5).
	Pinned  bool   `gorm:"not null;default:false"`
	Reasons string `gorm:"type:text;not null;default:'[]'"`
}

// WeekPlanCook — готовка плана до проекции: в еде (рутина, время, номер блюда) или в дне заготовки.
type WeekPlanCook struct {
	ID         uint   `gorm:"primaryKey"`
	WeekPlanID uint   `gorm:"not null;uniqueIndex:idx_week_plan_cook"`
	Key        string `gorm:"type:varchar(96);not null;uniqueIndex:idx_week_plan_cook"` // weekplan.Cook.ID
	RecipeID   uint   `gorm:"not null"`
	Mode       string `gorm:"type:varchar(8);not null"` // regular | twice | ahead | once
	// Еда, где готовим; пусто — день заготовки (Date, Start).
	SlotRoutineID *uint
	SlotTime      string    `gorm:"type:varchar(5);not null;default:''"`
	SlotPosition  int       `gorm:"not null;default:0"`
	Date          time.Time `gorm:"type:date;not null"`
	Start         string    `gorm:"type:varchar(5);not null;default:''"`
	ReadyBy       string    `gorm:"type:varchar(5);not null;default:''"`
	Total         Halves    `gorm:"column:total_half;not null;default:0"`
	ActiveMin     int       `gorm:"not null;default:0"`
	// Кто готовит по календарю (номер человека; после удаления аккаунта — 0).
	PersonID uint `gorm:"not null;default:0"`
	// Части и пакеты в запас — JSON []weekplan.Part, []weekplan.NewPack.
	Parts string `gorm:"type:text;not null;default:'[]'"`
	Packs string `gorm:"type:text;not null;default:'[]'"`
	// Из какой готовой основы собирают блюдо — JSON weekplan.CookBase; пусто — готовим целиком.
	Base    string `gorm:"type:text;not null;default:''"`
	Fixed   bool   `gorm:"not null;default:false"`
	Reasons string `gorm:"type:text;not null;default:'[]'"`
}

// KitchenRules — правила кухни дома (PRD 6.7), JSON plans.Rules. Нет строки — правила по умолчанию, автоплан выключен.
type KitchenRules struct {
	OrganizationID uint      `gorm:"primaryKey;autoIncrement:false"`
	Rules          string    `gorm:"type:text;not null;default:'{}'"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// KidRefusal — «Не ела» (С5): рецепт уходит из детских слотов на «Не ела убирает на» недель (PRD 6.7).
type KidRefusal struct {
	ID             uint      `gorm:"primaryKey" json:"id"`
	OrganizationID uint      `gorm:"index;not null" json:"-"`
	RecipeID       uint      `gorm:"index;not null;uniqueIndex:idx_kid_refusal_task" json:"recipe_id"`
	TaskID         uint      `gorm:"not null;uniqueIndex:idx_kid_refusal_task" json:"task_id"`
	Date           time.Time `gorm:"type:date;not null" json:"date"`
	ByUserID       *uint     `json:"-"`
	CreatedAt      time.Time `json:"created_at"`
}
