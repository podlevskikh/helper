package models

import "time"

// StaffDay — прошедший день человека: каким он был по обычному графику. Пишется, когда день закончился, и потом
// не меняется: новый график и обновлённый список праздников прошлое не переписывают. Особые дни (отпуск, отгул,
// рабочий вместо выходного) накладываются поверх из StaffDayOverride. Строка есть — человек в этот день был в доме.
type StaffDay struct {
	ID             uint      `gorm:"primaryKey" json:"-"`
	OrganizationID uint      `gorm:"not null;uniqueIndex:idx_staff_day,priority:1" json:"-"`
	UserID         uint      `gorm:"not null;index;uniqueIndex:idx_staff_day,priority:2" json:"-"`
	Date           time.Time `gorm:"type:date;not null;uniqueIndex:idx_staff_day,priority:3" json:"date"`
	Weekly         bool      `gorm:"not null;default:false" json:"weekly"`
	Holiday        string    `json:"holiday,omitempty"`
	// Restored — день восстановлен по графику, действовавшему при заполнении (сам график того дня не сохранился).
	Restored  bool      `gorm:"not null;default:false" json:"restored"`
	CreatedAt time.Time `json:"-"`
}

// Что записано в журнал.
const (
	DayEventAdded    = "override_added"
	DayEventRemoved  = "override_removed"
	DayEventChanged  = "override_changed"
	DayEventSchedule = "schedule_changed" // Kind — какая настройка, Before/After — было и стало
	DayEventBaseline = "baseline"         // настройка на момент, когда журнал появился
	DayEventJoined   = "joined"
	DayEventLeft     = "left"
	DayEventRole     = "role_changed"
)

// StaffDayEvent — журнал изменений графика и особых дней. Только добавление: строки не правятся и не удаляются,
// пока есть дом и аккаунт человека. Пишется в одной транзакции с самим изменением.
type StaffDayEvent struct {
	ID             uint       `gorm:"primaryKey" json:"id"`
	OrganizationID uint       `gorm:"index;not null" json:"-"`
	UserID         uint       `gorm:"index;not null" json:"-"`
	CreatedBy      uint       `gorm:"not null;default:0" json:"created_by"` // 0 — аккаунт удалён или приложение
	Action         string     `gorm:"size:32;not null" json:"action"`
	Kind           string     `gorm:"size:32" json:"kind,omitempty"`
	StartDate      *time.Time `gorm:"type:date" json:"start_date,omitempty"`
	EndDate        *time.Time `gorm:"type:date" json:"end_date,omitempty"`
	Paid           *bool      `json:"paid,omitempty"`
	Note           string     `json:"note,omitempty"`
	Before         string     `json:"before,omitempty"`
	After          string     `json:"after,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
}

// StaffFormer — человек, который был в доме и удалил аккаунт: ни имени, ни номера. Живёт FormerDays дней.
type StaffFormer struct {
	ID             uint      `gorm:"primaryKey" json:"id"`
	OrganizationID uint      `gorm:"index;not null" json:"-"`
	FirstDate      time.Time `gorm:"type:date;not null" json:"first_date"`
	LastDate       time.Time `gorm:"type:date;not null" json:"last_date"`
	DeleteAfter    time.Time `gorm:"index;not null" json:"delete_after"`
	CreatedAt      time.Time `json:"-"`
}

// StaffFormerDay — день удалившего аккаунт: только итог, без заметок и без того, кто что менял.
type StaffFormerDay struct {
	ID             uint      `gorm:"primaryKey" json:"-"`
	FormerID       uint      `gorm:"index;not null" json:"-"`
	OrganizationID uint      `gorm:"index;not null" json:"-"`
	Date           time.Time `gorm:"type:date;not null" json:"-"`
	UsualWorking   bool      `json:"-"`
	Working        bool      `json:"-"`
	Reason         string    `json:"-"`
	Holiday        string    `json:"-"`
	Paid           *bool     `json:"-"`
	Restored       bool      `json:"-"`
}

// FormerDays — сколько дней после удаления аккаунта дом видит дни без имени (политика конфиденциальности).
const FormerDays = 30
