package batches

import (
	"errors"
	"math"
	"regexp"
	"slices"
	"strconv"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/shopping"
)

// Количество готовки впрок, выбор посуды и пересчёт под новую посуду (docs/заготовки/разработка-24-12/02-контракт.md,
// §4.1, §4.2, §4.4 и §14). Меняются только заготовки в запас: размер частей на еду ведёт сама еда. Сама партия не
// меняется никогда — только по нажатию человека.

var (
	ErrFitChanged = errors.New("fit_changed") // этого выхода уже нет: изменилась посуда или количество
)

// PrepAmountIn — новое количество; nil — не менять.
type PrepAmountIn struct {
	Packs        *int
	PackServings *models.Halves
	Place        *string
}

// prepCook — готовка впрок со всем, что нужно для расчёта. Посуду только читаем: её строку блокирует лишь «Кухня».
type prepCook struct {
	*models.Cook
	rec    models.Recipe
	parts  []models.Batch // без отменённых
	amount models.PrepAmount
}

// open — готовку ещё можно менять: задумана, день не прошёл и не отмечен.
func (c *prepCook) open(tx *gorm.DB) (bool, error) {
	if c.State != models.CookPlanned || c.NotDoneAt != nil || clock.Day(c.Date.UTC()).Before(clock.OrgToday(tx, c.OrganizationID)) {
		return false, nil
	}
	prep, _, err := loadPrep(tx, c.OrganizationID, c.TaskID)
	return err == nil && !prep.Completed, err
}

func readPrepCook(tx *gorm.DB, org, id uint) (*prepCook, error) {
	c, err := loadPrepCook(tx, org, id)
	if err != nil {
		return nil, err
	}
	p := &prepCook{Cook: c}
	if err := tx.Limit(1).Find(&p.rec, c.RecipeID).Error; err != nil {
		return nil, err
	}
	if p.parts, err = prepParts(tx, c); err != nil {
		return nil, err
	}
	p.amount = models.PrepAmountOf(p.rec, p.parts)
	return p, nil
}

func loadOpenCook(tx *gorm.DB, org, id uint) (*prepCook, error) {
	c, err := readPrepCook(tx, org, id)
	if err != nil {
		return nil, err
	}
	if ok, err := c.open(tx); err != nil || !ok {
		return nil, errOr(err, ErrAnswered)
	}
	return c, nil
}

// ChangePrepCook — «Изменить количество»: сколько заготовок, по сколько порций и где они будут лежать. Правка руками
// сбрасывает задуманное раньше количество и выбор про посуду.
func ChangePrepCook(tx *gorm.DB, org, id uint, in PrepAmountIn, actor *uint) error {
	c, err := loadOpenCook(tx, org, id)
	if err != nil {
		return err
	}
	packs, size, place := c.amount.Packs, c.amount.Size, c.amount.Place
	if in.Packs != nil {
		packs = *in.Packs
	}
	if in.PackServings != nil {
		size = *in.PackServings
	}
	if in.Place != nil {
		place = *in.Place
	}
	if place != models.PlaceFreezer && place != models.PlaceFridge {
		return ErrBadPlace
	}
	if packs < 0 || packs > models.MaxPrepParts || !models.ValidServings(size) ||
		packs+c.amount.MealParts == 0 || packs+c.amount.MealParts > models.MaxPrepParts {
		return ErrBadParts
	}
	same := packs == c.amount.Packs && (in.PackServings == nil || c.amount.Stock == models.Halves(packs)*size)
	if same { // разные заготовки не выравниваем, если размер не назвали
		return movePacks(tx, c, place)
	}
	if err := setPacks(tx, c, packs, size, place, actor); err != nil {
		return err
	}
	return saveCook(tx, c.ID, map[string]any{"fit_choice": "", "fit_key": "", "intended_packs": nil})
}

// movePacks — то же количество, другое место.
func movePacks(tx *gorm.DB, c *prepCook, place string) error {
	return tx.Model(&models.Batch{}).Where("cook_id = ? AND eat_task_id IS NULL AND state = ? AND place <> ?",
		c.ID, models.BatchPlanned, place).Update("place", place).Error
}

// setPacks — ровно n заготовок по size порций: имеющиеся правим, недостающие добавляем, лишние отменяем с конца, но
// сначала те, что не отложены как основа блюда.
func setPacks(tx *gorm.DB, c *prepCook, n int, size models.Halves, place string, actor *uint) error {
	have := []models.Batch{}
	salted := c.rec.Audience != "child"
	for _, b := range c.parts {
		if b.EatTaskID == 0 {
			have = append(have, b)
		}
	}
	if len(have) > 0 {
		salted = slices.ContainsFunc(have, func(b models.Batch) bool { return !b.BeforeSalt })
	}
	slices.SortStableFunc(have, func(a, b models.Batch) int { return isBase(b) - isBase(a) })
	for i := range min(n, len(have)) {
		if err := tx.Model(&models.Batch{}).Where("id = ?", have[i].ID).
			Updates(map[string]any{"servings_half": size, "place": place}).Error; err != nil {
			return err
		}
	}
	for i := len(have); i < n; i++ {
		b := models.Batch{OrganizationID: c.OrganizationID, CookID: c.ID, RecipeID: c.RecipeID, Label: c.RecipeName, Lang: c.rec.Lang,
			EatDate: c.Date, Servings: size, Place: place, State: models.BatchPlanned, BeforeSalt: !salted, CreatedByUserID: actor}
		if err := tx.Create(&b).Error; err != nil {
			return err
		}
	}
	// Отменяем последними: у готовки без единой части отменилась бы и она сама.
	for i := len(have) - 1; i >= n; i-- {
		have[i].Servings = 0 // не «пропала», а не нужна: в итоге «Вышло меньше» её не показываем
		if err := cancelUncooked(tx, &have[i]); err != nil {
			return err
		}
	}
	return retotalPrep(tx, c.Cook)
}

func isBase(b models.Batch) int {
	if b.BaseTaskID != nil {
		return 1
	}
	return 0
}

// PrepFitIn — выбор в «Что можно сделать». Остальное — для «Купить»: пункт покупок называет приложение (оно знает язык
// человека), ClientID — номер запроса: повтор второй кастрюли не заведёт.
type PrepFitIn struct {
	Choice, Item, Quantity, ClientID string
}

// SetPrepCookFit — «Что можно сделать», когда партия не входит в посуду: меньше порций, в двух кастрюлях, купить
// кастрюлю или оставить.
func SetPrepCookFit(tx *gorm.DB, org, id uint, in PrepFitIn, actor *uint) error {
	choice := in.Choice
	if !slices.Contains([]string{kitchen.ChoiceReduce, kitchen.ChoiceTwoPots, kitchen.ChoiceBuyPot, kitchen.ChoiceKeep}, choice) {
		return ErrBadChoice
	}
	if choice == kitchen.ChoiceBuyPot {
		return shopping.Do(tx, org, actor, func(s *shopping.Session) error { return buyPot(tx, s, org, id, in) })
	}
	c, err := loadOpenCook(tx, org, id)
	if err != nil {
		return err
	}
	f := c.amount.Fit(models.LoadKitchen(tx, org), c.rec)
	if choice == kitchen.ChoiceReduce && c.IntendedPacks != nil && (f == nil || f.Code == kitchen.FitOK) {
		return nil // повтор: уже уменьшили
	}
	if f == nil || f.Option(choice) == nil {
		return ErrFitChanged
	}
	if choice == kitchen.ChoiceReduce {
		return resize(tx, c, f.Option(choice).Packs, actor)
	}
	return saveCook(tx, c.ID, map[string]any{"fit_choice": choice, "fit_key": f.Key()})
}

// buyPot — «Купить кастрюлю»: пункт в покупках. Готовку не меняем и выбора не храним: предупреждение уйдёт, когда
// кастрюля появится в «Кухне». Повтор выполненного запроса — успех, даже если посуда или готовка с тех пор изменились.
func buyPot(tx *gorm.DB, s *shopping.Session, org, id uint, in PrepFitIn) error {
	if done, err := s.PotAdded(in.ClientID); err != nil || done {
		return err
	}
	c, err := loadOpenCook(tx, org, id)
	if err != nil {
		return err
	}
	f := c.amount.Fit(models.LoadKitchen(tx, org), c.rec)
	if f == nil || f.Option(in.Choice) == nil {
		return ErrFitChanged
	}
	size := f.Option(in.Choice).Size
	// Размер считаем мы, а название прислали: в нём другое число — человек видел прежний расчёт.
	if n := digits.FindAllString(in.Item, -1); len(n) > 0 && !slices.Contains(n, strconv.Itoa(size)) {
		return ErrFitChanged
	}
	return s.AddPot(in.ClientID, in.Item, in.Quantity, size)
}

var digits = regexp.MustCompile(`\d+`)

// resize — столько заготовок, сколько входит в посуду; первое уменьшение запоминает, сколько задумали.
func resize(tx *gorm.DB, c *prepCook, n int, actor *uint) error {
	fields := map[string]any{"fit_choice": "", "fit_key": ""}
	if n != c.amount.Packs || c.amount.Stock != models.Halves(n)*c.amount.Size {
		if err := setPacks(tx, c, n, c.amount.Size, c.amount.Place, actor); err != nil {
			return err
		}
		if n < c.amount.Packs && c.IntendedPacks == nil {
			fields["intended_packs"] = c.amount.Packs
		}
	}
	return saveCook(tx, c.ID, fields)
}

// proposal — сколько заготовок готовить под посуду k: наибольшее целое, что входит, но не больше задуманного.
// ok=false — оставить как есть: менять нечего или не входит ни одной.
func (c *prepCook) proposal(k kitchen.Kitchen) (n int, ok bool) {
	want := c.amount
	if c.IntendedPacks != nil {
		want.Packs = min(*c.IntendedPacks, models.MaxPrepParts-want.MealParts)
		if want.Packs != c.amount.Packs {
			want.Stock = models.Halves(want.Packs) * want.Size
		}
	}
	if want.Packs < 1 {
		return 0, false
	}
	n = want.Packs
	if f := want.Fit(k, c.rec); f != nil && f.Code != kitchen.FitOK {
		less := f.Option(kitchen.ChoiceReduce)
		if less == nil {
			return 0, false
		}
		n = less.Packs
	}
	return n, n != c.amount.Packs
}

// Recheck — готовка впрок, которой касается перемена посуды.
type Recheck struct {
	CookID     uint          `json:"cook_id"`
	TaskID     uint          `json:"task_id"`
	Date       string        `json:"date"`
	RecipeID   uint          `json:"recipe_id"`
	RecipeName string        `json:"recipe_name"`
	Total      models.Halves `json:"total"`
	To         *RecheckTo    `json:"to"` // что станет после «Пересчитать»; null — то же количество
}

// RecheckTo — предложенное количество.
type RecheckTo struct {
	Packs        int           `json:"packs"`
	PackServings models.Halves `json:"pack_servings"`
	Total        models.Halves `json:"total"`
}

// RecheckKitchen — о каких готовках спросить «Пересчитать готовку впрок?», когда посуда before стала after: все
// задуманные с сегодняшнего дня, у рецепта которых есть данные о посуде. Черновик недели готовок в днях не имеет.
func RecheckKitchen(db *gorm.DB, org uint, before, after kitchen.Kitchen) ([]Recheck, error) {
	out := []Recheck{}
	if !kitchen.FitChanged(before, after) {
		return out, nil
	}
	var ids []uint
	if err := db.Model(&models.Cook{}).Where("organization_id = ? AND prep AND state = ? AND date >= ?",
		org, models.CookPlanned, clock.OrgToday(db, org)).Order("date, id").Pluck("id", &ids).Error; err != nil {
		return nil, err
	}
	for _, id := range ids {
		c, err := readPrepCook(db, org, id)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			continue // убрали, пока читали
		}
		if err != nil {
			return nil, err
		}
		if c.rec.Batch == nil || len(c.rec.Batch.Vessels) == 0 {
			continue
		}
		if ok, err := c.open(db); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		} else if !ok {
			continue
		}
		r := Recheck{CookID: c.ID, TaskID: c.TaskID, Date: c.Date.UTC().Format(time.DateOnly), RecipeID: c.RecipeID,
			RecipeName: c.RecipeName, Total: c.Total}
		if n, ok := c.proposal(after); ok {
			r.To = &RecheckTo{Packs: n, PackServings: c.amount.Size, Total: c.amount.Meals + models.Halves(n)*c.amount.Size}
		}
		out = append(out, r)
	}
	return out, nil
}

// Recalculated — готовка, у которой «Пересчитать» изменил количество.
type Recalculated struct {
	CookID uint          `json:"cook_id"`
	TaskID uint          `json:"task_id"`
	Total  models.Halves `json:"total"`
}

// RecalculateKitchen — «Пересчитать»: количество готовок ids под посуду дома, посчитанное заново. Чужая или
// незнакомая готовка — gorm.ErrRecordNotFound и ни одной правки; уже приготовленные и прошедшие пропускаем.
func RecalculateKitchen(tx *gorm.DB, org uint, ids []uint, actor *uint) ([]Recalculated, error) {
	ids = slices.Compact(slices.Sorted(slices.Values(ids)))
	if len(ids) > 0 && ids[len(ids)-1] > math.MaxInt64 { // такого номера в базе быть не может, запрос на нём падает
		return nil, gorm.ErrRecordNotFound
	}
	var own int64
	if err := tx.Model(&models.Cook{}).Where("organization_id = ? AND prep AND id IN ?", org, ids).Count(&own).Error; err != nil {
		return nil, err
	}
	if int(own) != len(ids) {
		return nil, gorm.ErrRecordNotFound
	}
	k := models.LoadKitchen(tx, org)
	out := []Recalculated{}
	for _, id := range ids {
		c, err := loadOpenCook(tx, org, id)
		if errors.Is(err, ErrAnswered) || errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		was := c.Total
		n, ok := c.proposal(k)
		if !ok {
			continue
		}
		if err := resize(tx, c, n, actor); err != nil {
			return nil, err
		}
		if c.Total != was {
			out = append(out, Recalculated{CookID: c.ID, TaskID: c.TaskID, Total: c.Total})
		}
	}
	return out, nil
}
