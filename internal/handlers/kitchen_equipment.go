package handlers

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/recipelog"
	"podlevskikh/awesomeProject/internal/routines"
	"podlevskikh/awesomeProject/internal/shopping"
)

// «Посуда и техника» (docs/заготовки/разработка-24-12/02-контракт.md, §1 и §14–§15). Смотрят все в доме, правит тот же,
// кто правит «Кухню», — manage_routines. Вакууматор хранится здесь, в kitchen-rules — его копия (см. setRulesVacuum).

// kitchenEquipmentView — ответ GET, PUT и later. Поле посуды null — «не отметили».
type kitchenEquipmentView struct {
	Filled     bool `json:"filled"`      // лист хоть раз сохранили
	AskedLater bool `json:"asked_later"` // на «Какая у вас посуда?» ответили «Позже»
	// Ask — показать карточку «Какая у вас посуда?» в дне: спросить можно и есть несделанная готовка впрок.
	Ask       bool              `json:"ask"`
	CanEdit   bool              `json:"can_edit"`
	Equipment kitchen.Equipment `json:"equipment"`
}

// hiddenRecipes — сколько рецептов дома не под кухню (сами в меню не попадут): до сохранения и после.
type hiddenRecipes struct {
	Before int `json:"before"`
	After  int `json:"after"`
}

func (h *AdminHandler) equipmentView(c *gin.Context, row models.KitchenEquipment, k kitchen.Kitchen) (kitchenEquipmentView, error) {
	v := kitchenEquipmentView{Filled: k.Filled, AskedLater: row.AskedLaterAt != nil, Equipment: k.Equipment,
		CanEdit: middleware.Can(middleware.MustMembership(c), middleware.CapManageRoutines)}
	if v.Filled || v.AskedLater || !v.CanEdit {
		return v, nil
	}
	org := h.orgID(c)
	err := h.db.Raw(`SELECT EXISTS (SELECT 1 FROM schedule_tasks st JOIN daily_schedules ds ON ds.id = st.schedule_id
		WHERE st.organization_id = ? AND st.task_type = ? AND st.completed = false AND ds.date >= ?)`,
		org, models.TaskPrep, clock.OrgToday(h.db, org)).Scan(&v.Ask).Error
	return v, err
}

// GetKitchenEquipment — GET /admin/api/kitchen-equipment.
func (h *AdminHandler) GetKitchenEquipment(c *gin.Context) {
	org := h.orgID(c)
	var row models.KitchenEquipment
	if err := h.db.Where("organization_id = ?", org).Limit(1).Find(&row).Error; err != nil {
		serverError(c, err)
		return
	}
	h.sendEquipment(c, row, row.Kitchen(plans.LoadRules(h.db, org).Vacuum))
}

func (h *AdminHandler) sendEquipment(c *gin.Context, row models.KitchenEquipment, k kitchen.Kitchen) {
	v, err := h.equipmentView(c, row, k)
	if err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, v)
}

// PutKitchenEquipment — PUT /admin/api/kitchen-equipment {equipment: {…}, from?}: сохранить лист. Поля нет — не трогаем
// (второй человек мог его поправить), null — снять ответ. Первое сохранение, даже без полей, — «заполнено».
func (h *AdminHandler) PutKitchenEquipment(c *gin.Context) {
	var in struct {
		Equipment json.RawMessage `json:"equipment"`
		From      string          `json:"from"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		bad(c, "bad_json", err.Error())
		return
	}
	org := h.orgID(c)
	var row models.KitchenEquipment
	var before, after kitchen.Kitchen
	err := h.lockedEquipment(org, func(tx *gorm.DB, locked *models.KitchenEquipment, rules plans.Rules) error {
		before = locked.Kitchen(rules.Vacuum)
		// Правим то, что человек видел: вакууматор из правил кухни становится ответом листа.
		data, err := before.Equipment.Apply(in.Equipment)
		if err != nil {
			return err
		}
		locked.Data = data
		if locked.FilledAt == nil {
			now := time.Now()
			locked.FilledAt = &now
		}
		if err := tx.Save(locked).Error; err != nil {
			return err
		}
		row, after = *locked, locked.Kitchen(false)
		return setRulesVacuum(tx, org, rules, after.HasVacuum())
	})
	if err != nil {
		equipmentError(c, err)
		return
	}

	hidden, err := refitMenus(h.rdb(c, recipelog.CauseRecipeEdit), org, before, after)
	if err != nil {
		serverError(c, err)
		return
	}

	// Задуманные готовки, которых касается перемена посуды (§14.15): после черновиков, их блюда уже сменились.
	recheck, err := batches.RecheckKitchen(h.db, org, before, after)
	if err != nil {
		serverError(c, err)
		return
	}

	v, err := h.equipmentView(c, row, after)
	if err != nil {
		serverError(c, err)
		return
	}
	first := "no"
	if !before.Filled {
		first = "yes"
	}
	trackEvent(h.db, eventWho{c: c, home: org, role: memberRole(c), day: true}, "kitchen_ware_saved",
		map[string]any{"first": first, "from": wareFrom(c, in.From)})
	c.JSON(http.StatusOK, struct {
		kitchenEquipmentView
		Recheck []batches.Recheck `json:"recheck"`
		Hidden  hiddenRecipes     `json:"hidden"`
	}{v, recheck, hidden})
}

// KitchenEquipmentLater — POST /admin/api/kitchen-equipment/later: «Позже» на «Какая у вас посуда?», одно на дом.
// Повтор безвреден.
func (h *AdminHandler) KitchenEquipmentLater(c *gin.Context) {
	var row models.KitchenEquipment
	var k kitchen.Kitchen
	err := h.lockedEquipment(h.orgID(c), func(tx *gorm.DB, locked *models.KitchenEquipment, rules plans.Rules) error {
		if locked.AskedLaterAt == nil {
			now := time.Now()
			locked.AskedLaterAt = &now
			if err := tx.Save(locked).Error; err != nil {
				return err
			}
		}
		row, k = *locked, locked.Kitchen(rules.Vacuum)
		return nil
	})
	if err != nil {
		equipmentError(c, err)
		return
	}
	h.sendEquipment(c, row, k)
}

// lockedEquipment — правка посуды в транзакции: строка дома под блокировкой и правила кухни, прочитанные под ней.
func (h *AdminHandler) lockedEquipment(org uint, fn func(tx *gorm.DB, row *models.KitchenEquipment, rules plans.Rules) error) error {
	return h.db.Transaction(func(tx *gorm.DB) error {
		if err := shopping.LockLive(tx, org); err != nil {
			return err
		}
		row, err := models.LockKitchenEquipment(tx, org)
		if err != nil {
			return err
		}
		return fn(tx, row, plans.LoadRules(tx, org))
	})
}

// setRulesVacuum — копия вакууматора в правилах кухни, на случай отката сервера. «Не знаем» там — false.
func setRulesVacuum(tx *gorm.DB, org uint, rules plans.Rules, vacuum bool) error {
	if rules.Vacuum == vacuum {
		return nil
	}
	rules.Vacuum = vacuum
	return plans.SaveRules(tx, org, rules)
}

// saveRules — записать правила «Кухни». vacuum — что прислали (nil — ничего): в посуду он идёт, только если отличается
// от того, что мы отдали бы сейчас, иначе старая форма, которая шлёт все поля, превратила бы «не знаем» в «нет».
func (h *AdminHandler) saveRules(org uint, r plans.Rules, vacuum *bool) error {
	return h.lockedEquipment(org, func(tx *gorm.DB, row *models.KitchenEquipment, now plans.Rules) error {
		r.Vacuum = row.Kitchen(now.Vacuum).HasVacuum()
		if vacuum != nil && *vacuum != r.Vacuum {
			r.Vacuum = *vacuum
			row.Data.VacuumSealer = vacuum
			if err := tx.Save(row).Error; err != nil {
				return err
			}
		}
		return plans.SaveRules(tx, org, r)
	})
}

// homeRules — правила «Кухни» для ответа: вакууматор — по посуде, а не по копии в правилах.
func homeRules(db *gorm.DB, org uint) plans.Rules {
	r := plans.LoadRules(db, org)
	r.Vacuum = models.LoadKitchen(db, org).HasVacuum()
	return r
}

// refitMenus — меню под новую посуду. Звать, когда посуда сохранена и транзакция закрыта. Черновики недель: блюда не под
// кухню меняем, пустые из-за посуды места дозаполняем. Ошибка здесь ответ не ломает: посуда уже записана, а черновик
// соберётся заново по расписанию. Вернёт, сколько рецептов не под кухню было и стало.
func refitMenus(db *gorm.DB, org uint, before, after kitchen.Kitchen) (hiddenRecipes, error) {
	hidden, opened, err := hiddenBy(db, org, before, after)
	if err != nil {
		return hidden, err
	}
	if _, err := plans.SwapNoWare(db, org); err != nil {
		log.Printf("kitchen equipment: swap drafts, org %d: %v", org, err)
	}
	if opened { // рецепты снова в подборе: пустые места будущих дней дозаполняем, как при новом рецепте
		routines.FillRecipes(db, org)
	}
	return hidden, nil
}

// hiddenBy — сколько рецептов меню не под кухню было и стало; opened — какой-то рецепт теперь можно готовить.
func hiddenBy(db *gorm.DB, org uint, before, after kitchen.Kitchen) (n hiddenRecipes, opened bool, err error) {
	var rows []models.Recipe
	err = db.Select("needs").
		Where("organization_id = ? AND is_active = ? AND needs IS NOT NULL", org, true).Find(&rows).Error
	for _, r := range rows {
		was, is := before.Cookable(r.Needs), after.Cookable(r.Needs)
		if !was {
			n.Before++
		}
		if !is {
			n.After++
		}
		opened = opened || is && !was
	}
	return n, opened, err
}

// equipmentError — 400 с кодом и полем, если не прошла проверка.
func equipmentError(c *gin.Context, err error) {
	var f *kitchen.FieldError
	if !errors.As(err, &f) {
		serverError(c, err)
		return
	}
	field := f.Field
	if field == "" {
		field = "equipment"
	}
	c.JSON(http.StatusBadRequest, gin.H{"error": f.Error(), "code": f.Code, "field": field})
}

// wareFrom — откуда сохранили посуду, для аналитики: ИИ-приложение узнаём сами; незнакомое — «Кухня», сохранению не мешает.
func wareFrom(c *gin.Context, from string) string {
	if middleware.InternalCall(c.Request.Context()) {
		return "mcp"
	}
	if slices.Contains([]string{"prep", "routine", "recipe"}, from) {
		return from
	}
	return "kitchen"
}
