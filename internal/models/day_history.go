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
