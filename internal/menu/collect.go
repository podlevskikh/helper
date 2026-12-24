package menu

import (
	"encoding/json"
	"slices"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/quantity"
)

// Source — для какого блюда нужен продукт: задача-приём пищи, рецепт, день, порции.
// Removed — блюдо убрали из меню после того, как список собрали (продукт остаётся, «можно убрать»).
type Source struct {
	TaskID     uint          `json:"task_id"`
	RecipeID   uint          `json:"recipe_id"`
	Recipe     string        `json:"recipe"`
	Date       string        `json:"date"` // YYYY-MM-DD
	Meal       string        `json:"meal"` // «Обед»
	Servings   models.Halves `json:"servings"`
	PerPortion string        `json:"per_portion,omitempty"` // «100 г»
	Removed    bool          `json:"removed,omitempty"`
}

// DayMeal — приём пищи в меню дня.
type DayMeal struct {
	TaskID   uint          `json:"task_id"`
	Time     string        `json:"time"`
	Meal     string        `json:"meal"`
	Servings models.Halves `json:"servings"`
	Passed   bool          `json:"passed"` // сегодня и уже прошёл (или отмечен сделанным) — не покупаем
	// День заготовки (задача 07): блюда — его готовки, порции — сколько всего (пакеты и части в еды; там — готовое).
	Prep    bool        `json:"prep,omitempty"`
	Recipes []DayRecipe `json:"recipes"`
	recipes []models.Recipe
	// Свои порции блюд (суп ×1 при остальных ×2): recipe_id → порции. Нет — порции приёма пищи.
	perRecipe map[uint]models.Halves
	// На два раза: что здесь готовое и на сколько порций больше готовить для другого дня.
	ready map[uint]bool
	extra map[uint]models.Halves
	base  map[uint]bool // для какого блюда отложена основа
}

// servingsOf — сколько порций готовить этого блюда: готовое не готовим, на два раза — вместе со второй частью.
func (m DayMeal) servingsOf(recipeID uint) models.Halves {
	if m.ready[recipeID] {
		return 0
	}
	n := m.Servings
	if v, ok := m.perRecipe[recipeID]; ok && v > 0 {
		n = v
	}
	return n + m.extra[recipeID]
}

// batchInfo — партии «на два раза»: что в задаче только разогреть и на сколько порций больше
// готовить, потому что вторая часть нужна в другой день.
func batchInfo(db *gorm.DB, taskIDs []uint) (ready map[uint]map[uint]bool, extra map[uint]map[uint]models.Halves) {
	ready, extra = map[uint]map[uint]bool{}, map[uint]map[uint]models.Halves{}
	for id, views := range models.BatchViews(db, taskIDs) {
		for _, v := range views {
			if v.Role == models.BatchEat {
				if ready[id] == nil {
					ready[id] = map[uint]bool{}
				}
				ready[id][v.RecipeID] = true
				continue
			}
			if extra[id] == nil {
				extra[id] = map[uint]models.Halves{}
			}
			extra[id][v.RecipeID] += v.EatServings
		}
	}
	return ready, extra
}

type DayRecipe struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

type Day struct {
	Date  string    `json:"date"`
	Meals []DayMeal `json:"meals"`
}

// Need — продукт блюда на одну порцию.
type Need struct {
	Name   string
	Amount float64 // 0 — без количества
	Unit   string
	Raw    string // как в рецепте: «100 г»
	Pantry bool   // по словам «обычно есть дома»
}

// Dish — блюдо приёма пищи и сколько порций готовить (0 — готовое, только разогреть).
type Dish struct {
	Recipe   models.Recipe
	Servings models.Halves
	// Base — блюдо собирают из отложенной основы: продукты, которые она заменяет, не нужны.
	Base bool
}

// Needs — продукты блюда на порцию, без тех, что заменяет отложенная основа.
func (d Dish) Needs() []Need {
	all := DishNeeds(d.Recipe)
	if !d.Base {
		return all
	}
	skip := ReplacedKeys(d.Recipe)
	return slices.DeleteFunc(all, func(n Need) bool { return skip[Key(n.Name)] })
}

func init() { models.ReplacedNames = ReplacedNames }

// ReplacedNames — продукты из состава блюда r, которые заменяет его основа, — названиями как в составе. Имя из связи,
// которого в составе больше нет, пропускаем.
func ReplacedNames(r models.Recipe) []string {
	out := []string{}
	if r.MadeFrom == nil {
		return out
	}
	want := map[string]bool{}
	for _, n := range r.MadeFrom.Replaces {
		want[Key(n)] = true
	}
	for _, ing := range Parse(r.Ingredients) {
		if k := Key(ing.Name); k != "" && want[k] && !slices.Contains(out, ing.Name) {
			out = append(out, ing.Name)
		}
	}
	return out
}

// ReplacedKeys — ключи этих продуктов: и как в составе, и как в покупках.
func ReplacedKeys(r models.Recipe) map[string]bool {
	out := map[string]bool{}
	for _, n := range ReplacedNames(r) {
		out[Key(n)], out[Key(ShopName(n).Shop)] = true, true
	}
	return out
}

// Dishes — блюда приёма пищи.
func (m DayMeal) Dishes() []Dish {
	out := make([]Dish, 0, len(m.recipes))
	for _, r := range m.recipes {
		n := m.servingsOf(r.ID)
		out = append(out, Dish{Recipe: r, Servings: n, Base: n > 0 && m.base[r.ID] && r.MadeFrom != nil})
	}
	return out
}

// TaskDishes — блюда одной задачи-еды и сколько порций каждого в ней готовят: готовое (вторая часть, пакет) — 0,
// на два раза — вместе с другими частями. Нужен Preload("Recipes") и Preload("Recipe").
func TaskDishes(db *gorm.DB, t models.ScheduleTask) []Dish {
	ready, extra := batchInfo(db, []uint{t.ID})
	m := DayMeal{Servings: Servings(t), recipes: TaskRecipes(t), perRecipe: models.DishServings(db, []uint{t.ID})[t.ID],
		ready: ready[t.ID], extra: extra[t.ID], base: models.BaseDishes(db, []uint{t.ID})[t.ID]}
	return m.Dishes()
}

// MealLabel: «Обед - all» → «Обед».
func MealLabel(title string) string { return models.MealTitle(title) }

// TaskRecipes — блюда приёма пищи. Планировщик пишет блюдо в старое поле recipe_id, а связь
// meal_recipes остаётся пустой; тогда блюдо — это Recipe (нужен Preload("Recipe")).
func TaskRecipes(t models.ScheduleTask) []models.Recipe {
	if len(t.Recipes) > 0 {
		return t.Recipes
	}
	if t.Recipe != nil {
		return []models.Recipe{*t.Recipe}
	}
	return nil
}

// recipeBase — на сколько порций записан рецепт (0 — на 1).
func recipeBase(r models.Recipe) int {
	if r.Servings > 0 {
		return r.Servings
	}
	return 1
}

// Servings — сколько порций готовить в задаче, в половинках.
func Servings(t models.ScheduleTask) models.Halves {
	if t.Servings > 0 {
		return t.Servings
	}
	return models.DefaultMealServings
}

// Menu — приёмы пищи с блюдами за дни [from, to] (канонические дни clock.Day: полночь UTC;
// from — сегодня дома).
// now — текущее время дома: сегодняшние прошедшие приёмы помечаются Passed.
func Menu(db *gorm.DB, orgID uint, from, to time.Time, now time.Time) ([]Day, error) {
	var tasks []models.ScheduleTask
	if err := db.Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND schedule_tasks.task_type IN ? AND ds.date >= ? AND ds.date <= ?",
			orgID, []string{"meal", models.TaskPrep}, from, to).
		Preload("Recipes").Preload("Recipe").Order("schedule_tasks.time ASC, schedule_tasks.id ASC").
		Find(&tasks).Error; err != nil {
		return nil, err
	}
	dateOf := map[uint]string{}
	if len(tasks) > 0 {
		ids := []uint{}
		for _, t := range tasks {
			ids = append(ids, t.ScheduleID)
		}
		var scheds []models.DailySchedule
		db.Where("id IN ?", ids).Find(&scheds)
		for _, s := range scheds {
			dateOf[s.ID] = s.Date.UTC().Format("2006-01-02")
		}
	}
	taskIDs := make([]uint, 0, len(tasks))
	for _, t := range tasks {
		taskIDs = append(taskIDs, t.ID)
	}
	prepRecipes, err := prepCooks(db, tasks)
	if err != nil {
		return nil, err
	}
	overrides := models.DishServings(db, taskIDs)
	ready, extra := batchInfo(db, taskIDs)
	bases := models.BaseDishes(db, taskIDs)
	today := now.Format("2006-01-02")
	hm := now.Format("15:04")
	byDate := map[string][]DayMeal{}
	for _, t := range tasks {
		d := dateOf[t.ScheduleID]
		if d == "" {
			continue
		}
		recipes := TaskRecipes(t)
		m := DayMeal{TaskID: t.ID, Time: t.Time, Meal: MealLabel(t.Title), Servings: Servings(t), recipes: recipes,
			Recipes: []DayRecipe{}, perRecipe: overrides[t.ID], ready: ready[t.ID], extra: extra[t.ID], base: bases[t.ID]}
		if t.TaskType == models.TaskPrep {
			if len(prepRecipes[t.ID]) == 0 {
				continue // готовок нет — покупать нечего
			}
			// Своей еды нет: только части готовок (extra), без порций по умолчанию.
			m.Prep, m.Servings, m.recipes, m.perRecipe, m.ready = true, 0, prepRecipes[t.ID], nil, nil
			recipes = m.recipes
		}
		m.Passed = t.Completed || (d == today && t.Time != "" && t.Time < hm)
		for _, r := range recipes {
			m.Recipes = append(m.Recipes, DayRecipe{ID: r.ID, Name: r.Name})
		}
		byDate[d] = append(byDate[d], m)
	}
	days := []Day{}
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		key := d.Format("2006-01-02")
		meals := byDate[key]
		if meals == nil {
			meals = []DayMeal{}
		}
		days = append(days, Day{Date: key, Meals: meals})
	}
	return days, nil
}

// prepCooks — рецепты готовок дней заготовки (кроме отменённых): задача → рецепты по порядку готовок. Рецепт удалили —
// покупать по нему нечего.
func prepCooks(db *gorm.DB, tasks []models.ScheduleTask) (map[uint][]models.Recipe, error) {
	out := map[uint][]models.Recipe{}
	ids := []uint{}
	for _, t := range tasks {
		if t.TaskType == models.TaskPrep {
			ids = append(ids, t.ID)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	var cooks []models.Cook
	if err := db.Where("task_id IN ? AND prep = ? AND state <> ?", ids, true, models.CookCancelled).Order("id").Find(&cooks).Error; err != nil {
		return nil, err
	}
	rids := []uint{}
	for _, c := range cooks {
		rids = append(rids, c.RecipeID)
	}
	var recipes []models.Recipe
	if len(rids) > 0 {
		if err := db.Where("id IN ?", rids).Find(&recipes).Error; err != nil {
			return nil, err
		}
	}
	by := map[uint]models.Recipe{}
	for _, r := range recipes {
		by[r.ID] = r
	}
	for _, c := range cooks {
		if r, ok := by[c.RecipeID]; ok {
			out[c.TaskID] = append(out[c.TaskID], r)
		}
	}
	return out, nil
}

// DishNeeds — продукты рецепта на одну порцию (воду не покупаем). Рецепт записан на r.Servings порций — делим.
// Название — чистое, для покупок (ShopName): «scallions, thinly sliced» → «Scallions».
// Повторы одного продукта в одной единице складываются; «1 л + 2 уп.» — две строки.
func DishNeeds(r models.Recipe) []Need {
	out := []Need{}
	at := map[string]int{}
	base := float64(recipeBase(r))
	for _, ing := range Parse(r.Ingredients) {
		if Key(ing.Name) == "" || Skip(ing.Name) {
			continue
		}
		parts := Parts(ing.Raw)
		if len(parts) == 0 {
			parts = []quantity.Part{{}}
		}
		for _, p := range parts {
			k := Key(ing.Name) + "|" + p.Unit
			if i, ok := at[k]; ok {
				out[i].Amount += p.Amount / base
				continue
			}
			at[k] = len(out)
			sn := ShopName(ing.Name)
			out = append(out, Need{Name: sn.Shop, Amount: p.Amount / base, Unit: p.Unit, Raw: ing.Raw, Pantry: Pantry(ing.Name)})
		}
	}
	return out
}

// Примерный вес зубчика чеснока и пучка зелени — чтобы граммы складывались с зубчиками и пучками.
const (
	cloveGrams = 5
	bunchGrams = 30
)

// Total — сколько купить: одинаковые единицы сложены и округлены вверх до удобного. Один продукт в штуках и в граммах
// (картофель «1 шт» в борще и «200 г» в курице) — граммы переводим в штуки.
func Total(name string, amounts []quantity.Part) []quantity.Part {
	sum := map[string]float64{}
	order := []string{}
	for _, p := range amounts {
		if p.Amount <= 0 {
			continue
		}
		if _, ok := sum[p.Unit]; !ok {
			order = append(order, p.Unit)
		}
		sum[p.Unit] += p.Amount
	}
	if w := PieceGrams(name); w > 0 && sum[quantity.G] > 0 && sum[quantity.Pcs] > 0 {
		sum[quantity.Pcs] += sum[quantity.G] / w
		delete(sum, quantity.G)
	}
	// Чеснок «2 зубч.» и «30 г», зелень «1 пучок» и «10 г» — в зубчиках и пучках.
	for _, u := range []struct {
		unit  string
		grams float64
	}{{"зубч.", cloveGrams}, {"пучок", bunchGrams}} {
		if sum[u.unit] > 0 && sum[quantity.G] > 0 {
			sum[u.unit] += sum[quantity.G] / u.grams
			delete(sum, quantity.G)
		}
	}
	// Молоко «50 г» и «550 мл»: у жидкостей грамм ≈ миллилитр — одна строка в той единице, которой больше.
	if g, ml := sum[quantity.G], sum[quantity.Ml]; g > 0 && ml > 0 {
		if ml >= g {
			sum[quantity.Ml] += g
			delete(sum, quantity.G)
		} else {
			sum[quantity.G] += ml
			delete(sum, quantity.Ml)
		}
	}
	out := []quantity.Part{}
	for _, u := range order {
		if v, ok := sum[u]; ok {
			out = append(out, quantity.Large(quantity.Part{Amount: Round(v, u), Unit: u}))
		}
	}
	return out
}

// EncodeSources и DecodeSources — поле shopping_list_items.sources.
func EncodeSources(s []Source) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func DecodeSources(s string) []Source {
	var out []Source
	if s != "" {
		_ = json.Unmarshal([]byte(s), &out)
	}
	return out
}
