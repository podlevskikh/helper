package batches

import (
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipelog"
)

// Запас (задача 06; PRD автоплана: словарь «Пакет запаса», H2–H5, 6.6, 10 «Запас»). Пакет — часть готовки без еды
// (eat_task_id пусто) со сроком «съесть до». «В еду» и «Из запаса» отдают пакет блюду еды целиком — дальше он живёт
// как готовая часть: «Достать из морозилки» накануне, еду отметили — съеден. Сняли с еды (отменили, заменили блюдо,
// убрали еду) — пакет возвращается в запас, а не пропадает. Правила хранения — models/stock.go.

// Ошибки запаса — машинные коды ответа (вместе с models.Err*).
var (
	ErrRecipeGone = errors.New("recipe_gone")  // рецепт пакета удалили: в еду его не поставить, только «Съели» или «Выбросили»
	ErrBadPlace   = errors.New("bad_place")    // место — fridge или freezer
	ErrBadState   = errors.New("bad_state")    // закрыть можно только как eaten или discarded
	ErrPackInMeal = errors.New("pack_in_meal") // пакет уже в еде: закрыть его — правка меню (manage_schedule), 403
	ErrNoName     = errors.New("bad_input")    // пакет без рецепта — нужно название
)

// PackIn — пакет, который кладут руками («+ Пакет»).
type PackIn struct {
	RecipeID   uint // 0 — пакет «просто с названием» (покупное): тогда Label обязателен
	Servings   models.Halves
	Place      string
	BestBefore *time.Time // пусто — самый долгий срок по правилам; у покупного (без рецепта) — «Годен до» с упаковки
	BeforeSalt bool
	Label      string // пусто — название рецепта
	DishTypeID *uint  // тип блюда покупного (NEW-06); у рецепта — тип рецепта
	MealRole   string // whole | needs_side | пусто
}

// Роль готовой еды в приёме пищи (NEW-06).
const (
	RoleWhole     = "whole"
	RoleNeedsSide = "needs_side"
)

// ErrBadRole — роль — whole или needs_side.
var ErrBadRole = errors.New("bad_meal_role")

// AddPack кладёт пакет в запас: готовка «положили руками» и пакет без еды.
func AddPack(tx *gorm.DB, org uint, in PackIn, actor *uint) (*models.Batch, error) {
	if in.Place != models.PlaceFridge && in.Place != models.PlaceFreezer {
		return nil, ErrBadPlace
	}
	label := strings.TrimSpace(in.Label)
	lang := models.AuthorLangPtr(tx, actor) // подпись пакета написал человек
	var rec models.Recipe
	switch {
	case in.RecipeID != 0:
		if err := tx.Where("organization_id = ?", org).First(&rec, in.RecipeID).Error; err != nil {
			return nil, err
		}
		if label == "" || label == rec.Name {
			label, lang = rec.Name, rec.Lang // название рецепта — на языке рецепта
		}
	case label == "":
		return nil, ErrNoName
	}
	if err := models.CheckPlace(in.Place, rec); err != nil {
		return nil, err
	}
	today := clock.OrgToday(tx, org)
	window := link(org) && rec.ID != 0
	stored := forStock(tx, org, rec)
	best := models.PackLimitIn(window, in.Place, today, stored, in.BeforeSalt)
	if in.BestBefore != nil {
		best = clock.Day(*in.BestBefore)
	}
	check := models.CheckBestBeforeIn(window, in.Place, today, best, stored, in.BeforeSalt)
	if in.BestBefore != nil && rec.ID == 0 { // покупное: «Годен до» с упаковки сильнее правил хранения (задача 15)
		check = models.CheckBoughtBestBefore(today, best)
	}
	if check != nil {
		return nil, check
	}
	now := clock.Now()
	c := models.Cook{OrganizationID: org, RecipeID: rec.ID, RecipeName: label, Date: today, Total: in.Servings,
		State: models.CookCooked, CookedAt: &now, CreatedByUserID: actor}
	if rec.ID != 0 {
		c.RecipeName = rec.Name
	}
	if err := tx.Create(&c).Error; err != nil {
		return nil, err
	}
	if in.MealRole != "" && in.MealRole != RoleWhole && in.MealRole != RoleNeedsSide {
		return nil, ErrBadRole
	}
	b := models.Batch{OrganizationID: org, CookID: c.ID, RecipeID: rec.ID, Label: label, EatDate: today, Servings: in.Servings,
		Place: in.Place, State: models.BatchInStock, BestBefore: &best, BeforeSalt: in.BeforeSalt, Manual: true, CreatedByUserID: actor,
		Lang: lang, MealRole: in.MealRole}
	if rec.ID == 0 && in.DishTypeID != nil {
		var n int64
		if err := tx.Model(&models.DishType{}).Where("id = ? AND organization_id = ?", *in.DishTypeID, org).Count(&n).Error; err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, gorm.ErrRecordNotFound
		}
		b.DishTypeID = in.DishTypeID
	}
	if err := tx.Create(&b).Error; err != nil {
		return nil, err
	}
	return &b, nil
}

// PackView — пакет на экране «Запас».
type PackView struct {
	ID         uint          `json:"id"`
	RecipeID   uint          `json:"recipe_id"`
	Label      string        `json:"label"`
	Servings   models.Halves `json:"servings"`
	Place      string        `json:"place"`
	State      string        `json:"state"`
	BestBefore string        `json:"best_before"`
	BeforeSalt bool          `json:"before_salt"`
	Manual     bool          `json:"manual"`
	Made       string        `json:"made"`                // когда положили (день готовки)
	ThawedAt   *time.Time    `json:"thawed_at,omitempty"` // достали из морозилки
	Expired    bool          `json:"expired"`             // срок вышел: только «Выбросили»
	RecipeGone bool          `json:"recipe_gone,omitempty"`
	// В какую еду отдан (пусто — лежит без еды).
	EatTaskID uint   `json:"eat_task_id,omitempty"`
	EatDate   string `json:"eat_date,omitempty"`
	EatTime   string `json:"eat_time,omitempty"`
	EatMeal   string `json:"eat_meal,omitempty"`
	// Заготовка отложена для блюда этой еды как основа: рецепт блюда. Сама она в еде не стоит.
	ForRecipeID uint   `json:"for_recipe_id,omitempty"`
	Lang        string `json:"lang,omitempty"` // язык подписи пакета (models/lang.go); нет — неизвестен
	// Детская порция не съедена к 18:00 второго дня (П-1, дома пачки): to_adult — во взрослую еду OfferMeal,
	// discard — взрослой еды в окне нет, только «Выбросить».
	// Готовая еда (NEW-06): тип блюда и роль; NeedsType — покупное без типа: план его в меню не поставит, админу
	// подсказка «Пельмени без типа — указать, чтобы поставить в меню?».
	DishTypeID *uint       `json:"dish_type_id,omitempty"`
	MealRole   string      `json:"meal_role,omitempty"`
	NeedsType  bool        `json:"needs_type,omitempty"`
	Offer      string      `json:"offer,omitempty"`
	OfferMeal  *PackOption `json:"offer_meal,omitempty"`
}

// Stock — пакеты, которые сейчас лежат: в запасе и отданные в еду, которую ещё не съели. Порядок — как их брать:
// «съесть до» ↑, положили ↑, id ↑.
func Stock(db *gorm.DB, org uint) ([]PackView, error) {
	var list []models.Batch
	if err := db.Where("organization_id = ? AND best_before IS NOT NULL AND (state IN ? OR (state IN ? AND eat_task_id IS NOT NULL))",
		org, []string{models.BatchInStock, models.BatchBase}, []string{models.BatchPlanned, models.BatchCooked}).Find(&list).Error; err != nil {
		return nil, err
	}
	cooks, err := models.CooksOf(db, list)
	if err != nil {
		return nil, err
	}
	recipes, tasks := []uint{}, []uint{}
	for _, b := range list {
		recipes = append(recipes, b.RecipeID)
		if b.EatTaskID != 0 {
			tasks = append(tasks, b.EatTaskID)
		}
		if b.BaseTaskID != nil {
			tasks = append(tasks, *b.BaseTaskID)
		}
	}
	live := map[uint]bool{}
	var ids []uint
	if err := db.Model(&models.Recipe{}).Where("id IN ? AND organization_id = ?", recipes, org).Pluck("id", &ids).Error; err != nil {
		return nil, err
	}
	for _, id := range ids {
		live[id] = true
	}
	meals := map[uint]models.ScheduleTask{}
	if len(tasks) > 0 {
		var ts []models.ScheduleTask
		if err := db.Select("id", "schedule_id", "title", "time").Where("id IN ?", tasks).Find(&ts).Error; err != nil {
			return nil, err
		}
		for _, t := range ts {
			meals[t.ID] = t
		}
	}
	now, loc := clock.Now(), clock.OrgLocation(db, org)
	out := make([]PackView, 0, len(list))
	for _, b := range list {
		v := PackView{ID: b.ID, RecipeID: b.RecipeID, Label: b.Label, Servings: b.Servings, Place: b.Place, State: b.State,
			BestBefore: b.BestBefore.Format(dateFormat), BeforeSalt: b.BeforeSalt, Manual: b.Manual,
			Made: cooks[b.CookID].Date.Format(dateFormat), ThawedAt: b.ThawedAt, RecipeGone: b.RecipeID != 0 && !live[b.RecipeID],
			Expired: models.PackExpired(b, now, loc), Lang: models.LangStr(b.Lang), DishTypeID: b.DishTypeID, MealRole: b.MealRole,
			NeedsType: link(org) && b.RecipeID == 0 && b.DishTypeID == nil && b.State == models.BatchInStock}
		if t, ok := meals[b.EatTaskID]; ok {
			v.EatTaskID, v.EatDate, v.EatTime, v.EatMeal = t.ID, b.EatDate.Format(dateFormat), t.Time, models.MealTitle(t.Title)
		}
		if k, ok := baseOf(&b); ok && b.State == models.BatchBase { // прежнее приложение покажет «отдано еде»
			v.State, v.ForRecipeID = models.BatchCooked, k.recipe
			if t, ok := meals[k.task]; ok {
				day, err := dateOf(db, t.ScheduleID)
				if err != nil {
					return nil, err
				}
				v.EatTaskID, v.EatDate, v.EatTime, v.EatMeal = t.ID, day.Format(dateFormat), t.Time, models.MealTitle(t.Title)
			}
		}
		if made := cooks[b.CookID].Date; link(org) && b.State == models.BatchInStock && b.BeforeSalt && b.Place == models.PlaceFridge &&
			b.ThawedAt == nil && b.RecipeID != 0 && !now.Before(models.KidOfferAt(made, loc)) {
			o, err := kidOffer(db, org, &b, made)
			if err != nil {
				return nil, err
			}
			v.Offer, v.OfferMeal = OfferDiscard, o
			if o != nil {
				v.Offer = OfferToAdult
			}
		}
		out = append(out, v)
	}
	sortPacks(out)
	return out, nil
}

func sortPacks(l []PackView) {
	less := func(a, b PackView) bool {
		if a.BestBefore != b.BestBefore {
			return a.BestBefore < b.BestBefore
		}
		if a.Made != b.Made {
			return a.Made < b.Made
		}
		return a.ID < b.ID
	}
	for i := 1; i < len(l); i++ {
		for j := i; j > 0 && less(l[j], l[j-1]); j-- {
			l[j], l[j-1] = l[j-1], l[j]
		}
	}
}

// loadPack — пакет дома (не часть «на два раза»).
func loadPack(tx *gorm.DB, org, id uint) (*models.Batch, error) {
	var b models.Batch
	if err := tx.Where("organization_id = ? AND best_before IS NOT NULL", org).First(&b, id).Error; err != nil {
		return nil, err
	}
	return &b, nil
}

// lockPack — то же с блокировкой строки до конца транзакции: заведение дня (ClaimPack) не возьмёт его параллельно.
func lockPack(tx *gorm.DB, org, id uint) (*models.Batch, error) {
	return loadPack(tx.Clauses(clause.Locking{Strength: "UPDATE"}), org, id)
}

// HasPack — пакет есть в этом доме (чужой — 404 раньше проверки тела запроса).
func HasPack(db *gorm.DB, org, id uint) bool {
	_, err := loadPack(db, org, id)
	return err == nil
}

// ClosePack — «Съели» или «Выбросили». Пакет, отданный в еду, сначала возвращается в запас (в еде — снова прежнее блюдо);
// это правка меню, поэтому только canPlan (manage_schedule), помощнику — ErrPackInMeal. Просроченный — только «Выбросили».
func ClosePack(tx *gorm.DB, org, id uint, state string, canPlan bool) (*models.Batch, error) {
	if err := SyncTx(tx, org); err != nil { // еду только что отметили — пакет уже съеден, а не «в еде»
		return nil, err
	}
	b, err := lockPack(tx, org, id) // чужой или нет — 404 раньше разбора тела
	if err != nil {
		return nil, err
	}
	if state != models.BatchEaten && state != models.BatchDiscarded {
		return nil, ErrBadState
	}
	switch {
	case b.State == models.BatchCooked || b.State == models.BatchPlanned || b.State == models.BatchBase:
		if !canPlan {
			return nil, ErrPackInMeal
		}
	case b.State != models.BatchInStock:
		return nil, models.ErrPackTaken
	}
	if state == models.BatchEaten && models.PackExpired(*b, clock.Now(), clock.OrgLocation(tx, org)) {
		return nil, models.ErrExpired
	}
	if b.BaseTaskID != nil { // отложена для блюда: оно остаётся, основу ему подберёт сверка
		if err := freeBase(tx, b); err != nil {
			return nil, err
		}
	}
	if b.State != models.BatchInStock {
		if err := release(tx, b); err != nil {
			return nil, err
		}
	}
	upd := map[string]any{"state": state}
	if state == models.BatchDiscarded {
		upd["discarded_at"] = clock.Now()
	}
	res := tx.Model(&models.Batch{}).Where("id = ? AND state = ?", b.ID, models.BatchInStock).Updates(upd)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, models.ErrPackTaken
	}
	b.State = state
	return b, nil
}

// release — пакет снова в запасе: еда, куда его отдали, получает прежнее блюдо (если её не отметили), «Достать» уходит.
func release(tx *gorm.DB, b *models.Batch) error {
	if b.EatTaskID != 0 {
		eat, err := loadMeal(tx, b.OrganizationID, b.EatTaskID)
		if err != nil {
			return err
		}
		if eat != nil && holds(tx, eat, b) && !eat.Completed {
			if err := restore(tx, eat, b); err != nil {
				return err
			}
		}
	}
	if err := tx.Model(&models.TaskDish{}).Where("batch_id = ?", b.ID).Update("batch_id", nil).Error; err != nil {
		return err
	}
	if err := dropThaw(tx, b); err != nil {
		return err
	}
	b.EatTaskID, b.Position, b.PrevRecipeID, b.EatAdded, b.State, b.ThawTaskID, b.ThawUserID = 0, nil, nil, false, models.BatchInStock, nil, nil
	return tx.Model(&models.Batch{}).Where("id = ?", b.ID).Updates(map[string]any{"eat_task_id": nil, "position": nil,
		"prev_recipe_id": nil, "eat_added": false, "state": models.BatchInStock, "thaw_task_id": nil, "thaw_user_id": nil}).Error
}

// packMeal — еда как место для пакета.
func packMeal(tx *gorm.DB, org uint, t *models.ScheduleTask, day time.Time) models.PackMeal {
	kid := false
	if t.RoutineID != nil {
		var r models.Routine
		if tx.Select("id", "for_kid").Where("organization_id = ?", org).First(&r, *t.RoutineID).Error == nil {
			kid = r.ForKid
		}
	}
	return models.PackMeal{Date: day, Time: t.Time, ForKid: kid, Loc: clock.OrgLocation(tx, org)}
}

// fits — пакет b можно отдать в еду t (день day): еда не отмечена и не прошла, ближайшие дни, правила хранения.
func fits(tx *gorm.DB, org uint, b *models.Batch, t *models.ScheduleTask, day time.Time) error {
	today := clock.OrgToday(tx, org)
	switch {
	case t.Completed:
		return ErrCompleted
	case day.Before(today):
		return ErrPast
	case !day.Before(today.AddDate(0, 0, Days)) && !(PlanDay != nil && PlanDay(tx, org, day)):
		return ErrBadDay
	}
	if b.RecipeID != 0 {
		var n int64
		if err := tx.Model(&models.Recipe{}).Where("id = ? AND organization_id = ?", b.RecipeID, org).Count(&n).Error; err != nil {
			return err
		}
		if n == 0 {
			return ErrRecipeGone
		}
	}
	m := packMeal(tx, org, t, day)
	return models.PackFits(asAdult(tx, org, b, m), m, clock.Now(), models.KidStockOn(tx, org))
}

// asAdult — детская порция из холодильника во взрослую еду (П-1, CR-03): в домах пачки её срок — взрослое окно
// рецепта от дня готовки, а не «до завтра». Иначе — пакет как есть.
func asAdult(tx *gorm.DB, org uint, b *models.Batch, m models.PackMeal) models.Batch {
	out := *b
	if m.ForKid || !b.BeforeSalt || b.Place != models.PlaceFridge || b.ThawedAt != nil || b.RecipeID == 0 || !link(org) {
		return out
	}
	var rec models.Recipe
	var c models.Cook
	if tx.Where("organization_id = ?", org).First(&rec, b.RecipeID).Error != nil || tx.Select("id", "date").First(&c, b.CookID).Error != nil {
		return out
	}
	if by := adultEatBy(rec, c.Date); b.BestBefore == nil || by.After(*b.BestBefore) {
		out.BestBefore = &by
	}
	return out
}

// Предложения по детской порции (PackView.Offer).
const (
	OfferToAdult = "to_adult" // поставить во взрослую еду (OfferMeal)
	OfferDiscard = "discard"  // взрослой еды в окне нет: только «Выбросить»
)

// kidOffer — детская порция в холодильнике, которую не съели к 18:00 второго дня (П-1): первая взрослая еда, куда
// её можно поставить в окне взрослых; nil — некуда (тогда «Выбросить»). Только дома пачки.
func kidOffer(db *gorm.DB, org uint, b *models.Batch, made time.Time) (*PackOption, error) {
	var rec models.Recipe
	if err := db.Where("organization_id = ?", org).Limit(1).Find(&rec, b.RecipeID).Error; err != nil || rec.ID == 0 || rec.IsBase() {
		return nil, err
	}
	today := clock.OrgToday(db, org)
	last := clock.Day(adultEatBy(rec, made))
	if last.Before(today) {
		return nil, nil
	}
	var tasks []models.ScheduleTask
	if err := db.Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND schedule_tasks.task_type = 'meal' AND schedule_tasks.completed = false AND ds.date >= ? AND ds.date <= ?",
			org, today, last).
		Preload("Recipes").Preload("Recipe").Order("ds.date, schedule_tasks.time, schedule_tasks.id").Find(&tasks).Error; err != nil {
		return nil, err
	}
	for i := range tasks {
		t := &tasks[i]
		day, err := dateOf(db, t.ScheduleID)
		if err != nil {
			return nil, err
		}
		if kid, err := forKid(db, t); err != nil || kid {
			if err != nil {
				return nil, err
			}
			continue
		}
		if passed(db, org, day, t.Time) || fits(db, org, b, t, day) != nil {
			continue
		}
		// Детская порция во взрослую еду добавляется своим блюдом (макет A4, kidToAdult): место по типу не ищем,
		// «вместо» не говорим; еду, где взрослые едят это же блюдо, пропускаем.
		if has(t, b.RecipeID) {
			continue
		}
		return &PackOption{TaskID: t.ID, Date: day.Format(dateFormat), Time: t.Time, Meal: models.MealTitle(t.Title)}, nil
	}
	return nil, nil
}

// PackOption — еда, в которую можно отдать пакет.
type PackOption struct {
	TaskID   uint   `json:"task_id"`
	Date     string `json:"date"`
	Time     string `json:"time"`
	Meal     string `json:"meal"`
	ForKid   bool   `json:"for_kid,omitempty"`
	Replaces string `json:"replaces,omitempty"` // вместо какого блюда; пусто — добавится
	// Почему нельзя (код models.Err*); пусто — можно.
	Blocked string `json:"blocked,omitempty"`
}

// PackMeals — еда ближайших дней для «В еду…»: подходящие и те, куда нельзя, с причиной (малышу, срок).
func PackMeals(db *gorm.DB, org, id uint) ([]PackOption, error) {
	b, err := loadPack(db, org, id)
	if err != nil {
		return nil, err
	}
	if b.State != models.BatchInStock {
		return nil, models.ErrPackTaken
	}
	today := clock.OrgToday(db, org)
	var tasks []models.ScheduleTask
	if err := db.Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND schedule_tasks.task_type = 'meal' AND schedule_tasks.completed = false AND ds.date >= ? AND ds.date < ?",
			org, today, today.AddDate(0, 0, Days)).
		Preload("Recipes").Preload("Recipe").Order("ds.date, schedule_tasks.time, schedule_tasks.id").Find(&tasks).Error; err != nil {
		return nil, err
	}
	out := []PackOption{}
	for i := range tasks {
		t := &tasks[i]
		day, err := dateOf(db, t.ScheduleID)
		if err != nil {
			return nil, err
		}
		m := packMeal(db, org, t, day)
		o := PackOption{TaskID: t.ID, Date: day.Format(dateFormat), Time: t.Time, Meal: models.MealTitle(t.Title), ForKid: m.ForKid}
		s, err := packSlot(db, t, b.RecipeID, 0)
		if err != nil {
			if !errors.Is(err, ErrReady) {
				return nil, err
			}
			o.Blocked = ErrReady.Error()
		} else if s.recipe != 0 && s.recipe != b.RecipeID {
			var r models.Recipe
			if db.Select("id", "name").First(&r, s.recipe).Error == nil {
				o.Replaces = r.Name
			}
		}
		if o.Blocked == "" {
			if err := fits(db, org, b, t, day); err != nil {
				o.Blocked = err.Error()
			}
		}
		out = append(out, o)
	}
	return out, nil
}

// TaskPacks — «Из запаса» в еде: пакеты, которые сюда можно поставить (старые первыми).
func TaskPacks(db *gorm.DB, org, taskID uint) ([]PackView, error) {
	t, err := loadMeal(db, org, taskID)
	if err != nil {
		return nil, err
	}
	if t == nil {
		return nil, gorm.ErrRecordNotFound
	}
	day, err := dateOf(db, t.ScheduleID)
	if err != nil {
		return nil, err
	}
	all, err := Stock(db, org)
	if err != nil {
		return nil, err
	}
	out := []PackView{}
	for _, v := range all {
		if v.State != models.BatchInStock {
			continue
		}
		b, err := loadPack(db, org, v.ID)
		if err != nil {
			return nil, err
		}
		if fits(db, org, b, t, day) == nil {
			out = append(out, v)
		}
	}
	return out, nil
}

// packSlot — блюдо еды t, вместо которого встанет пакет рецепта recipe. replace — блюдо, которое назвали («Из запаса»
// у этого блюда); 0 — это же блюдо, иначе первое того же типа, иначе пакет добавится. Готовое заменить нельзя.
func packSlot(tx *gorm.DB, t *models.ScheduleTask, recipe, replace uint) (slot, error) {
	list, err := slots(tx, t)
	if err != nil {
		return slot{}, err
	}
	pick := -1
	if replace != 0 {
		for i, s := range list {
			if s.recipe == replace {
				pick = i
			}
		}
		if pick < 0 {
			return slot{}, ErrNotInMeal
		}
	}
	for i, s := range list {
		if pick < 0 && recipe != 0 && s.recipe == recipe {
			pick = i
		}
	}
	if pick < 0 && recipe != 0 {
		var rec models.Recipe
		if err := tx.Select("id", "dish_type_id").First(&rec, recipe).Error; err == nil && rec.DishTypeID != nil {
			for i, s := range list {
				var typ *uint
				if s.recipe != 0 {
					var r models.Recipe
					if tx.Select("id", "dish_type_id").First(&r, s.recipe).Error == nil {
						typ = r.DishTypeID
					}
				} else if s.row != nil {
					typ = s.row.DishTypeID
				}
				if typ != nil && *typ == *rec.DishTypeID {
					pick = i
					break
				}
			}
		}
	}
	if pick < 0 {
		return slot{}, nil
	}
	if list[pick].recipe != 0 {
		if b, err := eatBatch(tx, t.ID, list[pick].recipe); err != nil || b != nil {
			return slot{}, errors.Join(err, boolErr(b != nil, ErrReady))
		}
	}
	return list[pick], nil
}

// PutPack — «В еду…» и «Из запаса»: пакет id целиком в еду taskID вместо блюда replace (0 — подберём место).
func PutPack(tx *gorm.DB, org, id, taskID, replace uint) error {
	return putPack(tx, org, id, taskID, replace, false)
}

// PutPackByHand — то же, когда еду выбрал человек («В еду…», «Из запаса», «+ Пакет» сразу в еду): детская порция до
// соли во взрослую еду без «вместо» добавляется ещё одним блюдом (макет A4). План (sync) ставит пакет на свой слот —
// ему PutPack.
func PutPackByHand(tx *gorm.DB, org, id, taskID, replace uint) error {
	return putPack(tx, org, id, taskID, replace, true)
}

func putPack(tx *gorm.DB, org, id, taskID, replace uint, byHand bool) error {
	b, err := lockPack(tx, org, id)
	if err != nil {
		return err
	}
	if b.BaseTaskID != nil && (byHand || b.State != models.BatchBase) { // человек решил иначе: блюдо, за которым она отложена, получит другие
		if err := freeBase(tx, b); err != nil {
			return err
		}
	}
	if b.State != models.BatchInStock {
		return models.ErrPackTaken
	}
	eat, err := loadMeal(tx, org, taskID)
	if err != nil {
		return err
	}
	if eat == nil {
		return gorm.ErrRecordNotFound
	}
	day, err := dateOf(tx, eat.ScheduleID)
	if err != nil {
		return err
	}
	if err := fits(tx, org, b, eat, day); err != nil {
		return err
	}
	var s slot
	add := false
	if byHand && replace == 0 {
		if add, err = kidToAdult(tx, org, b, eat); err != nil {
			return err
		}
	}
	if !add {
		if s, err = packSlot(tx, eat, b.RecipeID, replace); err != nil {
			return err
		}
	}
	if b.RecipeID == 0 && replace == 0 && s.row == nil && b.DishTypeID != nil { // NEW-06: покупное — в пустое блюдо своего типа
		if s, err = emptyDishFor(tx, eat, *b.DishTypeID); err != nil {
			return err
		}
	}
	// Вместо блюда, которое здесь готовили на несколько раз: его части тоже возвращаются.
	if s.recipe != 0 {
		parts, err := cookParts(tx, eat.ID, s.recipe)
		if err != nil {
			return err
		}
		if err := cancelAll(tx, parts); err != nil {
			return err
		}
	}
	if b.RecipeID == 0 {
		return placeNamed(tx, eat, s, b, day)
	}
	var rec models.Recipe
	if err := tx.Where("organization_id = ?", org).First(&rec, b.RecipeID).Error; err != nil {
		return err
	}
	pos := 0
	if s.row != nil {
		pos = s.row.Position
	}
	if err := models.TakePack(tx, b, eat.ID, day, pos); err != nil {
		return err
	}
	upd := map[string]any{"eat_added": s.recipe == 0 && s.row == nil, "position": nil}
	b.EatAdded, b.Position = s.recipe == 0 && s.row == nil, nil
	if s.recipe != 0 {
		upd["prev_recipe_id"], b.PrevRecipeID = s.recipe, &s.recipe
	}
	if s.row != nil {
		upd["position"], b.Position = pos, &pos
	}
	if err := tx.Model(&models.Batch{}).Where("id = ?", b.ID).Updates(upd).Error; err != nil {
		return err
	}
	return place(tx, eat, s, rec, b)
}

// kidToAdult — детская порция до соли во взрослую еду (дом пачки, макет A4: «Котлеты с пюре, пюре Алисы»): она
// добавляется своим блюдом, блюдо взрослых того же типа (своё или из готовки на два раза) остаётся. Тот же рецепт уже
// стоит у взрослых — ErrBadDay: взрослым — с солью, а блюдо в еде одно на рецепт (снять порцию — снять и его).
// false — не этот случай (в детскую еду, без пачки, не до соли): место как обычно.
func kidToAdult(tx *gorm.DB, org uint, b *models.Batch, eat *models.ScheduleTask) (bool, error) {
	if !b.BeforeSalt || b.RecipeID == 0 || !link(org) {
		return false, nil
	}
	kid, err := forKid(tx, eat)
	if err != nil || kid {
		return false, err
	}
	if has(eat, b.RecipeID) {
		return false, ErrBadDay
	}
	return true, nil
}

// emptyDishFor — пустое блюдо еды eat для покупного типа typ: своего типа, иначе без типа; блюдо другого типа (место
// супа) не берём, и блюдо, которое уже кормит часть или пакет с его номером, — тоже (план считает его занятым). Нет
// такого — slot{}: покупное встанет новым блюдом.
func emptyDishFor(tx *gorm.DB, eat *models.ScheduleTask, typ uint) (slot, error) {
	list, err := slots(tx, eat)
	if err != nil {
		return slot{}, err
	}
	var fed []int
	if err := active(tx).Model(&models.Batch{}).Where("eat_task_id = ? AND position IS NOT NULL", eat.ID).
		Pluck("position", &fed).Error; err != nil {
		return slot{}, err
	}
	taken := map[int]bool{}
	for _, p := range fed {
		taken[p] = true
	}
	var out slot
	for _, x := range list {
		if x.recipe != 0 || x.row == nil || x.row.BatchID != nil || taken[x.row.Position] {
			continue
		}
		if x.row.DishTypeID != nil && *x.row.DishTypeID == typ {
			return x, nil
		}
		if x.row.DishTypeID == nil && out.row == nil {
			out = x
		}
	}
	return out, nil
}

// placeNamed ставит в еду пакет без рецепта: блюдо без рецепта со ссылкой на пакет — на место s (вместо блюда s.recipe)
// или новым номером. EatAdded — номер добавили (вернули в запас — номер уходит).
func placeNamed(tx *gorm.DB, eat *models.ScheduleTask, s slot, b *models.Batch, day time.Time) error {
	defer recipelog.Scope(tx, recipelog.ReasonCookTwice)()
	if s.recipe != 0 {
		if err := MoveLegacyDish(tx, eat); err != nil {
			return err
		}
		if err := removeDish(tx, eat, s.recipe); err != nil {
			return err
		}
	}
	row := s.row
	if row == nil {
		var last models.TaskDish
		err := tx.Where("task_id = ?", eat.ID).Order("position DESC").First(&last).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		pos := last.Position + 1
		if errors.Is(err, gorm.ErrRecordNotFound) {
			pos = len(menu.TaskRecipes(*eat)) + 1
		}
		row = &models.TaskDish{TaskID: eat.ID, Position: pos, BatchID: &b.ID}
		if err := tx.Create(row).Error; err != nil {
			return err
		}
	} else if err := tx.Model(&models.TaskDish{}).Where("id = ?", row.ID).
		Updates(map[string]any{"recipe_id": nil, "batch_id": b.ID}).Error; err != nil {
		return err
	}
	if err := models.TakePack(tx, b, eat.ID, day, row.Position); err != nil {
		return err
	}
	upd := map[string]any{"eat_added": s.row == nil, "prev_recipe_id": nil}
	b.EatAdded, b.PrevRecipeID = s.row == nil, nil
	if s.recipe != 0 {
		upd["prev_recipe_id"], b.PrevRecipeID = s.recipe, &s.recipe
	}
	return tx.Model(&models.Batch{}).Where("id = ?", b.ID).Updates(upd).Error
}

// restoreNamed — пакет без рецепта уходит из еды: на его месте снова прежнее блюдо, добавленный номер убираем.
func restoreNamed(tx *gorm.DB, eat *models.ScheduleTask, b *models.Batch) error {
	defer recipelog.Scope(tx, recipelog.ReasonCookCancel)()
	var row models.TaskDish
	hasRow := tx.Where("task_id = ? AND batch_id = ?", eat.ID, b.ID).First(&row).Error == nil
	var prev *models.Recipe
	if b.PrevRecipeID != nil && !has(eat, *b.PrevRecipeID) {
		var r models.Recipe
		err := tx.Where("organization_id = ?", b.OrganizationID).First(&r, *b.PrevRecipeID).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err == nil {
			prev = &r
			if err := AddDish(tx, eat, r); err != nil {
				return err
			}
		}
	}
	switch {
	case hasRow && b.EatAdded:
		return tx.Delete(&row).Error
	case hasRow && prev != nil:
		return tx.Model(&models.TaskDish{}).Where("id = ?", row.ID).Updates(map[string]any{"recipe_id": prev.ID, "batch_id": nil}).Error
	}
	return nil
}
