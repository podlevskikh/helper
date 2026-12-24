// Package weekplan — ядро автоплана недели (PRD meal-plan, разделы 6.2, 6.4, 6.7, 7).
//
// Build — чистая детерминированная функция: по слотам недели, дням заготовки, рецептам, запасу
// и правилам дома собирает план. Без БД, без часов и без rand: всё, что нужно, приходит во Input.
// Перестановка входных списков на результат не влияет. Validate проверяет жёсткие правила H1–H9.
package weekplan

import (
	"fmt"
	"strconv"
	"time"
)

// Date — календарный день дома: число дней от 1970-01-01. В JSON — "2006-01-02".
type Date int32

// DateOf — день по году, месяцу и числу.
func DateOf(y int, m time.Month, d int) Date {
	return Date(time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Unix() / 86400)
}

// ParseDate разбирает "2006-01-02".
func ParseDate(s string) (Date, error) {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return 0, fmt.Errorf("weekplan: date %q: %w", s, err)
	}
	return DateOf(t.Year(), t.Month(), t.Day()), nil
}

// Time — полночь дня в UTC (для арифметики месяцев и дня недели).
func (d Date) Time() time.Time { return time.Unix(int64(d)*86400, 0).UTC() }

func (d Date) String() string { return d.Time().Format(time.DateOnly) }

// Weekday — день недели.
func (d Date) Weekday() time.Weekday { return d.Time().Weekday() }

// AddMonths — тот же день через n месяцев; нет такого дня — последний день месяца: 29.12 и 2 месяца — 28.02, а не 01.03.
func (d Date) AddMonths(n int) Date {
	t := d.Time().AddDate(0, n, 0)
	if t.Day() != d.Time().Day() {
		t = t.AddDate(0, 0, -t.Day())
	}
	return DateOf(t.Year(), t.Month(), t.Day())
}

func (d Date) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

func (d *Date) UnmarshalText(b []byte) error {
	v, err := ParseDate(string(b))
	*d = v
	return err
}

// Clock — время дня в минутах от полуночи. В JSON — "11:30".
type Clock int

// At — время по часам и минутам.
func At(h, m int) Clock { return Clock(h*60 + m) }

func (c Clock) String() string { return fmt.Sprintf("%02d:%02d", int(c)/60, int(c)%60) }

func (c Clock) MarshalText() ([]byte, error) { return []byte(c.String()), nil }

func (c *Clock) UnmarshalText(b []byte) error {
	t, err := time.Parse("15:04", string(b))
	if err != nil {
		return fmt.Errorf("weekplan: clock %q: %w", b, err)
	}
	*c = At(t.Hour(), t.Minute())
	return nil
}

// Halves — порции в половинках (PRD 6.3): 1 = ½ взрослой порции.
type Halves int

// SlotKey — ключ слота: одно блюдо одной еды (рутина, дата, время, номер блюда).
type SlotKey struct {
	RoutineID uint  `json:"routine_id"`
	Date      Date  `json:"date"`
	Time      Clock `json:"time"`
	Position  int   `json:"position"`
}

func (k SlotKey) String() string {
	return strconv.FormatUint(uint64(k.RoutineID), 10) + "/" + k.Date.String() + "/" + k.Time.String() + "/" + strconv.Itoa(k.Position)
}

func (k SlotKey) less(o SlotKey) bool {
	if k.Date != o.Date {
		return k.Date < o.Date
	}
	if k.Time != o.Time {
		return k.Time < o.Time
	}
	if k.RoutineID != o.RoutineID {
		return k.RoutineID < o.RoutineID
	}
	return k.Position < o.Position
}

// meal — еда слота (рутина, дата, время): H7 считает еды, а не блюда.
func (k SlotKey) meal() SlotKey { k.Position = 0; return k }

// Feed — «как кормим» (routines.feed_mode).
type Feed string

const (
	FeedCook     Feed = "cook"      // готовить в этой еде
	FeedStock    Feed = "stock"     // из запаса (пакет или день заготовки)
	FeedFromMeal Feed = "from_meal" // часть «сразу» другой еды того же дня (детский ужин из семейного)
	FeedNoCook   Feed = "nocook"    // без готовки
)

// Meal — приём пищи: нужен правилу «свежих ужинов».
type Meal string

const (
	Breakfast Meal = "breakfast"
	Lunch     Meal = "lunch"
	Dinner    Meal = "dinner"
	Snack     Meal = "snack"
)

// Slot — спрос: одно блюдо одной еды недели.
type Slot struct {
	Key       SlotKey `json:"key"`
	Servings  Halves  `json:"servings"`
	ForKid    bool    `json:"for_kid"`
	DishTypes []uint  `json:"dish_types"` // допустимые типы блюд
	Meal      Meal    `json:"meal,omitempty"`
	Feed      Feed    `json:"feed"`
	// FeedFrom — рутина, частью которой кормим (Feed = from_meal), в тот же день.
	FeedFrom uint `json:"feed_from,omitempty"`
	// FallbackNoCook — «из запаса → без готовки»: не нашли пакет — без готовки, без предупреждения.
	FallbackNoCook bool `json:"fallback_nocook,omitempty"`
	// CookID — кто готовит в этот день (уже с учётом календаря: выходной помощницы → владелица).
	CookID uint `json:"cook_id"`
	// Pin — закреплённый рецепт (ручная правка, «Оставить»): готовится здесь, автоплан его не меняет (H8).
	Pin uint `json:"pin,omitempty"`
	// Shown — Pin пришёл из заведённого дня, а не от человека: место то же, но причина «уже в дне», а не «закреплено вами».
	Shown bool `json:"shown,omitempty"`
	// Prefer — рецепт, который уже стоит в дне, в неутверждённой неделе дома с флагом пачки (CR-02, SoftenShown): обычный
	// кандидат — остаётся, если ничего лучше нет, но бюджет, морозилка, готовка впрок и остаток ужина могут его сменить
	// (тогда у слота причина dish_changed).
	Prefer uint `json:"prefer,omitempty"`
	// BaseFor — еда уже заведена, и в ней стоит это блюдо из основы: заготовки ему уже отложила или не нашла сверка
	// (batches.syncBases). Кроме отложенных, ему годятся только те, что приготовит сам план.
	BaseFor uint `json:"base_for,omitempty"`
	// BaseOff — человек вернул основу этой еды в запас: блюду BaseFor её больше не предлагаем.
	BaseOff bool `json:"base_off,omitempty"`
}

// SoftenShown — неделя ещё не утверждена (CR-02, решение 16.12): блюда «уже в дне» (Shown) из закреплённых становятся
// обычными кандидатами (Prefer). Закреплённое человеком (Pin без Shown) не трогаем никогда. Только с флагом пачки.
func SoftenShown(in *Input) {
	if !in.PrepLink {
		return
	}
	for i := range in.Slots {
		if s := &in.Slots[i]; s.Shown && s.Pin != 0 {
			s.Prefer, s.Pin = s.Pin, 0
		}
	}
}

// PrepDay — день заготовки недели.
type PrepDay struct {
	Date        Date  `json:"date"`
	Start       Clock `json:"start"`
	DurationMin int   `json:"duration_min"`
	PersonID    uint  `json:"person_id"`
	Working     bool  `json:"working"` // рабочий ли день у того, кто его делает (H9)
	// Busy — готовок в этот день уже ставит план другой недели (CR-16: готовка впрок в вс кормит и пн–ср следующей);
	// их минуты уже вычтены из DurationMin.
	Busy int `json:"busy,omitempty"`
	// NoBase — основы, которые в этот день план не ставит: её отсюда убрали руками, или её уже готовит другая неделя.
	NoBase []uint `json:"no_base,omitempty"`
}

func (p PrepDay) end() int64 { return moment(p.Date, p.Start+Clock(p.DurationMin)) }

// Audience — для кого рецепт.
type Audience string

const (
	Family Audience = "family"
	Child  Audience = "child"
)

// Теги рецепта, которые знает автоплан.
const (
	TagHandsOn = "hands-on"
	TagSimple  = "simple"
)

// Recipe — рецепт с полями PRD 8.4.
type Recipe struct {
	ID         uint `json:"id"`
	DishTypeID uint `json:"dish_type_id"`
	Active     bool `json:"active"` // «Сейчас готовим»
	// ActiveMin — активные минуты; nil — неизвестно, считаем пессимистично PrepMin + CookMin.
	ActiveMin  *int `json:"active_min,omitempty"`
	PrepMin    int  `json:"prep_min,omitempty"`
	CookMin    int  `json:"cook_min,omitempty"`
	MakeAhead  bool `json:"make_ahead,omitempty"`
	FridgeDays int  `json:"fridge_days,omitempty"`
	// KeepsDays — сколько дней блюдо держит вкус (NEW-01, recipes.keeps_days; неизвестно — 0): 0 — только к столу,
	// 1 — на завтра, 3 — 2–3 дня. Остаток ужина на обед — от 1 (CR-01). Окно порции — models.PortionWindow.
	KeepsDays     int      `json:"keeps_days,omitempty"`
	FreezerOK     bool     `json:"freezer_ok,omitempty"`
	FreezerMonths int      `json:"freezer_months,omitempty"`
	KidOK         bool     `json:"kid_ok,omitempty"`
	Audience      Audience `json:"audience,omitempty"` // пусто = family
	Tags          []string `json:"tags,omitempty"`
	// Products — продукты рецепта, имена как у OnHand.Product (6.8): сборка входа приводит обе стороны к одному ключу.
	Products []string `json:"products,omitempty"`
	// Rating — оценка дома, 0 — не оценён.
	Rating float64 `json:"rating,omitempty"`
	// Метки рецепта для разнообразия (решение 16.12.2026): основной белок, основа (паста, рис…), формат (вок,
	// противень…), кухня, «тяжёлое». Пусто — неизвестно.
	Protein string `json:"protein,omitempty"`
	Base    string `json:"base,omitempty"`
	Format  string `json:"format,omitempty"`
	Cuisine string `json:"cuisine,omitempty"`
	Heavy   bool   `json:"heavy,omitempty"`
	// Fresh — скоропортящиеся продукты рецепта: ключ → сколько дней свежий после покупки (menu.ShelfDays, ≤ 5).
	Fresh map[string]int `json:"fresh,omitempty"`
	// Component — рецепт не блюдо, а заготовка для других (CR-16): соус, маринад, фарш (storage.Component по названию).
	// В готовку впрок — только когда его ждёт рецепт меню в окне готовки (Needs), никогда сам по себе в запас.
	Component string `json:"component,omitempty"`
	// Needs — рецепты-заготовки (Component), которые нужны этому блюду: соус к пасте, маринад к курице, фарш к котлетам.
	Needs []uint `json:"needs,omitempty"`
	// RawProtein — главное в блюде — сырая рыба или курица (storage.RawProtein): в готовке впрок только маринад или
	// морозилка, в холодильник впрок не готовим (CR-16).
	RawProtein bool `json:"raw_protein,omitempty"`
	// Side — рецепт — гарнир (тип блюда «Гарнир», отварная крупа, основа без белка): его план добавляет свежим к
	// готовой еде, которой нужен гарнир (NEW-06, Pack.NeedsSide).
	Side bool `json:"side,omitempty"`
	// Yield — сколько выходит по рецепту, в половинках (recipes.servings × 2); 0 — неизвестно. Блюдо на несколько дней:
	// кастрюля больше серии — остаток заготовками (NEW-09, NEW-04).
	Yield Halves `json:"yield,omitempty"`
	// NoWare — в доме нет посуды или техники, без которой блюдо с нуля не приготовить (kitchen.Cookable). Рецепт остаётся
	// в доме (Active), но сам план его не ставит: закреплённое, стоящее в дне и готовое из запаса не меняются.
	NoWare bool `json:"no_ware,omitempty"`
	// IsBase — рецепт готовят как основу для других блюд (models.Recipe.IsBase). Сам план блюдом его не ставит: ни
	// готовкой, ни пакетом из запаса. Закреплённое и стоящее в дне остаётся — это выбор человека.
	IsBase bool `json:"is_base,omitempty"`
	// BaseWareOK — у рецепта есть основа (recipes.made_from), и собрать блюдо из готовой основы посуды хватает (С1).
	// Пока основу еде не выделили, решает только NoWare.
	BaseWareOK bool `json:"base_ware_ok,omitempty"`
	// Из чего собирают (recipes.made_from), только в домах с флагом пачки и пока связь действует: основа, сколько её на
	// порцию, минуты сборки и продукты, которые она заменяет (ключи, как Products).
	BaseRecipe   uint     `json:"base_recipe,omitempty"`
	BasePer      Halves   `json:"base_per,omitempty"`
	BaseMin      int      `json:"base_min,omitempty"`
	BaseReplaces []string `json:"base_replaces,omitempty"`
	// Партия (recipes.batch), только с флагом пачки: BatchMin минут у плиты на BatchHalves порций. 0 — не знаем. У основы
	// ещё размер заготовки, сколько их в партии и наименьшая разумная партия (0 — не знаем).
	BatchMin    int    `json:"batch_min,omitempty"`
	BatchHalves Halves `json:"batch_halves,omitempty"`
	BatchPack   Halves `json:"batch_pack,omitempty"`
	BatchPacks  int    `json:"batch_packs,omitempty"`
	BatchLeast  Halves `json:"batch_least,omitempty"`
}

// Рецепты-заготовки (Recipe.Component, CR-16).
const (
	ComponentSauce    = "sauce"
	ComponentMarinade = "marinade"
	ComponentMince    = "mince"
)

// Minutes — активные минуты готовки рецепта (неизвестно → подготовка + готовка).
func (r Recipe) Minutes() int {
	if r.ActiveMin != nil {
		return *r.ActiveMin
	}
	return r.PrepMin + r.CookMin
}

func (r Recipe) has(tag string) bool {
	for _, t := range r.Tags {
		if t == tag {
			return true
		}
	}
	return false
}

// Place — где лежит часть или пакет.
type Place string

const (
	Now     Place = "now"     // «сразу», в тот же день
	Fridge  Place = "fridge"  // холодильник
	Freezer Place = "freezer" // морозилка
)

// Pack — пакет запаса (часть без слота).
type Pack struct {
	ID         uint   `json:"id"`
	RecipeID   uint   `json:"recipe_id"`
	DishTypeID uint   `json:"dish_type_id"`
	Halves     Halves `json:"halves"`
	Place      Place  `json:"place"`       // fridge или freezer
	BestBefore Date   `json:"best_before"` // «съесть до», включительно
	CookedOn   Date   `json:"cooked_on"`
	BeforeSalt bool   `json:"before_salt"`
	// TakenOut — когда пакет достали из морозилки размораживаться: малышу — не дольше 24 ч после «Достать» (H3).
	// Пусто — не размораживается (в холодильнике срок — BestBefore, H2).
	TakenOut time.Time `json:"taken_out,omitzero"`
	// ReservedFor — пакет уже отдан еде (зафиксировано, H8).
	ReservedFor *SlotKey `json:"reserved_for,omitempty"`
	// NeedsSide — «Нужен гарнир» (NEW-06, batches.meal_role = needs_side; у заготовки из рецепта — по рецепту): там, где
	// план ставит её в еду, он добавляет свежий гарнир (side_added), его продукты идут в покупки.
	NeedsSide bool `json:"needs_side,omitempty"`
}

// BasePack — заготовка основы, которой эта неделя может распоряжаться: лежит в запасе, отложена еде недели или задумана
// готовкой впрок, которая уже стоит в днях. Обещанных другим неделям здесь нет. Блюдом план её не ставит.
type BasePack struct {
	ID         uint      `json:"id"`
	RecipeID   uint      `json:"recipe_id"`
	Halves     Halves    `json:"halves"`
	Place      Place     `json:"place"`
	BestBefore Date      `json:"best_before"`
	BeforeSalt bool      `json:"before_salt,omitempty"`
	TakenOut   time.Time `json:"taken_out,omitzero"`
	// CookID — задуманная: готовка базы, которая её сделает, её день и конец готовки впрок (день и время после него).
	CookID   string `json:"cook_id,omitempty"`
	CookedOn Date   `json:"cooked_on,omitempty"`
	ReadyOn  Date   `json:"ready_on,omitempty"`
	ReadyAt  Clock  `json:"ready_at,omitempty"`
	// HeldFor, HeldBy — отложена этому блюду этой еды.
	HeldFor *SlotKey `json:"held_for,omitempty"`
	HeldBy  uint     `json:"held_by,omitempty"`
}

// OnHand — продукт «дома» (PRD 6.8): купленное по списку, внесённое руками или «Использовать на этой неделе».
// Бонус получает рецепт с этим продуктом, приготовленный не позже UseBy (F-P3) или на этой неделе (F-P7).
type OnHand struct {
	Product string  `json:"product"` // имя как в рецептах; сравнивается без регистра и пробелов по краям
	Amount  float64 `json:"amount,omitempty"`
	Unit    string  `json:"unit,omitempty"`
	Bought  Date    `json:"bought,omitempty"`
	UseBy   Date    `json:"use_by,omitempty"` // «использовать до», включительно; 0 — без срока
	// UseSoon — «Использовать на этой неделе» (F-P7): бонус и без записи о покупке.
	UseSoon bool `json:"use_soon,omitempty"`
}

// HardShelfDays — продукт со сроком не больше стольких дней (рыба и фарш — 2, мясо и птица — 3) ставится строго до
// UseBy (F-P3; сроки — задача 15).
const HardShelfDays = 3

// Served — что ели (история 4 недель).
type Served struct {
	RecipeID uint `json:"recipe_id"`
	Date     Date `json:"date"`
	ForKid   bool `json:"for_kid,omitempty"`
}

// Refusal — отметка «Не ела».
type Refusal struct {
	RecipeID uint `json:"recipe_id"`
	Date     Date `json:"date"`
}

// Rules — правила дома (PRD 6.7).
type Rules struct {
	BudgetMin       int          `json:"budget_min"`                  // бюджет активной готовки в обычный день
	PersonBudgetMin map[uint]int `json:"person_budget_min,omitempty"` // свой бюджет человека, если задан
	FreshDinners    int          `json:"fresh_dinners"`               // свежих ужинов в неделю, не меньше
	AdultMaxRepeats int          `json:"adult_max_repeats"`           // взрослые: одно блюдо за неделю
	KidMaxRepeats   int          `json:"kid_max_repeats"`             // малыш: одно блюдо за неделю
	KidBuffer       int          `json:"kid_buffer"`                  // буфер детских пакетов
	RefusalWeeks    int          `json:"refusal_weeks"`               // «Не ела» убирает из детских слотов на
	FridgeDays      int          `json:"fridge_days"`                 // общий предел холодильника («только на завтра»)
	PrepCleanupMin  int          `json:"prep_cleanup_min"`            // уборка в конце дня заготовки (H6)
	PrepMaxCooks    int          `json:"prep_max_cooks"`              // готовок в дне заготовки (H6)
	KidStockEnabled bool         `json:"kid_stock_enabled"`           // детские слоты из запаса (раздел 7; выключатель на случай отката)
	// NoFreshRule — FreshDinners не читаем: в дом пачки готовое встаёт в любой ужин (Р16). Ноль в FreshDinners этого не
	// скажет: он значит «по умолчанию».
	NoFreshRule bool `json:"no_fresh_rule,omitempty"`
}

// DefaultRules — правила по умолчанию (PRD 6.7, 6.4).
func DefaultRules() Rules {
	return Rules{BudgetMin: 60, FreshDinners: 4, AdultMaxRepeats: 2, KidMaxRepeats: 3, KidBuffer: 2,
		RefusalWeeks: 4, FridgeDays: 1, PrepCleanupMin: 30, PrepMaxCooks: 3}
}

func (r Rules) budget(person uint) int {
	if b, ok := r.PersonBudgetMin[person]; ok {
		return b
	}
	return r.BudgetMin
}

// Input — всё, из чего собирается план (PRD 6.2).
type Input struct {
	Week     Date      `json:"week"` // понедельник
	Slots    []Slot    `json:"slots"`
	PrepDays []PrepDay `json:"prep_days"`
	Recipes  []Recipe  `json:"recipes"`
	Stock    []Pack    `json:"stock"`
	// Cooks — зафиксированные готовки (приготовленные или уже идущие): переходят в план как есть (H8).
	Cooks    []Cook    `json:"cooks,omitempty"`
	Rules    Rules     `json:"rules"`
	History  []Served  `json:"history,omitempty"`
	Refusals []Refusal `json:"refusals,omitempty"`
	// OnHand — продукты «дома» и «Использовать на этой неделе» (6.8).
	OnHand []OnHand `json:"on_hand,omitempty"`
	// Now — момент сборки по часам дома: еды не позже него — прошедшие (H8).
	Now      time.Time      `json:"now"`
	Location *time.Location `json:"-"`
	Seed     uint64         `json:"seed"`
	// PrepLink — дому включена пачка «еда без лишнего» (features.PrepLink, PREP_LINK_HOMES). С ней план не читает
	// make_ahead: впрок — по keeps_days и freezer_ok, keeps_days = 0 не бывает в twice и ahead (CR-15, П-3).
	PrepLink bool `json:"prep_link,omitempty"`
	// Helpers — помощники дома (роль helper): заготовки из морозилки — сначала в дни, когда готовит не она (П-5, CR-06).
	Helpers []uint `json:"helpers,omitempty"`
	// NextApproved — меню следующей недели утверждено: еду на несколько дней из него можно готовить впрок в конце этой
	// (CR-16). Нет — предупреждение approve_for_fridge_food.
	NextApproved bool `json:"next_approved,omitempty"`
	// FreezerRoom — сколько ещё заготовок войдёт в морозилку («Посуда и техника», P6): больше план не готовит. nil — не
	// знаем, предела нет. Части, которые ждут в морозилке свою еду, не ограничиваем: иначе еда осталась бы без блюда.
	FreezerRoom *int `json:"freezer_room,omitempty"`
	// BasePacks — заготовки основ (bases.go), только с флагом пачки.
	BasePacks []BasePack `json:"base_packs,omitempty"`
}

// SourceKind — откуда еда слота.
type SourceKind string

const (
	SourceCook   SourceKind = "cook"   // готовка здесь
	SourcePart   SourceKind = "part"   // часть другой готовки
	SourcePack   SourceKind = "pack"   // пакет запаса
	SourceNoCook SourceKind = "nocook" // без готовки
	SourceNone   SourceKind = "none"   // нет источника (с предупреждением)
)

// Source — источник слота.
type Source struct {
	Kind       SourceKind `json:"kind"`
	CookID     string     `json:"cook_id,omitempty"`
	PackID     uint       `json:"pack_id,omitempty"`
	Place      Place      `json:"place,omitempty"`
	BeforeSalt bool       `json:"before_salt,omitempty"`
}

// Reason — код причины с параметрами; тексты собирает клиент.
type Reason struct {
	Code   string         `json:"code"`
	Params map[string]any `json:"params,omitempty"`
}

// SlotPlan — ответ на слот.
type SlotPlan struct {
	Key      SlotKey  `json:"key"`
	Servings Halves   `json:"servings"`
	ForKid   bool     `json:"for_kid"`
	RecipeID uint     `json:"recipe_id,omitempty"`
	Source   Source   `json:"source"`
	Fixed    bool     `json:"fixed,omitempty"`
	Reasons  []Reason `json:"reasons,omitempty"`
}

// Mode — способ готовки (structure.md).
type Mode string

const (
	Regular Mode = "regular" // в еде на одну еду
	Twice   Mode = "twice"   // в еде на 2–3 еды
	Ahead   Mode = "ahead"   // в день заготовки
	Once    Mode = "once"    // закреплено человеком
)

// Part — доля готовки для слота.
type Part struct {
	Slot       SlotKey `json:"slot"`
	Halves     Halves  `json:"halves"`
	Place      Place   `json:"place"`
	BeforeSalt bool    `json:"before_salt,omitempty"`
}

// NewPack — пакет, который готовка кладёт в запас.
type NewPack struct {
	Halves     Halves `json:"halves"`
	Place      Place  `json:"place"`
	BestBefore Date   `json:"best_before"`
	BeforeSalt bool   `json:"before_salt,omitempty"`
}

// CookBase — блюдо собирают из готовой основы. Какие именно заготовки, решает сверка в базе (batches.syncBases): план
// лишь помнит, сколько порций обещал, и готовку впрок, если эти заготовки ещё предстоит сделать.
type CookBase struct {
	RecipeID   uint   `json:"recipe_id"`
	Halves     Halves `json:"halves"`
	PrepCookID string `json:"prep_cook_id,omitempty"`
}

// Cook — одна готовка.
type Cook struct {
	ID       string `json:"id"`
	RecipeID uint   `json:"recipe_id"`
	Mode     Mode   `json:"mode"`
	// Slot — еда, в которой готовим; nil — день заготовки (Date, Start).
	Slot      *SlotKey  `json:"slot,omitempty"`
	Date      Date      `json:"date"`
	Start     Clock     `json:"start,omitempty"`
	ReadyBy   Clock     `json:"ready_by"`
	Total     Halves    `json:"total"`
	ActiveMin int       `json:"active_min"`
	PersonID  uint      `json:"person_id"`
	Parts     []Part    `json:"parts,omitempty"`
	Packs     []NewPack `json:"packs,omitempty"`
	Fixed     bool      `json:"fixed,omitempty"`
	Reasons   []Reason  `json:"reasons,omitempty"`
	Base      *CookBase `json:"base,omitempty"` // нет — готовим целиком
}

// DayMinutes — минуты готовки человека за день: в еде (бюджет) и в дне заготовки.
type DayMinutes struct {
	Date      Date `json:"date"`
	PersonID  uint `json:"person_id"`
	CookMin   int  `json:"cook_min"`
	PrepMin   int  `json:"prep_min,omitempty"`
	BudgetMin int  `json:"budget_min"`
}

// Purchase — покупки как проекция (шаг 8): продукты на всё количество готовки в день готовки.
type Purchase struct {
	Date     Date   `json:"date"`
	CookID   string `json:"cook_id"`
	RecipeID uint   `json:"recipe_id"`
	Halves   Halves `json:"halves"`
}

// Plan — план недели.
type Plan struct {
	Week     Date         `json:"week"`
	Seed     uint64       `json:"seed"`
	Slots    []SlotPlan   `json:"slots"`
	Cooks    []Cook       `json:"cooks"`
	Minutes  []DayMinutes `json:"minutes"`
	Warnings []Reason     `json:"warnings,omitempty"`
}

// Purchases — продукты по дням готовки: готовки на всё количество; части и пакеты продуктов не добавляют.
func (p Plan) Purchases() []Purchase {
	var out []Purchase
	for _, c := range p.Cooks {
		if !c.Fixed && c.Total > 0 {
			out = append(out, Purchase{Date: c.Date, CookID: c.ID, RecipeID: c.RecipeID, Halves: c.Total})
		}
	}
	return out
}

// Коды причин и предупреждений (тексты — на клиенте).
const (
	ReasonPicked          = "picked"             // {last_used_days | never}: по кругу, дольше всех не стоял
	ReasonPinned          = "pinned"             // закреплено человеком
	ReasonFixed           = "fixed"              // приготовлено или зарезервировано
	ReasonPast            = "past"               // еда прошла
	ReasonFromStock       = "from_stock"         // {pack_id, best_before}
	ReasonFromPrep        = "from_prep"          // {cook_id, prep_date}
	ReasonKidFromMeal     = "kid_from_meal"      // {cook_id}: детская часть до соли
	ReasonAnchorForKid    = "anchor_for_kid"     // {from_recipe}: якорь заменён на «малышу можно»
	ReasonMovedToPrep     = "moved_to_prep"      // {over_budget_min, prep_date}
	ReasonTwiceFrom       = "twice_from"         // {cook_id, over_budget_min}
	ReasonReplacedFaster  = "replaced_faster"    // {from_recipe, over_budget_min}
	ReasonNoCook          = "nocook"             // без готовки по распорядку
	ReasonStockEmpty      = "stock_empty"        // запаса нет → без готовки
	ReasonKidStockOff     = "kid_stock_disabled" // детский запас выключен (раздел 7) → готовим здесь
	ReasonRepeatOverLimit = "repeat_over_limit"  // {recipe_id, limit}
	ReasonKidRefused      = "kid_refused"        // {recipe_id}: «Не ела» за последние недели
	ReasonKidConsecutive  = "kid_consecutive"    // {recipe_id}: одно блюдо малышу два дня подряд
	ReasonNoSource        = "no_source"          // {slot, why}
	ReasonNoKitchenMatch  = "no_kitchen_match"   // {dish_type_id, hidden}: место пустое, а рецепты есть, но для них нет посуды
	ReasonSingleKidRecipe = "prep_single_recipe" // в дне заготовки один детский рецепт вместо двух
	ReasonBuffer          = "kid_buffer"         // {packs}: буфер детских пакетов
	ReasonUsesOnHand      = "uses_on_hand"       // {product, amount?, unit?, use_by?, hard?, use_soon?}: рецепт тратит продукт «дома»

	// Подбор после разбора 16.12.2026 (docs/меню-без-отходов/разбор-подбора-16-12.md).
	ReasonInDay        = "in_day"        // блюдо уже стоит в заведённом дне (не правка человека): не меняем
	ReasonLoved        = "loved"         // {rating, last_used_days?}: любимое, 4–5★
	ReasonNewRecipe    = "new_recipe"    // новый рецепт на пробу: не ели 4 недели и без оценки
	ReasonQuick        = "quick"         // {min}: быстрое, будний день
	ReasonLeftover     = "leftover"      // {cook_id}: остаток вчерашнего ужина на обед
	ReasonRepeatClose  = "repeat_close"  // {recipe_id, days}: то же блюдо близко (штраф)
	ReasonNewOverCap   = "new_over_cap"  // новых рецептов в неделе уже 2 (штраф)
	ReasonSlowWeekday  = "slow_weekday"  // {min}: долгое блюдо в будний день (штраф)
	ReasonProteinClose = "protein_close" // {protein}: тот же белок в соседний день (штраф)
	ReasonBaseRepeat   = "base_repeat"   // {base}: та же основа (паста…) в соседний день или третий раз за неделю (штраф)
	ReasonHeavyClose   = "heavy_close"   // тяжёлое после тяжёлого (штраф)
	ReasonSharesFresh  = "shares_fresh"  // {product}: скоропорт делит с блюдами соседних дней (одна пачка на 2–3 блюда)
	ReasonLateFresh    = "late_fresh"    // {product, days}: скоропорт к концу недели после закупки испортится (штраф)

	// «Еда без лишнего» (PRD docs/заготовки, CR-02): блюдо, которое уже стояло в дне, план поменял на другое —
	// {from_recipe, to_recipe}; экран «Блюдо поменялось: …» (from_recipe_name добавляет ответ плана).
	ReasonDishChanged = "dish_changed"

	WarnNoSource   = "no_source"         // {slot, why}
	WarnOverBudget = "over_budget"       // {date, person_id, min, budget_min}
	WarnFewFresh   = "few_fresh_dinners" // {have, want}
	WarnPrepDayOff = "prep_day_off"      // {date}: день заготовки в нерабочий день (H9)
	WarnKidNoKidOK = "kid_anchor_not_ok" // {slot}: ужин малыша не из семейного
)

// Причины «нет источника».
const (
	WhyNoRecipe   = "no_recipe" // нет подходящего рецепта
	WhyNoStock    = "no_stock"  // нет пакета и не успевает день заготовки
	WhyNoAnchor   = "no_anchor" // нет семейной еды, частью которой кормим
	WhyNotKidOK   = "anchor_not_kid_ok"
	WhyAnchorFull = "anchor_full"    // готовка якоря уже кормит 3 еды (H7)
	WhyPinNotKid  = "pin_not_kid_ok" // малышу закрепили рецепт не «малышу можно»: H4 важнее закрепления
)

func moment(d Date, c Clock) int64 { return int64(d)*1440 + int64(c) }

// momentOf — момент по часам дома (минуты от эпохи в часовом поясе дома).
func momentOf(t time.Time, loc *time.Location) int64 {
	if loc == nil {
		loc = time.UTC
	}
	t = t.In(loc)
	return moment(DateOf(t.Year(), t.Month(), t.Day()), At(t.Hour(), t.Minute()))
}

// thawLimit — сколько размороженный пакет живёт в холодильнике для малыша (H3).
const thawLimit = 24 * 60

// KidFreezerMonths — детские порции в морозилке не дольше стольких месяцев (ответ специалиста 10.12.2026).
const KidFreezerMonths = 3

// takeOut — когда достать пакет из морозилки к еде (С4, WP-09): еда до 12:00 включительно — накануне в 12:00, иначе накануне в 20:00.
func takeOut(k SlotKey) int64 {
	if k.Time <= At(12, 0) {
		return moment(k.Date-1, At(12, 0))
	}
	return moment(k.Date-1, At(20, 0))
}
