package batches

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

// Замена готового блюда (CR-05 PRD «еда без лишнего», только дома пачки). Приготовленная часть не пропадает:
// замена отдаёт её ближайшей подходящей еде (П-2) со строкой «Котлеты со вт → ужин ср»; места нет — новый клиент
// (confirm_orphan) спрашивает человека (409 orphan_ready), старый оставляет порцию в холодильнике без еды со строкой.

// Что сделать с готовым без еды.
const (
	OrphanAuto     = "auto"      // нашлось место по П-2 — туда
	OrphanTomorrow = "tomorrow"  // съесть завтра вместо блюда еды
	OrphanDayAfter = "day_after" // послезавтра, если окно позволяет
	OrphanFreezer  = "freezer"   // в морозилку (морозится и держит вкус, П-3)
	OrphanDiscard  = "discard"   // выбросить
	OrphanFridge   = "fridge"    // оставить в холодильнике без еды (старый клиент)
)

// ErrBadOrphan — такого варианта для этой порции нет.
var ErrBadOrphan = errors.New("bad_orphan_choice")

// OrphanOption — вариант для готового без еды; для tomorrow и day_after — еда.
type OrphanOption struct {
	Kind string `json:"kind"`
	*Fit
}

// Orphan — готовая часть в еде, которую сейчас заменят.
type Orphan struct {
	BatchID  uint          `json:"batch_id"`
	RecipeID uint          `json:"recipe_id"`
	Recipe   string        `json:"recipe"`
	Servings models.Halves `json:"servings"`
	FromDate string        `json:"from_date"`
	FromMeal string        `json:"from_meal"`
	// Fit — куда поставим сами (П-2); nil — места нет, нужен выбор из Options.
	Fit     *Fit           `json:"fit,omitempty"`
	Options []OrphanOption `json:"options"`
}

// OrphanCheck — блюдо from в еде taskID — приготовленная часть готовки: что с ней будет при замене. nil — не готовое
// (или дом без пачки): замена как раньше.
func OrphanCheck(tx *gorm.DB, org, taskID, from uint) (*Orphan, error) {
	if !link(org) {
		return nil, nil
	}
	b, err := one(active(tx).Where("organization_id = ? AND eat_task_id = ? AND recipe_id = ?", org, taskID, from))
	if err != nil || b == nil || b.IsPack() {
		return nil, err
	}
	cooked, c, err := cookedNow(tx, b, true)
	if err != nil || !cooked || c == nil {
		return nil, err
	}
	eat, err := loadMeal(tx, org, taskID)
	if err != nil || eat == nil {
		return nil, err
	}
	kid, err := forKid(tx, eat)
	if err != nil {
		return nil, err
	}
	rec, err := recipeOf(tx, c)
	if err != nil {
		return nil, err
	}
	o := &Orphan{BatchID: b.ID, RecipeID: rec.ID, Recipe: rec.Name, Servings: b.Servings, FromDate: b.EatDate.Format(dateFormat),
		FromMeal: models.MealTitle(eat.Title), Options: []OrphanOption{}}
	cookDay := clock.Day(c.Date.UTC())
	last := models.EatBy(rec, cookDay, kid)
	skip := map[uint]bool{taskID: true, c.TaskID: true}
	var parts []models.Batch
	if err := active(tx).Where("cook_id = ? AND eat_task_id IS NOT NULL", c.ID).Find(&parts).Error; err != nil {
		return nil, err
	}
	for _, p := range parts {
		skip[p.EatTaskID] = true
	}
	fits, err := fitMeals(tx, org, fitQuery{rec: rec, kid: kid, last: last, skip: skip})
	if err != nil {
		return nil, err
	}
	if len(fits) > 0 {
		o.Fit = &fits[0]
		return o, nil
	}
	any := rec
	any.DishTypeID = nil // без своего места — «вместо …» в любой еде дня
	today := clock.OrgToday(tx, org)
	for i, kind := range []string{OrphanTomorrow, OrphanDayAfter} {
		day := today.AddDate(0, 0, i+1)
		if day.After(clock.Day(last)) {
			break
		}
		f, err := fitMeals(tx, org, fitQuery{rec: any, kid: kid, first: day, last: day, skip: skip})
		if err != nil {
			return nil, err
		}
		if len(f) > 0 {
			o.Options = append(o.Options, OrphanOption{Kind: kind, Fit: &f[0]})
		}
	}
	if rec.FreezerOK && keepsDays(rec) >= 1 && !kid {
		o.Options = append(o.Options, OrphanOption{Kind: OrphanFreezer})
	}
	o.Options = append(o.Options, OrphanOption{Kind: OrphanDiscard})
	return o, nil
}

// ResolveOrphan — замена прошла, часть o стала порцией без еды (orphan): выполнить выбор. choice пусто — auto, если
// есть место, иначе fridge. taskID — еда варианта tomorrow/day_after (0 — из варианта). Отвечает, что выбрали.
func ResolveOrphan(tx *gorm.DB, org uint, o *Orphan, choice string, taskID uint) (string, error) {
	if choice == "" {
		choice = OrphanFridge
		if o.Fit != nil {
			choice = OrphanAuto
		}
	}
	var b models.Batch
	if err := tx.Where("organization_id = ?", org).First(&b, o.BatchID).Error; err != nil {
		return choice, err
	}
	if b.State == models.BatchBase && choice != OrphanFridge { // сверка уже отложила её для блюда, а человек решил иначе
		if err := freeBase(tx, &b); err != nil {
			return choice, err
		}
	}
	if b.State != models.BatchInStock {
		return choice, nil // часть не стала порцией (не приготовлена) — делать нечего
	}
	var to *Fit
	switch choice {
	case OrphanFridge:
		return choice, nil
	case OrphanAuto:
		to = o.Fit
	case OrphanTomorrow, OrphanDayAfter:
		for _, x := range o.Options {
			if x.Kind == choice && (taskID == 0 || x.TaskID == taskID) {
				to = x.Fit
			}
		}
	case OrphanFreezer, OrphanDiscard:
		ok := false
		for _, x := range o.Options {
			ok = ok || x.Kind == choice
		}
		if !ok {
			return choice, ErrBadOrphan
		}
	default:
		return choice, ErrBadOrphan
	}
	if (choice == OrphanAuto || choice == OrphanTomorrow || choice == OrphanDayAfter) && to == nil {
		return choice, ErrBadOrphan
	}
	if to != nil { // в еду: правила хранения проверяет PutPack; не пустили при auto — порция остаётся в холодильнике
		if err := PutPack(tx, org, b.ID, to.TaskID, 0); err != nil {
			if choice == OrphanAuto && !errors.Is(err, gorm.ErrRecordNotFound) {
				return OrphanFridge, nil
			}
			return choice, err
		}
	}
	if err := tx.Where("batch_id = ? AND code = ?", b.ID, models.NoteOrphan).Delete(&models.ReadyNote{}).Error; err != nil {
		return choice, err
	}
	ref := noteRef{batch: b.ID, cook: b.CookID}
	p := map[string]any{"recipe": o.Recipe, "servings": o.Servings, "from_date": o.FromDate, "from_meal": o.FromMeal}
	switch choice {
	case OrphanDiscard:
		return choice, tx.Model(&models.Batch{}).Where("id = ?", b.ID).
			Updates(map[string]any{"state": models.BatchDiscarded, "discarded_at": clock.Now()}).Error
	case OrphanFreezer:
		rec, err := recipeOf(tx, &models.Cook{OrganizationID: org, RecipeID: b.RecipeID, RecipeName: b.Label})
		if err != nil {
			return choice, err
		}
		rec = forStock(tx, org, rec)
		best := models.PackLimit(models.PlaceFreezer, clock.Day(b.EatDate.UTC()), rec, false)
		var c models.Cook
		if tx.Limit(1).Find(&c, b.CookID); c.ID != 0 {
			best = models.PackLimit(models.PlaceFreezer, clock.Day(c.Date.UTC()), rec, false)
		}
		if err := tx.Model(&models.Batch{}).Where("id = ?", b.ID).Updates(map[string]any{"place": models.PlaceFreezer, "best_before": best}).Error; err != nil {
			return choice, err
		}
		p["place"] = models.PlaceFreezer
		return choice, note(tx, org, models.NoteMoved, p, ref)
	}
	p["to_date"], p["to_meal"] = to.Date, to.Meal
	if to.Replaces != "" {
		p["instead_of"] = to.Replaces
	}
	ref.task = to.TaskID
	return choice, note(tx, org, models.NoteMoved, p, ref)
}

// UndoOrphan — «Вернуть» замену: часть id снова в еде taskID вместо блюда recipe, если с тех пор её не трогали
// (лежит в запасе или стоит в неотмеченной еде; выброшенную по выбору при замене тоже возвращаем). Не вышло — тихо.
func UndoOrphan(tx *gorm.DB, org, id, taskID, recipe uint) error {
	b, err := lockPack(tx, org, id)
	if err != nil {
		return sqlErr(err)
	}
	switch b.State {
	case models.BatchDiscarded:
		if err := tx.Model(&models.Batch{}).Where("id = ?", b.ID).Update("state", models.BatchInStock).Error; err != nil {
			return err
		}
		b.State = models.BatchInStock
	case models.BatchPlanned, models.BatchCooked:
		eat, err := loadMeal(tx, org, b.EatTaskID)
		if err != nil || eat == nil || eat.Completed {
			return err
		}
		if err := release(tx, b); err != nil {
			return err
		}
	case models.BatchBase:
		if err := freeBase(tx, b); err != nil {
			return err
		}
	case models.BatchInStock:
	default:
		return nil
	}
	// Точка сохранения: правила хранения не пускают — всё, что PutPack успел, откатываем, порция остаётся в запасе
	// (тихо); ошибку базы возвращаем.
	if err := tx.Transaction(func(t *gorm.DB) error { return PutPack(t, org, b.ID, taskID, recipe) }); err != nil {
		return sqlErr(err)
	}
	return tx.Where("batch_id = ? AND code IN ?", b.ID, []string{models.NoteOrphan, models.NoteMoved}).Delete(&models.ReadyNote{}).Error
}

// sqlErr — ошибка базы (её возвращаем); «не нашли» и отказ по правилам — nil (тихо).
func sqlErr(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return err
	}
	return nil
}
