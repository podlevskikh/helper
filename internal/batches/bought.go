package batches

import (
	"encoding/json"
	"errors"
	"sort"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
)

// «Не сделано» → «Подобрать другое», а продукты блюда уже куплены (NEW-08, плашка A3 макета): админ видит «Сливки и
// тыква для супа уже куплены» / «Приготовьте суп до сб, 19.12, иначе продукты пропадут» и кнопки «Сварить в сб» и
// «Понятно». Купленное берём из покупок: блюдо, собранное в список (shopping_menu_dishes) в день готовки или в дни
// ждавших её еды, → его продукты (shopping_needs) → пункты, отмеченные купленными. Считаем только скоропорт: срок
// записи «дома» (её могли поправить), иначе срок по отделу и продукту от дня покупки (menu.ShelfDays). «До» —
// самый ранний такой срок: позже часть продуктов уже пропадёт.

// NoteBought — код строки админу «уже куплены» (ReadyNote.Code).
const NoteBought = "ready_bought"

// BoughtMax — сколько продуктов называем в плашке.
const BoughtMax = 3

// BoughtView — что уже куплено под блюдо и до какого дня его приготовить.
type BoughtView struct {
	Recipe   string       `json:"recipe"`
	RecipeID uint         `json:"recipe_id"`
	Products []string     `json:"products"`       // как в списке покупок, самые скоропортящиеся первыми, до BoughtMax
	Until    string       `json:"until"`          // YYYY-MM-DD включительно
	Redo     *NotDoneMeal `json:"redo,omitempty"` // «Сварить в …»: ближайшая подходящая еда до Until; нет — только «Понятно»
}

type boughtItem struct {
	ID          uint
	Item        string
	Category    string
	PurchasedAt *time.Time
	UseBy       *time.Time
	Closed      bool
	PantryRow   bool
}

// boughtKey — еда, под которую собирали блюдо: день и название еды (как shopping_menu_dishes.meal); meal пусто — любая
// еда этого дня (задачу готовки уже не найти).
type boughtKey struct{ date, meal string }

// boughtFor — скоропорт, купленный под блюдо готовки c в едах keys; nil — ничего такого нет (или всё уже пропало).
// То же блюдо в другой, не отменённой еде того же дня — её покупки не наши.
func boughtFor(tx *gorm.DB, c *models.Cook, keys []boughtKey) (*BoughtView, error) {
	if c.RecipeID == 0 || len(keys) == 0 {
		return nil, nil
	}
	org := c.OrganizationID
	var pairs [][]any
	var days []string
	for _, k := range keys {
		if k.meal == "" {
			days = append(days, k.date)
		} else {
			pairs = append(pairs, []any{k.date, k.meal})
		}
	}
	q := tx.Model(&models.ShoppingMenuDish{}).Where("organization_id = ? AND recipe_id = ?", org, c.RecipeID)
	switch {
	case len(pairs) > 0 && len(days) > 0:
		q = q.Where("((date, meal) IN ? OR date IN ?)", pairs, days)
	case len(pairs) > 0:
		q = q.Where("(date, meal) IN ?", pairs)
	default:
		q = q.Where("date IN ?", days)
	}
	var dishIDs []uint
	if err := q.Pluck("id", &dishIDs).Error; err != nil || len(dishIDs) == 0 {
		return nil, err
	}
	var rows []boughtItem
	if err := tx.Table("shopping_needs n").
		Select(`DISTINCT i.id, i.item, i.category, i.purchased_at, p.use_by, p.closed_at IS NOT NULL AS closed, p.id IS NOT NULL AS pantry_row`).
		Joins("JOIN shopping_list_items i ON i.id = n.item_id").
		Joins("LEFT JOIN pantry_items p ON p.shopping_item_id = i.id").
		Where("n.organization_id = ? AND n.dish_id IN ? AND n.pantry = false AND i.organization_id = ? AND i.purchased = true AND i.purchased_at IS NOT NULL",
			org, dishIDs, org).
		Order("i.id").Scan(&rows).Error; err != nil {
		return nil, err
	}
	loc := clock.OrgLocation(tx, org)
	today := clock.OrgToday(tx, org)
	type fresh struct {
		name  string
		until time.Time
	}
	list := []fresh{}
	for _, r := range rows {
		if r.Closed { // продукт уже израсходовали: пропадать нечему
			continue
		}
		var until time.Time
		switch {
		case r.PantryRow && r.UseBy != nil:
			until = clock.Day(*r.UseBy)
		case r.PantryRow: // запись «дома» без срока: человек сказал, что не портится
			continue
		default:
			days := menu.ShelfDays(r.Item, r.Category)
			if days == 0 {
				continue
			}
			p := r.PurchasedAt.In(loc)
			until = clock.Day(time.Date(p.Year(), p.Month(), p.Day(), 0, 0, 0, 0, time.UTC)).AddDate(0, 0, days)
		}
		if until.Before(today) {
			continue
		}
		list = append(list, fresh{r.Item, until})
	}
	if len(list) == 0 {
		return nil, nil
	}
	sort.SliceStable(list, func(a, b int) bool { return list[a].until.Before(list[b].until) })
	v := &BoughtView{Recipe: c.RecipeName, RecipeID: c.RecipeID, Products: []string{}, Until: list[0].until.Format(dateFormat)}
	seen := map[string]bool{}
	for _, f := range list {
		if seen[f.name] || len(v.Products) >= BoughtMax {
			continue
		}
		seen[f.name] = true
		v.Products = append(v.Products, f.name)
	}
	fits, err := boughtFits(tx, c, list[0].until, 1)
	if err != nil {
		return nil, err
	}
	if len(fits) > 0 {
		f := fits[0]
		v.Redo = &NotDoneMeal{TaskID: f.TaskID, Date: f.Date, Time: f.Time, Meal: f.Meal, Replaces: f.Replaces}
		if t, err := loadMeal(tx, org, f.TaskID); err == nil && t != nil {
			if s, err := packSlot(tx, t, c.RecipeID, 0); err == nil {
				v.Redo.Servings = slotServings(t, s)
			}
		}
	}
	return v, nil
}

// boughtFits — еды, куда можно поставить блюдо готовки c до until (П-2: тот же тип и аудитория, будущее, не
// закреплено); еды, где это блюдо уже стоит, не предлагаем.
func boughtFits(tx *gorm.DB, c *models.Cook, until time.Time, max int) ([]Fit, error) {
	rec, err := recipeOf(tx, c)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	kid := false
	if !c.Prep {
		t, err := loadMeal(tx, c.OrganizationID, c.TaskID)
		if err != nil {
			return nil, err
		}
		if t != nil {
			if kid, err = forKid(tx, t); err != nil {
				return nil, err
			}
		}
	}
	return fitMeals(tx, c.OrganizationID, fitQuery{rec: rec, kid: kid, last: until, max: max, noSame: true})
}

// boughtNote — строка «уже куплены» готовки id и её параметры; ErrNotMarked — строки нет.
func boughtNote(tx *gorm.DB, org, id uint) (*models.ReadyNote, *BoughtView, error) {
	var n models.ReadyNote
	err := tx.Where("organization_id = ? AND cook_id = ? AND code = ?", org, id, NoteBought).Order("id DESC").First(&n).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, ErrNotMarked
	}
	if err != nil {
		return nil, nil, err
	}
	var v BoughtView
	if err := json.Unmarshal([]byte(n.Params), &v); err != nil {
		return nil, nil, err
	}
	return &n, &v, nil
}

// HasBought — у готовки id есть плашка «уже куплены» (ответ на неё идёт через тот же выбор, что «Не сделано»).
func HasBought(db *gorm.DB, org, id uint) bool {
	var n int64
	db.Model(&models.ReadyNote{}).Where("organization_id = ? AND cook_id = ? AND code = ?", org, id, NoteBought).Count(&n)
	return n > 0
}

// BoughtOK — «Понятно»: плашка уходит. ErrNotMarked — её нет.
func BoughtOK(tx *gorm.DB, org, id uint) error {
	if !link(org) {
		return ErrLinkOff
	}
	if _, _, err := boughtNote(tx, org, id); err != nil {
		return err
	}
	return tx.Where("organization_id = ? AND cook_id = ? AND code = ?", org, id, NoteBought).Delete(&models.ReadyNote{}).Error
}

// BoughtPlan — «Сварить в …»: блюдо Recipe встаёт в еду Task вместо блюда From (0 — добавится).
type BoughtPlan struct {
	Task   *models.ScheduleTask
	From   uint
	Recipe models.Recipe
	View   *NotDoneView
}

// BoughtRedo — куда ставим блюдо по «Сварить в …» плашки готовки id: еда taskID (0 — из плашки, а если она уже не
// подходит — ближайшая подходящая до «до»). Еда не подходит — ErrBadChoice; подходящих нет — ErrNoDepends.
// Саму замену делает вызывающий (как «Заменить блюдо»: замена дня, покупки, партии), потом BoughtOK.
func BoughtRedo(tx *gorm.DB, org, id, taskID uint) (*BoughtPlan, error) {
	if !link(org) {
		return nil, ErrLinkOff
	}
	_, v, err := boughtNote(tx, org, id)
	if err != nil {
		return nil, err
	}
	c, rec, err := boughtCook(tx, org, id)
	if err != nil {
		return nil, err
	}
	if c == nil || rec.ID == 0 { // рецепт удалили: варить нечего (плашку убирает DropGoneBought)
		return nil, ErrNoDepends
	}
	until, err := time.Parse(dateFormat, v.Until)
	if err != nil {
		return nil, err
	}
	fits, err := boughtFits(tx, c, until, 50)
	if err != nil {
		return nil, err
	}
	if len(fits) == 0 {
		return nil, ErrNoDepends
	}
	pick := -1
	for i, f := range fits {
		if taskID != 0 && f.TaskID == taskID || taskID == 0 && v.Redo != nil && f.TaskID == v.Redo.TaskID {
			pick = i
			break
		}
	}
	switch {
	case pick < 0 && taskID != 0:
		return nil, ErrBadChoice
	case pick < 0:
		pick = 0
	}
	f := fits[pick]
	t, err := loadMeal(tx, org, f.TaskID)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, ErrBadChoice
	}
	s, err := packSlot(tx, t, rec.ID, 0)
	if err != nil {
		return nil, ErrBadChoice
	}
	meal := NotDoneMeal{TaskID: f.TaskID, Date: f.Date, Time: f.Time, Meal: f.Meal, Servings: slotServings(t, s), Replaces: f.Replaces}
	return &BoughtPlan{Task: t, From: s.recipe, Recipe: rec,
		View: &NotDoneView{CookID: c.ID, Recipe: c.RecipeName, Meals: []NotDoneMeal{}, Redo: &meal}}, nil
}

// boughtCook — отменённая готовка id с плашкой «уже куплены» и её рецепт; nil или rec.ID == 0 — готовку или рецепт
// удалили.
func boughtCook(tx *gorm.DB, org, id uint) (*models.Cook, models.Recipe, error) {
	var c models.Cook // готовка уже отменена («Подобрать другое»)
	if err := tx.Where("organization_id = ? AND task_id <> 0", org).Limit(1).Find(&c, id).Error; err != nil || c.ID == 0 {
		return nil, models.Recipe{}, err
	}
	rec, err := recipeOf(tx, &c)
	return &c, rec, err
}

// DropGoneBought — «Сварить в …» ответили no_dependents, потому что готовку или рецепт удалили: плашка «уже куплены»
// уходит (варить нечего). Отдельно от отменённой транзакции ответа. Рецепт на месте — ничего.
func DropGoneBought(db *gorm.DB, org, id uint) error {
	c, rec, err := boughtCook(db, org, id)
	if err != nil || c != nil && rec.ID != 0 {
		return err
	}
	return db.Where("organization_id = ? AND cook_id = ? AND code = ?", org, id, NoteBought).Delete(&models.ReadyNote{}).Error
}
