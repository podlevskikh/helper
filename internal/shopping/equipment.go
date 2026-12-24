package shopping

import (
	"errors"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
)

// Посуда в покупках (docs/заготовки/разработка-24-12/02-контракт.md, §5): «Купить кастрюлю» из готовки впрок и вопрос
// «Кастрюля на 8 л теперь есть?». Что это посуда, помнит пункт (ShoppingListItem.Equipment): по названию не угадываем.

// EquipmentAskDays — сколько дней после покупки ждём ответа про «Кухню».
const EquipmentAskDays = 14

const opEquipment = "equipment"

var (
	ErrBadOpID   = errors.New("op_id is required")
	ErrNotBought = errors.New("not_bought") // спросили о купленном, а отметку тем временем сняли
)

// PotAdded — этот запрос «Купить кастрюлю» уже выполнен. Тот же opID у другого действия — ErrOpReused.
func (s *Session) PotAdded(opID string) (bool, error) {
	if !ValidOpID(opID) {
		return false, ErrBadOpID
	}
	op, ok, err := s.op(opID)
	if err != nil || !ok {
		return false, err
	}
	if op.Kind != opEquipment || op.ItemID == nil || op.Result != "" {
		return false, ErrOpReused
	}
	return true, nil
}

// AddPot — кастрюля на size литров в списке, одна: такая уже есть (models.EquipmentOpen) — вторую не заводим. Вписанный
// руками пункт с тем же названием становится этой кастрюлей: человек попросил купить именно её.
func (s *Session) AddPot(opID, name, qty string, size int) error {
	if done, err := s.PotAdded(opID); err != nil || done {
		return err
	}
	name, qty = oneLine(name, maxItem), oneLine(qty, maxQty)
	key, equipment := menu.Key(name), models.PotEquipment(size)
	if key == "" {
		return ErrEmpty
	}
	var pot, typed *models.ShoppingListItem
	for _, it := range s.items {
		switch {
		case it.Equipment == equipment && it.EquipmentOpen():
			if pot == nil || pot.Purchased { // некупленная важнее той, что в корзине
				pot = it
			}
		case typed == nil && it.Equipment == "" && !it.Purchased && it.Manual && !it.FromMenu && it.PastAt == nil && menu.Key(it.Item) == key:
			typed = it
		}
	}
	var err error
	switch {
	case pot != nil:
		if pot.EquipmentAnswer != "" { // отметку сняли после ответа, а кастрюля снова нужна: купят — спросим опять
			pot.EquipmentAnswer = ""
			err = s.save(pot)
		}
	case typed != nil:
		pot = typed
		pot.Equipment = equipment
		pot.Category = s.itemCategory(pot)
		err = s.save(pot)
	default:
		pot, err = s.create(name, qty, equipment)
	}
	if err != nil {
		return err
	}
	return s.saveOp(opID, opEquipment, &pot.ID, "")
}

// AnswerEquipment — ответ «Добавить в „Кухню“» (add) или «Не нужно» о купленной посуде, в том числе из законченного
// похода. Отвечают один раз: answered — ответ новый (false — повтор или уже ответили), size > 0 — эту кастрюлю пора
// записать в «Кухню».
func (s *Session) AnswerEquipment(opID string, id uint, add bool) (size int, answered bool, err error) {
	answer := models.EquipmentNo
	if add {
		answer = models.EquipmentAdded
	}
	op, ok, err := s.op(opID)
	if err != nil {
		return 0, false, err
	}
	if ok {
		if op.Kind != opEquipment || op.ItemID == nil || *op.ItemID != id || op.Result != answer {
			return 0, false, ErrOpReused
		}
		return 0, false, nil
	}
	var it models.ShoppingListItem
	err = s.tx.Where("organization_id = ? AND equipment <> ''", s.Org).First(&it, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, false, ErrNotFound
	}
	if err != nil {
		return 0, false, err
	}
	if it.EquipmentAnswer == "" {
		if !it.Purchased {
			return 0, false, ErrNotBought
		}
		if err := s.tx.Model(&it).UpdateColumn("equipment_answer", answer).Error; err != nil {
			return 0, false, err
		}
		answered = true
		if add {
			_, size, _ = it.EquipmentSize()
		}
	}
	return size, answered, s.saveOp(opID, opEquipment, &it.ID, answer)
}

// EquipmentAsks — о какой купленной посуде спросить: за EquipmentAskDays дней, без ответа, и в корзине, и в истории.
func EquipmentAsks(db *gorm.DB, org uint, now time.Time) ([]EquipmentAsk, error) {
	var rows []models.ShoppingListItem
	if err := db.Where("organization_id = ? AND equipment <> '' AND equipment_answer = '' AND purchased AND list_id IS NOT NULL AND purchased_at >= ?",
		org, now.AddDate(0, 0, -EquipmentAskDays)).Order("purchased_at, id").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := []EquipmentAsk{}
	for _, it := range rows {
		if code, size, ok := it.EquipmentSize(); ok {
			out = append(out, EquipmentAsk{ItemID: it.ID, EquipmentView: EquipmentView{Code: code, Size: size}})
		}
	}
	return out, nil
}
