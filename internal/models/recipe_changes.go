package models

import "time"

// RecipeChange — журнал рецептов: какой рецепт встал в приём пищи, ушёл из него или сменился на другой, и что
// меняли в самих рецептах библиотеки (завели, поправили, удалили); кто это сделал и почему. Пишут триггеры базы на
// meal_recipes и recipes (internal/recipelog): так в журнал попадает любое изменение, и то, что сделано путём,
// который не подписан. Кто и почему — из пометок транзакции (recipelog.Tag);
// без пометки — «система, причина неизвестна». Живёт год (handlers.RunRetention) и уходит вместе с домом.
type RecipeChange struct {
	ID             uint       `gorm:"primaryKey" json:"id"`
	OrganizationID uint       `gorm:"index:idx_recipe_changes_org,priority:1;not null" json:"-"`
	CreatedAt      time.Time  `gorm:"index:idx_recipe_changes_org,priority:2;not null" json:"at"`
	TaskID         uint       `gorm:"index;not null;default:0" json:"task_id,omitempty"` // 0 — правка рецепта в библиотеке
	TaskDate       *time.Time `gorm:"type:date" json:"date,omitempty"`
	TaskTitle      string     `gorm:"type:text" json:"task,omitempty"`
	TaskCreatedAt  *time.Time `json:"-"` // для передачи блюда новой задаче вместо убранной (routines.Handover)
	// TaskTime — время задачи дня ("" — без времени): блюдо убранной еды переходит только еде в то же время.
	TaskTime   string `gorm:"type:varchar(8);not null;default:''" json:"-"`
	RoutineID  *uint  `json:"routine_id,omitempty"`
	DishTypeID *uint  `json:"dish_type_id,omitempty"`
	// Action: added — блюдо встало, removed — ушло, replaced — одно на место другого (в одной транзакции);
	// recipe_created, recipe_edited (Fields — что поменяли), recipe_deleted — рецепт в библиотеке.
	Action      string `gorm:"type:varchar(16);not null" json:"action"`
	Fields      string `gorm:"type:text;not null;default:''" json:"fields,omitempty"`
	OldRecipeID *uint  `json:"old_recipe_id,omitempty"`
	OldName     string `gorm:"type:text" json:"old_recipe,omitempty"`
	NewRecipeID *uint  `json:"new_recipe_id,omitempty"`
	NewName     string `gorm:"type:text" json:"new_recipe,omitempty"`
	// ActorKind: user — человек в приложении, mcp — ИИ-приложение от имени человека, system — сервер сам.
	ActorKind   string `gorm:"type:varchar(16);not null" json:"actor"`
	ActorUserID *uint  `json:"actor_user_id,omitempty"`
	// Cause — что запустило (правка повторяющейся задачи, открыли день, ночной планировщик); Reason — что сделали с блюдом.
	Cause  string `gorm:"type:varchar(40);not null" json:"cause"`
	Reason string `gorm:"type:varchar(40);not null" json:"reason"`
	TxID   int64  `gorm:"index;not null" json:"-"`
}
