package models

import (
	"encoding/json"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/kitchen"
)

// KitchenEquipment — «Посуда и техника» дома. Нет строки — ничего не знаем. Отдельно от KitchenRules: правила пишутся
// структурой целиком, и сервер прошлой версии стёр бы незнакомые ему ключи.
type KitchenEquipment struct {
	OrganizationID uint              `gorm:"primaryKey;autoIncrement:false"`
	Data           kitchen.Equipment `gorm:"type:text;not null"`
	// Когда лист сохранили в первый раз; пусто — числа могли появиться без листа (вакууматор, купленная кастрюля).
	FilledAt     *time.Time
	AskedLaterAt *time.Time // нажали «Позже» на «Какая у вас посуда?»
	UpdatedAt    time.Time
}

// TableName — «equipment» неисчисляемое: без явного имени оно зависело бы от правил множественного числа gorm.
func (KitchenEquipment) TableName() string { return "kitchen_equipment" }

// Kitchen — кухня для расчётов; rulesVacuum — «есть вакууматор» из правил кухни: берём, пока в посуде ответа нет.
func (e KitchenEquipment) Kitchen(rulesVacuum bool) kitchen.Kitchen {
	k := kitchen.Kitchen{Filled: e.FilledAt != nil, Equipment: e.Data}
	if k.VacuumSealer == nil && rulesVacuum {
		k.VacuumSealer = &rulesVacuum
	}
	return k
}

// LoadKitchen — посуда и техника дома, один раз на операцию. Нет строки или она не читается — «ничего не знаем»:
// ничего не прячем (как LoadRules). Вакууматора в посуде нет — смотрим правила кухни: «да» там значит да, «нет» —
// не знаем, потому что старая форма шлёт «нет» всегда.
func LoadKitchen(db *gorm.DB, org uint) kitchen.Kitchen {
	var row KitchenEquipment
	if db.Where("organization_id = ?", org).Limit(1).Find(&row).Error != nil {
		row = KitchenEquipment{}
	}
	vacuum := false
	if row.Data.VacuumSealer == nil {
		vacuum = rulesVacuum(db, org)
	}
	return row.Kitchen(vacuum)
}

// LockKitchenEquipment — строка посуды дома под блокировкой (FOR UPDATE), для правки; нет — заводим пустую: она значит то
// же «ничего не знаем», зато двое, кто пишет первыми, ждут друг друга. Звать в транзакции после shopping.LockLive и до
// batches.Lock (порядок блокировок — internal/plans/rules.go).
func LockKitchenEquipment(tx *gorm.DB, org uint) (*KitchenEquipment, error) {
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&KitchenEquipment{OrganizationID: org}).Error; err != nil {
		return nil, err
	}
	var row KitchenEquipment
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("organization_id = ?", org).Take(&row).Error; err != nil {
		return nil, err
	}
	return &row, nil
}

// rulesVacuum — plans.Rules.Vacuum из kitchen_rules (пакет plans сюда не позвать: круг импортов).
func rulesVacuum(db *gorm.DB, org uint) bool {
	var row KitchenRules
	var rules struct {
		Vacuum bool `json:"vacuum"`
	}
	if db.Where("organization_id = ?", org).Limit(1).Find(&row).Error != nil || row.OrganizationID == 0 {
		return false
	}
	return json.Unmarshal([]byte(row.Rules), &rules) == nil && rules.Vacuum
}
