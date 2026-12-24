package models

import (
	"errors"
	"os"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Запас: пакеты без еды в холодильнике и морозилке (PRD автоплана: словарь «Пакет запаса», H2–H5, 7, 10 «Запас»;
// задача 06). Жёсткие правила хранения — здесь, в одном месте: их проверяют и ручная раскладка (batches), и
// заведение дня «из запаса» (routines).
//
// Правила для малыша — по ответу специалиста 10.12.2026 (PRD 7, helper/docs/work/meal-prep/food-safety.md): детские
// порции в морозилке до 3 месяцев, разморозка в холодильнике и съесть за 24 часа, из холодильника — до завтра, как взрослым.

// Ошибки правил — машинные коды ответа.
var (
	ErrFridgeTooLong  = errors.New("fridge_too_long")  // в холодильнике — только до завтра (H2): дольше — в морозилку
	ErrFreezerTooLong = errors.New("freezer_too_long") // дольше срока рецепта в морозилке
	ErrExpired        = errors.New("expired")          // срок вышел к этой еде (H5); у размороженного — 24 часа
	ErrKidStockOff    = errors.New("kid_stock_off")    // детские пакеты выключены (kid_stock_enabled — выключатель)
	ErrSalted         = errors.New("salted")           // малышу — только пакет «до соли» (H4)
	ErrThawLate       = errors.New("thaw_late")        // малышу из морозилки в тот же день: разморозить в холодильнике не успеть
	ErrPackTaken      = errors.New("pack_taken")       // пакет уже в другой еде, съеден или выброшен (H5: целиком, один раз)
	ErrFreezerNotOK   = errors.New("freezer_not_ok")   // у рецепта нет «можно заморозить»: морозилка закрыта (ответ Тани, 10.12.2026)
	ErrBadBestBefore  = errors.New("bad_date")         // срок с упаковки дальше BoughtYears: опечатка в годе
)

// BoughtYears — срок с упаковки покупного пакета не дальше стольких лет от сегодня.
const BoughtYears = 3

// FreezerMonthsDefault — сколько пакет лежит в морозилке, если у рецепта срок не задан.
const FreezerMonthsDefault = 3

// KidFreezerMonths — детская порция («до соли») в морозилке не дольше стольких месяцев, даже если рецепт держится
// дольше (ответ специалиста 10.12.2026).
const KidFreezerMonths = 3

// ThawHours — после «Достать» пакет съесть за столько часов (H3).
const ThawHours = 24

// KidStockOn — можно ли детской еде ставить пакеты (и детские части в морозилку). По умолчанию включено во всех домах
// (ответ специалиста 10.12.2026); kid_stock_enabled = false — выключатель на случай отката. KID_STOCK_ENABLED=1
// включает всем домам сразу и сильнее настройки дома (выключить одному дому при нём нельзя).
func KidStockOn(db *gorm.DB, org uint) bool {
	if v := os.Getenv("KID_STOCK_ENABLED"); v == "1" || v == "true" {
		return true
	}
	var o Organization
	return db.Select("id", "kid_stock_enabled").First(&o, org).Error == nil && o.KidStockEnabled
}

// PackLimit — до какого дня пакет может лежать, если положили его в день made (H2): холодильник — меньшее из срока
// рецепта и «только на завтра», морозилка — срок рецепта или FreezerMonthsDefault; детская порция (beforeSalt) — не
// дольше KidFreezerMonths.
func PackLimit(place string, made time.Time, r Recipe, beforeSalt bool) time.Time {
	if place == PlaceFridge {
		days := FridgeDays
		if r.FridgeDays != nil && *r.FridgeDays > 0 && *r.FridgeDays < days {
			days = *r.FridgeDays
		}
		return made.AddDate(0, 0, days)
	}
	months := FreezerMonthsDefault
	if r.FreezerMonths != nil && *r.FreezerMonths > 0 {
		months = *r.FreezerMonths
	}
	if beforeSalt {
		months = min(months, KidFreezerMonths)
	}
	until := made.AddDate(0, months, 0)
	if until.Day() != made.Day() { // такого дня в месяце нет — последний день, как weekplan.Date.AddMonths
		until = until.AddDate(0, 0, -until.Day())
	}
	return until
}

// InVacuum — рецепт со сроком морозилки для новой заготовки: есть вакууматор (vacuum) и срок в вакууме известен —
// берём его. Уже лежащих заготовок не касается: у них свой «съесть до».
func (r Recipe) InVacuum(vacuum bool) Recipe {
	if vacuum && r.FreezerMonthsVacuum != nil && *r.FreezerMonthsVacuum > 0 {
		r.FreezerMonths = r.FreezerMonthsVacuum
	}
	return r
}

// CheckPlace — пакет рецепта r можно положить в place: в морозилку — только рецепт «можно заморозить».
// Пакет без рецепта (покупное, r пустой) — в любое место.
func CheckPlace(place string, r Recipe) error {
	if place == PlaceFreezer && r.ID != 0 && !r.FreezerOK {
		return ErrFreezerNotOK
	}
	return nil
}

// CheckBestBefore — «съесть до» в пределах правил хранения: не в прошлом и не дальше PackLimit.
func CheckBestBefore(place string, made, bestBefore time.Time, r Recipe, beforeSalt bool) error {
	switch {
	case bestBefore.Before(made):
		return ErrExpired
	case !bestBefore.After(PackLimit(place, made, r, beforeSalt)):
		return nil
	case place == PlaceFridge:
		return ErrFridgeTooLong
	default:
		return ErrFreezerTooLong
	}
}

// CheckBoughtBestBefore — «Годен до» с упаковки покупного пакета (без рецепта, задача 15): правила хранения
// приложения («холодильник — только до завтра», срок морозилки) для него не действуют — действует введённый срок,
// только не в прошлом и не дальше BoughtYears.
func CheckBoughtBestBefore(made, bestBefore time.Time) error {
	switch {
	case bestBefore.Before(made):
		return ErrExpired
	case bestBefore.After(made.AddDate(BoughtYears, 0, 0)):
		return ErrBadBestBefore
	}
	return nil
}

// PackMeal — еда, в которую ставят пакет. Date — день (полночь UTC), Time — «ЧЧ:ММ», Loc — пояс дома.
type PackMeal struct {
	Date   time.Time
	Time   string
	ForKid bool
	Loc    *time.Location
}

// At — когда еда, как момент времени.
func (m PackMeal) At() time.Time {
	loc := m.Loc
	if loc == nil {
		loc = time.UTC
	}
	h, mm := 23, 59
	if t, err := time.Parse("15:04", m.Time); err == nil {
		h, mm = t.Hour(), t.Minute()
	}
	return time.Date(m.Date.Year(), m.Date.Month(), m.Date.Day(), h, mm, 0, 0, loc)
}

// PackFits — можно ли поставить пакет в эту еду (H3–H5). today — сегодня в доме, kidOn — KidStockOn. Малышу из
// холодильника — как взрослым, до «съесть до» (H3 после ответа специалиста 10.12.2026), размороженный — за 24 часа.
func PackFits(b Batch, m PackMeal, now time.Time, kidOn bool) error {
	if b.BestBefore == nil {
		return ErrPackTaken
	}
	if m.Date.After(*b.BestBefore) || (b.ThawedAt != nil && m.At().After(b.ThawedAt.Add(ThawHours*time.Hour))) {
		return ErrExpired
	}
	if !m.ForKid {
		return nil
	}
	switch {
	case !kidOn:
		return ErrKidStockOff
	case !b.BeforeSalt:
		return ErrSalted
	case b.Place == PlaceFridge: // размороженный тоже в холодильнике: 24 часа проверены выше
		return nil
	case now.After(m.ThawBy()):
		return ErrThawLate // «Достать» накануне уже прошло: за ночь в холодильнике не разморозится
	}
	return nil
}

// ThawBy — когда пакет для этой еды надо достать из морозилки: накануне в ThawAt (12:00 или 20:00), время дома.
func (m PackMeal) ThawBy() time.Time {
	loc := m.Loc
	if loc == nil {
		loc = time.UTC
	}
	h, mm := 20, 0
	if ThawAt(m.Time) == "12:00" {
		h = 12
	}
	d := m.Date.AddDate(0, 0, -1)
	return time.Date(d.Year(), d.Month(), d.Day(), h, mm, 0, 0, loc)
}

// PackExpired — срок пакета вышел сейчас: «съесть до» раньше сегодняшнего дня дома или прошло 24 часа после «Достать».
// Одно правило для экрана «Запас» и «Съели» (просроченный — только «Выбросили»).
func PackExpired(b Batch, now time.Time, loc *time.Location) bool {
	if loc == nil {
		loc = time.UTC
	}
	if b.BestBefore != nil && b.BestBefore.Format(time.DateOnly) < now.In(loc).Format(time.DateOnly) {
		return true
	}
	return b.ThawedAt != nil && now.After(b.ThawedAt.Add(ThawHours*time.Hour))
}

// ThawAt — во сколько накануне напоминаем достать из морозилки: еда до 12:00 (12:00 тоже) — в 12:00, позже — в 20:00.
func ThawAt(mealTime string) string {
	if mealTime != "" && mealTime <= "12:00" {
		return "12:00"
	}
	return "20:00"
}

// ClaimPack — самый старый подходящий пакет для блюда еды «из запаса» (feed_mode = stock): тип рецепта из types,
// порядок «съесть до» ↑, приготовлено ↑, id ↑ (PRD 6.4, фаза Б, шаг 1). Строка выбранного пакета блокируется до конца
// транзакции (занятые другими пропускаем); отдать его еде — TakePack в той же транзакции. nil — подходящего нет.
func ClaimPack(tx *gorm.DB, org uint, types []uint, m PackMeal, now time.Time, kidOn bool, skip map[uint]bool) (*Batch, error) {
	if len(types) == 0 || (m.ForKid && !kidOn) {
		return nil, nil
	}
	q := tx.Model(&Batch{}).Select("batches.*").
		Joins("JOIN recipes r ON r.id = batches.recipe_id AND r.organization_id = batches.organization_id").
		Joins("LEFT JOIN cooks c ON c.id = batches.cook_id").
		Where("batches.organization_id = ? AND batches.state = ? AND batches.best_before >= ? AND r.dish_type_id IN ?",
			org, BatchInStock, m.Date, types)
	if m.ForKid {
		q = q.Where("batches.before_salt")
	}
	var list []Batch
	if err := q.Order("batches.best_before, c.date, batches.id").Find(&list).Error; err != nil || len(list) == 0 {
		return nil, err
	}
	bases, err := BaseRecipes(tx, org) // основу для других блюд сами блюдом не ставим
	if err != nil {
		return nil, err
	}
	// Блокируем только выбранный: занятый другой транзакцией («Съели», «В еду», соседний день) — пропускаем.
	for i := range list {
		if skip[list[i].RecipeID] || bases[list[i].RecipeID] || PackFits(list[i], m, now, kidOn) != nil {
			continue
		}
		var got []Batch
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
			Where("id = ? AND state = ?", list[i].ID, BatchInStock).Find(&got).Error; err != nil {
			return nil, err
		}
		if len(got) == 1 {
			return &got[0], nil
		}
	}
	return nil, nil
}

// TakePack отдаёт пакет блюду номер pos еды task (день date): пакет — «готовое» в этой еде.
func TakePack(tx *gorm.DB, b *Batch, task uint, date time.Time, pos int) error {
	res := tx.Model(&Batch{}).Where("id = ? AND state = ?", b.ID, BatchInStock).Updates(map[string]any{
		"eat_task_id": task, "eat_date": date, "position": pos, "prev_recipe_id": nil, "eat_added": false, "state": BatchCooked})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrPackTaken
	}
	b.EatTaskID, b.EatDate, b.Position, b.State = task, date, &pos, BatchCooked
	return nil
}
