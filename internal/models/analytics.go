package models

import "time"

// TaskMark — отметка задачи или её снятие (план аналитики фронта, §3–§4): task_completed / task_uncompleted
// живут только здесь, в PostHog поштучно не уходят (ночью — сводка home_day_summary). Без названий и текста.
// Хранится год (retention.go).
type TaskMark struct {
	ID             uint      `gorm:"primaryKey"`
	OrganizationID uint      `gorm:"not null;index:idx_task_marks_org_at,priority:1"`
	TaskID         uint      `gorm:"not null;index"`
	UserID         uint      `gorm:"not null;default:0"`                  // кто нажал; 0 — аккаунт удалён
	Role           string    `gorm:"type:varchar(8);not null;default:''"` // роль в доме в момент отметки
	Source         string    `gorm:"type:varchar(4);not null;default:''"` // app | web | mcp | push (кнопка в уведомлении)
	Done           bool      `gorm:"not null"`                            // true — отметили, false — сняли отметку
	Routine        bool      `gorm:"not null;default:false"`              // задача из «Регулярного» или повторяющаяся
	Backdated      bool      `gorm:"not null;default:false"`              // день задачи раньше сегодняшнего (по времени дома)
	CreatedAt      time.Time `gorm:"not null;index:idx_task_marks_org_at,priority:2"`
}

// ReadyCheck — ночная проверка готового (NEW-02, «выброшенное и залежалое») за день дома уже прошла: один раз на дом
// и день, даже при двух серверах.
type ReadyCheck struct {
	OrganizationID uint      `gorm:"primaryKey;autoIncrement:false"`
	Day            time.Time `gorm:"primaryKey;type:date"`
	CreatedAt      time.Time
}

// HomeDaySummary — ночная сводка дома за день уже отправлена (один раз на дом и день, даже при двух серверах).
type HomeDaySummary struct {
	OrganizationID uint      `gorm:"primaryKey;autoIncrement:false"`
	Day            time.Time `gorm:"primaryKey;type:date"`
	CreatedAt      time.Time
}
