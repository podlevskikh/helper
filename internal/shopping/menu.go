package shopping

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/quantity"
	"podlevskikh/awesomeProject/internal/routines"
)

// Меню → список. Собранное помнится блюдами (shopping_menu_dishes: день + приём пищи + блюдо + порции) и продуктами
// блюд (shopping_needs: снимок рецепта и пункт, куда вошло). Поменяли меню — Sync сравнивает собранное с меню и
// подстраивает некупленное; купленное, правленое и удалённое руками не трогает.

// MaxDays — на сколько дней вперёд собирают меню.
const MaxDays = 7

// MaxAhead — на сколько дней вперёд может начинаться сбор: столько же, на сколько вперёд утверждают недели
// (plans.HorizonWeeks).
const MaxAhead = 28

// EnsureDays заводит ближайшие дни и те, что уже взяли в список дальше них (неделю после утверждения берут целиком):
// правка распорядка убирает все будущие дни, и без дальних подстройка сочла бы их блюда убранными из меню.
func EnsureDays(db *gorm.DB, org uint) {
	today := clock.OrgToday(db, org)
	var dates []time.Time
	for i := 0; i < MaxDays; i++ {
		dates = append(dates, today.AddDate(0, 0, i))
	}
	var far []string
	if err := db.Model(&models.ShoppingMenuDish{}).Where("organization_id = ? AND date >= ?", org,
		today.AddDate(0, 0, MaxDays).Format(dateFormat)).Distinct().Order("date").Pluck("date", &far).Error; err != nil {
		log.Printf("shopping: collected days of org %d: %v", org, err)
	}
	for _, s := range far {
		if d, err := time.Parse(dateFormat, s); err == nil {
			dates = append(dates, d)
		}
	}
	routines.EnsureDates(db, org, dates)
}

// EnsureFrom заводит дни сбора, который начинается не сегодня: дальше MaxDays дней приложение их само не держит.
func EnsureFrom(db *gorm.DB, org uint, from time.Time, n int) {
	from, n = span(clock.OrgToday(db, org), from, n)
	dates := make([]time.Time, 0, n)
	for i := 0; i < n; i++ {
		dates = append(dates, from.AddDate(0, 0, i))
	}
	routines.EnsureDates(db, org, dates)
}

// span — дни сбора: пустое начало — сегодня; прошедшие дни недели отрезаем, конец остаётся тем же (хотя бы сегодня).
func span(today, from time.Time, n int) (time.Time, int) {
	if from.IsZero() {
		return today, n
	}
	if from.Before(today) {
		n -= int(today.Sub(from).Hours() / 24)
		from = today
	}
	return from, max(n, 1)
}

// DayInfo — день меню и кем он добавлен в список.
type DayInfo struct {
	Date    string
	Dishes  []string
	Meals   []DayMeal
	Added   bool
	AddedBy *uint
	AddedAt time.Time
	// Waiting — автоплан включён, а план недели этого дня ещё не собран: блюд нет, они придут с планом (09).
	Waiting bool
}

// PlanWaiting — день ждёт план недели (ставит пакет plans; без него — никогда).
var PlanWaiting func(db *gorm.DB, org uint, date time.Time) bool

// DayMeal — приём пищи дня и его блюда (пусто — рецепта нет).
type DayMeal struct {
	Meal   string   `json:"meal"`
	Dishes []string `json:"dishes"`
}

// DishRef — блюдо, у рецепта которого не записаны продукты.
type DishRef struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

// Почему из меню нечего добавить (Plan.Empty).
const (
	EmptyNoMeals     = "no_meals"     // в эти дни нет приёмов пищи
	EmptyNoRecipes   = "no_recipes"   // приёмы пищи есть, рецептов у них нет
	EmptyNoProducts  = "no_products"  // блюда есть, но у их рецептов не записаны продукты
	EmptyWaitingPlan = "waiting_plan" // блюд нет: дни ждут план недели (автоплан, 09)
)

// Change — что станет с пунктом после сбора.
type Change struct {
	Item      string
	Quantity  string
	Parts     []quantity.Part
	PrevParts []quantity.Part
}

// Covered — пункт, вписанный руками, покрывает меню: в списке большее из двух («Kiwi: 8, для меню нужно 4»).
type Covered struct {
	Item   string `json:"item"`
	Manual string `json:"manual"` // сколько вписано руками
	Menu   string `json:"menu"`   // сколько нужно блюдам, уже в списке и добавляемым
}

// Plan — что попадёт (или попало) в список.
type Plan struct {
	From, To string
	Days     []DayInfo
	NewDays  []string
	// ChangedDays — уже добавленные дни, где меню выросло (новое, вернувшееся блюдо, больше порций): их продукты
	// добираются той же кнопкой. Они есть и в NewDays (так было до 21.12). Grown — сколько продуктов это добавит или
	// увеличит.
	ChangedDays []string
	Grown       int
	Covered     []Covered
	Add         []Change
	More        []Change
	Bought      []string
	Pantry      []string
	// NoProducts — блюда ещё не добавленных дней без продуктов в рецепте; Empty — почему добавить нечего.
	NoProducts []DishRef
	Empty      string
}

type dishKey struct {
	date, meal string
	recipe     uint
}

// current — блюдо в меню сейчас.
type current struct {
	key      dishKey
	recipe   models.Recipe
	servings models.Halves
	base     bool // все эти порции собирают из отложенной основы
	passed   bool
}

func currentDishes(db *gorm.DB, org uint, from, to time.Time) ([]*current, error) {
	out, _, err := currentMenu(db, org, from, to)
	return out, err
}

// currentMenu — блюда меню и сами дни (с приёмами пищи без рецепта).
func currentMenu(db *gorm.DB, org uint, from, to time.Time) ([]*current, []menu.Day, error) {
	days, err := menu.Menu(db, org, from, to, clock.OrgNow(db, org))
	if err != nil {
		return nil, nil, err
	}
	out := []*current{}
	at := map[dishKey]*current{}
	for _, d := range days {
		for _, m := range d.Meals {
			for _, dish := range m.Dishes() {
				k := dishKey{d.Date, m.Meal, dish.Recipe.ID}
				if c := at[k]; c != nil { // то же блюдо двум людям в один приём
					if dish.Servings > 0 { // основа только у одного — продукты берём на всех
						c.base = dish.Base && (c.base || c.servings == 0)
					}
					c.servings += dish.Servings
					c.passed = c.passed && m.Passed
					continue
				}
				c := &current{key: k, recipe: dish.Recipe, servings: dish.Servings, base: dish.Base, passed: m.Passed}
				at[k] = c
				out = append(out, c)
			}
		}
	}
	return out, days, nil
}

// recorded — собранные блюда с сегодняшнего дня.
func recorded(db *gorm.DB, org uint, today string) ([]*models.ShoppingMenuDish, error) {
	var rows []*models.ShoppingMenuDish
	err := db.Where("organization_id = ? AND date >= ?", org, today).Order("created_at, id").Find(&rows).Error
	return rows, err
}

func keyOf(d *models.ShoppingMenuDish) dishKey { return dishKey{d.Date, d.Meal, d.RecipeID} }

// ── Подстройка под меню ──────────────────────────────────────────────────────

type change struct {
	rec      *models.ShoppingMenuDish // собранное блюдо (nil — новое)
	cur      *current                 // блюдо в меню (nil — убрали)
	servings models.Halves
	base     bool // из отложенной основы: заменённые ею продукты не покупаем
}

// lostBase — блюдо собирали в список с основой, а теперь её нет: его продукты снова нужны.
func (c change) lostBase() bool {
	return c.rec != nil && c.cur != nil && c.rec.BaseReady && !c.base && c.servings > 0
}

func diff(db *gorm.DB, org uint) ([]change, error) {
	today := clock.OrgToday(db, org)
	recs, err := recorded(db, org, today.Format(dateFormat))
	if err != nil || len(recs) == 0 {
		return nil, err
	}
	last := today
	added := map[string]bool{}
	byKey := map[dishKey]*models.ShoppingMenuDish{}
	for _, r := range recs {
		added[r.Date] = true
		byKey[keyOf(r)] = r
		if t, err := time.Parse(dateFormat, r.Date); err == nil && t.After(last) {
			last = t
		}
	}
	cur, err := currentDishes(db, org, today, last)
	if err != nil {
		return nil, err
	}
	out := []change{}
	seen := map[dishKey]bool{}
	fresh := []*current{}
	for _, c := range cur {
		if !added[c.key.date] {
			continue
		}
		r := byKey[c.key]
		if r == nil {
			if !c.passed {
				fresh = append(fresh, c)
			}
			continue
		}
		seen[c.key] = true
		if (r.Removed || r.Servings != c.servings || c.servings > 0 && r.BaseReady != c.base) && !c.passed {
			out = append(out, change{rec: r, cur: c, servings: c.servings, base: c.base})
		}
	}
	gone := []*models.ShoppingMenuDish{}
	for _, r := range recs {
		if !r.Removed && !seen[keyOf(r)] {
			gone = append(gone, r)
		}
	}
	// То же блюдо в другом приёме пищи или в другой собранный день — перенесли: ничего не докупаем.
	for _, sameDay := range []bool{true, false} {
		for i, c := range fresh {
			if c == nil {
				continue
			}
			for j, r := range gone {
				if r != nil && r.RecipeID == c.key.recipe && (!sameDay || r.Date == c.key.date) {
					out = append(out, change{rec: r, cur: c, servings: c.servings, base: c.base})
					fresh[i], gone[j] = nil, nil
					break
				}
			}
		}
	}
	for _, r := range gone {
		if r != nil {
			out = append(out, change{rec: r})
		}
	}
	for _, c := range fresh {
		if c != nil {
			out = append(out, change{cur: c, servings: c.servings, base: c.base})
		}
	}
	return out, nil
}

// LockLive — блокировка живого списка раньше строк меню: так же её берёт удаление аккаунта, и они не ждут друг друга
// по кругу. Списка ещё нет — блокировать нечего.
func LockLive(tx *gorm.DB, org uint) error {
	var id uint
	return tx.Raw("SELECT id FROM shopping_lists WHERE organization_id = ? AND status = 'open' FOR UPDATE", org).Scan(&id).Error
}

// SyncTx — подстроить список под меню внутри транзакции изменения меню (замена блюда, порции…). actor — кто поменял.
func SyncTx(tx *gorm.DB, org uint, actor *uint) error {
	ch, err := diff(tx, org)
	if err != nil || len(shrinkOnly(ch)) == 0 {
		return err
	}
	return Do(tx, org, actor, func(s *Session) error { return s.Sync() })
}

// SyncNow — то же при чтении: ловит всё, что меняет меню без нас (выходной, пересборка дня, «Ритм дома»), и прошедшие
// дни (settlePast). Есть расхождение с меню — сначала досбираем дни: их могли стереть, чтобы собрать заново.
func SyncNow(db *gorm.DB, org uint) error {
	ch, err := diff(db, org)
	if err != nil {
		return err
	}
	past, err := pastPending(db, org)
	if err != nil {
		return err
	}
	shrink := len(shrinkOnly(ch)) > 0
	if !shrink && !past {
		return nil
	}
	if shrink {
		EnsureDays(db, org)
	}
	return Do(db, org, nil, func(s *Session) error { return s.Sync() })
}

// shrinkOnly — сама подстройка списка ничего не добавляет (решение владелицы 05.12.2026: «в список попадает
// только то, что я сама взяла из меню»). Убрали блюдо или порций стало меньше — некупленное уходит; новое блюдо
// в уже собранном дне, вернувшееся блюдо и рост порций ждут «Взять из меню». Перенос блюда в другой приём —
// не покупка: собранное переезжает, но порций не больше прежнего. Основа блюда появилась — продукты, которые она
// заменяет, уходят; пропала — это рост: ждёт «Взять из меню».
func shrinkOnly(ch []change) []change {
	out := ch[:0]
	for _, c := range ch {
		switch {
		case c.rec == nil: // новое блюдо
			continue
		case c.cur == nil: // блюдо ушло
		case c.rec.Removed: // блюдо вернулось
			continue
		default: // порций не больше прежнего; пропала основа — её продукты ждут, как рост
			c.base = c.base || c.lostBase()
			c.servings = min(c.servings, c.rec.Servings)
			if keyOf(c.rec) == c.cur.key && c.servings == c.rec.Servings && (c.servings == 0 || c.base == c.rec.BaseReady) {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}

// Returned — собранные блюда, у которых пропала основа: их продукты ждут «Взять из меню». Сравнивают до и после правки
// (ReturnedMore), чтобы сказать «Продукты вернулись».
func Returned(db *gorm.DB, org uint) (map[string]bool, error) {
	ch, err := diff(db, org)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, c := range ch {
		if c.lostBase() {
			out[fmt.Sprint(c.cur.key)] = true
		}
	}
	return out, nil
}

// ReturnedMore — в after есть блюда, которых не было в before.
func ReturnedMore(before, after map[string]bool) bool {
	for k := range after {
		if !before[k] {
			return true
		}
	}
	return false
}

// growth — то, что подстройка отложила до «Взять из меню» (после shrinkOnly в расхождении остаётся только это):
// новое блюдо в собранном дне, вернувшееся блюдо, порций стало больше (в том числе «на два раза»).
func growth(ch []change, from, to string) []change {
	var out []change
	for _, c := range ch {
		if c.cur != nil && c.cur.key.date >= from && c.cur.key.date <= to {
			out = append(out, c)
		}
	}
	return out
}

// Sync приводит собранное к меню — только в сторону «меньше» (shrinkOnly) — и отпускает доли прошедших дней.
func (s *Session) Sync() error {
	if err := s.settlePast(); err != nil {
		return err
	}
	ch, err := diff(s.tx, s.Org)
	if err != nil {
		return err
	}
	return s.apply(shrinkOnly(ch))
}

// apply вносит изменения меню в собранное.
func (s *Session) apply(ch []change) error {
	var err error
	// Сначала убираем, потом добавляем: «было блюдо А, стало Б» с общим продуктом — просто другое количество.
	touched := map[uint]bool{}
	var attach []*models.ShoppingNeed
	collect := ""
	for _, pass := range []bool{false, true} {
		for _, c := range ch {
			if (c.cur != nil) != pass {
				continue
			}
			var loose []*models.ShoppingNeed
			if c.rec == nil {
				d, needs, err := s.newDish(c.cur, s.collectOf(c.cur.key.date))
				if err != nil {
					return err
				}
				collect = d.Collect
				for _, n := range needs {
					if !n.Pantry {
						loose = append(loose, n)
					}
				}
			} else {
				if c.cur != nil {
					c.rec.Date, c.rec.Meal, c.rec.Recipe = c.cur.key.date, c.cur.key.meal, c.cur.recipe.Name
					c.rec.Removed, c.rec.Servings, c.rec.BaseReady = false, c.servings, c.base && c.servings > 0
				} else {
					c.rec.Removed = true
				}
				if err := s.tx.Save(c.rec).Error; err != nil {
					return err
				}
				collect = c.rec.Collect
				skip := map[string]bool{}
				if c.base && c.cur != nil {
					skip = menu.ReplacedKeys(c.cur.recipe)
				}
				if loose, err = s.scale(c.rec, c.servings, skip, touched); err != nil {
					return err
				}
			}
			attach = append(attach, loose...)
		}
	}
	_, err = s.attachTouched(attach, collect, touched, false)
	return err
}

// collectOf — op_id сбора, в котором добавили день.
func (s *Session) collectOf(date string) string {
	var d models.ShoppingMenuDish
	s.tx.Where("organization_id = ? AND date = ?", s.Org, date).Order("created_at, id").First(&d)
	return d.Collect
}

// scale — продукты блюда на новое число порций (0 — блюдо убрали); skip — продукты, которых не нужно: их заменяет
// отложенная основа. Возвращает то, чего теперь не хватает в списке.
func (s *Session) scale(d *models.ShoppingMenuDish, all models.Halves, skip map[string]bool, touched map[uint]bool) ([]*models.ShoppingNeed, error) {
	var rows []*models.ShoppingNeed
	if err := s.tx.Where("dish_id = ?", d.ID).Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	type group struct{ rows []*models.ShoppingNeed }
	groups := map[string]*group{}
	order := []string{}
	for _, n := range rows {
		k := menu.Key(n.Name) + "|" + n.Unit
		if groups[k] == nil {
			groups[k] = &group{}
			order = append(order, k)
		}
		groups[k].rows = append(groups[k].rows, n)
	}
	var loose []*models.ShoppingNeed
	for _, k := range order {
		var settled float64
		var bought, deleted bool
		var open []*models.ShoppingNeed // в списке некупленным или пока никуда
		for _, n := range groups[k].rows {
			st, err := s.stateOf(n)
			if err != nil {
				return nil, err
			}
			switch st {
			case needBought:
				bought = true
				settled += n.Amount
			case needDeleted:
				deleted = true
			default:
				open = append(open, n)
			}
		}
		if deleted { // убрали руками — больше не предлагаем
			continue
		}
		first := groups[k].rows[0]
		servings := all
		if skip[menu.Key(first.Name)] {
			servings = 0
		}
		want := first.Per*servings.Servings() - settled
		needed := want > 1e-9
		if first.Per == 0 {
			want, needed = 0, servings > 0 && !bought
		}
		for i, n := range open {
			if n.ItemID != nil {
				touched[*n.ItemID] = true
			}
			switch {
			case i > 0: // лишняя доля
				if err := s.tx.Delete(n).Error; err != nil {
					return nil, err
				}
				continue
			case needed:
				n.Amount = want
				if n.ItemID == nil && !n.Pantry {
					loose = append(loose, n)
				}
			default:
				n.Amount = 0
				n.ItemID = nil
			}
			if err := s.tx.Save(n).Error; err != nil {
				return nil, err
			}
		}
		if len(open) == 0 && needed && !first.Pantry {
			n := &models.ShoppingNeed{OrganizationID: s.Org, DishID: d.ID, Name: first.Name, Per: first.Per, Amount: want,
				Unit: first.Unit, Raw: first.Raw}
			if err := s.tx.Create(n).Error; err != nil {
				return nil, err
			}
			loose = append(loose, n)
		}
	}
	return loose, nil
}

const (
	needOpen = iota
	needBought
	needDeleted
)

// stateOf — что стало с долей продукта: в списке (или пока никуда), куплена, убрана руками.
func (s *Session) stateOf(n *models.ShoppingNeed) (int, error) {
	if n.ItemID == nil {
		return needOpen, nil
	}
	if it := s.active(*n.ItemID); it != nil {
		if it.Purchased {
			return needBought, nil
		}
		return needOpen, nil
	}
	var it models.ShoppingListItem
	err := s.tx.First(&it, *n.ItemID).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound): // запись истории удалили
		return needBought, nil
	case err != nil:
		return 0, err
	case it.RemovedAt != nil && it.RemovedAuto:
		return needOpen, nil
	case it.RemovedAt != nil:
		return needDeleted, nil
	}
	return needBought, nil
}

// newDish записывает блюдо собранным и его продукты (пока никуда).
func (s *Session) newDish(c *current, collect string) (*models.ShoppingMenuDish, []*models.ShoppingNeed, error) {
	mem, err := memories(s.tx, s.Org)
	if err != nil {
		return nil, nil, err
	}
	d := &models.ShoppingMenuDish{OrganizationID: s.Org, Date: c.key.date, Meal: c.key.meal, RecipeID: c.key.recipe,
		Recipe: c.recipe.Name, Servings: c.servings, BaseReady: c.base, Collect: collect, AddedByUserID: s.Actor, CreatedAt: s.Now}
	if err := s.tx.Create(d).Error; err != nil {
		return nil, nil, err
	}
	out := []*models.ShoppingNeed{}
	skip := map[string]bool{}
	if c.base { // помним и заменённые продукты: пропадёт основа — их снова предложит «Взять из меню»
		skip = menu.ReplacedKeys(c.recipe)
	}
	// Готовое (на два раза, порций 0): помним блюдо, чтобы день считался собранным, но продуктов не берём.
	for _, n := range menu.DishNeeds(c.recipe) {
		row := &models.ShoppingNeed{OrganizationID: s.Org, DishID: d.ID, Name: oneLine(n.Name, maxItem), Per: n.Amount,
			Amount: n.Amount * c.servings.Servings(), Unit: n.Unit, Raw: n.Raw, Pantry: atHome(mem, n)}
		replaced := skip[menu.Key(row.Name)]
		if replaced {
			row.Amount = 0
		}
		if err := s.tx.Create(row).Error; err != nil {
			return nil, nil, err
		}
		if !replaced {
			out = append(out, row)
		}
	}
	if c.servings == 0 {
		out = nil
	}
	return d, out, nil
}

type attached struct {
	added  []*models.ShoppingListItem
	before map[uint]string // прежнее количество пунктов, которые уже были
	byID   map[uint]*models.ShoppingListItem
}

// attach кладёт продукты в список: к такому же некупленному пункту, иначе — новым.
func (s *Session) attach(needs []*models.ShoppingNeed, collect string) (attached, error) {
	return s.attachTouched(needs, collect, map[uint]bool{}, true)
}

// attachTouched — то же и пересчёт пунктов, у которых доли изменились (touched). grow — прибавлять ли к правленому
// руками: да, когда человек сам добавил дни; нет, когда список подстраивается под меню.
func (s *Session) attachTouched(needs []*models.ShoppingNeed, collect string, touched map[uint]bool, grow bool) (attached, error) {
	out := attached{before: map[uint]string{}, byID: map[uint]*models.ShoppingListItem{}}
	sort.SliceStable(needs, func(i, j int) bool {
		a, b := menu.DeptRank(s.category(needs[i].Name)), menu.DeptRank(s.category(needs[j].Name))
		if a != b {
			return a < b
		}
		return strings.ToLower(needs[i].Name) < strings.ToLower(needs[j].Name)
	})
	plus := map[uint][]quantity.Part{}
	// Новый пункт называем самым частым написанием продукта в этих блюдах: «Scallions», а не «Scallion».
	spelled := map[string][]string{}
	for _, n := range needs {
		k := menu.Key(n.Name)
		spelled[k] = append(spelled[k], n.Name)
	}
	role := ""
	for pos, n := range needs {
		key := menu.Key(n.Name)
		it := s.sameFood(key)
		if it != nil && it.PastAt != nil { // в блоке «Блюда уже прошли», а продукт снова нужен меню — снова в «Купить»
			at := s.Now
			it.PastAt, it.SortAt, it.Position, it.Collect = nil, &at, pos+1, collect
			out.added = append(out.added, it)
		} else if it == nil {
			var err error
			if it, err = s.autoRemoved(key); err != nil {
				return out, err
			}
			at := s.Now
			if it != nil {
				s.revive(it)
				it.Collect, it.SortAt, it.Position = collect, &at, pos+1
			} else {
				if role == "" {
					role = s.roleAdded()
				}
				it = &models.ShoppingListItem{OrganizationID: s.Org, ListID: &s.Live.ID, Item: menu.Display(spelled[key]), Category: s.category(n.Name),
					AddedBy: role, AddedByUserID: s.Actor, FromMenu: true, SortAt: &at, Position: pos + 1, Collect: collect, CreatedAt: s.Now,
					Lang: s.dishLang(n.DishID)}
				if err := s.tx.Create(it).Error; err != nil {
					return out, err
				}
				s.items = append(s.items, it)
			}
			out.added = append(out.added, it)
		} else if _, ok := out.before[it.ID]; !ok && out.byID[it.ID] == nil {
			out.before[it.ID] = it.Quantity
			if collect != "" {
				it.Collect = collect
			}
		}
		out.byID[it.ID] = it
		n.ItemID = &it.ID
		if err := s.tx.Save(n).Error; err != nil {
			return out, err
		}
		if grow {
			plus[it.ID] = append(plus[it.ID], quantity.Part{Amount: n.Amount, Unit: n.Unit})
		}
		touched[it.ID] = true
	}
	ids := make([]uint, 0, len(touched))
	for id := range touched {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		if it := s.active(id); it != nil && !it.Purchased {
			if err := s.recompute(it, plus[id]); err != nil {
				return out, err
			}
		}
	}
	return out, nil
}

// autoRemoved — пункт, который недавно убрала подстройка: блюдо вернули — возвращается он же.
func (s *Session) autoRemoved(key string) (*models.ShoppingListItem, error) {
	var rows []*models.ShoppingListItem
	if err := s.tx.Where("organization_id = ? AND removed_auto AND removed_at >= ?", s.Org, s.Now.AddDate(0, 0, -1)).
		Order("removed_at DESC, id DESC").Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, it := range rows {
		if menu.Key(it.Item) == key {
			return it, nil
		}
	}
	return nil, nil
}

// recompute — количество пункта из долей блюд и вписанного руками. Правленое руками не пересчитываем, только
// прибавляем новое (plus). Пункт, который больше никому не нужен, уходит.
func (s *Session) recompute(it *models.ShoppingListItem, plus []quantity.Part) error {
	var needs []models.ShoppingNeed
	if err := s.tx.Where("item_id = ?", it.ID).Order("id").Find(&needs).Error; err != nil {
		return err
	}
	if len(needs) == 0 && !it.Manual && !it.Edited {
		return s.remove(it, true)
	}
	parts := make([]quantity.Part, 0, len(needs))
	for _, n := range needs {
		parts = append(parts, quantity.Part{Amount: n.Amount, Unit: n.Unit})
	}
	it.FromMenu = len(needs) > 0
	src, err := s.sources(needs)
	if err != nil {
		return err
	}
	it.Sources = src
	q := it.Quantity
	if it.Edited {
		if add := menu.Total(it.Item, plus); len(add) > 0 {
			q = quantity.Format(quantity.Sum(quantity.Parse(it.Quantity), add))
		}
	} else if manual := quantity.Parse(it.ManualQty); len(needs) > 0 {
		// Ручное покрывает меню (решение 21.12.2026): большее из двух, а не сумма; несравнимое складывается.
		need := menu.Total(it.Item, parts)
		out, hit := quantity.Cover(manual, need)
		// «Уже в списке вручную» — только когда ручного хватает на всё меню; иначе пункт и так в «Нужно больше» (решение 21.12.2026).
		if hit && s.covered != nil && quantity.Format(out) == quantity.Format(quantity.Sum(manual)) {
			s.covered[it.ID] = Covered{Item: it.Item, Manual: it.ManualQty, Menu: quantity.Format(need)}
		}
		q = quantity.Format(out)
	} else {
		q = it.ManualQty
	}
	if err := s.setQuantity(it, q); err != nil {
		return err
	}
	return s.save(it)
}

// sources — для каких блюд пункт (снимок для экрана и истории).
func (s *Session) sources(needs []models.ShoppingNeed) (string, error) {
	if len(needs) == 0 {
		return "", nil
	}
	ids := []uint{}
	for _, n := range needs {
		ids = append(ids, n.DishID)
	}
	var dishes []models.ShoppingMenuDish
	if err := s.tx.Where("id IN ?", ids).Find(&dishes).Error; err != nil {
		return "", err
	}
	byID := map[uint]models.ShoppingMenuDish{}
	for _, d := range dishes {
		byID[d.ID] = d
	}
	out := []menu.Source{}
	for _, n := range needs {
		if d, ok := byID[n.DishID]; ok {
			out = append(out, menu.Source{RecipeID: d.RecipeID, Recipe: d.Recipe, Date: d.Date, Meal: d.Meal, Servings: d.Servings, PerPortion: n.Raw})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Date < out[j].Date })
	return menu.EncodeSources(out), nil
}

// ── Сбор ─────────────────────────────────────────────────────────────────────

// MenuDays — n дней меню с from (пусто — с сегодня) и кем каждый добавлен.
func (s *Session) MenuDays(from time.Time, n int) (*Plan, []*current, error) {
	from, n = span(clock.OrgToday(s.tx, s.Org), from, n)
	to := from.AddDate(0, 0, n-1)
	p := &Plan{From: from.Format(dateFormat), To: to.Format(dateFormat)}
	recs, err := recorded(s.tx, s.Org, p.From)
	if err != nil {
		return nil, nil, err
	}
	first := map[string]*models.ShoppingMenuDish{}
	known := map[dishKey]bool{}
	for _, r := range recs {
		if first[r.Date] == nil {
			first[r.Date] = r
		}
		known[keyOf(r)] = true
	}
	cur, days, err := currentMenu(s.tx, s.Org, from, to)
	if err != nil {
		return nil, nil, err
	}
	mealsOf := map[string][]menu.DayMeal{}
	for _, d := range days {
		mealsOf[d.Date] = d.Meals
	}
	fresh := []*current{}
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		date := d.Format(dateFormat)
		info := DayInfo{Date: date, Dishes: []string{}}
		if r := first[date]; r != nil {
			info.Added, info.AddedBy, info.AddedAt = true, r.AddedByUserID, r.CreatedAt
		}
		names := map[string]bool{}
		n := 0
		for _, c := range cur {
			if c.key.date != date || (c.passed && !known[c.key]) {
				continue
			}
			if !names[c.recipe.Name] {
				names[c.recipe.Name] = true
				info.Dishes = append(info.Dishes, c.recipe.Name)
			}
			if !info.Added {
				fresh = append(fresh, c)
				n++
			}
		}
		if n > 0 {
			p.NewDays = append(p.NewDays, date)
		}
		// Приёмы пищи по времени; одноимённые (завтрак двум людям) — одной строкой.
		info.Meals = []DayMeal{}
		mealAt := map[string]int{}
		for _, m := range mealsOf[date] {
			var dishes []string
			for _, d := range m.Dishes() {
				if !m.Passed || known[dishKey{date, m.Meal, d.Recipe.ID}] {
					dishes = append(dishes, d.Recipe.Name)
				}
			}
			if m.Passed && len(dishes) == 0 {
				continue // прошёл без собранных блюд — не покупаем и не показываем
			}
			i, ok := mealAt[m.Meal]
			if !ok {
				i = len(info.Meals)
				mealAt[m.Meal] = i
				info.Meals = append(info.Meals, DayMeal{Meal: m.Meal, Dishes: []string{}})
			}
			for _, name := range dishes {
				if !contains(info.Meals[i].Dishes, name) {
					info.Meals[i].Dishes = append(info.Meals[i].Dishes, name)
				}
			}
		}
		if len(info.Dishes) == 0 && !info.Added && PlanWaiting != nil {
			info.Waiting = PlanWaiting(s.tx, s.Org, d)
		}
		p.Days = append(p.Days, info)
	}
	return p, fresh, nil
}

// Collect добавляет в список ещё не добавленные дни из ближайших n.
func (s *Session) Collect(n int, collect string) (*Plan, error) {
	return s.CollectFrom(time.Time{}, n, collect)
}

// CollectFrom — то же для n дней с from (пусто — с сегодня).
func (s *Session) CollectFrom(from time.Time, n int, collect string) (*Plan, error) {
	if err := s.Sync(); err != nil {
		return nil, err
	}
	p, fresh, err := s.MenuDays(from, n)
	if err != nil {
		return nil, err
	}
	fresh = p.withProducts(fresh)
	// Что изменилось в уже собранных днях в сторону «больше» — докупаем только сейчас, по кнопке.
	ch, err := diff(s.tx, s.Org)
	if err != nil {
		return nil, err
	}
	pre := map[uint]string{}
	known := map[uint]bool{}
	for _, it := range s.items {
		pre[it.ID], known[it.ID] = it.Quantity, true
	}
	s.covered = map[uint]Covered{}
	if grow := growth(ch, p.From, p.To); len(grow) > 0 {
		if err := s.apply(grow); err != nil {
			return nil, err
		}
		for _, c := range grow {
			if !contains(p.NewDays, c.cur.key.date) {
				p.NewDays = append(p.NewDays, c.cur.key.date)
			}
			if !contains(p.ChangedDays, c.cur.key.date) {
				p.ChangedDays = append(p.ChangedDays, c.cur.key.date)
			}
		}
		sort.Strings(p.NewDays)
		sort.Strings(p.ChangedDays)
		p.Empty = ""
		for _, it := range s.items {
			if !it.Purchased && (!known[it.ID] || !quantity.Equal(quantity.Parse(pre[it.ID]), quantity.Parse(it.Quantity))) {
				p.Grown++
			}
		}
	}
	var needs []*models.ShoppingNeed
	stock, err := s.boughtToday()
	if err != nil {
		return nil, err
	}
	covered := []string{}
	pantry := map[string]bool{}
	for _, c := range fresh {
		_, rows, err := s.newDish(c, collect)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if r.Pantry {
				if k := menu.Key(r.Name); !pantry[k] {
					pantry[k] = true
					p.Pantry = append(p.Pantry, r.Name)
				}
				continue
			}
			hit, rest, err := s.cover(stock, r)
			if err != nil {
				return nil, err
			}
			if hit {
				covered = append(covered, r.Name)
			}
			if rest != nil {
				needs = append(needs, rest)
			}
		}
	}
	for _, r := range needs {
		if err := s.included(menu.Key(r.Name), collect); err != nil {
			return nil, err
		}
	}
	res, err := s.attach(needs, collect)
	if err != nil {
		return nil, err
	}
	inList := map[string]bool{}
	for _, r := range needs {
		inList[menu.Key(r.Name)] = true
	}
	added := map[uint]bool{}
	for _, it := range res.added {
		added[it.ID] = true
	}
	for _, it := range s.items {
		if !known[it.ID] && !added[it.ID] && !it.Purchased && it.RemovedAt == nil {
			res.added = append(res.added, it) // дописал рост порций
		} else if _, ok := res.before[it.ID]; !ok && known[it.ID] && !added[it.ID] {
			res.before[it.ID] = pre[it.ID]
		}
	}
	for _, it := range res.added {
		p.Add = append(p.Add, Change{Item: it.Item, Quantity: it.Quantity, Parts: quantity.Parse(it.Quantity)})
	}
	for _, it := range s.items {
		if prev, ok := res.before[it.ID]; ok && !quantity.Equal(quantity.Parse(prev), quantity.Parse(it.Quantity)) {
			p.More = append(p.More, Change{Item: it.Item, Parts: quantity.Parse(it.Quantity), PrevParts: quantity.Parse(prev)})
		}
	}
	seen := map[string]bool{}
	for _, name := range covered {
		if k := menu.Key(name); !seen[k] && !inList[k] {
			seen[k] = true
			p.Bought = append(p.Bought, name)
		}
	}
	for id, c := range s.covered {
		if it := s.active(id); it != nil && !it.Purchased {
			p.Covered = append(p.Covered, c)
		}
	}
	sort.Slice(p.Covered, func(i, j int) bool { return strings.ToLower(p.Covered[i].Item) < strings.ToLower(p.Covered[j].Item) })
	s.covered = nil
	return p, nil
}

// withProducts — блюда дней, где хоть у одного рецепта записаны продукты. День, где продуктов нет ни у одного блюда,
// не собираем и не помечаем добавленным: в список из него ничего не попало бы. Заодно — какие блюда без продуктов
// (NoProducts) и, если добавить нечего, почему (Empty).
func (p *Plan) withProducts(fresh []*current) []*current {
	has := map[string]bool{}
	seen := map[uint]bool{}
	for _, c := range fresh {
		if len(menu.DishNeeds(c.recipe)) > 0 {
			has[c.key.date] = true
		} else if !seen[c.recipe.ID] {
			seen[c.recipe.ID] = true
			p.NoProducts = append(p.NoProducts, DishRef{ID: c.recipe.ID, Name: c.recipe.Name})
		}
	}
	keep := fresh[:0:0]
	for _, c := range fresh {
		if has[c.key.date] {
			keep = append(keep, c)
		}
	}
	days := p.NewDays[:0:0]
	for _, d := range p.NewDays {
		if has[d] {
			days = append(days, d)
		}
	}
	p.NewDays = days
	if len(p.NewDays) == 0 {
		p.Empty = p.emptyReason()
	}
	return keep
}

// emptyReason — почему из ещё не добавленных дней нечего добавить. Все дни уже добавлены — причины нет.
func (p *Plan) emptyReason() string {
	var open, meals, dishes, waiting int
	for _, d := range p.Days {
		if d.Added {
			continue
		}
		open++
		if d.Waiting {
			waiting++
		}
		for _, m := range d.Meals {
			meals++
			dishes += len(m.Dishes)
		}
	}
	switch {
	case open == 0:
		return ""
	case dishes > 0:
		return EmptyNoProducts
	case waiting > 0:
		return EmptyWaitingPlan
	case meals > 0:
		return EmptyNoRecipes
	case open == len(p.Days):
		return EmptyNoMeals
	}
	return ""
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// CollectOnce — сбор по запросу приложения: повтор op_id возвращает то же.
func (s *Session) CollectOnce(opID string, from time.Time, n int) ([]string, error) {
	days, _, err := s.CollectSeen(opID, from, n, nil)
	return days, err
}

// ErrPlanChanged — план сбора уже не тот, что видел человек: ничего не добавлено.
var ErrPlanChanged = errors.New("shopping: the menu plan changed since it was shown")

// CollectSeen — CollectOnce, но только если seen подтверждает получившийся план (nil — без проверки).
// Не подтвердил — ErrPlanChanged и новый план; Do откатывает собранное. Проверка в той же блокировке,
// что и запись, поэтому между «сравнили» и «добавили» меню не поменяется.
func (s *Session) CollectSeen(opID string, from time.Time, n int, seen func(*Plan) bool) ([]string, *Plan, error) {
	if op, ok, err := s.op(opID); err != nil {
		return nil, nil, err
	} else if ok {
		var days []string
		if op.Kind != "menu" {
			return nil, nil, ErrOpReused
		}
		return days, nil, json.Unmarshal([]byte(op.Result), &days)
	}
	p, err := s.CollectFrom(from, n, opID)
	if err != nil {
		return nil, nil, err
	}
	if seen != nil && !seen(p) {
		return nil, p, ErrPlanChanged
	}
	raw, _ := json.Marshal(p.NewDays)
	return p.NewDays, p, s.saveOp(opID, "menu", nil, string(raw))
}

// Collected — сбор с этим op_id уже был (повтор запроса): какие дни он добавил.
func Collected(db *gorm.DB, org, actor uint, opID string) ([]string, bool, error) {
	var op models.ShoppingOp
	err := db.Where("organization_id = ? AND user_id = ? AND op_id = ? AND kind = ?", org, actor, opID, "menu").First(&op).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var days []string
	return days, true, json.Unmarshal([]byte(op.Result), &days)
}

// errPreview откатывает пробный сбор.
var errPreview = errors.New("preview")

// Preview — что попадёт в список: тот же сбор, но с откатом.
func Preview(db *gorm.DB, org uint, actor *uint, n int) (*Plan, error) {
	return PreviewFrom(db, org, actor, time.Time{}, n)
}

// PreviewFrom — то же для n дней с from (пусто — с сегодня).
func PreviewFrom(db *gorm.DB, org uint, actor *uint, from time.Time, n int) (*Plan, error) {
	var p *Plan
	err := Do(db, org, actor, func(s *Session) (err error) {
		if p, err = s.CollectFrom(from, n, "preview"); err != nil {
			return err
		}
		return errPreview
	})
	if err != nil && !errors.Is(err, errPreview) {
		return nil, err
	}
	return p, nil
}

// ── Куплено сегодня ──────────────────────────────────────────────────────────

// stockItem — купленное сегодня (в корзине или уже в истории) и сколько из него ещё ничьё.
type stockItem struct {
	id     uint
	key    string
	name   string
	parts  map[string]float64 // в базовых единицах; пусто — количества нет
	linked bool               // куплено под меню: принадлежит своим блюдам
}

func (s *Session) boughtToday() ([]*stockItem, error) {
	loc := clock.OrgLocation(s.tx, s.Org)
	y, m, d := s.Now.In(loc).Date()
	var rows []models.ShoppingListItem
	if err := s.tx.Where("organization_id = ? AND purchased AND equipment = '' AND list_id IS NOT NULL AND purchased_at >= ?", s.Org,
		time.Date(y, m, d, 0, 0, 0, 0, loc)).Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := []*stockItem{}
	for _, it := range rows {
		st := &stockItem{id: it.ID, key: menu.Key(it.Item), name: it.Item, parts: map[string]float64{}}
		for _, p := range quantity.Parse(it.Quantity) {
			if b := quantity.Base(p); b.Amount > 0 {
				st.parts[b.Unit] += b.Amount
			}
		}
		var needs []models.ShoppingNeed
		if err := s.tx.Where("item_id = ?", it.ID).Find(&needs).Error; err != nil {
			return nil, err
		}
		st.linked = len(needs) > 0
		for _, n := range needs {
			st.take(n.Unit, n.Amount)
		}
		out = append(out, st)
	}
	return out, nil
}

// take забирает из купленного до want; граммы и штуки сводятся по весу штуки.
func (st *stockItem) take(unit string, want float64) float64 {
	k := 1.0
	if _, ok := st.parts[unit]; !ok {
		w := menu.PieceGrams(st.name)
		switch {
		case w > 0 && unit == quantity.G && st.parts[quantity.Pcs] > 0:
			unit, k = quantity.Pcs, 1/w
		case w > 0 && unit == quantity.Pcs && st.parts[quantity.G] > 0:
			unit, k = quantity.G, w
		}
	}
	got := st.parts[unit]
	if got > want*k {
		got = want * k
	}
	if got <= 1e-9 {
		return 0
	}
	st.parts[unit] -= got
	return got / k
}

func (st *stockItem) comparable(unit string) bool {
	if _, ok := st.parts[unit]; ok {
		return true
	}
	if menu.PieceGrams(st.name) == 0 {
		return false
	}
	_, g := st.parts[quantity.G]
	_, p := st.parts[quantity.Pcs]
	return (unit == quantity.Pcs && g) || (unit == quantity.G && p)
}

// cover — продукт уже куплен сегодня: доля привязывается к купленному. rest — чего не хватает (nil — хватает).
func (s *Session) cover(stock []*stockItem, n *models.ShoppingNeed) (hit bool, rest *models.ShoppingNeed, err error) {
	key := menu.Key(n.Name)
	for _, st := range stock {
		if st.key != key {
			continue
		}
		id := st.id
		switch {
		case n.Amount == 0: // «зелень» без количества — уже есть
		case !st.comparable(n.Unit):
			// Куплено руками и сравнить нельзя («Молоко» без количества, «2 пачки») — считаем, что хватит.
			if st.linked {
				continue
			}
		default:
			got := st.take(n.Unit, n.Amount)
			if got <= 0 {
				continue
			}
			if got < n.Amount-1e-9 {
				part := *n
				part.ID, part.Amount, part.ItemID = 0, got, &id
				if err := s.tx.Create(&part).Error; err != nil {
					return hit, n, err
				}
				n.Amount -= got
				hit = true
				continue
			}
		}
		n.ItemID = &id
		return true, nil, s.tx.Save(n).Error
	}
	return hit, n, nil
}
