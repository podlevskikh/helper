package handlers

import (
	"cmp"
	"slices"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/models"
)

// События «Готовки впрок» и «Кухни» (docs/заготовки/разработка-24-12/01-требования.md, раздел 5): одно на действие
// человека. Повтор запроса и правка, которая ничего не поменяла, события не дают: сравниваем, что было и что стало, в
// той же транзакции. Без названий, дат и количеств.

// homeEvent — событие человека из запроса в доме org. Вызывать после коммита.
func homeEvent(c *gin.Context, db *gorm.DB, org uint, name string, props map[string]any) {
	trackEvent(db, eventWho{c: c, home: org, role: memberRole(c), day: true}, name, props)
}

// cookNow — готовка впрок, какой её видит событие.
type cookNow struct {
	total       models.Halves
	packs       []models.Halves // заготовки по размеру, без частей на еду
	choice, key string          // выбор про посуду
	vessel      string          // самая узкая посуда
	pots        []pot           // кастрюли в покупках
}

type pot struct {
	ID              uint
	Equipment       string
	EquipmentAnswer string
}

func readCookNow(tx *gorm.DB, org, id uint) (cookNow, error) {
	var ck models.Cook
	if err := tx.Where("organization_id = ? AND prep", org).First(&ck, id).Error; err != nil {
		return cookNow{}, err
	}
	var parts []models.Batch
	if err := tx.Where("cook_id = ? AND state <> ?", id, models.BatchCancelled).Order("id").Find(&parts).Error; err != nil {
		return cookNow{}, err
	}
	var r models.Recipe
	if err := tx.Select("id", "needs", "batch").Limit(1).Find(&r, ck.RecipeID).Error; err != nil {
		return cookNow{}, err
	}
	now := cookNow{total: ck.Total, choice: ck.FitChoice, key: ck.FitKey}
	for _, b := range parts {
		if b.EatTaskID == 0 {
			now.packs = append(now.packs, b.Servings)
		}
	}
	slices.Sort(now.packs)
	if f := models.PrepAmountOf(r, parts).Fit(models.LoadKitchen(tx, org), r); f != nil {
		now.vessel = f.Vessel
	}
	err := tx.Model(&models.ShoppingListItem{}).Where("organization_id = ? AND equipment <> ''", org).Order("id").Scan(&now.pots).Error
	return now, err
}

// cookChange — правка готовки id, которая запоминает, какой готовка была и стала.
func cookChange(was, now *cookNow, f func(tx *gorm.DB, org, id uint, actor *uint) error) func(tx *gorm.DB, org, id uint, actor *uint) error {
	return func(tx *gorm.DB, org, id uint, actor *uint) (err error) {
		if *was, err = readCookNow(tx, org, id); err != nil {
			return err
		}
		if err := f(tx, org, id, actor); err != nil {
			return err
		}
		*now, err = readCookNow(tx, org, id)
		return err
	}
}

// amountDir — prep_cook_changed.dir: порций стало more, less или same (столько же, но другие заготовки); "" — количество
// прежнее (повтор или поменяли только место).
func amountDir(was, now cookNow) string {
	switch cmp.Compare(now.total, was.total) {
	case 1:
		return "more"
	case -1:
		return "less"
	}
	if slices.Equal(was.packs, now.packs) {
		return ""
	}
	return "same"
}

// fitProps — метки prep_fit_choice; nil — выбор ничего не поменял (повтор, «уже в покупках»).
func fitProps(choice string, was, now cookNow) map[string]any {
	changed := false
	switch choice {
	case kitchen.ChoiceReduce:
		changed = amountDir(was, now) != ""
	case kitchen.ChoiceBuyPot:
		changed = !slices.Equal(was.pots, now.pots)
	default:
		changed = was.choice != now.choice || was.key != now.key
	}
	name := map[string]string{kitchen.ChoiceReduce: "less", kitchen.ChoiceTwoPots: "two_pots", kitchen.ChoiceBuyPot: "buy", kitchen.ChoiceKeep: "keep"}[choice]
	if !changed || name == "" {
		return nil
	}
	props := map[string]any{"choice": name}
	if w := fitWare(was.vessel); w != "" {
		props["ware"] = w
	}
	return props
}

// fitWare — prep_fit_choice.ware: чем меряли партию.
func fitWare(vessel string) string {
	switch vessel {
	case kitchen.Pot, kitchen.Pan, kitchen.Tray:
		return vessel
	case kitchen.DeepDish, kitchen.RoundDish, kitchen.LoafDish, kitchen.MuffinPan:
		return "form"
	}
	return ""
}

// Куда руками поставили блюдо, для которого на кухне нет вещи (missing_ware_placed.where).
const (
	placedMeal = "meal"
	placedWeek = "week"
	placedPrep = "prep"
)

// warePlaced — событие missing_ware_placed, одно на действие: хоть для одного из поставленных рецептов нет посуды. meal —
// задача еды (0 — неделя и готовка впрок): там верим строке «На кухне нет» у самого блюда — у готового из запаса и у
// прошедшей еды её нет.
func warePlaced(c *gin.Context, db *gorm.DB, org uint, where string, meal uint, recipes ...uint) {
	if len(recipes) == 0 {
		return
	}
	var rs []models.Recipe
	if db.Select("id", "needs").Where("organization_id = ? AND id IN ? AND needs IS NOT NULL", org, recipes).Find(&rs).Error != nil {
		return
	}
	k := models.LoadKitchen(db, org)
	rs = slices.DeleteFunc(rs, func(r models.Recipe) bool { return k.Cookable(r.Needs) })
	if len(rs) == 0 || meal != 0 && !shownMissing(db, meal, rs) {
		return
	}
	homeEvent(c, db, org, "missing_ware_placed", map[string]any{"where": where})
}

// shownMissing — у блюда еды meal видно «На кухне нет». Блюдо ещё без места в задаче (старая правка списком) — верим рецепту.
func shownMissing(db *gorm.DB, meal uint, rs []models.Recipe) bool {
	var t models.ScheduleTask
	if db.Preload("Recipes").Preload("Recipe").First(&t, meal).Error != nil || t.Completed {
		return false
	}
	list := []models.ScheduleTask{t}
	models.FillMealInfo(db, list)
	return slices.ContainsFunc(rs, func(r models.Recipe) bool {
		i := slices.IndexFunc(list[0].Dishes, func(d models.TaskDishView) bool { return d.RecipeID != nil && *d.RecipeID == r.ID })
		return i < 0 || len(list[0].Dishes[i].Missing) > 0
	})
}

// baseMealDone — событие base_meal_done: отметили еду, собранную из заготовок основы; packs — сколько их ушло. Звать
// после сверки партий (она переводит отложенные за едой заготовки в done) и до записи отметки в task_marks: сняли отметку
// и поставили снова — еда та же, второго события нет.
func baseMealDone(c *gin.Context, db *gorm.DB, task *models.ScheduleTask, actor uint) {
	var packs, marks int64
	if db.Model(&models.Batch{}).Where("organization_id = ? AND base_task_id = ? AND state = ?", task.OrganizationID, task.ID, models.BatchDone).
		Count(&packs).Error != nil || packs == 0 {
		return
	}
	if db.Model(&models.TaskMark{}).Where("organization_id = ? AND task_id = ? AND done", task.OrganizationID, task.ID).
		Count(&marks).Error != nil || marks > 0 {
		return
	}
	trackEvent(db, eventWho{c: c, user: actor, home: task.OrganizationID, day: true}, "base_meal_done", map[string]any{"packs": packs})
}
