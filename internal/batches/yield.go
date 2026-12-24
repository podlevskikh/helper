package batches

import (
	"errors"
	"fmt"
	"math"
	"sort"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

// «Вышло меньше / больше» у любой готовки (CR-08 PRD «еда без лишнего», только дома пачки). Меньше — снимаем сначала
// заготовки этой готовки, потом еды с конца, детские последними; замен не предлагаем, еды просто получают меньше.
// Больше — шторка: «Съесть завтра» (ближайшая подходящая еда, П-2), «Убрать в морозилку» (морозится и держит вкус,
// П-3), «Выбросить». У блюда «к столу» «больше» нет: лишнее не ставим, его считает ночная проверка.

// MaxYield — «вышло» не больше стольких половинок (100 порций): опечатка.
const MaxYield models.Halves = 200

// ErrLinkOff — дому не включена пачка «еда без лишнего»: маршрута для него нет.
var ErrLinkOff = errors.New("prep_link_off")

// Куда лишние порции.
const (
	ExtraTomorrow = "tomorrow"
	ExtraFreezer  = "freezer"
	ExtraDiscard  = "discard"
	ExtraNone     = "none" // «к столу»: лишнее не ставим (считается выброшенным)
	// ExtraFridge — лишнее в холодильник без еды: так отвечает тот, кто не ведёт расписание (помощница), еду
	// под эти порции план выберет сам при следующей сборке.
	ExtraFridge = "fridge"
)

// YieldOption — вариант «Куда лишние порции?». Для tomorrow — еда.
type YieldOption struct {
	Kind string `json:"kind"`
	*Fit
}

// Discrepancy — прошлое расхождение у рецепта: по плану и вышло (половинки).
type Discrepancy struct {
	Planned models.Halves `json:"planned"`
	Actual  models.Halves `json:"actual"`
}

// YieldView — шторка «Сколько порций вышло?».
type YieldView struct {
	CookID   uint           `json:"cook_id"`
	RecipeID uint           `json:"recipe_id"`
	Recipe   string         `json:"recipe"`
	Planned  models.Halves  `json:"planned"`
	Yield    *models.Halves `json:"yield,omitempty"`
	// More — у блюда бывает «Вышло больше» (не «к столу»).
	More bool `json:"more"`
	// Options — для лишних порций (считаны на одну лишнюю порцию: еда и морозилка не зависят от числа), по порядку;
	// Preselected — вариант плана (первый).
	Options     []YieldOption `json:"options"`
	Preselected string        `json:"preselected,omitempty"`
	// Last — прошлое расхождение рецепта: если новое такое же, «Поправить рецепт» включён по умолчанию.
	Last           *Discrepancy `json:"last,omitempty"`
	RecipeServings int          `json:"recipe_servings"`
	// Штучное блюдо (NEW-05): штук на порцию, сколько задумали и куда («Вафли ~12 шт. → завтраки пн, вт по ~4,
	// ~4 в морозилку»), сколько вышло штук. Нет pieces_per_serving — полей нет.
	PiecesPerServing int          `json:"pieces_per_serving,omitempty"`
	PlannedPieces    int          `json:"planned_pieces,omitempty"`
	Pieces           *int         `json:"pieces,omitempty"`
	Split            []PieceShare `json:"split,omitempty"`
	KcalPerPiece     int          `json:"kcal_per_piece,omitempty"` // «≈», только надпись
}

// PieceShare — сколько штук идёт в еду или в запас.
type PieceShare struct {
	Kind   string `json:"kind"` // meal | freezer | fridge
	TaskID uint   `json:"task_id,omitempty"`
	Date   string `json:"date,omitempty"`
	Meal   string `json:"meal,omitempty"`
	Pieces int    `json:"pieces"`
}

// pieceSplit — куда идут штуки готовки c: своя еда, части, заготовки (по порциям, округление до штуки).
func pieceSplit(tx *gorm.DB, c *models.Cook, pps int) ([]PieceShare, error) {
	out := []PieceShare{}
	_, meals, err := remainder(tx, c)
	if err != nil {
		return nil, err
	}
	for _, m := range meals {
		out = append(out, PieceShare{Kind: "meal", TaskID: m.TaskID, Date: m.Date, Meal: m.Meal, Pieces: models.PiecesOf(m.Servings, pps)})
	}
	var packs []models.Batch
	if err := tx.Where("cook_id = ? AND eat_task_id IS NULL AND state IN ?", c.ID, []string{models.BatchPlanned, models.BatchInStock, models.BatchBase}).
		Order("id").Find(&packs).Error; err != nil {
		return nil, err
	}
	for _, b := range packs {
		place := b.Place
		if place == "" {
			place = models.PlaceFreezer
		}
		out = append(out, PieceShare{Kind: place, Pieces: models.PiecesOf(b.Servings, pps)})
	}
	return out, nil
}

// YieldIn — ответ шторки.
type YieldIn struct {
	Servings models.Halves
	To       string // tomorrow | freezer | discard; пусто — вариант плана
	TaskID   uint   // для tomorrow: еда из Options (0 — первая)
	Fix      *bool  // «Поправить рецепт»; nil — по умолчанию (второе такое же расхождение подряд)
	Pieces   *int   // штучное блюдо: сколько штук вышло (Servings тогда считаются из штук)
	// Plan — отвечает тот, кто ведёт расписание (manage_schedule). Без него лишнее не ставится ни в какую еду:
	// TaskID не читаем, tomorrow и вариант по умолчанию — заготовка без еды (холодильник в окне порции, иначе
	// морозилка); выбросить можно.
	Plan bool
}

// YieldResult — что сделали.
type YieldResult struct {
	Cook      *models.Cook
	Extra     models.Halves // сколько лишних (0 — не больше)
	To        string        // куда лишние; пусто — не больше
	Fit       *Fit          // еда для tomorrow
	Fixed     bool          // рецепт поправили
	Servings  int           // порции рецепта после правки
	Discarded models.Halves // лишнее, которое некуда деть (discard, «к столу»)
}

// loadCook — готовка в еде или в дне заготовки этого дома (не пакет «руками»), не отменённая.
func loadCook(tx *gorm.DB, org, id uint) (*models.Cook, error) {
	var c models.Cook
	if err := tx.Where("organization_id = ? AND task_id <> 0 AND state <> ?", org, models.CookCancelled).First(&c, id).Error; err != nil {
		return nil, err
	}
	return &c, nil
}

// HasCook — готовка есть в этом доме (чужая — 404 раньше тела запроса).
func HasCook(db *gorm.DB, org, id uint) bool {
	_, err := loadCook(db, org, id)
	return err == nil
}

func recipeOf(tx *gorm.DB, c *models.Cook) (models.Recipe, error) {
	var rec models.Recipe
	err := tx.Where("organization_id = ?", c.OrganizationID).Limit(1).Find(&rec, c.RecipeID).Error
	if rec.ID == 0 {
		rec.Name = c.RecipeName
	}
	return rec, err
}

// lastDiscrepancy — прошлое расхождение рецепта (recipes.yield_last «план:вышло»).
func lastDiscrepancy(rec models.Recipe) *Discrepancy {
	var p, a int
	if _, err := fmt.Sscanf(rec.YieldLast, "%d:%d", &p, &a); err != nil || p <= 0 || a <= 0 {
		return nil
	}
	return &Discrepancy{Planned: models.Halves(p), Actual: models.Halves(a)}
}

// mealParts — части готовки в едах (не съеденные и не отменённые).
func mealParts(tx *gorm.DB, c *models.Cook) ([]models.Batch, error) {
	var list []models.Batch
	err := tx.Where("cook_id = ? AND eat_task_id IS NOT NULL AND state IN ?", c.ID, []string{models.BatchPlanned, models.BatchCooked}).
		Order("id").Find(&list).Error
	return list, err
}

// moreOptionsFor — варианты «Куда лишние порции?» для того, кто отвечает: с расписанием — moreOptions, без него —
// только заготовки без еды (холодильник, пока окно порции не прошло; морозилка) и выбросить.
func moreOptionsFor(tx *gorm.DB, c *models.Cook, rec models.Recipe, plan bool) ([]YieldOption, error) {
	if plan {
		return moreOptions(tx, c, rec)
	}
	out := []YieldOption{}
	if !adultEatBy(rec, clock.Day(c.Date.UTC())).Before(clock.OrgToday(tx, c.OrganizationID)) {
		out = append(out, YieldOption{Kind: ExtraFridge})
	}
	if rec.FreezerOK && keepsDays(rec) >= 1 {
		out = append(out, YieldOption{Kind: ExtraFreezer})
	}
	return append(out, YieldOption{Kind: ExtraDiscard}), nil
}

// moreOptions — куда лишние порции готовки c: ближайшая подходящая еда в окне (если готовка ещё может кормить еду),
// морозилка (морозится и держит вкус), выбросить.
func moreOptions(tx *gorm.DB, c *models.Cook, rec models.Recipe) ([]YieldOption, error) {
	out := []YieldOption{}
	parts, err := mealParts(tx, c)
	if err != nil {
		return nil, err
	}
	if c.Prep || len(parts) < models.MaxCookParts {
		skip := map[uint]bool{c.TaskID: true}
		for _, b := range parts {
			skip[b.EatTaskID] = true
		}
		fits, err := fitMeals(tx, c.OrganizationID, fitQuery{rec: rec, last: adultEatBy(rec, clock.Day(c.Date.UTC())), skip: skip})
		if err != nil {
			return nil, err
		}
		if len(fits) > 0 {
			out = append(out, YieldOption{Kind: ExtraTomorrow, Fit: &fits[0]})
		}
	}
	if rec.FreezerOK && keepsDays(rec) >= 1 {
		out = append(out, YieldOption{Kind: ExtraFreezer})
	}
	return append(out, YieldOption{Kind: ExtraDiscard}), nil
}

// YieldInfo — шторка «Сколько порций вышло?» готовки id.
func YieldInfo(db *gorm.DB, org, id uint, plan bool) (*YieldView, error) {
	if !link(org) {
		return nil, ErrLinkOff
	}
	c, err := loadCook(db, org, id)
	if err != nil {
		return nil, err
	}
	rec, err := recipeOf(db, c)
	if err != nil {
		return nil, err
	}
	v := &YieldView{CookID: c.ID, RecipeID: c.RecipeID, Recipe: rec.Name, Planned: c.Total, Yield: c.Yield, More: keepsDays(rec) >= 1,
		Last: lastDiscrepancy(rec), RecipeServings: rec.Servings, Options: []YieldOption{}}
	if v.More {
		if v.Options, err = moreOptionsFor(db, c, rec, plan); err != nil {
			return nil, err
		}
		v.Preselected = v.Options[0].Kind
		if rec.Pieces() > 0 && hasKind(v.Options, ExtraFreezer) { // лишние штуки — в морозилку (NEW-05)
			v.Preselected = ExtraFreezer
		}
	}
	if pps := rec.Pieces(); pps > 0 {
		v.PiecesPerServing, v.PlannedPieces, v.Pieces = pps, models.PiecesOf(c.Total, pps), c.Pieces
		if v.Split, err = pieceSplit(db, c, pps); err != nil {
			return nil, err
		}
		if rec.Kcal > 0 {
			v.KcalPerPiece = (rec.Kcal + pps/2) / pps
		}
	}
	return v, nil
}

// cookAll — готовку приготовили: части в едах готовы, заготовки в запасе (день заготовки — PrepDone).
func cookAll(tx *gorm.DB, c *models.Cook) error {
	if c.Prep {
		if c.State != models.CookPlanned {
			return nil
		}
		done, err := PrepDone(tx, c.OrganizationID, c.ID, nil)
		if err != nil {
			return err
		}
		*c = *done
		return nil
	}
	var list []models.Batch
	if err := tx.Where("cook_id = ? AND state = ?", c.ID, models.BatchPlanned).Order("id").Find(&list).Error; err != nil {
		return err
	}
	for i := range list {
		b := &list[i]
		if b.EatTaskID == 0 && b.BestBefore == nil {
			if err := toStock(tx, b, c); err != nil {
				return err
			}
			continue
		}
		b.State = models.BatchCooked
		if err := save(tx, b); err != nil {
			return err
		}
	}
	now := clock.Now()
	c.State, c.CookedAt, c.Answered = models.CookCooked, &now, true
	return saveCook(tx, c.ID, map[string]any{"state": c.State, "cooked_at": now, "answered": true})
}

// shrink — готового на need меньше: сначала заготовки этой готовки (не отложенные для блюда как основа; морозилка, потом
// холодильник, новые первыми), потом части в едах с конца, детские последними. Часть, которой не осталось, уходит из еды: там снова прежнее блюдо,
// строка админу. Своя еда готовки не теряет.
func shrink(tx *gorm.DB, c *models.Cook, need models.Halves) error {
	var packs []models.Batch
	if err := tx.Where("cook_id = ? AND eat_task_id IS NULL AND state IN ?", c.ID, []string{models.BatchInStock, models.BatchBase}).
		Order("base_task_id IS NOT NULL, CASE WHEN place = 'freezer' THEN 0 ELSE 1 END, id DESC").Find(&packs).Error; err != nil {
		return err
	}
	for i := range packs {
		if need <= 0 {
			return nil
		}
		b := &packs[i]
		if err := freeBase(tx, b); err != nil { // хватит ли блюду оставшихся, решит сверка
			return err
		}
		take := min(need, b.Servings)
		need -= take
		b.Servings -= take
		upd := map[string]any{"servings_half": b.Servings}
		if b.Servings == 0 {
			upd["state"] = models.BatchCancelled
		}
		if err := tx.Model(&models.Batch{}).Where("id = ?", b.ID).Updates(upd).Error; err != nil {
			return err
		}
	}
	parts, err := mealParts(tx, c)
	if err != nil {
		return err
	}
	return trimParts(tx, c.OrganizationID, parts, need)
}

// trimParts — частям в едах на need порций меньше: с конца, детские последними. Опустевшая часть уходит из еды
// (там снова прежнее блюдо), строка админу ready_short.
func trimParts(tx *gorm.DB, org uint, parts []models.Batch, need models.Halves) error {
	if need <= 0 || len(parts) == 0 {
		return nil
	}
	type at struct {
		kid  bool
		when string
	}
	key := map[uint]at{}
	ids := []uint{}
	for _, b := range parts {
		ids = append(ids, b.EatTaskID)
	}
	var rows []struct {
		ID     uint
		Time   string
		Date   string
		ForKid bool
	}
	if err := tx.Model(&models.ScheduleTask{}).Select("schedule_tasks.id, schedule_tasks.time, to_char(ds.date, 'YYYY-MM-DD') AS date, COALESCE(r.for_kid, false) AS for_kid").
		Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Joins("LEFT JOIN routines r ON r.id = schedule_tasks.routine_id").
		Where("schedule_tasks.id IN ?", ids).Scan(&rows).Error; err != nil {
		return err
	}
	for _, r := range rows {
		key[r.ID] = at{kid: r.ForKid, when: r.Date + " " + r.Time}
	}
	sort.SliceStable(parts, func(i, j int) bool {
		a, b := key[parts[i].EatTaskID], key[parts[j].EatTaskID]
		if a.kid != b.kid {
			return !a.kid
		}
		return a.when > b.when
	})
	for i := range parts {
		if need <= 0 {
			return nil
		}
		b := &parts[i]
		take := min(need, b.Servings)
		need -= take
		b.Servings -= take
		if b.Servings > 0 {
			if err := save(tx, b); err != nil {
				return err
			}
			continue
		}
		if err := dropPart(tx, b); err != nil {
			return err
		}
	}
	return nil
}

// dropPart — готового для еды не осталось: еда получает прежнее блюдо (замену не подбираем), строка админу.
func dropPart(tx *gorm.DB, b *models.Batch) error {
	eat, err := loadMeal(tx, b.OrganizationID, b.EatTaskID)
	if err != nil {
		return err
	}
	p := map[string]any{"recipe": b.Label}
	if eat != nil {
		p["date"], p["meal"] = b.EatDate.Format(dateFormat), models.MealTitle(eat.Title)
		if holds(tx, eat, b) && !eat.Completed {
			if b.PrevRecipeID != nil {
				var prev models.Recipe
				if tx.Select("id", "name").Limit(1).Find(&prev, *b.PrevRecipeID); prev.ID != 0 {
					p["replaced_by"] = prev.Name
				}
			}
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
	b.State, b.Servings = models.BatchCancelled, 0
	if err := save(tx, b); err != nil {
		return err
	}
	code := models.NoteShort
	if p["replaced_by"] != nil {
		code = models.NoteGone
	}
	return note(tx, b.OrganizationID, code, p, noteRef{batch: b.ID, cook: b.CookID, task: b.EatTaskID})
}

// SetYield — сколько вышло у готовки id (CR-08). Готовка заодно считается приготовленной.
func SetYield(tx *gorm.DB, org, id uint, in YieldIn, actor *uint) (*YieldResult, error) {
	if !link(org) {
		return nil, ErrLinkOff
	}
	c, err := loadCook(tx, org, id)
	if err != nil {
		return nil, err
	}
	if in.Pieces != nil { // штучное: порции из штук
		rec, err := recipeOf(tx, c)
		if err != nil {
			return nil, err
		}
		if rec.Pieces() == 0 || *in.Pieces < 1 {
			return nil, ErrBadYield
		}
		in.Servings = models.HalvesOfPieces(*in.Pieces, rec.Pieces())
		if in.To == "" && rec.Pieces() > 0 {
			in.To = ExtraFreezer // больше — в морозилку, если можно (иначе вариант плана)
			if opts, err := moreOptions(tx, c, rec); err != nil || !hasKind(opts, ExtraFreezer) {
				in.To = ""
			}
		}
	}
	if in.Servings < 1 || in.Servings > MaxYield {
		return nil, ErrBadYield
	}
	if c.Yield != nil {
		if *c.Yield == in.Servings {
			return &YieldResult{Cook: c}, nil // повтор
		}
		return nil, ErrAnswered
	}
	if clock.Day(c.Date.UTC()).After(clock.OrgToday(tx, org)) {
		return nil, ErrNotYet
	}
	rec, err := recipeOf(tx, c)
	if err != nil {
		return nil, err
	}
	planned := c.Total
	if err := cookAll(tx, c); err != nil {
		return nil, err
	}
	before, err := snapshot(tx, c, rec)
	if err != nil {
		return nil, err
	}
	res := &YieldResult{Cook: c}
	switch {
	case in.Servings < planned:
		if err := shrink(tx, c, planned-in.Servings); err != nil {
			return nil, err
		}
	case in.Servings > planned:
		res.Extra = in.Servings - planned
		if err := more(tx, c, rec, in, res, actor); err != nil {
			return nil, err
		}
	}
	c.Yield = &in.Servings
	fields := map[string]any{"yield_half": in.Servings}
	if in.Pieces != nil {
		c.Pieces, fields["pieces"] = in.Pieces, *in.Pieces
	}
	if in.Servings < planned {
		c.State, fields["state"] = models.CookPartial, models.CookPartial
	}
	if res.To != "" { // итог «больше» — для строки «Вышло 10: 4 сейчас, 4 → обед чт, 2 в морозилку»
		fields["extra_to"], fields["extra_half"] = res.To, res.Extra
		if res.Fit != nil {
			fields["extra_task_id"] = res.Fit.TaskID
		}
	}
	if err := fixRecipe(tx, rec, planned, in, res); err != nil {
		return nil, err
	}
	if err := before.finish(tx, c); err != nil {
		return nil, err
	}
	fields["yield_undo"] = before.json()
	return res, saveCook(tx, c.ID, fields)
}

// more — лишние res.Extra порций: в еду, в морозилку или выбросить.
func more(tx *gorm.DB, c *models.Cook, rec models.Recipe, in YieldIn, res *YieldResult, actor *uint) error {
	if keepsDays(rec) < 1 { // «к столу»: лишнее никуда не ставим
		res.To, res.Discarded = ExtraNone, res.Extra
		return nil
	}
	opts, err := moreOptionsFor(tx, c, rec, in.Plan)
	if err != nil {
		return err
	}
	to := in.To
	if !in.Plan {
		in.TaskID = 0 // еду выбирает только план
		if to == ExtraTomorrow {
			to = ""
		}
	}
	if to == "" {
		to = opts[0].Kind
	}
	var pick *YieldOption
	for i := range opts {
		if opts[i].Kind == to && (to != ExtraTomorrow || in.TaskID == 0 || opts[i].TaskID == in.TaskID) {
			pick = &opts[i]
			break
		}
	}
	if pick == nil {
		return ErrBadDay // варианта нет (еда занята, блюдо не морозится)
	}
	res.To = to
	switch to {
	case ExtraDiscard:
		res.Discarded = res.Extra
		return nil
	case ExtraFridge:
		_, err := fridgePackAs(tx, c, rec, res.Extra, actor, models.NoteMore)
		return err
	case ExtraFreezer:
		b, err := AddStockPack(tx, c, res.Extra, actor)
		if err != nil {
			return err
		}
		return note(tx, c.OrganizationID, models.NoteMore, map[string]any{"recipe": rec.Name, "servings": res.Extra, "place": models.PlaceFreezer},
			noteRef{batch: b.ID, cook: c.ID})
	}
	res.Fit = pick.Fit
	if err := addExtraPart(tx, c, rec, pick.TaskID, actor); err != nil {
		return err
	}
	b, err := one(tx.Where("cook_id = ? AND eat_task_id = ? AND state <> ?", c.ID, pick.TaskID, models.BatchCancelled))
	if err != nil || b == nil {
		return errors.Join(err, boolErr(b == nil, ErrBadDay))
	}
	b.Servings, b.State = res.Extra, models.BatchCooked
	if err := save(tx, b); err != nil {
		return err
	}
	if err := retotalCooked(tx, c); err != nil {
		return err
	}
	return note(tx, c.OrganizationID, models.NoteMore, map[string]any{"recipe": rec.Name, "servings": res.Extra, "to_date": pick.Date,
		"to_meal": pick.Meal}, noteRef{batch: b.ID, cook: c.ID, task: pick.TaskID})
}

// addExtraPart — новая часть готовки c в еду eatID (в еде готовки или в дне заготовки).
func addExtraPart(tx *gorm.DB, c *models.Cook, rec models.Recipe, eatID uint, actor *uint) error {
	if c.Prep {
		prep, day, err := loadPrep(tx, c.OrganizationID, c.TaskID)
		if err != nil {
			return err
		}
		return addPrepPart(tx, prep, c, rec, eatID, prepEnd(tx, c.OrganizationID, prep, day), actor)
	}
	cook, err := loadMeal(tx, c.OrganizationID, c.TaskID)
	if err != nil {
		return err
	}
	eat, err := loadMeal(tx, c.OrganizationID, eatID)
	if err != nil {
		return err
	}
	if cook == nil || eat == nil {
		return ErrBadDay
	}
	at, err := fitAt(tx, eat, rec)
	if err != nil {
		return err
	}
	return addPart(tx, cook, c, rec, eatID, at, actor)
}

// fitAt — номер блюда еды eat, куда встанет готовое рецепта rec, как его показал fitMeals (packSlot): то же блюдо,
// того же типа, иначе — добавится (len).
func fitAt(tx *gorm.DB, eat *models.ScheduleTask, rec models.Recipe) (int, error) {
	s, err := packSlot(tx, eat, rec.ID, 0)
	if err != nil {
		return 0, err
	}
	list, err := slots(tx, eat)
	if err != nil {
		return 0, err
	}
	for i, x := range list {
		if (s.row != nil && x.row != nil && x.row.ID == s.row.ID) || (s.row == nil && s.recipe != 0 && x.recipe == s.recipe) {
			return i, nil
		}
	}
	return len(list), nil
}

// retotalCooked — «всего» приготовленной готовки: своя еда, части и пакеты (вместе с лишними).
func retotalCooked(tx *gorm.DB, c *models.Cook) error {
	var sum models.Halves
	if err := tx.Model(&models.Batch{}).Select("COALESCE(SUM(servings_half), 0)::int").
		Where("cook_id = ? AND state <> ?", c.ID, models.BatchCancelled).Scan(&sum).Error; err != nil {
		return err
	}
	if !c.Prep {
		if cook, err := loadMeal(tx, c.OrganizationID, c.TaskID); err == nil && cook != nil {
			sum += servingsOf(tx, cook, c.RecipeID)
		}
	}
	c.Total = sum
	return saveCook(tx, c.ID, map[string]any{"total_half": sum})
}

// fixRecipe — «Поправить рецепт»: порции рецепта — сколько выходит из тех же продуктов (покупки делят на них, так что
// в следующий раз купим ровно на нужное). Без правки — запоминаем расхождение: второе такое же подряд — правка по
// умолчанию. Вышло как задумали — расхождения нет.
func fixRecipe(tx *gorm.DB, rec models.Recipe, planned models.Halves, in YieldIn, res *YieldResult) error {
	if rec.ID == 0 || planned <= 0 {
		return nil
	}
	if in.Servings == planned {
		return tx.Model(&models.Recipe{}).Where("id = ?", rec.ID).Update("yield_last", "").Error
	}
	fix := false
	if last := lastDiscrepancy(rec); last != nil {
		fix = int(last.Actual)*int(planned) == int(in.Servings)*int(last.Planned)
	}
	if in.Fix != nil {
		fix = *in.Fix
	}
	if !fix || rec.Servings <= 0 {
		return tx.Model(&models.Recipe{}).Where("id = ?", rec.ID).
			Update("yield_last", fmt.Sprintf("%d:%d", planned, in.Servings)).Error
	}
	n := max(1, int(math.Round(float64(rec.Servings)*float64(in.Servings)/float64(planned))))
	res.Fixed, res.Servings = true, n
	return tx.Model(&models.Recipe{}).Where("id = ?", rec.ID).Updates(map[string]any{"servings": n, "yield_last": ""}).Error
}

// hasKind — среди вариантов есть kind.
func hasKind(opts []YieldOption, kind string) bool {
	for _, o := range opts {
		if o.Kind == kind {
			return true
		}
	}
	return false
}
