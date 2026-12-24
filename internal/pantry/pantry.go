// Package pantry — продукты «Дома» (PRD автоплана 6.8, F-P1, F-P2, F-P4, F-P6, F-P7): купленное по списку
// становится записью со сроком по отделу, отметка готовки списывает продукты рецепта, замена блюда с купленными
// продуктами подсказывает дни в пределах срока. Всё приблизительно: это подсказка, а не складской учёт.
// Список покупок отсюда ничего не добавляет (SHOP-48). Сопоставление с рецептами — по menu.Key названия продукта.
//
// Не путать с «Обычно есть дома» (menu.Pantry, shopping.TakeFromPantry): там базовые продукты без количества.
package pantry

import (
	"errors"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/quantity"
)

const (
	dateFormat = "2006-01-02"
	// closeShare — остаток меньше этой доли записи закрывает её (F-P2).
	closeShare = 0.1
	// soonDays — «Использовать на этой неделе» без срока: подбор замен смотрит неделю вперёд.
	soonDays = 6
	// MaxProduct — длина названия продукта.
	MaxProduct = 120
)

var (
	ErrNotFound    = errors.New("not_found")
	ErrBadProduct  = errors.New("bad_product")
	ErrBadQuantity = errors.New("bad_quantity")
	ErrBadDate     = errors.New("bad_date")
)

// View — запись «дома» для приложения и MCP.
type View struct {
	ID       uint     `json:"id"`
	Product  string   `json:"product"`
	Amount   *float64 `json:"amount"`
	Unit     string   `json:"unit,omitempty"`
	Quantity string   `json:"quantity,omitempty"` // «370 г»; пусто — количество неизвестно
	BoughtOn string   `json:"bought_on,omitempty"`
	UseBy    string   `json:"use_by,omitempty"`
	Source   string   `json:"source"`
	UseSoon  bool     `json:"use_soon"`
	Expired  bool     `json:"expired,omitempty"` // «использовать до» прошло: в подбор не идёт, можно закрыть
	Lang     string   `json:"lang,omitempty"`    // язык названия (models/lang.go); нет — неизвестен
}

func view(it models.PantryItem, today time.Time) View {
	v := View{ID: it.ID, Product: it.Product, Amount: it.Amount, Unit: it.Unit, Source: it.Source, UseSoon: it.UseSoon,
		Lang: models.LangStr(it.Lang)}
	if it.Amount != nil {
		v.Quantity = menu.Format(*it.Amount, it.Unit)
	}
	if it.BoughtOn != nil {
		v.BoughtOn = it.BoughtOn.Format(dateFormat)
	}
	if it.UseBy != nil {
		v.UseBy = it.UseBy.Format(dateFormat)
		v.Expired = it.UseBy.Before(today)
	}
	return v
}

// Key — ключ продукта для сопоставления с рецептами.
func Key(product string) string { return menu.Key(product) }

// parseQty — «370 г», «1,5 кг», «2 шт», «10» → количество в базовой единице; пусто — неизвестно. Без числа
// («пучок», «много») — ErrBadQuantity: списывать нечего, пусть напишут «1 пучок» или оставят пустым.
func parseQty(q string) (*float64, string, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, "", nil
	}
	if utf8.RuneCountInString(q) > 40 {
		return nil, "", ErrBadQuantity
	}
	// Единицы — как у рецептов (menu.Parts): «Яйца 10» — штуки, ложки — сокращениями; иначе списание не сравнит
	// «10» с «2 шт» и закроет запись целиком.
	for _, b := range menu.Parts(q) {
		if b.Amount > 1e6 {
			return nil, "", ErrBadQuantity
		}
		a := b.Amount
		return &a, b.Unit, nil
	}
	return nil, "", ErrBadQuantity // «много-много»: числа нет, списать нечего
}

func open(db *gorm.DB, org uint) *gorm.DB {
	return db.Where("organization_id = ? AND closed_at IS NULL", org)
}

// List — открытые записи дома: сначала со сроком (ближе — выше), потом без срока.
func List(db *gorm.DB, org uint, today time.Time) ([]View, error) {
	var rows []models.PantryItem
	if err := open(db, org).Order("use_by ASC NULLS LAST, id").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]View, 0, len(rows))
	for _, it := range rows {
		out = append(out, view(it, today))
	}
	return out, nil
}

// Bought — купленный пункт списка.
type Bought struct {
	ItemID   uint
	Name     string // как в списке: «Шампиньоны»
	Key      string // ключ продукта в рецептах (пункт могли переименовать)
	Quantity string
	Category string  // отдел пункта (дом мог поправить)
	Lang     *string // язык названия пункта
}

// FromTrip — F-P1: купленное в походе становится записями «дома». Только скоропортящееся (срок по отделу и
// продукту); базовые продукты остаются в «Обычно есть дома». Повтор того же пункта записи не задваивает.
func FromTrip(tx *gorm.DB, org uint, items []Bought, day time.Time) (int, error) {
	n := 0
	for _, b := range items {
		days := menu.ShelfDays(b.Name, b.Category)
		if days == 0 || b.Key == "" {
			continue
		}
		amount, unit, _ := parseQty(b.Quantity)
		d, until := day, day.AddDate(0, 0, days)
		id := b.ItemID
		it := models.PantryItem{OrganizationID: org, Product: clip(b.Name), Key: clip(b.Key), Amount: amount, Start: amount, Unit: unit,
			BoughtOn: &d, UseBy: &until, Source: models.PantryShopping, ShoppingItemID: &id, Lang: b.Lang}
		res := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "shopping_item_id"}}, DoNothing: true}).Create(&it)
		if res.Error != nil {
			return n, res.Error
		}
		n += int(res.RowsAffected)
	}
	return n, nil
}

func clip(s string) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > MaxProduct {
		s = string([]rune(s)[:MaxProduct])
	}
	return s
}

// Input — запись руками или через MCP (F-P6, F-P7).
type Input struct {
	Product  string
	Quantity string  // «370 г»; пусто — без количества
	UseBy    *string // ГГГГ-ММ-ДД; nil — по отделу и продукту, "" — без срока
	UseSoon  bool
	Lang     *string // язык того, кто пишет (models/lang.go)
}

func parseDate(s string, today time.Time) (*time.Time, error) {
	if s == "" {
		return nil, nil
	}
	d, err := time.Parse(dateFormat, s)
	if err != nil || d.Before(today.AddDate(-1, 0, 0)) || d.After(today.AddDate(1, 0, 0)) {
		return nil, ErrBadDate
	}
	return &d, nil
}

// Add — «Есть дома» руками или «Использовать на этой неделе» без записи о покупке.
func Add(db *gorm.DB, org uint, in Input, today time.Time) (View, error) {
	name := strings.TrimSpace(in.Product)
	if name == "" || utf8.RuneCountInString(name) > MaxProduct || Key(name) == "" {
		return View{}, ErrBadProduct
	}
	amount, unit, err := parseQty(in.Quantity)
	if err != nil {
		return View{}, err
	}
	it := models.PantryItem{OrganizationID: org, Product: name, Key: clip(Key(name)), Amount: amount, Start: amount, Unit: unit,
		Source: models.PantryManual, UseSoon: in.UseSoon, Lang: in.Lang}
	if amount != nil {
		d := today
		it.BoughtOn = &d
	}
	switch {
	case in.UseBy == nil:
		if days := menu.ShelfDays(name, ""); days > 0 {
			d := today.AddDate(0, 0, days)
			it.UseBy = &d
		}
	default:
		if it.UseBy, err = parseDate(*in.UseBy, today); err != nil {
			return View{}, err
		}
	}
	if err := db.Create(&it).Error; err != nil {
		return View{}, err
	}
	return view(it, today), nil
}

// Patch — правка записи: поля nil не меняются.
type Patch struct {
	Quantity *string // "" — количество неизвестно
	UseBy    *string // "" — без срока
	UseSoon  *bool
	Closed   *bool // «Закончилось» / «Выбросили»
}

// Update — правка записи дома.
func Update(db *gorm.DB, org, id uint, p Patch, today time.Time, now time.Time) (View, error) {
	var it models.PantryItem
	if err := db.Where("organization_id = ?", org).First(&it, id).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return View{}, ErrNotFound
	} else if err != nil {
		return View{}, err
	}
	upd := map[string]any{}
	if p.Quantity != nil {
		amount, unit, err := parseQty(*p.Quantity)
		if err != nil {
			return View{}, err
		}
		it.Amount, it.Start, it.Unit = amount, amount, unit
		upd["amount"], upd["start"], upd["unit"] = amount, amount, unit
	}
	if p.UseBy != nil {
		d, err := parseDate(*p.UseBy, today)
		if err != nil {
			return View{}, err
		}
		it.UseBy = d
		upd["use_by"] = d
	}
	if p.UseSoon != nil {
		it.UseSoon = *p.UseSoon
		upd["use_soon"] = it.UseSoon
	}
	if p.Closed != nil {
		if *p.Closed {
			if it.ClosedAt == nil {
				it.ClosedAt = &now
			}
		} else {
			it.ClosedAt = nil
		}
		upd["closed_at"] = it.ClosedAt
	}
	if len(upd) > 0 {
		upd["updated_at"] = now
		if err := db.Model(&models.PantryItem{}).Where("id = ?", it.ID).Updates(upd).Error; err != nil {
			return View{}, err
		}
	}
	return view(it, today), nil
}

// usable — запись идёт в подбор: не просрочена; без срока — только «Использовать на этой неделе».
func usable(it models.PantryItem, today time.Time) bool {
	if it.UseBy != nil {
		return !it.UseBy.Before(today)
	}
	return it.UseSoon
}

// recipeKeys — ключи продуктов рецепта.
func recipeKeys(r models.Recipe) []string {
	var out []string
	for _, n := range menu.DishNeeds(r) {
		if k := menu.Key(n.Name); k != "" && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

// RecipeUse — рецепт тратит продукты «дома».
type RecipeUse struct {
	RecipeID uint     `json:"recipe_id"`
	Products []string `json:"products"`
	UseBy    string   `json:"use_by,omitempty"` // самый ранний срок среди них
}

// RecipesUsing — рецепты «Сейчас готовим», которые тратят продукты «дома» в пределах срока или «Использовать на
// этой неделе» (F-P7: замены подбирают рецепты с ними). Ближе срок — выше. Для которых нет посуды и основы для
// других блюд — не предлагаем.
func RecipesUsing(db *gorm.DB, org uint, today time.Time) ([]RecipeUse, error) {
	var items []models.PantryItem
	if err := open(db, org).Order("use_by ASC NULLS LAST, id").Find(&items).Error; err != nil {
		return nil, err
	}
	items = slices.DeleteFunc(items, func(it models.PantryItem) bool { return !usable(it, today) })
	out := []RecipeUse{}
	if len(items) == 0 {
		return out, nil
	}
	var recipes []models.Recipe
	if err := db.Where("organization_id = ? AND is_active", org).Order("id").Find(&recipes).Error; err != nil {
		return nil, err
	}
	ware := models.LoadKitchen(db, org)
	for _, r := range recipes {
		if !ware.Cookable(r.Needs) || r.IsBase() {
			continue
		}
		keys := recipeKeys(r)
		u := RecipeUse{RecipeID: r.ID, Products: []string{}}
		for _, it := range items {
			if !slices.Contains(keys, it.Key) || slices.Contains(u.Products, it.Product) {
				continue
			}
			u.Products = append(u.Products, it.Product)
			if it.UseBy != nil && u.UseBy == "" {
				u.UseBy = it.UseBy.Format(dateFormat)
			}
		}
		if len(u.Products) > 0 {
			out = append(out, u)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].UseBy, out[j].UseBy
		if (a == "") != (b == "") {
			return b == ""
		}
		return a < b
	})
	return out, nil
}

// Matches — какие из продуктов рецепт использует (фильтр uses в MCP find_recipes): названия как их дал человек.
func Matches(r models.Recipe, products []string) []string {
	keys := recipeKeys(r)
	var out []string
	for _, p := range products {
		if k := Key(p); k != "" && slices.Contains(keys, k) {
			out = append(out, strings.TrimSpace(p))
		}
	}
	return out
}

// ForRecipe — F-P4: продукты «дома», которые купили под рецепт (есть в рецепте, срок не прошёл).
func ForRecipe(db *gorm.DB, org uint, r models.Recipe, today time.Time) ([]View, error) {
	keys := recipeKeys(r)
	out := []View{}
	if len(keys) == 0 {
		return out, nil
	}
	var items []models.PantryItem
	if err := open(db, org).Where("key IN ?", keys).Order("use_by ASC NULLS LAST, id").Find(&items).Error; err != nil {
		return nil, err
	}
	for _, it := range items {
		if usable(it, today) {
			out = append(out, view(it, today))
		}
	}
	return out, nil
}

// Day — еда, куда можно переставить блюдо с купленными продуктами (F-P4): вместо её блюда того же типа.
type Day struct {
	TaskID          uint   `json:"task_id"`
	Date            string `json:"date"`
	Time            string `json:"time"`
	Meal            string `json:"meal"`
	ReplaceRecipeID uint   `json:"replace_recipe_id"`
	ReplaceRecipe   string `json:"replace_recipe"`
}

// SwapDays — еды с сегодня до самого раннего «использовать до» продуктов (без срока — неделя), кроме самой задачи:
// не отмеченные и не прошедшие, где есть блюдо того же типа, что рецепт, и самого рецепта ещё нет.
func SwapDays(db *gorm.DB, org uint, task models.ScheduleTask, r models.Recipe, items []View, now time.Time) ([]Day, error) {
	out := []Day{}
	if len(items) == 0 {
		return out, nil
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	until := today.AddDate(0, 0, soonDays)
	for _, it := range items {
		if it.UseBy == "" {
			continue
		}
		if d, err := time.Parse(dateFormat, it.UseBy); err == nil && d.Before(until) {
			until = d
		}
	}
	var tasks []models.ScheduleTask
	if err := db.Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND schedule_tasks.task_type = ? AND schedule_tasks.id <> ? AND NOT schedule_tasks.completed AND ds.date >= ? AND ds.date <= ?",
			org, "meal", task.ID, today, until).
		Preload("Recipes").Preload("Recipe").
		Order("ds.date, schedule_tasks.time, schedule_tasks.id").Find(&tasks).Error; err != nil {
		return nil, err
	}
	dates := map[uint]time.Time{}
	if len(tasks) > 0 {
		ids := make([]uint, 0, len(tasks))
		for _, t := range tasks {
			ids = append(ids, t.ScheduleID)
		}
		var scheds []models.DailySchedule
		if err := db.Where("id IN ?", ids).Find(&scheds).Error; err != nil {
			return nil, err
		}
		for _, s := range scheds {
			dates[s.ID] = s.Date.UTC()
		}
	}
	hm := now.Format("15:04")
	for _, t := range tasks {
		d := dates[t.ScheduleID]
		if d.Equal(today) && t.Time != "" && t.Time <= hm {
			continue // уже прошла
		}
		dishes := menu.TaskRecipes(t)
		if slices.ContainsFunc(dishes, func(x models.Recipe) bool { return x.ID == r.ID }) {
			continue
		}
		for _, x := range dishes {
			if sameType(x.DishTypeID, r.DishTypeID) {
				out = append(out, Day{TaskID: t.ID, Date: d.Format(dateFormat), Time: t.Time, Meal: models.MealTitle(t.Title),
					ReplaceRecipeID: x.ID, ReplaceRecipe: x.Name})
				break
			}
		}
	}
	return out, nil
}

func sameType(a, b *uint) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// UseTask — F-P2: отметили еду — из «дома» списываются продукты её блюд на количество готовки (готовое и пакеты
// не тратят продуктов). Записи одного продукта — по сроку. Остаток меньше 10 % или несравнимые единицы — запись
// закрывается. Повторная отметка ничего не списывает второй раз.
func UseTask(tx *gorm.DB, org uint, task models.ScheduleTask, now time.Time) error {
	var done int64
	if err := tx.Model(&models.PantryUse{}).Where("organization_id = ? AND task_id = ?", org, task.ID).Count(&done).Error; err != nil || done > 0 {
		return err
	}
	var items []models.PantryItem
	if err := open(tx, org).Clauses(clause.Locking{Strength: "UPDATE"}).Order("use_by ASC NULLS LAST, id").Find(&items).Error; err != nil {
		return err
	}
	if len(items) == 0 {
		return nil
	}
	for _, d := range menu.TaskDishes(tx, task) {
		if d.Servings <= 0 {
			continue
		}
		for _, n := range d.Needs() {
			if err := take(tx, org, task.ID, items, menu.Key(n.Name), n.Unit, n.Amount*d.Servings.Servings(), now); err != nil {
				return err
			}
		}
	}
	return nil
}

func take(tx *gorm.DB, org, taskID uint, items []models.PantryItem, key, unit string, want float64, now time.Time) error {
	for i := range items {
		it := &items[i]
		if it.ClosedAt != nil || it.Key != key {
			continue
		}
		k, ok := ratio(it, unit)
		use := models.PantryUse{OrganizationID: org, TaskID: taskID, ItemID: it.ID}
		if !ok || want <= 0 {
			use.Closed = true // количества нет или не сравнить: продукт ушёл в блюдо
			if it.Amount != nil {
				a := *it.Amount
				use.Amount = &a
				zero := 0.0
				it.Amount = &zero
			}
		} else {
			got := math.Min(*it.Amount, want*k)
			left := *it.Amount - got
			use.Amount = &got
			it.Amount = &left
			want -= got / k
			use.Closed = it.Start == nil || left < closeShare**it.Start-1e-9
		}
		if use.Closed {
			it.ClosedAt = &now
		}
		if err := tx.Create(&use).Error; err != nil {
			return err
		}
		if err := tx.Model(&models.PantryItem{}).Where("id = ?", it.ID).
			Updates(map[string]any{"amount": it.Amount, "closed_at": it.ClosedAt, "updated_at": now}).Error; err != nil {
			return err
		}
		if want <= 1e-9 || !ok {
			return nil
		}
	}
	return nil
}

// ratio — сколько единиц записи в одной единице рецепта; false — не сравнить.
func ratio(it *models.PantryItem, unit string) (float64, bool) {
	if it.Amount == nil {
		return 0, false
	}
	if it.Unit == unit {
		return 1, true
	}
	if w := menu.PieceGrams(it.Product); w > 0 {
		switch {
		case it.Unit == quantity.Pcs && unit == quantity.G:
			return 1 / w, true
		case it.Unit == quantity.G && unit == quantity.Pcs:
			return w, true
		}
	}
	return 0, false
}

// UndoTask — сняли отметку еды: списанное возвращается, закрытые ею записи открываются.
func UndoTask(tx *gorm.DB, org, taskID uint, now time.Time) error {
	var uses []models.PantryUse
	if err := tx.Where("organization_id = ? AND task_id = ?", org, taskID).Order("id").Find(&uses).Error; err != nil {
		return err
	}
	for _, u := range uses {
		var it models.PantryItem
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("organization_id = ?", org).First(&it, u.ItemID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				continue
			}
			return err
		}
		upd := map[string]any{"updated_at": now}
		if u.Amount != nil && it.Amount != nil {
			upd["amount"] = *it.Amount + *u.Amount
		}
		if u.Closed {
			upd["closed_at"] = nil
		}
		if err := tx.Model(&models.PantryItem{}).Where("id = ?", it.ID).Updates(upd).Error; err != nil {
			return err
		}
	}
	return tx.Where("organization_id = ? AND task_id = ?", org, taskID).Delete(&models.PantryUse{}).Error
}
