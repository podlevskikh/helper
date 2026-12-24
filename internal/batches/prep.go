package batches

import (
	"errors"
	"slices"
	"sort"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/shopping"
)

// День заготовки (задача 07; PRD автоплана С1, H1, H3, H4, 6.6 «Вышло меньше»). Готовки дня заготовки наполняют руками:
// рецепт, пакеты в запас (сколько и по сколько) и части в конкретные еды. Пакеты до отметки — задуманные части без еды
// и без «съесть до»; отметили готовку — лежат в запасе с датами. Части в еды — как «на два раза»: в еде готовое.

var (
	ErrDuplicate = errors.New("duplicate")   // этот рецепт в дне заготовки уже готовят
	ErrBadParts  = errors.New("bad_parts")   // некуда разложить: ни пакетов, ни еды; или слишком много
	ErrBadYield  = errors.New("bad_yield")   // «вышло» — от ½
	ErrPackUsed  = errors.New("pack_used")   // пакет уже съели, выбросили или отдали в еду: отметку не снять
	ErrPartial   = errors.New("partial")     // «вышло меньше» не снять: какая-то еда уже вернула своё
	ErrNotPrepOK = errors.New("prep_future") // день заготовки ещё не настал
)

// PrepCookIn — готовка в дне заготовки.
type PrepCookIn struct {
	RecipeID     uint
	Packs        int           // сколько пакетов в запас
	PackServings models.Halves // по сколько в пакете
	Place        string        // freezer (по умолчанию) | fridge
	BeforeSalt   bool          // пакеты откладывают до соли: их можно малышу
	Eats         []uint        // еды, куда идут части
}

// loadPrep — задача дня заготовки дома (gorm.ErrRecordNotFound — нет такой).
func loadPrep(tx *gorm.DB, org, id uint) (*models.ScheduleTask, time.Time, error) {
	var t models.ScheduleTask
	if err := tx.Where("organization_id = ? AND task_type = ?", org, models.TaskPrep).First(&t, id).Error; err != nil {
		return nil, time.Time{}, err
	}
	day, err := dateOf(tx, t.ScheduleID)
	return &t, day, err
}

// prepEnd — конец дня заготовки по часам дома.
func prepEnd(tx *gorm.DB, org uint, t *models.ScheduleTask, day time.Time) time.Time {
	return models.PrepEnd(day, t.Time, models.PrepDuration(*t), clock.OrgLocation(tx, org))
}

// AddPrepCook — новая готовка в дне заготовки taskID.
func AddPrepCook(tx *gorm.DB, org, taskID uint, in PrepCookIn, actor *uint) (*models.Cook, error) {
	prep, day, err := loadPrep(tx, org, taskID)
	if err != nil {
		return nil, err
	}
	switch {
	case prep.Completed:
		return nil, ErrCompleted
	case day.Before(clock.OrgToday(tx, org)):
		return nil, ErrPast
	}
	if in.Place == "" {
		in.Place = models.PlaceFreezer
	}
	if in.Place != models.PlaceFreezer && in.Place != models.PlaceFridge {
		return nil, ErrBadPlace
	}
	eats := []uint{}
	seen := map[uint]bool{}
	for _, id := range in.Eats {
		if !seen[id] {
			seen[id] = true
			eats = append(eats, id)
		}
	}
	// Каждое число — до предела раньше суммы: огромное packs иначе переполняет её и проходит проверку.
	if in.Packs < 0 || in.Packs > models.MaxPrepParts || len(eats) > models.MaxPrepParts ||
		(in.Packs > 0 && !models.ValidServings(in.PackServings)) || in.Packs+len(eats) == 0 ||
		in.Packs+len(eats) > models.MaxPrepParts {
		return nil, ErrBadParts
	}
	var rec models.Recipe
	if err := tx.Where("organization_id = ?", org).First(&rec, in.RecipeID).Error; err != nil {
		return nil, err
	}
	if in.BeforeSalt && !rec.FeedsKid() {
		return nil, ErrSalty
	}
	// П-3: блюдо «только к столу» (keeps_days = 0) впрок не готовят; неизвестный срок (nil) не запрещаем.
	if models.PrepLinkOn(org) && rec.KeepsDays != nil && *rec.KeepsDays == 0 {
		return nil, ErrTableOnly
	}
	var have []models.Cook
	if err := tx.Where("task_id = ? AND prep = ? AND state <> ?", prep.ID, true, models.CookCancelled).Find(&have).Error; err != nil {
		return nil, err
	}
	for _, c := range have {
		if c.RecipeID == rec.ID {
			return nil, ErrDuplicate
		}
	}
	if len(have) >= models.MaxPrepCooks {
		return nil, ErrTooMany
	}
	c := &models.Cook{OrganizationID: org, RecipeID: rec.ID, RecipeName: rec.Name, TaskID: prep.ID, Prep: true, Date: day,
		State: models.CookPlanned, CreatedByUserID: actor}
	if err := tx.Create(c).Error; err != nil {
		return nil, err
	}
	for i := 0; i < in.Packs; i++ {
		b := models.Batch{OrganizationID: org, CookID: c.ID, RecipeID: rec.ID, Label: rec.Name, Lang: rec.Lang, EatDate: day, Servings: in.PackServings,
			Place: in.Place, State: models.BatchPlanned, BeforeSalt: in.BeforeSalt || rec.Audience == "child", CreatedByUserID: actor}
		if err := tx.Create(&b).Error; err != nil {
			return nil, err
		}
	}
	end := prepEnd(tx, org, prep, day)
	for _, id := range eats {
		if err := addPrepPart(tx, prep, c, rec, id, end, actor); err != nil {
			return nil, err
		}
	}
	return c, retotalPrep(tx, c)
}

// addPrepPart — часть готовки дня заготовки в еду eatID: только после конца сессии (H1), детской — по kidDayOK (H3) и
// до соли (H4). Встаёт на место блюда того же типа (иначе — первого блюда): еду не готовят, в ней готовое.
func addPrepPart(tx *gorm.DB, prep *models.ScheduleTask, c *models.Cook, rec models.Recipe, eatID uint, end time.Time, actor *uint) error {
	eat, err := loadMeal(tx, c.OrganizationID, eatID)
	if err != nil {
		return err
	}
	if eat == nil {
		return ErrBadDay
	}
	eatDay, err := dateOf(tx, eat.ScheduleID)
	if err != nil {
		return err
	}
	if !models.AfterPrep(end, eatDay, eat.Time, clock.OrgLocation(tx, c.OrganizationID)) {
		return ErrBadDay
	}
	at, err := prepSlot(tx, eat, rec)
	if err != nil {
		return err
	}
	return addPart(tx, prep, c, rec, eatID, at, actor)
}

// prepSlot — какое блюдо еды заменит часть: то же блюдо, блюдо того же типа, иначе первое (нет блюд — добавится).
func prepSlot(tx *gorm.DB, eat *models.ScheduleTask, rec models.Recipe) (int, error) {
	list, err := slots(tx, eat)
	if err != nil || len(list) == 0 {
		return 0, err
	}
	for i, s := range list {
		if s.recipe == rec.ID {
			return i, nil
		}
	}
	if rec.DishTypeID != nil {
		for i, s := range list {
			if s.row != nil && s.row.DishTypeID != nil && *s.row.DishTypeID == *rec.DishTypeID {
				return i, nil
			}
		}
		for i, s := range list {
			if s.recipe == 0 {
				continue
			}
			var r models.Recipe
			if tx.Select("id", "dish_type_id").First(&r, s.recipe).Error == nil && r.DishTypeID != nil && *r.DishTypeID == *rec.DishTypeID {
				return i, nil
			}
		}
	}
	return 0, nil
}

// retotalPrep — «всего» задуманной готовки дня заготовки: пакеты и части (своей еды у неё нет).
func retotalPrep(tx *gorm.DB, c *models.Cook) error {
	var total models.Halves
	if err := tx.Model(&models.Batch{}).Select("COALESCE(SUM(servings_half), 0)::int").
		Where("cook_id = ? AND state <> ?", c.ID, models.BatchCancelled).Scan(&total).Error; err != nil {
		return err
	}
	if total == c.Total {
		return nil
	}
	c.Total = total
	return saveCook(tx, c.ID, map[string]any{"total_half": total})
}

// loadPrepCook — готовка дня заготовки дома.
func loadPrepCook(tx *gorm.DB, org, id uint) (*models.Cook, error) {
	var c models.Cook
	if err := tx.Where("organization_id = ? AND prep = ?", org, true).First(&c, id).Error; err != nil {
		return nil, err
	}
	return &c, nil
}

func prepParts(tx *gorm.DB, c *models.Cook) ([]models.Batch, error) {
	var list []models.Batch
	err := tx.Where("cook_id = ? AND state <> ?", c.ID, models.BatchCancelled).Order("id").Find(&list).Error
	return list, err
}

// RemovePrepCook — убрать задуманную готовку из дня заготовки: части отменяются, в еды возвращается своё.
func RemovePrepCook(tx *gorm.DB, org, id uint) error {
	c, err := loadPrepCook(tx, org, id)
	if err != nil {
		return err
	}
	if c.State != models.CookPlanned {
		return ErrAnswered
	}
	list, err := prepParts(tx, c)
	if err != nil {
		return err
	}
	if err := cancelAll(tx, list); err != nil {
		return err
	}
	return saveCook(tx, c.ID, map[string]any{"state": models.CookCancelled})
}

// PrepOptions — в какие еды можно положить часть готовки recipe дня заготовки taskID: после конца сессии, в ближайшие
// дни; детские — по kidDayOK (H3), солёное малышу — с пометкой Salty.
func PrepOptions(db *gorm.DB, org, taskID, recipe uint) (*models.ScheduleTask, []Option, error) {
	prep, day, err := loadPrep(db, org, taskID)
	if err != nil {
		return nil, nil, err
	}
	var rec models.Recipe
	if err := db.Where("organization_id = ?", org).First(&rec, recipe).Error; err != nil {
		return nil, nil, err
	}
	var tasks []models.ScheduleTask
	if err := db.Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND schedule_tasks.task_type = 'meal' AND schedule_tasks.completed = false AND ds.date >= ? AND ds.date < ?",
			org, day, clock.OrgToday(db, org).AddDate(0, 0, Days)).
		Preload("Recipes").Preload("Recipe").Order("ds.date, schedule_tasks.time, schedule_tasks.id").Find(&tasks).Error; err != nil {
		return nil, nil, err
	}
	end, loc := prepEnd(db, org, prep, day), clock.OrgLocation(db, org)
	freezer := kidFreezer(db, org, rec)
	out := []Option{}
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
		if !models.AfterPrep(end, d, t.Time, loc) || (kid && !kidDayOK(day, d, freezer)) {
			continue
		}
		at, err := prepSlot(db, t, rec)
		if err != nil {
			return nil, nil, err
		}
		s, ok, err := slotAt(db, t, at)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			continue // там готовое
		}
		o := Option{TaskID: t.ID, Date: d.Format(dateFormat), Time: t.Time, Meal: models.MealTitle(t.Title),
			Place: placeFor(org, rec, day, d, kid), Servings: slotServings(t, s), Kid: kid, Salty: kid && !rec.FeedsKid()}
		if !partOK(org, rec, o.Place, kid) {
			continue // П-3
		}
		if s.recipe != 0 && s.recipe != rec.ID {
			var r models.Recipe
			if db.Select("id", "name").First(&r, s.recipe).Error == nil {
				o.Replaces = r.Name
			}
		}
		out = append(out, o)
	}
	return prep, out, nil
}

// ── Отметка готовки ──────────────────────────────────────────────────────────

// PrepDone — готовку дня заготовки приготовили. yield — сколько вышло (nil — как задумали). Меньше задуманного — еды
// теряют источник с конца, детские последними; что осталось сверх еды, ложится в пакеты по порядку (лишние пакеты
// отменяются). Пакеты — в запас с «съесть до» от дня готовки, части в еды — приготовлены.
func PrepDone(tx *gorm.DB, org, id uint, yield *models.Halves) (*models.Cook, error) {
	c, err := loadPrepCook(tx, org, id)
	if err != nil {
		return nil, err
	}
	if yield != nil && *yield < 1 {
		return nil, ErrBadYield
	}
	if c.State == models.CookCancelled {
		return nil, gorm.ErrRecordNotFound
	}
	if c.State != models.CookPlanned {
		if yield == nil || (c.Yield == nil && *yield >= c.Total) || (c.Yield != nil && *c.Yield == *yield) {
			return c, nil // уже отметили так же
		}
		return nil, ErrAnswered
	}
	if c.Date.After(clock.OrgToday(tx, org)) {
		return nil, ErrNotPrepOK
	}
	list, err := prepParts(tx, c)
	if err != nil {
		return nil, err
	}
	var rec models.Recipe
	if err := tx.Limit(1).Find(&rec, c.RecipeID).Error; err != nil { // удалённый рецепт: сроки по умолчанию
		return nil, err
	}
	full := yield == nil || *yield >= c.Total
	var before *yieldUndo
	if !full {
		if before, err = snapshot(tx, c, rec); err != nil {
			return nil, err
		}
		if list, err = lose(tx, list, *yield); err != nil {
			return nil, err
		}
	}
	stored := forStock(tx, org, rec)
	for i := range list {
		b := &list[i]
		if b.EatTaskID != 0 {
			b.State = models.BatchCooked
			if err := save(tx, b); err != nil {
				return nil, err
			}
			continue
		}
		best := models.PackLimitIn(link(org), b.Place, c.Date, stored, b.BeforeSalt)
		if err := tx.Model(&models.Batch{}).Where("id = ?", b.ID).
			Updates(map[string]any{"state": models.BatchInStock, "best_before": best, "servings_half": b.Servings}).Error; err != nil {
			return nil, err
		}
	}
	now := clock.Now()
	c.State, c.CookedAt, c.Yield = models.CookCooked, &now, nil
	fields := map[string]any{"state": c.State, "cooked_at": now, "yield_half": nil}
	if !full {
		c.State, c.Yield = models.CookPartial, yield
		if err := before.finish(tx, c); err != nil {
			return nil, err
		}
		c.YieldUndo = before.json()
		fields["state"], fields["yield_half"], fields["yield_undo"] = c.State, *yield, c.YieldUndo
	}
	return c, saveCook(tx, c.ID, fields)
}

// lose — «вышло меньше»: еды теряют источник с конца плана, детские — последними, пока оставшиеся влезают в yield;
// остаток — в пакеты по порядку. Возвращает части, которые остались (у пакетов — новые порции).
func lose(tx *gorm.DB, list []models.Batch, yield models.Halves) ([]models.Batch, error) {
	meals, packs := []models.Batch{}, []models.Batch{}
	for _, b := range list {
		if b.EatTaskID != 0 {
			meals = append(meals, b)
		} else {
			packs = append(packs, b)
		}
	}
	ids := []uint{}
	for _, b := range meals {
		ids = append(ids, b.EatTaskID)
	}
	type at struct {
		kid  bool
		when string
	}
	key := map[uint]at{}
	if len(ids) > 0 {
		var rows []struct {
			ID     uint
			Time   string
			Date   time.Time
			ForKid bool
		}
		if err := tx.Model(&models.ScheduleTask{}).Select("schedule_tasks.id, schedule_tasks.time, ds.date, COALESCE(r.for_kid, false) AS for_kid").
			Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
			Joins("LEFT JOIN routines r ON r.id = schedule_tasks.routine_id").
			Where("schedule_tasks.id IN ?", ids).Scan(&rows).Error; err != nil {
			return nil, err
		}
		for _, r := range rows {
			key[r.ID] = at{kid: r.ForKid, when: r.Date.Format(dateFormat) + " " + r.Time}
		}
	}
	// Порядок потери: взрослые с конца, потом детские с конца.
	sort.SliceStable(meals, func(i, j int) bool {
		a, b := key[meals[i].EatTaskID], key[meals[j].EatTaskID]
		if a.kid != b.kid {
			return !a.kid
		}
		return a.when > b.when
	})
	var sum models.Halves
	for _, b := range meals {
		sum += b.Servings
	}
	kept := []models.Batch{}
	for i := range meals {
		if sum > yield {
			sum -= meals[i].Servings
			if err := cancelUncooked(tx, &meals[i]); err != nil {
				return nil, err
			}
			continue
		}
		kept = append(kept, meals[i])
	}
	left := yield - sum
	slices.SortStableFunc(packs, func(a, b models.Batch) int { return isBase(b) - isBase(a) }) // отложенные для блюда теряем последними
	for i := range packs {
		b := &packs[i]
		if left <= 0 {
			if err := cancelUncooked(tx, b); err != nil {
				return nil, err
			}
			continue
		}
		if b.Servings > left {
			b.Servings = left
		}
		left -= b.Servings
		kept = append(kept, *b)
	}
	return kept, nil
}

// cancelUncooked — отменить задуманную часть, которой не готовили: и когда время готовки уже прошло, порцией без еды
// (П-4) она не становится.
func cancelUncooked(tx *gorm.DB, b *models.Batch) error { return cancelHow(tx, b, false, false) }

// forStock — рецепт со сроками для новой заготовки: есть вакууматор — морозилка по сроку в вакууме.
func forStock(tx *gorm.DB, org uint, rec models.Recipe) models.Recipe {
	if rec.FreezerMonthsVacuum == nil {
		return rec
	}
	return rec.InVacuum(models.LoadKitchen(tx, org).HasVacuum())
}

// PrepUndo — снять отметку готовки дня заготовки (ошибся): пакеты снова задуманы, части — тоже. Нельзя, если пакет
// уже съели, выбросили или отдали в еду (ErrPackUsed), или из-за «вышло меньше» еда вернула своё (ErrPartial).
// Те же условия приложению говорит models.PrepCanUndo.
func PrepUndo(tx *gorm.DB, org, id uint) (*models.Cook, error) {
	c, err := loadPrepCook(tx, org, id)
	if err != nil {
		return nil, err
	}
	switch c.State {
	case models.CookPlanned:
		return c, nil
	case models.CookCancelled:
		return nil, gorm.ErrRecordNotFound
	}
	var prep models.ScheduleTask
	if tx.Select("id", "completed").First(&prep, c.TaskID).Error == nil && prep.Completed {
		return nil, ErrCompleted // сначала снять отметку дня заготовки
	}
	if c.State == models.CookPartial && c.YieldUndo == "" {
		return nil, ErrPartial
	}
	if c.YieldUndo != "" { // сначала — ответ «Вышло N»
		if c, err = revertYield(tx, c); errors.Is(err, ErrUndoUnsafe) {
			return nil, ErrPackUsed
		}
		if err != nil || c.State == models.CookPlanned {
			return c, err
		}
	}
	list, err := prepParts(tx, c)
	if err != nil {
		return nil, err
	}
	if !models.PrepLies(list) {
		return nil, ErrPackUsed
	}
	for _, b := range list {
		if err := tx.Model(&models.Batch{}).Where("id = ?", b.ID).
			Updates(map[string]any{"state": models.BatchPlanned, "best_before": nil}).Error; err != nil {
			return nil, err
		}
	}
	c.State, c.CookedAt = models.CookPlanned, nil
	return c, saveCook(tx, c.ID, map[string]any{"state": c.State, "cooked_at": nil})
}

// ── Перенос дня заготовки ────────────────────────────────────────────────────

// FollowPrep — день заготовки регулярной routineID перенесли («Перенести на завтра») или вернули: задуманные готовки
// задач from переходят в его задачу в день date. Части на еду раньше конца новой сессии (H1) и детские, которым новый
// день не подходит (kidDayOK, H3), отменяются — там снова своё блюдо. Задачи в этот день нет — готовки остаются как были (Sync их отменит).
func FollowPrep(tx *gorm.DB, org, routineID uint, from []uint, date time.Time) error {
	if len(from) == 0 {
		return nil
	}
	var prep models.ScheduleTask
	err := tx.Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND schedule_tasks.routine_id = ? AND schedule_tasks.task_type = ? AND ds.date = ? AND schedule_tasks.completed = false",
			org, routineID, models.TaskPrep, date).First(&prep).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var cooks []models.Cook
	if err := tx.Where("organization_id = ? AND prep = ? AND state = ? AND task_id IN ?", org, true, models.CookPlanned, from).
		Find(&cooks).Error; err != nil {
		return err
	}
	return followCooks(tx, &prep, cooks, date)
}

// MovedPrep — задачу дня заготовки prepID переставили на день date (переехала сама строка): за ней идут её задуманные
// готовки и их части.
func MovedPrep(tx *gorm.DB, org, prepID uint, date time.Time) error {
	prep, _, err := loadPrep(tx, org, prepID)
	if err != nil {
		return err
	}
	cooks, err := PlannedPrep(tx, org, prepID)
	if err != nil {
		return err
	}
	return followCooks(tx, prep, cooks, date)
}

// followCooks — общий хвост FollowPrep и MovedPrep: задуманные готовки cooks — в задаче prep дня date. Обновляет день и
// место частей; часть, которой новый день не подходит, отменяется, и в еду возвращается её блюдо. Еду, которая уже
// прошла или отмечена, не трогаем: из готовки она уходит, а блюдо в ней остаётся (H8).
func followCooks(tx *gorm.DB, prep *models.ScheduleTask, cooks []models.Cook, date time.Time) error {
	org := prep.OrganizationID
	end, loc := prepEnd(tx, org, prep, date), clock.OrgLocation(tx, org)
	kidStock := models.KidStockOn(tx, org)
	for i := range cooks {
		c := &cooks[i]
		var rec models.Recipe
		if err := tx.Where("organization_id = ?", org).Limit(1).Find(&rec, c.RecipeID).Error; err != nil {
			return err
		}
		// Собранные покупки едут с готовкой: в новом дне их могли ещё не собирать.
		meal := menu.MealLabel(prep.Title)
		moved, stay, err := prepShares(tx, c, meal)
		if err != nil {
			return err
		}
		if err := shopping.Follow(tx, org, c.RecipeID, meal, clock.Day(c.Date.UTC()), date, moved, stay); err != nil {
			return err
		}
		c.TaskID, c.Date = prep.ID, date
		if err := saveCook(tx, c.ID, map[string]any{"task_id": prep.ID, "date": date}); err != nil {
			return err
		}
		list, err := prepParts(tx, c)
		if err != nil {
			return err
		}
		for j := range list {
			b := &list[j]
			if b.EatTaskID == 0 {
				// Заготовка без еды. Бронь основы (BaseTaskID) едет с ней: годится ли блюду новый день, решает syncBases в
				// SyncTx следом (блюдо раньше конца готовки или срок вышел — бронь снимается).
				if err := tx.Model(&models.Batch{}).Where("id = ?", b.ID).Update("eat_date", date).Error; err != nil {
					return err
				}
				continue
			}
			eat, err := loadMeal(tx, org, b.EatTaskID)
			if err != nil {
				return err
			}
			where, fits := "", false
			if eat != nil {
				kid, err := forKid(tx, eat)
				if err != nil {
					return err
				}
				where, fits = PrepPlace(org, rec, date, end, b.EatDate, eat.Time, kid, kidStock, loc)
			}
			if !fits {
				gone := eat != nil && mealPassed(tx, org, eat, b.EatDate)
				if err := cancelHow(tx, b, gone, false); err != nil {
					return err
				}
				continue
			}
			b.Place = where
			if err := tx.Model(&models.Batch{}).Where("id = ?", b.ID).Update("place", b.Place).Error; err != nil {
				return err
			}
		}
		if err := retotalPrep(tx, c); err != nil {
			return err
		}
	}
	return nil
}

// prepShares — сколько порций в готовке c и в других готовках впрок того же рецепта в тот же день, названных так же:
// в покупках у них одна запись.
func prepShares(tx *gorm.DB, c *models.Cook, meal string) (own, others models.Halves, err error) {
	var rows []struct {
		ID    uint
		Title string
		Sum   models.Halves
	}
	err = tx.Raw(`SELECT k.id, st.title, SUM(b.servings_half)::int AS sum FROM cooks k
		JOIN batches b ON b.cook_id = k.id AND b.state <> ? LEFT JOIN schedule_tasks st ON st.id = k.task_id
		WHERE k.organization_id = ? AND k.prep AND k.recipe_id = ? AND k.date = ? AND k.state <> ? GROUP BY k.id, st.title`,
		models.BatchCancelled, c.OrganizationID, c.RecipeID, clock.Day(c.Date.UTC()), models.CookCancelled).Scan(&rows).Error
	for _, r := range rows {
		if r.ID == c.ID {
			own = r.Sum
		} else if menu.MealLabel(r.Title) == meal {
			others += r.Sum
		}
	}
	return own, others, err
}

// PrepPlace — где лежит часть рецепта rec, приготовленная в день заготовки cook (кончится в end), до еды дня eatDate в
// eatAt; ok=false — этой еде она не подходит: еда раньше конца готовки (H1), детская позже срока (H3), блюдо не
// морозится.
func PrepPlace(org uint, rec models.Recipe, cook, end, eatDate time.Time, eatAt string, kid, kidStock bool, loc *time.Location) (string, bool) {
	where := placeFor(org, rec, cook, eatDate, kid)
	return where, models.AfterPrep(end, eatDate, eatAt, loc) && (!kid || kidDayOK(cook, eatDate, kidStock && rec.FreezerOK)) &&
		partOK(org, rec, where, kid)
}

// PlannedPrep — задуманные готовки задачи дня заготовки prepID.
func PlannedPrep(tx *gorm.DB, org, prepID uint) ([]models.Cook, error) {
	var cooks []models.Cook
	err := tx.Where("organization_id = ? AND prep = ? AND state = ? AND task_id = ?", org, true, models.CookPlanned, prepID).
		Order("id").Find(&cooks).Error
	return cooks, err
}

// CancelPrepCooks — дня заготовки не будет: его задуманные готовки cooks отменяются (и когда их время уже прошло — их
// не готовили), в еды возвращается своё, заготовок не будет. Возвращает части в еды, которые остались без источника;
// прошедшую и отмеченную еду не трогаем.
func CancelPrepCooks(tx *gorm.DB, org uint, cooks []models.Cook) ([]models.Batch, error) {
	var lost []models.Batch
	for i := range cooks {
		list, err := prepParts(tx, &cooks[i])
		if err != nil {
			return nil, err
		}
		for j := range list {
			b := &list[j]
			if err := freeBase(tx, b); err != nil { // блюдо из этой основы снова готовят целиком
				return nil, err
			}
			gone := false
			if b.EatTaskID != 0 {
				eat, err := loadMeal(tx, org, b.EatTaskID)
				if err != nil {
					return nil, err
				}
				if gone = eat == nil || mealPassed(tx, org, eat, b.EatDate); !gone {
					lost = append(lost, *b)
				}
			}
			if err := cancelHow(tx, b, gone, false); err != nil {
				return nil, err
			}
		}
		if err := saveCook(tx, cooks[i].ID, map[string]any{"state": models.CookCancelled}); err != nil {
			return nil, err
		}
	}
	return lost, nil
}

// AddPrepPart — часть уже задуманной готовки дня заготовки cookID в еду eatID. Нужна плану недели (задача 09): день
// еды заводится позже дня заготовки, и часть встаёт, когда еда появилась. Правила те же, что у AddPrepCook.
func AddPrepPart(tx *gorm.DB, org, cookID, eatID uint) error {
	c, err := loadPrepCook(tx, org, cookID)
	if err != nil {
		return err
	}
	if c.State != models.CookPlanned {
		return ErrCompleted
	}
	prep, day, err := loadPrep(tx, org, c.TaskID)
	if err != nil {
		return err
	}
	var rec models.Recipe
	if err := tx.Where("organization_id = ?", org).First(&rec, c.RecipeID).Error; err != nil {
		return err
	}
	if err := addPrepPart(tx, prep, c, rec, eatID, prepEnd(tx, org, prep, day), nil); err != nil {
		return err
	}
	return retotalPrep(tx, c)
}
