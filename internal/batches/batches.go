// Package batches — «на два раза»: блюдо готовят один раз, части откладывают на другие еды.
// Правила — helper/docs/work/meal-prep/step-1-twice.md и PRD автоплана (H1, H3, H4, H7; задача 04).
//
// Партия — это готовка (models.Cook: где и когда готовят, отметка «приготовили») и её части (models.Batch: для какой
// еды отложено). Готовка кормит до трёх еды, включая свою (models.MaxCookParts): часть «сразу» — в тот же день раньше
// или позже, «холодильник» — назавтра, «морозилка» — дальше. Детской еде — только «сразу» и до соли. Отменили или
// заменили что-то без нас (удалили задачу, поменяли «Распорядок», отметили готовку) — Sync приводит партии к задачам,
// как покупки к меню.
package batches

import (
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipelog"
	"podlevskikh/awesomeProject/internal/routines"
	"podlevskikh/awesomeProject/internal/shopping"
)

// Days — вторую часть можно поставить в ближайшие дни, которые уже собраны (вместе с сегодняшним).
const Days = routines.Days

// PlanDay — день в неделе утверждённого плана с автопланом (internal/plans): части плана встают и в день дальше Days —
// его завели заранее, перелистав неделю (QA релиза 20, S1). nil — нет.
var PlanDay func(db *gorm.DB, org uint, day time.Time) bool

const dateFormat = "2006-01-02"

// Ошибки выбора — машинные коды ответа.
var (
	ErrNotInMeal = errors.New("not_in_meal") // блюда нет в этой еде
	ErrReady     = errors.New("is_ready")    // блюдо здесь готовое
	ErrCompleted = errors.New("completed")   // еду уже отметили
	ErrPast      = errors.New("past_date")   // день прошёл
	ErrBadDay    = errors.New("bad_day")     // в эту еду поставить нельзя
	ErrAnswered  = errors.New("answered")    // уже ответили или готовку отметили
	ErrNotYet    = errors.New("not_yet")     // второй день не настал: помощнику отвечать рано
	ErrTooMany   = errors.New("too_many")    // готовка кормит не больше трёх еды, включая свою (H7)
	ErrSalty     = errors.New("salty")       // детской еде — только часть до соли рецепта «малышу можно» (H4)
)

// Lock — партии дома меняет один запрос за раз. Список покупок блокируем раньше, как и правки меню.
func Lock(tx *gorm.DB, org uint) error {
	if err := shopping.LockLive(tx, org); err != nil {
		return err
	}
	return tx.Exec("SELECT pg_advisory_xact_lock(?::int, 1)", int32(org)).Error
}

// ── Блюда еды ────────────────────────────────────────────────────────────────

// loadMeal — задача еды с блюдами (nil — задачи нет).
func loadMeal(tx *gorm.DB, org, id uint) (*models.ScheduleTask, error) {
	var t models.ScheduleTask
	err := tx.Preload("Recipes").Preload("Recipe").Where("organization_id = ? AND task_type = ?", org, "meal").First(&t, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &t, err
}

func dateOf(tx *gorm.DB, scheduleID uint) (time.Time, error) {
	var s models.DailySchedule
	err := tx.Select("id", "date").First(&s, scheduleID).Error
	return clock.Day(s.Date.UTC()), err
}

func has(t *models.ScheduleTask, recipe uint) bool {
	for _, r := range menu.TaskRecipes(*t) {
		if r.ID == recipe {
			return true
		}
	}
	return false
}

// holds — пакет или часть b стоит в еде t: у части — её рецепт среди блюд, у пакета без рецепта — его строка блюда.
func holds(tx *gorm.DB, t *models.ScheduleTask, b *models.Batch) bool {
	if b.RecipeID != 0 {
		return has(t, b.RecipeID)
	}
	var n int64
	tx.Model(&models.TaskDish{}).Where("task_id = ? AND batch_id = ?", t.ID, b.ID).Count(&n)
	return n > 0
}

// slot — блюдо по номеру; пустое — типа блюда без рецептов.
type slot struct {
	row    *models.TaskDish
	recipe uint
}

// slots — блюда еды по порядку: номера «Распорядка», дальше — добавленные (у старой еды — по номеру рецепта,
// как их показывает приложение: заменённое стоит на месте исходного).
func slots(tx *gorm.DB, t *models.ScheduleTask) ([]slot, error) {
	var rows []models.TaskDish
	if err := tx.Where("task_id = ?", t.ID).Order("position, id").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := []slot{}
	seen := map[uint]bool{}
	for i := range rows {
		if rows[i].RecipeID == nil && rows[i].BatchID != nil { // занято пакетом без рецепта: не свободное место
			continue
		}
		s := slot{row: &rows[i]}
		if rows[i].RecipeID != nil && has(t, *rows[i].RecipeID) {
			s.recipe = *rows[i].RecipeID
			seen[s.recipe] = true
		}
		out = append(out, s)
	}
	var swaps []models.MealSwap
	if err := tx.Where("task_id = ?", t.ID).Find(&swaps).Error; err != nil {
		return nil, err
	}
	place := map[uint]uint{}
	for _, s := range swaps {
		place[s.CurrentRecipeID] = s.OriginalRecipeID
	}
	rest := []uint{}
	for _, r := range menu.TaskRecipes(*t) {
		if !seen[r.ID] {
			rest = append(rest, r.ID)
		}
	}
	key := func(id uint) uint {
		if o, ok := place[id]; ok {
			return o
		}
		return id
	}
	sort.Slice(rest, func(i, j int) bool { return key(rest[i]) < key(rest[j]) })
	for _, id := range rest {
		out = append(out, slot{recipe: id})
	}
	return out, nil
}

// target — номер блюда второй еды, вместо которого встанет recipe: тот же номер, что и в первой; если recipe там уже
// есть — его место; нет такого номера — добавится (len).
func target(cook, eat []slot, recipe uint) int {
	for i, s := range eat {
		if s.recipe == recipe {
			return i
		}
	}
	for i, s := range cook {
		if s.recipe == recipe && i < len(eat) {
			return i
		}
	}
	return len(eat)
}

// MoveLegacyDish — блюдо, выбранное планировщиком, лежит только в recipe_id; переносим его в meal_recipes,
// чтобы дальше менять блюда одним способом.
func MoveLegacyDish(tx *gorm.DB, task *models.ScheduleTask) error {
	if len(task.Recipes) > 0 || task.Recipe == nil {
		return nil
	}
	defer recipelog.Scope(tx, recipelog.ReasonSilent)() // то же блюдо, другим способом: в журнал не пишем
	if err := addDish(tx, task.ID, task.Recipe.ID); err != nil {
		return err
	}
	task.Recipes = []models.Recipe{*task.Recipe}
	return nil
}

// Связь пишем напрямую: Association().Append сохранил бы и прежние блюда из task.Recipes.
func addDish(tx *gorm.DB, task, recipe uint) error {
	return tx.Exec("INSERT INTO meal_recipes (schedule_task_id, recipe_id) VALUES (?, ?) ON CONFLICT DO NOTHING", task, recipe).Error
}

func dropDish(tx *gorm.DB, task, recipe uint) error {
	return tx.Exec("DELETE FROM meal_recipes WHERE schedule_task_id = ? AND recipe_id = ?", task, recipe).Error
}

// names — описание, которое сервер сам написал из названий блюд («Борщ · Котлеты»); порядок не важен.
func names(recipes []models.Recipe) string {
	out := make([]string, 0, len(recipes))
	for _, r := range recipes {
		out = append(out, r.Name)
	}
	return strings.Join(out, " · ")
}

func sortedNames(s string) string {
	p := strings.Split(s, " · ")
	sort.Strings(p)
	return strings.Join(p, " · ")
}

// RenameDish — рецепт переименовали (rec — уже сохранённый, old — прежнее название): в приёмах пищи, где описание сервер
// сам написал из названий блюд, — новое название, и в прошлых днях тоже. Иначе старое название выглядит как комментарий
// человека, и замена блюда его уже не трогает. Комментарий, написанный руками, остаётся.
func RenameDish(tx *gorm.DB, rec models.Recipe, old string) error {
	if old == rec.Name {
		return nil
	}
	var tasks []models.ScheduleTask
	if err := tx.Preload("Recipes").Preload("Recipe").
		Where("organization_id = ? AND task_type = 'meal' AND description <> ''", rec.OrganizationID).
		Where("recipe_id = ? OR id IN (SELECT schedule_task_id FROM meal_recipes WHERE recipe_id = ?)", rec.ID, rec.ID).
		Find(&tasks).Error; err != nil {
		return err
	}
	for _, t := range tasks {
		now := menu.TaskRecipes(t)
		was := append([]models.Recipe{}, now...)
		for i := range was {
			if was[i].ID == rec.ID {
				was[i].Name = old
			}
		}
		if sortedNames(t.Description) != sortedNames(names(was)) {
			continue
		}
		if err := tx.Model(&models.ScheduleTask{}).Where("id = ?", t.ID).Update("description", names(now)).Error; err != nil {
			return err
		}
	}
	return nil
}

// setDishes приводит задачу к новым блюдам: recipe_id — на первое, описание из названий — на новые названия.
func setDishes(tx *gorm.DB, task *models.ScheduleTask, dishes []models.Recipe) error {
	upd := map[string]any{}
	first := func(id uint) bool { return task.RecipeID != nil && *task.RecipeID == id }
	kept := false
	for _, r := range dishes {
		kept = kept || first(r.ID)
	}
	if !kept {
		var id *uint
		if len(dishes) > 0 {
			id = &dishes[0].ID
		}
		upd["recipe_id"] = id
		task.RecipeID, task.Recipe = id, nil
	}
	if task.Description != "" && sortedNames(task.Description) == sortedNames(names(task.Recipes)) {
		upd["description"] = names(dishes)
		task.Description = names(dishes)
	}
	task.Recipes = dishes
	if len(upd) == 0 {
		return nil
	}
	return tx.Model(&models.ScheduleTask{}).Where("id = ?", task.ID).Updates(upd).Error
}

// ReplaceDish — убрать блюдо from, поставить to: тот же номер и порции, другой рецепт.
func ReplaceDish(tx *gorm.DB, task *models.ScheduleTask, from uint, to models.Recipe) error {
	if err := MoveLegacyDish(tx, task); err != nil {
		return err
	}
	if err := dropDish(tx, task.ID, from); err != nil {
		return err
	}
	if err := addDish(tx, task.ID, to.ID); err != nil {
		return err
	}
	if err := tx.Model(&models.TaskDish{}).Where("task_id = ? AND recipe_id = ?", task.ID, from).
		Update("recipe_id", to.ID).Error; err != nil {
		return err
	}
	if err := NewDish(tx, task.ID); err != nil {
		return err
	}
	list := []models.Recipe{}
	for _, r := range task.Recipes {
		switch {
		case r.ID == from:
			list = append(list, to)
		case r.ID != to.ID:
			list = append(list, r)
		}
	}
	return setDishes(tx, task, list)
}

// AddDish — поставить ещё одно блюдо.
func AddDish(tx *gorm.DB, task *models.ScheduleTask, rec models.Recipe) error {
	if err := MoveLegacyDish(tx, task); err != nil {
		return err
	}
	if err := addDish(tx, task.ID, rec.ID); err != nil {
		return err
	}
	if err := NewDish(tx, task.ID); err != nil {
		return err
	}
	return setDishes(tx, task, append(append([]models.Recipe{}, task.Recipes...), rec))
}

// removeDish — убрать блюдо, ничего не ставя вместо.
func removeDish(tx *gorm.DB, task *models.ScheduleTask, recipe uint) error {
	if err := dropDish(tx, task.ID, recipe); err != nil {
		return err
	}
	list := []models.Recipe{}
	for _, r := range task.Recipes {
		if r.ID != recipe {
			list = append(list, r)
		}
	}
	return setDishes(tx, task, list)
}

// ── Выбор дня ────────────────────────────────────────────────────────────────

// Option — еда, на которую можно оставить часть.
type Option struct {
	TaskID   uint          `json:"task_id"`
	Date     string        `json:"date"`
	Time     string        `json:"time"`
	Meal     string        `json:"meal"`
	Servings models.Halves `json:"servings"` // сколько отложим для неё
	Place    string        `json:"place"`
	// Вместо чего; пусто — добавится.
	Replaces string `json:"replaces,omitempty"`
	Current  bool   `json:"current,omitempty"`
	// Детская еда: часть откладывают до соли. Salty — рецепт не «малышу можно», поставить нельзя (H4).
	Kid   bool `json:"kid,omitempty"`
	Salty bool `json:"salty,omitempty"`
}

// cookMeal — еда, где готовим recipe: сегодня или позже, не отмечена, блюдо в ней есть и оно не готовое.
func cookMeal(tx *gorm.DB, org, taskID, recipe uint) (*models.ScheduleTask, time.Time, error) {
	t, err := loadMeal(tx, org, taskID)
	if err != nil {
		return nil, time.Time{}, err
	}
	if t == nil {
		return nil, time.Time{}, gorm.ErrRecordNotFound
	}
	day, err := dateOf(tx, t.ScheduleID)
	switch {
	case err != nil:
		return nil, day, err
	case t.Completed:
		return nil, day, ErrCompleted
	case day.Before(clock.OrgToday(tx, org)):
		return nil, day, ErrPast
	case !has(t, recipe):
		return nil, day, ErrNotInMeal
	}
	if b, err := eatBatch(tx, taskID, recipe); err != nil || b != nil {
		return nil, day, errors.Join(err, boolErr(b != nil, ErrReady))
	}
	return t, day, nil
}

func boolErr(v bool, err error) error {
	if v {
		return err
	}
	return nil
}

func active(tx *gorm.DB) *gorm.DB {
	return tx.Where("state IN ?", []string{models.BatchPlanned, models.BatchCooked})
}

func one(q *gorm.DB) (*models.Batch, error) {
	var b models.Batch
	err := q.Order("id DESC").First(&b).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &b, err
}

// eatBatch — партия, из которой это блюдо в этой еде (nil — готовим).
func eatBatch(tx *gorm.DB, task, recipe uint) (*models.Batch, error) {
	return one(tx.Where("state <> ? AND eat_task_id = ? AND recipe_id = ?", models.BatchCancelled, task, recipe))
}

// cookParts — задуманные части готовки этого блюда в этой еде (пусто — готовим на один раз или уже приготовили).
func cookParts(tx *gorm.DB, task, recipe uint) ([]models.Batch, error) {
	var list []models.Batch
	err := tx.Where("state = ? AND "+models.CookedIn+" AND recipe_id = ?", models.BatchPlanned, []uint{task}, recipe).Order("id").Find(&list).Error
	return list, err
}

// cancelAll отменяет части: на их еде снова прежнее блюдо.
func cancelAll(tx *gorm.DB, list []models.Batch) error {
	for i := range list {
		if err := cancel(tx, &list[i]); err != nil {
			return err
		}
	}
	return nil
}

// kidDayOK — детской еде дня eat можно часть готовки дня cook (H3 после ответа специалиста 10.12.2026): «сразу» в тот
// же день и из холодильника на завтра — всегда, из морозилки — пока включены детские пакеты и блюдо можно морозить
// (freezer = kidFreezer).
func kidDayOK(cook, eat time.Time, freezer bool) bool {
	// Окно детской порции — день готовки и следующий у всех домов (П-1): то же, что PlaceFor «на завтра».
	return !eat.Before(cook) && (models.PlaceIn(models.Recipe{}, cook, eat, true) != models.PlaceFreezer || freezer)
}

// kidFreezer — детскую часть блюда rec можно класть в морозилку: детские пакеты включены и блюдо морозится.
func kidFreezer(tx *gorm.DB, org uint, rec models.Recipe) bool {
	return rec.FreezerOK && models.KidStockOn(tx, org)
}

// forKid — еда детская (Routine.ForKid).
func forKid(tx *gorm.DB, t *models.ScheduleTask) (bool, error) {
	if t.RoutineID == nil {
		return false, nil
	}
	var n int64
	err := tx.Model(&models.Routine{}).Where("id = ? AND for_kid = ?", *t.RoutineID, true).Count(&n).Error
	return n > 0, err
}

// cookOf — готовка части.
func cookOf(tx *gorm.DB, b *models.Batch) (*models.Cook, error) {
	var c models.Cook
	if err := tx.First(&c, b.CookID).Error; err != nil {
		return nil, err
	}
	return &c, nil
}

// servingsOf — порции блюда recipe в еде t: свои у блюда, иначе как у всей еды.
func servingsOf(db *gorm.DB, t *models.ScheduleTask, recipe uint) models.Halves {
	if n := models.DishServings(db, []uint{t.ID})[t.ID][recipe]; n > 0 {
		return n
	}
	return menu.Servings(*t)
}

// spot — куда именно в еде eat встанет recipe. ok=false — там уже готовое (не из частей mine).
func spot(tx *gorm.DB, cook []slot, eat *models.ScheduleTask, recipe uint, mine []models.Batch) (slot, bool, error) {
	list, err := slots(tx, eat)
	if err != nil {
		return slot{}, false, err
	}
	i := target(cook, list, recipe)
	if i == len(list) {
		return slot{}, true, nil
	}
	if list[i].recipe == 0 {
		return list[i], true, nil
	}
	b, err := eatBatch(tx, eat.ID, list[i].recipe)
	if err != nil {
		return slot{}, false, err
	}
	return list[i], b == nil || inParts(mine, b.ID), nil
}

func inParts(list []models.Batch, id uint) bool {
	for _, b := range list {
		if b.ID == id {
			return true
		}
	}
	return false
}

// Options — на какую еду можно оставить часть блюда recipe из еды taskID: из ближайших семи дней, еда не отмечена и
// на этом месте не готовое. sameDay — и еда того же дня (часть «сразу»; старое приложение о ней не знает). Детская еда —
// по kidDayOK (H3).
func Options(db *gorm.DB, org, taskID, recipe uint, sameDay bool) (*models.ScheduleTask, []Option, error) {
	cook, day, err := cookMeal(db, org, taskID, recipe)
	if err != nil {
		return nil, nil, err
	}
	mine, err := cookParts(db, taskID, recipe)
	if err != nil {
		return nil, nil, err
	}
	from, err := slots(db, cook)
	if err != nil {
		return nil, nil, err
	}
	var rec models.Recipe
	if err := db.Where("organization_id = ?", org).First(&rec, recipe).Error; err != nil {
		return nil, nil, err
	}
	after := "ds.date > ?"
	if sameDay {
		after = "ds.date >= ?"
	}
	var tasks []models.ScheduleTask
	if err := db.Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND schedule_tasks.task_type = 'meal' AND schedule_tasks.completed = false AND schedule_tasks.id <> ? AND "+
			after+" AND ds.date < ?", org, taskID, day, clock.OrgToday(db, org).AddDate(0, 0, Days)).
		Preload("Recipes").Preload("Recipe").Order("ds.date, schedule_tasks.time, schedule_tasks.id").Find(&tasks).Error; err != nil {
		return nil, nil, err
	}
	out := []Option{}
	freezer := kidFreezer(db, org, rec)
	for i := range tasks {
		t := &tasks[i]
		d, err := dateOf(db, t.ScheduleID)
		if err != nil {
			return nil, nil, err
		}
		kid, err := forKid(db, t)
		if err != nil {
			return nil, nil, err
		}
		if kid && !kidDayOK(day, d, freezer) {
			continue
		}
		s, ok, err := spot(db, from, t, recipe, mine)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			continue
		}
		o := Option{TaskID: t.ID, Date: d.Format(dateFormat), Time: t.Time, Meal: models.MealTitle(t.Title),
			Place: placeFor(org, rec, day, d, kid), Servings: slotServings(t, s), Kid: kid, Salty: kid && !rec.FeedsKid()}
		if !partOK(org, rec, o.Place, kid) {
			continue // П-3: «к столу» или не морозится — дальше окна не откладываем
		}
		var part *models.Batch
		for j := range mine {
			if mine[j].EatTaskID == t.ID {
				part = &mine[j]
			}
		}
		o.Current = part != nil
		if part == nil && passed(db, org, d, t.Time) {
			continue // время этой еды сегодня уже прошло: части к ней не успеть (H1)
		}
		was := s.recipe
		if part != nil {
			was = 0
			if part.PrevRecipeID != nil {
				was = *part.PrevRecipeID
			}
		}
		if was != 0 && was != recipe {
			var r models.Recipe
			if db.Select("id", "name").First(&r, was).Error == nil {
				o.Replaces = r.Name
			}
		}
		out = append(out, o)
	}
	return cook, out, nil
}

// SaltySource — готовим в детской еде блюдо не «малышу до соли»: на несколько раз из него не готовим (QA релиза 20:
// цели малышу были помечены, а сам источник — нет). Уже отложенные части не трогаем.
func SaltySource(db *gorm.DB, cook *models.ScheduleTask, rec models.Recipe) (bool, error) {
	kid, err := forKid(db, cook)
	return kid && !rec.FeedsKid(), err
}

// slotServings — порции блюда на этом месте: свои или как у всей еды.
func slotServings(t *models.ScheduleTask, s slot) models.Halves {
	if s.row != nil && s.row.Servings > 0 {
		return s.row.Servings
	}
	return menu.Servings(*t)
}

// ── Поставить, изменить, отменить ────────────────────────────────────────────

// Set — приготовить recipe в еде taskID и на еду eats (до MaxCookParts; пусто — на один раз). Части на другие еды
// отменяются (там снова прежнее блюдо), на новые — добавляются к той же готовке.
func Set(tx *gorm.DB, org, taskID, recipe uint, eats []uint, actor *uint) error {
	return SetPacks(tx, org, taskID, recipe, eats, nil, actor)
}

// SetPacks — Set и заготовки в морозилку из этой же готовки (NEW-04, дома пачки): packs — порции каждой заготовки
// (nil — заготовки не трогаем, пусто — убрать). Заготовка — задуманная часть без еды; приготовили — она в запасе.
func SetPacks(tx *gorm.DB, org, taskID, recipe uint, eats []uint, packs []models.Halves, actor *uint) error {
	cook, day, err := cookMeal(tx, org, taskID, recipe)
	if err != nil {
		return err
	}
	want := map[uint]bool{}
	for _, id := range eats {
		if id == taskID || want[id] {
			return ErrBadDay
		}
		want[id] = true
	}
	if len(eats) > models.MaxCookParts {
		return ErrTooMany
	}
	var rec models.Recipe
	if err := tx.Where("organization_id = ?", org).First(&rec, recipe).Error; err != nil {
		return err
	}
	if err := checkPacks(org, rec, packs); err != nil {
		return err
	}
	parts, err := cookParts(tx, taskID, recipe)
	if err != nil {
		return err
	}
	var c *models.Cook
	had := map[uint]bool{}
	for i := range parts {
		if parts[i].EatTaskID == 0 { // заготовка этой готовки
			if c == nil {
				if c, err = cookOf(tx, &parts[i]); err != nil {
					return err
				}
			}
			if packs != nil {
				if err := cancel(tx, &parts[i]); err != nil {
					return err
				}
			}
			continue
		}
		if !want[parts[i].EatTaskID] {
			if err := cancel(tx, &parts[i]); err != nil {
				return err
			}
			continue
		}
		had[parts[i].EatTaskID] = true
		if c == nil {
			if c, err = cookOf(tx, &parts[i]); err != nil {
				return err
			}
		}
	}
	newCook := func() error {
		if c != nil {
			return nil
		}
		c = &models.Cook{OrganizationID: org, RecipeID: recipe, RecipeName: rec.Name, TaskID: cook.ID, Date: day,
			Total: servingsOf(tx, cook, recipe), State: models.CookPlanned, CreatedByUserID: actor}
		return tx.Create(c).Error
	}
	for _, id := range eats {
		if had[id] {
			continue
		}
		if salty, err := SaltySource(tx, cook, rec); err != nil || salty {
			return errors.Join(err, boolErr(salty, ErrSalty))
		}
		if err := newCook(); err != nil {
			return err
		}
		if err := addPart(tx, cook, c, rec, id, -1, actor); err != nil {
			return err
		}
	}
	for _, n := range packs {
		if err := newCook(); err != nil {
			return err
		}
		b := models.Batch{OrganizationID: org, CookID: c.ID, RecipeID: rec.ID, Label: rec.Name, Lang: rec.Lang, EatDate: day,
			Servings: n, Place: models.PlaceFreezer, State: models.BatchPlanned, CreatedByUserID: actor}
		if err := tx.Create(&b).Error; err != nil {
			return err
		}
	}
	if c == nil {
		return nil
	}
	return retotal(tx, c, cook)
}

// addPart — часть готовки c (в еде cook) для еды eatID: на место at (номер блюда с нуля; -1 — как в еде готовки, см. target).
// passed — еда в этот день и в это время уже прошла (по часам дома). Еда без времени не проходит до конца дня.
func passed(db *gorm.DB, org uint, day time.Time, at string) bool {
	now := clock.OrgNow(db, org)
	return at != "" && day.Format(dateFormat) == now.Format(dateFormat) && at <= now.Format("15:04")
}

func addPart(tx *gorm.DB, cook *models.ScheduleTask, c *models.Cook, rec models.Recipe, eatID uint, at int, actor *uint) error {
	org := c.OrganizationID
	eat, err := loadMeal(tx, org, eatID)
	if err != nil {
		return err
	}
	if eat == nil || eat.Completed || eat.ID == cook.ID {
		return ErrBadDay
	}
	eatDay, err := dateOf(tx, eat.ScheduleID)
	if err != nil {
		return err
	}
	if eatDay.Before(c.Date) || (!eatDay.Before(clock.OrgToday(tx, org).AddDate(0, 0, Days)) && !(PlanDay != nil && PlanDay(tx, org, eatDay))) {
		return ErrBadDay
	}
	if passed(tx, org, eatDay, eat.Time) {
		return ErrBadDay // еда сегодня уже прошла: часть к ней не успеть (H1)
	}
	kid, err := forKid(tx, eat)
	if err != nil {
		return err
	}
	switch {
	case kid && !kidDayOK(c.Date, eatDay, kidFreezer(tx, org, rec)): // H3
		return ErrBadDay
	case kid && !rec.FeedsKid():
		return ErrSalty
	}
	where := placeFor(org, rec, c.Date, eatDay, kid)
	if !partOK(org, rec, where, kid) {
		return ErrBadDay // П-3: дальше окна порции — только морозилка, а блюдо не морозится или «к столу»
	}
	var n int64 // заготовки в морозилку (без еды) — не еды: H7 считает только еды
	if err := tx.Model(&models.Batch{}).Where("cook_id = ? AND state <> ? AND eat_task_id IS NOT NULL", c.ID, models.BatchCancelled).Count(&n).Error; err != nil {
		return err
	}
	if n >= models.MaxCookParts && !c.Prep { // день заготовки под H7 не подпадает
		return ErrTooMany
	}
	var s slot
	ok := true
	if at < 0 {
		from, err := slots(tx, cook)
		if err != nil {
			return err
		}
		s, ok, err = spot(tx, from, eat, rec.ID, nil)
		if err != nil {
			return err
		}
	} else if s, ok, err = slotAt(tx, eat, at); err != nil {
		return err
	}
	if !ok {
		return ErrBadDay
	}
	// Вместо блюда, которое там готовили на два раза: его части тоже возвращаются.
	if s.recipe != 0 {
		list, err := cookParts(tx, eat.ID, s.recipe)
		if err != nil {
			return err
		}
		if err := cancelAll(tx, list); err != nil {
			return err
		}
	}
	b := models.Batch{OrganizationID: org, CookID: c.ID, RecipeID: rec.ID, Label: rec.Name, Lang: rec.Lang, EatTaskID: eat.ID, EatDate: eatDay,
		Servings: slotServings(eat, s), Place: where, State: models.BatchPlanned, CreatedByUserID: actor,
		BeforeSalt: kid && rec.Audience != "child"} // детский рецепт и так без соли
	if s.recipe != 0 {
		b.PrevRecipeID = &s.recipe
	}
	if s.row != nil {
		pos := s.row.Position
		b.Position = &pos
	}
	b.EatAdded = s.recipe == 0 && s.row == nil
	if err := tx.Create(&b).Error; err != nil {
		return err
	}
	if err := place(tx, eat, s, rec, &b); err != nil {
		return err
	}
	return nil
}

// slotAt — блюдо еды по номеру i (с нуля; нет такого — добавится). ok=false — там готовое.
func slotAt(tx *gorm.DB, eat *models.ScheduleTask, i int) (slot, bool, error) {
	list, err := slots(tx, eat)
	if err != nil || i >= len(list) {
		return slot{}, err == nil, err
	}
	if list[i].recipe == 0 {
		return list[i], true, nil
	}
	b, err := eatBatch(tx, eat.ID, list[i].recipe)
	return list[i], b == nil, err
}

// retotal — «всего» задуманной готовки: своя еда и части (до готовки следует за порциями еды).
func retotal(tx *gorm.DB, c *models.Cook, cook *models.ScheduleTask) error {
	var parts []models.Batch
	if err := tx.Where("cook_id = ? AND state = ?", c.ID, models.BatchPlanned).Find(&parts).Error; err != nil {
		return err
	}
	total := servingsOf(tx, cook, c.RecipeID)
	for _, b := range parts {
		total += b.Servings
	}
	if total == c.Total {
		return nil
	}
	c.Total = total
	return saveCook(tx, c.ID, map[string]any{"total_half": total})
}

// place ставит блюдо из пакета на место s второй еды.
func place(tx *gorm.DB, eat *models.ScheduleTask, s slot, rec models.Recipe, b *models.Batch) error {
	defer recipelog.Scope(tx, recipelog.ReasonCookTwice)()
	switch {
	case s.recipe == rec.ID: // то же блюдо стояло и само
		if err := MoveLegacyDish(tx, eat); err != nil {
			return err
		}
	case s.recipe != 0:
		if err := ReplaceDish(tx, eat, s.recipe, rec); err != nil {
			return err
		}
	default:
		if err := AddDish(tx, eat, rec); err != nil {
			return err
		}
	}
	if s.row != nil {
		return tx.Model(&models.TaskDish{}).Where("id = ?", s.row.ID).
			Updates(map[string]any{"recipe_id": rec.ID, "batch_id": b.ID}).Error
	}
	// Добавленное блюдо в еде «Распорядка» — своим номером: круг рецептов считает его приготовленным.
	var last models.TaskDish
	err := tx.Where("task_id = ?", eat.ID).Order("position DESC").First(&last).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || !b.EatAdded {
		return nil
	}
	if err != nil {
		return err
	}
	row := models.TaskDish{TaskID: eat.ID, Position: last.Position + 1, RecipeID: &rec.ID, BatchID: &b.ID}
	if err := tx.Create(&row).Error; err != nil {
		return err
	}
	b.Position = &row.Position
	return tx.Model(&models.Batch{}).Where("id = ?", b.ID).Update("position", row.Position).Error
}

// Cancel — отменить партию: на втором дне снова прежнее блюдо. Отложенная для блюда основа — «Вернуть в запас».
func Cancel(tx *gorm.DB, org, id uint) (*models.Batch, error) {
	var b models.Batch
	if err := tx.Where("organization_id = ? AND state IN ?", org, []string{models.BatchPlanned, models.BatchCooked, models.BatchBase}).First(&b, id).Error; err != nil {
		return nil, err
	}
	if b.BaseTaskID != nil {
		return &b, returnBase(tx, &b)
	}
	return &b, cancel(tx, &b)
}

// save пишет состояние части: только свои поля и только если строка есть (Save вернул бы удалённую).
func save(tx *gorm.DB, b *models.Batch) error {
	return tx.Model(&models.Batch{}).Where("id = ?", b.ID).Updates(map[string]any{"state": b.State, "servings_half": b.Servings,
		"thaw_task_id": b.ThawTaskID, "thaw_user_id": b.ThawUserID}).Error
}

// saveCook пишет у готовки только названные поля: у неё несколько частей, и шаги сверки держат её копии.
func saveCook(tx *gorm.DB, id uint, fields map[string]any) error {
	return tx.Model(&models.Cook{}).Where("id = ?", id).Updates(fields).Error
}

func cancel(tx *gorm.DB, b *models.Batch) error { return cancelKeep(tx, b, false) }

// cancelKeep — cancel; keep — вторая еда оставляет блюдо, которое ела из партии (готовку убрали вместе с её едой:
// блюдо в плане и в дне то же, готовят его теперь сами), а не возвращает то, что стояло до партии.
func cancelKeep(tx *gorm.DB, b *models.Batch, keep bool) error { return cancelHow(tx, b, keep, true) }

// cancelHow — cancelKeep; в домах пачки приготовленная часть не отменяется, а остаётся порцией без еды (CR-04).
// byTime — «приготовлено» и по прошедшему времени готовки (П-4); false — только по отметке (еду готовки «Не делать»:
// её не готовили).
func cancelHow(tx *gorm.DB, b *models.Batch, keep, byTime bool) error {
	if b.IsPack() { // пакет запаса не пропадает: снова лежит в запасе (PRD 6.6)
		return release(tx, b)
	}
	if link(b.OrganizationID) {
		cooked, c, err := cookedNow(tx, b, byTime)
		if err != nil {
			return err
		}
		if cooked {
			return orphan(tx, b, c, keep)
		}
	}
	var eat *models.ScheduleTask
	if b.EatTaskID != 0 { // задуманный пакет дня заготовки — без еды
		var err error
		if eat, err = loadMeal(tx, b.OrganizationID, b.EatTaskID); err != nil {
			return err
		}
	}
	if eat != nil && has(eat, b.RecipeID) && !eat.Completed && !keep {
		if err := restore(tx, eat, b); err != nil {
			return err
		}
	}
	if err := tx.Model(&models.TaskDish{}).Where("batch_id = ?", b.ID).Update("batch_id", nil).Error; err != nil {
		return err
	}
	if err := dropThaw(tx, b); err != nil {
		return err
	}
	b.State = models.BatchCancelled
	if err := save(tx, b); err != nil {
		return err
	}
	if b.BaseTaskID != nil { // была отложена для блюда как основа: хватит ли ему остальных, решит сверка
		b.BaseTaskID, b.BaseRecipeID = nil, nil
		if err := tx.Model(&models.Batch{}).Where("id = ?", b.ID).Updates(map[string]any{"base_task_id": nil, "base_recipe_id": nil}).Error; err != nil {
			return err
		}
	}
	// Других частей не осталось — отменена и готовка: блюдо готовят на один раз, как обычно.
	return tx.Model(&models.Cook{}).Where("id = ? AND state <> ? AND NOT EXISTS (SELECT 1 FROM batches x WHERE x.cook_id = cooks.id AND x.state <> ?)",
		b.CookID, models.CookCancelled, models.BatchCancelled).Update("state", models.CookCancelled).Error
}

// restore возвращает во вторую еду то, что там стояло.
func restore(tx *gorm.DB, eat *models.ScheduleTask, b *models.Batch) error {
	if b.RecipeID == 0 {
		return restoreNamed(tx, eat, b)
	}
	defer recipelog.Scope(tx, recipelog.ReasonCookCancel)()
	var row models.TaskDish
	hasRow := tx.Where("task_id = ? AND batch_id = ?", eat.ID, b.ID).First(&row).Error == nil
	if b.PrevRecipeID != nil && *b.PrevRecipeID == b.RecipeID {
		return nil
	}
	if b.PrevRecipeID != nil && !has(eat, *b.PrevRecipeID) {
		var prev models.Recipe
		err := tx.Where("organization_id = ?", b.OrganizationID).First(&prev, *b.PrevRecipeID).Error
		if err == nil {
			return ReplaceDish(tx, eat, b.RecipeID, prev)
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
	}
	if err := removeDish(tx, eat, b.RecipeID); err != nil {
		return err
	}
	switch {
	case hasRow && b.EatAdded:
		return tx.Delete(&row).Error
	case hasRow:
		return tx.Model(&models.TaskDish{}).Where("id = ?", row.ID).Update("recipe_id", nil).Error
	}
	return nil
}

// Answer — на втором дне спросили «приготовили?». Да — греем; нет — возвращается прежнее блюдо.
func Answer(tx *gorm.DB, org, id uint, cooked bool) (*models.Batch, error) {
	var b models.Batch
	if err := tx.Where("organization_id = ?", org).First(&b, id).Error; err != nil {
		return nil, err
	}
	if b.EatTaskID == 0 { // заготовка без еды: спрашивают только про часть, которую сегодня едят
		return nil, ErrNotInMeal
	}
	if cooked && b.State == models.BatchCooked {
		return &b, nil
	}
	c, err := cookOf(tx, &b)
	if err != nil {
		return nil, err
	}
	if b.State != models.BatchPlanned || c.Date.After(clock.OrgToday(tx, org)) {
		return nil, ErrAnswered
	}
	if !cooked {
		return &b, cancel(tx, &b)
	}
	c.Answered = true
	return &b, markCooked(tx, &b, c)
}

// BeforeReplace — блюдо from в еде taskID сейчас заменят. Готовили на два раза — второй день возвращает прежнее;
// было готовым — возвращается то, что стояло. Отвечает, какое блюдо теперь на этом месте (0 — никакого).
func BeforeReplace(tx *gorm.DB, taskID, from uint) (uint, bool, error) {
	now, _, changed, err := BeforeReplaceAt(tx, taskID, from)
	return now, changed, err
}

// BeforeReplaceAt — BeforeReplace; at — номер блюда еды, которое готовое занимало и оставило пустым (часть стояла
// в блюде без рецепта: её поставил план недели или день заготовки), 0 — такого нет.
func BeforeReplaceAt(tx *gorm.DB, taskID, from uint) (now uint, at int, changed bool, err error) {
	list, err := cookParts(tx, taskID, from)
	if err != nil {
		return from, 0, false, err
	}
	if err := cancelCookParts(tx, list); err != nil {
		return from, 0, false, err
	}
	b, err := one(active(tx).Where("eat_task_id = ? AND recipe_id = ?", taskID, from))
	if err != nil || b == nil {
		return from, 0, false, err
	}
	prev := b.PrevRecipeID // orphan (CR-04) очищает его у части, ставшей порцией
	if err := cancel(tx, b); err != nil {
		return from, 0, false, err
	}
	if prev != nil {
		return *prev, 0, true, nil
	}
	if b.Position != nil && !b.EatAdded {
		var n int64
		if err := tx.Model(&models.TaskDish{}).Where("task_id = ? AND position = ? AND recipe_id IS NULL AND batch_id IS NULL",
			taskID, *b.Position).Count(&n).Error; err != nil {
			return 0, 0, true, err
		}
		if n > 0 {
			at = *b.Position
		}
	}
	return 0, at, true, nil
}

// AddDishAt — поставить блюдо rec в пустое блюдо еды номер at (готовое, которое там стояло, убрали при замене): то же
// место, тип и порции, а не ещё одно блюдо рядом с пустым (его бы снова заняла часть из плана недели). at = 0 или
// блюдо уже занято — как AddDish.
func AddDishAt(tx *gorm.DB, task *models.ScheduleTask, at int, rec models.Recipe) error {
	if err := AddDish(tx, task, rec); err != nil || at <= 0 {
		return err
	}
	return tx.Model(&models.TaskDish{}).Where("task_id = ? AND position = ? AND recipe_id IS NULL AND batch_id IS NULL", task.ID, at).
		Update("recipe_id", rec.ID).Error
}

// DropRecipe — рецепт удаляют: его партии отменяются и уходят вместе с готовками, вместо удалённого на второй день
// возвращать нечего. Пакеты запаса остаются с названием-снимком (PRD 6.6, 15): еда в морозилке настоящая; отданный
// в еду пакет возвращается в запас.
func DropRecipe(tx *gorm.DB, recipe uint) error {
	var list []models.Batch
	if err := active(tx).Where("recipe_id = ?", recipe).Find(&list).Error; err != nil {
		return err
	}
	for i := range list {
		b := &list[i]
		if err := cancel(tx, b); err != nil {
			return err
		}
		if b.State == models.BatchInStock && link(b.OrganizationID) { // приготовленное осталось порцией: план её не поставит
			if err := note(tx, b.OrganizationID, models.NoteRecipeGone, map[string]any{"recipe": b.Label, "servings": b.Servings,
				"place": b.Place}, noteRef{batch: b.ID, cook: b.CookID}); err != nil {
				return err
			}
		}
	}
	if err := tx.Where("recipe_id = ? AND best_before IS NULL", recipe).Delete(&models.Batch{}).Error; err != nil {
		return err
	}
	if err := dropBoughtNotes(tx, recipe); err != nil {
		return err
	}
	if err := tx.Where("recipe_id = ? AND NOT EXISTS (SELECT 1 FROM batches b WHERE b.cook_id = cooks.id)", recipe).
		Delete(&models.Cook{}).Error; err != nil {
		return err
	}
	return tx.Model(&models.Batch{}).Where("prev_recipe_id = ?", recipe).Update("prev_recipe_id", nil).Error
}

// dropBoughtNotes — «… уже куплены. Приготовьте до …» (NEW-08) рецепта recipe: варить больше нечего, плашка уходит
// вместе с рецептом. Рецепт — из параметров плашки (отменённую готовку к этому времени могли уже убрать); разбираем их
// здесь, а не приведением в SQL: строка с испорченными параметрами не должна ломать удаление рецепта.
func dropBoughtNotes(tx *gorm.DB, recipe uint) error {
	var rows []models.ReadyNote
	like := "%\"recipe_id\":" + strconv.FormatUint(uint64(recipe), 10) + "%" // грубо отбираем текстом, точно — ниже
	if err := tx.Select("id", "params").Where("code = ? AND params LIKE ?", NoteBought, like).Find(&rows).Error; err != nil {
		return err
	}
	var ids []uint
	for _, n := range rows {
		var p struct {
			RecipeID uint `json:"recipe_id"`
		}
		if json.Unmarshal([]byte(n.Params), &p) == nil && p.RecipeID == recipe {
			ids = append(ids, n.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return tx.Delete(&models.ReadyNote{}, ids).Error
}

// CancelRoutine отменяет партии, в которых участвует еда регулярной задачи в подходящие дни (её удаляют, ставят на
// паузу или не делают в этот день). match — какие задачи уходят.
func CancelRoutine(db *gorm.DB, org, routineID uint, match func(t models.ScheduleTask, date time.Time) bool) error {
	return cancelRoutine(db, org, routineID, match, false)
}

// DropRoutine — регулярную удаляют: её партии отменяются, а еда, которая ела из её готовки, оставляет то же блюдо
// (ревью релиза 20: удалили завтрак — «Alice 1» на завтра получала прежнее блюдо, не то, что показывал план).
func DropRoutine(db *gorm.DB, org, routineID uint) error {
	return cancelRoutine(db, org, routineID, func(models.ScheduleTask, time.Time) bool { return true }, true)
}

func cancelRoutine(db *gorm.DB, org, routineID uint, match func(t models.ScheduleTask, date time.Time) bool, keep bool) error {
	var n int64
	if err := active(db.Model(&models.Batch{})).Where("organization_id = ?", org).Count(&n).Error; err != nil || n == 0 {
		return err
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := Lock(tx, org); err != nil {
			return err
		}
		var tasks []models.ScheduleTask
		if err := tx.Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
			Where("schedule_tasks.routine_id = ? AND schedule_tasks.completed = false AND ds.date >= ?", routineID, clock.OrgToday(tx, org)).
			Find(&tasks).Error; err != nil {
			return err
		}
		for _, t := range tasks {
			d, err := dateOf(tx, t.ScheduleID)
			if err != nil {
				return err
			}
			if !match(t, d) {
				continue
			}
			var list []models.Batch
			if err := tx.Where("(state = ? AND "+models.CookedIn+") OR (state IN ? AND eat_task_id = ?)", models.BatchPlanned, []uint{t.ID},
				[]string{models.BatchPlanned, models.BatchCooked}, t.ID).Find(&list).Error; err != nil {
				return err
			}
			for i := range list {
				b := &list[i]
				if b.EatTaskID != t.ID && link(org) { // готовка в этой еде, часть — в другой
					// Распорядок удалили (keep), а время готовки прошло — часть уже готова и остаётся в своей еде
					// (CR-04); еду готовки «Не делать» — её не готовили: считается только отметка.
					cooked, c, err := cookedNow(tx, b, keep)
					if err != nil {
						return err
					}
					if cooked && keep {
						if err := keepCooked(tx, b, c); err != nil {
							return err
						}
						continue
					}
					if err := cancelHow(tx, b, keep, keep); err != nil {
						return err
					}
					continue
				}
				if err := cancelKeep(tx, b, keep); err != nil {
					return err
				}
			}
		}
		return shopping.SyncTx(tx, org, nil)
	})
}
