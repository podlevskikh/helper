package models

import (
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/kitchen"
)

// Recipe represents a meal recipe
type Recipe struct {
	ID             uint   `gorm:"primaryKey" json:"id"`
	OrganizationID uint   `gorm:"index;not null;default:1" json:"organization_id"`
	Name           string `gorm:"not null" json:"name"`
	// Короткое название для подписи под фото в сетке (2 строки, до 40 знаков): «Бирьяни с креветками».
	// Пусто — клиенты показывают Name. Полное название остаётся в карточке, днях и списках.
	ShortName    string `gorm:"not null;default:''" json:"short_name"`
	Description  string `json:"description"`
	Ingredients  string `gorm:"type:text" json:"ingredients"` // JSON or text list
	Instructions string `gorm:"type:text" json:"instructions"`
	PrepTime     int    `json:"prep_time"` // in minutes
	CookTime     int    `json:"cook_time"` // in minutes
	Servings     int    `json:"servings"`
	// Калорийность одной порции, ккал; 0 — не указана (в карточке ничего не показываем).
	Kcal     int    `gorm:"not null;default:0" json:"kcal"`
	Category string `json:"category,omitempty"` // DEPRECATED: use MealTimes relation instead
	// DEPRECATED (expand/contract): вместо него Audience. Пока его шлёт старое приложение, сервер держит оба в согласии
	// (recipestore.SyncAudience); колонку удалить следующим релизом после выхода приложения с Audience.
	FamilyMember string  `json:"family_member"`           // all, adult, baby, specific person
	Tags         string  `json:"tags"`                    // comma-separated tags
	ImageURL     string  `json:"image_url"`               // URL to recipe image
	VideoURL     string  `json:"video_url"`               // URL to recipe video
	Rating       float64 `gorm:"default:0" json:"rating"` // 0-5 stars
	// В доме (true) или убран (false): убранного нет в списке, в подборе и в меню с завтрашнего дня (recipe-cleanup).
	IsActive bool `gorm:"default:true" json:"is_active"`
	// Когда и почему убран: manual — руками, rating — сам по оценке 1–2 (recipestore.Remove). У рецепта в доме — пусто.
	RemovedAt     *time.Time `json:"removed_at"`
	RemovedReason string     `gorm:"type:varchar(10);not null;default:''" json:"removed_reason"`
	// Когда поставили оценку (пусто — без оценки); «Поправить» — оценка 3–4, поставленная позже FixDoneAt.
	RatedAt *time.Time `json:"rated_at"`
	// Когда рецепт поправили (правка текста тем, кто ведёт дом) или оставили как есть — он уходит из «Поправить».
	FixDoneAt *time.Time `json:"fix_done_at"`
	// Кто последним правил рецепт (имя на момент правки) — видно в карточке: «Изменила Мария, 20 нояб.».
	UpdatedByID   *uint  `json:"updated_by_id,omitempty"`
	UpdatedByName string `json:"updated_by_name,omitempty"`
	// Тип блюда (свой у каждого дома: «Обед», «Суп»…) — по нему регулярная задача подбирает блюдо. Один тип у рецепта.
	DishTypeID *uint `gorm:"index" json:"dish_type_id,omitempty"`
	// Откуда рецепт (страница сайта) — в карточке «Источник». Видео — отдельно, в VideoURL.
	SourceURL string `json:"source_url"`
	// Загрузка списком, которой создан рецепт: «Отменить загрузку» удаляет созданные ею рецепты.
	ImportID *uint `gorm:"index" json:"import_id,omitempty"`

	// Поля для автоплана недели (docs/work/meal-plan/PRD.md, 8.4). nil у чисел — неизвестно.
	ActiveMin     *int `json:"active_min"`                                                 // минуты, когда руки заняты готовкой
	MakeAhead     bool `gorm:"not null;default:false" json:"make_ahead"`                   // можно в день заготовки
	FridgeDays    *int `json:"fridge_days"`                                                // дней в холодильнике
	FreezerOK     bool `gorm:"column:freezer_ok;not null;default:false" json:"freezer_ok"` // можно заморозить
	FreezerMonths *int `json:"freezer_months"`                                             // месяцев в морозилке
	KidOK         bool `gorm:"column:kid_ok;not null;default:false" json:"kid_ok"`         // детскую часть можно отложить до соли
	// Месяцев в морозилке в вакууме (дом с вакууматором); nil — вакуум срок не меняет.
	FreezerMonthsVacuum *int `json:"freezer_months_vacuum"`
	// Откуда сроки хранения: estimated — по справочнику («примерно»), manual — поправил человек, пусто — заданы до
	// справочника или неизвестны (recipestore.SettleStorage).
	StorageSource string `gorm:"type:varchar(10);not null;default:''" json:"storage_source"`
	// Сколько дней блюдо держит вкус в холодильнике (NEW-01): 0 — только к столу, 1 — на завтра, 3 — 2–3 дня;
	// nil — неизвестно (план считает как 0). Окно порции — models.EatBy. Людям слово «вкусно» не показываем.
	KeepsDays *int `gorm:"type:smallint" json:"keeps_days"`
	// Откуда keeps_days: estimated — по классу блюда (recipeterms), manual — поставил человек; оценка ручное не трогает.
	KeepsSource string `gorm:"type:text;not null;default:''" json:"keeps_source"`
	// Последнее расхождение «вышло / по плану» у готовки рецепта (CR-08), «план:вышло» в половинках; пусто — не было.
	// Второе такое же подряд — «Поправить рецепт» включён по умолчанию.
	YieldLast string `gorm:"type:varchar(16);not null;default:''" json:"-"`
	// Штук на порцию (котлеты, сырники); nil — блюдо не штучное или неизвестно.
	PiecesPerServing *int `gorm:"type:smallint" json:"pieces_per_serving"`
	// Для кого: family — едят все, child — только малыш (детский рецепт идёт в детские еды).
	Audience string `gorm:"type:varchar(10);not null;default:'family'" json:"audience"`
	// Метки для разнообразия меню (разбор подбора 16.12.2026), пусто — неизвестно. Белок: chicken, turkey, beef, fish,
	// seafood, eggs, dairy, legumes, tofu, none. Основа: pasta, rice, potato, grain, noodles, bread, none. Формат: soup,
	// stew, bake, stir_fry, salad, grill, pan, bowl. Кухня — свободно (italian, asian…). Heavy — сытное, жирное, сливочное.
	Protein string `gorm:"type:varchar(20);not null;default:''" json:"protein"`
	Base    string `gorm:"type:varchar(20);not null;default:''" json:"base"`
	Format  string `gorm:"type:varchar(20);not null;default:''" json:"format"`
	Cuisine string `gorm:"type:varchar(20);not null;default:''" json:"cuisine"`
	Heavy   bool   `gorm:"not null;default:false" json:"heavy"`
	// «Что нужно» (P17): группы вещей; nil — рецепт не проверен, пустой список — ничего особенного.
	Needs kitchen.Needs `gorm:"type:text" json:"needs"`
	// Данные о партии (готовка впрок): посуда, минуты, упаковка; nil — нет. Проверка — kitchen.ParseBatch.
	Batch *kitchen.Batch `gorm:"type:text" json:"batch"`
	// Блюдо собирают из готовой основы: рецепт основы и что она заменяет; nil — нет. Проверка — kitchen.ParseMadeFrom.
	MadeFrom *kitchen.MadeFrom `gorm:"type:text" json:"made_from"`
	// Lang — язык, на котором написаны название, описание, состав и способ (models/lang.go); nil — неизвестен.
	Lang      *string   `gorm:"type:varchar(8)" json:"lang,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	// Relations
	MealTimes []MealTime `gorm:"many2many:recipe_meal_times;" json:"meal_times,omitempty"` // multiple meal types for this recipe
}

// FeedsKid — детскую часть можно дать малышу (H4). С 16.12.2026 любое блюдо: пометок «малышу можно» и «для кого» в
// рецептах больше нет, малышу дают решением на месте (решение владелицы). Колонка kid_ok остаётся до следующего релиза.
func (r Recipe) FeedsKid() bool { return true }

// MealTime represents configured meal times
type MealTime struct {
	ID             uint   `gorm:"primaryKey" json:"id"`
	OrganizationID uint   `gorm:"index;not null;default:1" json:"organization_id"`
	Name           string `gorm:"not null" json:"name"`           // breakfast, lunch, dinner, snack1, babyfood, etc
	DefaultTime    string `gorm:"not null" json:"default_time"`   // HH:MM format (primary time, kept for backward compatibility)
	DefaultTimes   string `gorm:"type:text" json:"default_times"` // JSON array of times ["09:00", "12:00", "15:00"]
	FamilyMember   string `json:"family_member"`                  // who this meal is for
	Active         bool   `gorm:"default:true" json:"active"`
	// Перенесено в регулярную задачу «Ритма дома»: старый генератор такую запись больше не ставит в день.
	MigratedRoutineID *uint     `gorm:"index" json:"migrated_routine_id,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`

	// Relations
	Recipes []Recipe `gorm:"many2many:recipe_meal_times;" json:"recipes,omitempty"` // recipes for this meal type
}

// CleaningZone represents a zone in the house that needs cleaning
type CleaningZone struct {
	ID               uint   `gorm:"primaryKey" json:"id"`
	OrganizationID   uint   `gorm:"index;not null;default:1" json:"organization_id"`
	Name             string `gorm:"not null" json:"name"` // bedroom, kitchen, bathroom, etc
	Description      string `json:"description"`
	FrequencyPerWeek int    `gorm:"not null" json:"frequency_per_week"` // how many times per week
	Priority         string `gorm:"default:'medium'" json:"priority"`   // high, medium, low
	// Перенесено в регулярную задачу «Ритма дома»: старый генератор такую запись больше не ставит в день.
	MigratedRoutineID *uint     `gorm:"index" json:"migrated_routine_id,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// ChildcareSchedule represents daily childcare times (manually added each day)
type ChildcareSchedule struct {
	ID             uint      `gorm:"primaryKey" json:"id"`
	OrganizationID uint      `gorm:"index;not null;default:1" json:"organization_id"`
	Date           time.Time `gorm:"not null;index" json:"date"` // date for this schedule
	StartTime      string    `gorm:"not null" json:"start_time"` // HH:MM format
	EndTime        string    `gorm:"not null" json:"end_time"`   // HH:MM format
	Notes          string    `json:"notes"`
	// Перенесено в регулярную задачу «Ритма дома»: старый генератор такую запись больше не ставит в день.
	MigratedRoutineID *uint     `gorm:"index" json:"migrated_routine_id,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// DailySchedule represents the generated daily schedule for the helper
type DailySchedule struct {
	ID             uint      `gorm:"primaryKey" json:"id"`
	OrganizationID uint      `gorm:"index;not null;default:1" json:"organization_id"`
	Date           time.Time `gorm:"not null;index" json:"date"`
	Generated      bool      `gorm:"default:false" json:"generated"` // whether schedule was auto-generated
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`

	// Relations
	Tasks []ScheduleTask `gorm:"foreignKey:ScheduleID" json:"tasks"`
}

// TaskCategory — настраиваемая категория задач организации.
// Системные категории (is_default=true) создаются при миграции и не могут быть удалены.
type TaskCategory struct {
	ID             uint   `gorm:"primaryKey" json:"id"`
	OrganizationID uint   `gorm:"uniqueIndex:idx_org_category_name;index;not null" json:"organization_id"`
	Name           string `gorm:"uniqueIndex:idx_org_category_name;not null" json:"name"`
	Icon           string `json:"icon,omitempty"`                  // emoji или имя иконки
	Color          string `json:"color,omitempty"`                 // hex (#RRGGBB)
	IsDefault      bool   `gorm:"default:false" json:"is_default"` // системная — нельзя удалить
	// Постоянный ключ системной категории (meal | cleaning | childcare | custom):
	// по нему, а не по названию, планировщик находит категорию — название можно менять.
	SystemKey string `gorm:"index" json:"system_key,omitempty"`
	SortOrder int    `gorm:"default:0" json:"sort_order"`
	// Важность по умолчанию для задач категории: high | mid | normal
	Priority string `gorm:"default:'normal'" json:"priority"`
	// Lang — язык, на котором написано название своей категории (models/lang.go); nil — неизвестен.
	Lang      *string   `gorm:"type:varchar(8)" json:"lang,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ScheduleTask represents a single task in the daily schedule
type ScheduleTask struct {
	ID             uint   `gorm:"primaryKey" json:"id"`
	OrganizationID uint   `gorm:"index;not null;default:1" json:"organization_id"`
	ScheduleID     uint   `gorm:"not null;index" json:"schedule_id"`
	TaskType       string `gorm:"not null" json:"task_type"` // meal, cleaning, childcare, custom (legacy)
	Time           string `json:"time"`                      // HH:MM format (can be empty for flexible tasks like cleaning)
	EndTime        string `json:"end_time"`                  // HH:MM format (for childcare tasks with time range)
	Duration       int    `json:"duration"`                  // in minutes
	Title          string `gorm:"not null" json:"title"`
	Description    string `json:"description"`
	RecipeID       *uint  `json:"recipe_id,omitempty"` // if task_type is meal (deprecated, use Recipes relation)
	ZoneID         *uint  `json:"zone_id,omitempty"`   // if task_type is cleaning (deprecated, use Zones relation)
	// M2: категория и назначение
	TaskCategoryID   *uint `gorm:"index" json:"task_category_id,omitempty"`
	AssignedToUserID *uint `gorm:"index" json:"assigned_to_user_id,omitempty"`
	Completed        bool  `gorm:"default:false" json:"completed"`
	// Когда помощник отметил задачу выполненной (nil — не выполнена)
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	// Важность задачи: high | mid | normal; пусто — берётся из категории
	Priority string `json:"priority,omitempty"`
	// Задача создана из повторяющейся (RecurringTask) — nil для разовых
	RecurringTaskID *uint `gorm:"index" json:"recurring_task_id,omitempty"`
	// Задача собрана из регулярной задачи «Ритма дома» (Routine) — nil для разовых.
	RoutineID *uint `gorm:"index" json:"routine_id,omitempty"`
	// «Что входит»: пункты на момент сборки дня и отметки — JSON [{"text":"Плита","done":false}].
	Checklist string `gorm:"type:text" json:"checklist,omitempty"`
	// Сколько порций готовить в этот приём пищи, в половинках; 0 — по умолчанию (DefaultMealServings).
	Servings Halves `gorm:"column:servings_half" json:"servings"`
	// Кто поставил разовую задачу: в выходной исполнителя она переходит к нему. nil — неизвестно (поставили до обновления).
	CreatedBy *uint `json:"-"`
	// Разовая перешла, потому что этот помощник отдыхает; вышел на работу — вернётся к нему.
	RestFromUserID *uint `gorm:"index" json:"-"`
	// Поставили на отдыхающего намеренно: выходной её не трогает.
	RestKept bool `gorm:"default:false" json:"-"`
	// Метка регулярной задачи (Routine.AssigneeLabel), пока человек не вступил: «няня». Пусто — нет.
	AssigneeLabel string `gorm:"type:varchar(40);not null;default:''" json:"assignee_label,omitempty"`
	// «Достать из морозилки» для партии «на два раза».
	ThawBatchID *uint `gorm:"index" json:"thaw_batch_id,omitempty"`
	// «Готово к» (ЧЧ:ММ): часть готовки нужна в тот же день раньше этой еды (задача 04, H1). Пусто — ко времени еды.
	// От него считается «начать готовить» (notify.StartAt).
	ReadyBy string `gorm:"type:varchar(5);not null;default:''" json:"ready_by,omitempty"`
	// «Вернуть в запас» руками сняли с этой еды основу: сверка её обратно не берёт, пока блюдо не сменят.
	BaseOff bool `gorm:"not null;default:false" json:"-"`
	// Lang — язык, на котором написаны название, комментарий и «Что входит» (models/lang.go); nil — неизвестен.
	Lang      *string   `gorm:"type:varchar(8)" json:"lang,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	// Только в ответе (в базе нет): обычное число порций приёма пищи и замены блюд на этот день.
	// Заполняет FillMealInfo.
	UsualServings Halves `gorm:"-" json:"usual_servings,omitempty"`
	// Еда «для малыша» (Routine.ForKid): значок в дне и меню.
	ForKid bool `gorm:"-" json:"for_kid,omitempty"`
	// Детская еда: рецепты, у которых отметили «Не ела» (KidRefusal), — отметка в «Малыш сегодня».
	Refused []uint         `gorm:"-" json:"refused,omitempty"`
	Dishes  []TaskDishView `gorm:"-" json:"dishes,omitempty"`
	// Почему блюдо еды пустое (EmptyNoKitchen); пусто — обычное пустое место или всё стоит.
	EmptyReason string         `gorm:"-" json:"empty_reason,omitempty"`
	Swaps       []MealSwapView `gorm:"-" json:"swaps,omitempty"`
	// На два раза: партии, в которых участвует еда, и что достать из морозилки (FillBatches).
	Batches []BatchView `gorm:"-" json:"batches,omitempty"`
	// Основы, отложенные для блюд этой еды (дома пачки, FillBases).
	Bases []MealBase `gorm:"-" json:"bases,omitempty"`
	// День заготовки (TaskType = TaskPrep): его готовки и минуты (FillPrep).
	Prep *PrepView `gorm:"-" json:"prep,omitempty"`
	// Готовки еды (дома пачки, FillCooks): cook_id и итог «Вышло N».
	Cooks []CookView `gorm:"-" json:"cooks,omitempty"`
	// Задача «Ритма дома» перешла к другому (исполнитель отдыхает): чья она обычно.
	UsualUserID uint   `gorm:"-" json:"usual_user_id,omitempty"`
	UsualName   string `gorm:"-" json:"usual_name,omitempty"`

	// Relations
	Recipe       *Recipe        `gorm:"foreignKey:RecipeID" json:"recipe,omitempty"` // deprecated, use Recipes
	Recipes      []Recipe       `gorm:"many2many:meal_recipes;" json:"recipes,omitempty"`
	Zone         *CleaningZone  `gorm:"foreignKey:ZoneID" json:"zone,omitempty"` // deprecated, use Zones
	Zones        []CleaningZone `gorm:"many2many:task_zones;" json:"zones,omitempty"`
	TaskCategory *TaskCategory  `gorm:"foreignKey:TaskCategoryID" json:"task_category,omitempty"`
}

// ShoppingListItem represents items needed for shopping.
// Пункт либо «свободный» (старый плоский список, ListID = nil), либо входит в ShoppingList.
type ShoppingListItem struct {
	ID             uint       `gorm:"primaryKey" json:"id"`
	OrganizationID uint       `gorm:"index;not null;default:1" json:"organization_id"`
	ListID         *uint      `gorm:"index" json:"list_id,omitempty"`
	Item           string     `gorm:"not null" json:"item"`
	Quantity       string     `json:"quantity"`
	Category       string     `json:"category"` // produce, dairy, meat, etc
	Purchased      bool       `gorm:"default:false" json:"purchased"`
	PurchasedAt    *time.Time `json:"purchased_at,omitempty"`
	AddedBy        string     `json:"added_by"` // admin or helper
	AddedByUserID  *uint      `json:"added_by_user_id,omitempty"`
	Position       int        `gorm:"default:0" json:"position"`
	// Пункт собран из меню: сколько нужно по рецептам, сколько берём (помощник может уменьшить
	// или взять с запасом), единица («г», «мл», «шт»…) и для каких блюд — JSON []menu.Source.
	FromMenu   bool      `gorm:"default:false" json:"from_menu"`
	NeedAmount float64   `gorm:"default:0" json:"need_amount"`
	BuyAmount  float64   `gorm:"default:0" json:"buy_amount"`
	Unit       string    `gorm:"type:varchar(16)" json:"unit,omitempty"`
	Sources    string    `gorm:"type:text" json:"sources,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	// Живой список (пакет shopping).
	// Кто отметил купленным: «Закончить» уносит в историю только свои отметки.
	PurchasedByUserID *uint `gorm:"index" json:"-"`
	// Manual — пункт вписали руками (ManualQty — сколько); без этого пункт живёт, пока он нужен блюдам меню.
	Manual    bool   `gorm:"default:false" json:"-"`
	ManualQty string `json:"-"`
	// Edited — название или количество поправили руками: подстройка под меню его не трогает.
	Edited bool `gorm:"default:false" json:"-"`
	// Убран из списка: строка остаётся (изменения в походе, память дома), но list_id пуст.
	// RemovedAuto — убрала подстройка под меню, а не человек.
	RemovedAt       *time.Time `gorm:"index" json:"-"`
	RemovedByUserID *uint      `json:"-"`
	RemovedAuto     bool       `gorm:"default:false" json:"-"`
	// RemovedReason — почему убран, когда это не просто «смахнули»: "past" — блюда пункта прошли (сам через двое суток
	// или «Убрать все» из блока «Блюда уже прошли»).
	RemovedReason string `gorm:"type:varchar(16)" json:"-"`
	// PastAt — все блюда пункта прошли, а его не купили: пункт в блоке «Блюда уже прошли», а не в «Купить».
	PastAt *time.Time `json:"-"`
	// SortAt — место в списке (новое сверху, один сбор вместе); Collect — op_id сбора из меню.
	SortAt  *time.Time `json:"-"`
	Collect string     `gorm:"type:varchar(64)" json:"-"`
	// Пункт — посуда для «Кухни» («pot:8» — кастрюля на 8 л) и ответ «Добавить в „Кухню“?» (EquipmentAdded,
	// EquipmentNo); пусто — обычная покупка или ещё не ответили.
	Equipment       string `gorm:"type:varchar(24);not null;default:''" json:"-"`
	EquipmentAnswer string `gorm:"type:varchar(8);not null;default:''" json:"-"`
	// Lang — язык, на котором написано название (из меню — язык рецепта) (models/lang.go); nil — неизвестен.
	Lang *string `gorm:"type:varchar(8)" json:"lang,omitempty"`
}

// MealSwap — блюдо приёма пищи заменили на этот день. Одна строка на заменённое блюдо задачи:
// повторная замена меняет CurrentRecipeID, OriginalRecipeID остаётся первым — «Вернуть» возвращает его.
type MealSwap struct {
	ID               uint `gorm:"primaryKey" json:"id"`
	OrganizationID   uint `gorm:"index;not null" json:"organization_id"`
	TaskID           uint `gorm:"index;not null" json:"task_id"`
	OriginalRecipeID uint `gorm:"not null" json:"original_recipe_id"`
	CurrentRecipeID  uint `gorm:"not null" json:"current_recipe_id"`
	// Готовая часть, которую замена оставила без еды (CR-05): «Вернуть» ставит её обратно, если с тех пор её не трогали.
	OrphanBatchID   *uint     `json:"-"`
	CreatedByUserID *uint     `json:"created_by_user_id,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// MealSwapView — замена в ответе задачи.
type MealSwapView struct {
	OriginalRecipeID uint   `json:"original_recipe_id"`
	OriginalName     string `json:"original_name"`
	CurrentRecipeID  uint   `json:"current_recipe_id"`
}

// FillMealInfo дописывает задачам еды обычное число порций и замены блюд (для ответа API).
func FillMealInfo(db *gorm.DB, tasks []ScheduleTask) {
	FillBatches(db, tasks)
	FillPrep(db, tasks)
	ids := []uint{}
	idx := map[uint]int{}
	for i := range tasks {
		if tasks[i].TaskType != "meal" {
			continue
		}
		tasks[i].UsualServings = DefaultMealServings
		ids = append(ids, tasks[i].ID)
		idx[tasks[i].ID] = i
	}
	if len(ids) == 0 {
		return
	}
	fillRoutineDishes(db, tasks, ids, idx)
	fillKitchen(db, tasks, ids, idx)
	var swaps []MealSwap
	if db.Where("task_id IN ?", ids).Order("id").Find(&swaps).Error != nil || len(swaps) == 0 {
		return
	}
	rids := []uint{}
	for _, s := range swaps {
		rids = append(rids, s.OriginalRecipeID)
	}
	var recipes []Recipe
	db.Select("id", "name").Where("id IN ?", rids).Find(&recipes)
	names := map[uint]string{}
	for _, r := range recipes {
		names[r.ID] = r.Name
	}
	for _, s := range swaps {
		i := idx[s.TaskID]
		tasks[i].Swaps = append(tasks[i].Swaps, MealSwapView{OriginalRecipeID: s.OriginalRecipeID,
			OriginalName: names[s.OriginalRecipeID], CurrentRecipeID: s.CurrentRecipeID})
	}
}

// Статусы списка покупок.
const (
	ShoppingListDraft  = "draft"  // черновик сборок 3–5; новых не бывает
	ShoppingListOpen   = "open"   // живой список дома, ровно один (idx_shopping_lists_live)
	ShoppingListClosed = "closed" // поход в магазин: купленное (и копии того, что осталось)
	ShoppingListMerged = "merged" // прежний список, слитый в живой (parent_list_id)
)

// ShoppingList — чек-лист покупок с датой, автором и статусом (раздел «Входящие»).
type ShoppingList struct {
	ID              uint       `gorm:"primaryKey" json:"id"`
	OrganizationID  uint       `gorm:"index;not null" json:"organization_id"`
	ListDate        string     `gorm:"type:varchar(10);not null" json:"list_date"` // YYYY-MM-DD
	Status          string     `gorm:"type:varchar(16);index;not null;default:'draft'" json:"status"`
	CreatedByUserID uint       `gorm:"index" json:"created_by_user_id"`
	SentAt          *time.Time `json:"sent_at,omitempty"`
	ViewedAt        *time.Time `json:"viewed_at,omitempty"` // когда наниматель впервые открыл
	ClosedAt        *time.Time `json:"closed_at,omitempty"`
	ClosedByUserID  *uint      `json:"closed_by_user_id,omitempty"`
	ParentListID    *uint      `gorm:"index" json:"parent_list_id,omitempty"` // список, из которого перенесены пункты
	// Список «под меню»: какие дни покрывает (YYYY-MM-DD, включительно) и что из рецептов
	// обычно есть дома (соль, мука…) — показываем «проверьте», а не пунктами.
	MenuFrom   string    `gorm:"type:varchar(10)" json:"menu_from,omitempty"`
	MenuTo     string    `gorm:"type:varchar(10)" json:"menu_to,omitempty"`
	MenuPantry string    `gorm:"type:text" json:"menu_pantry,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`

	Items []ShoppingListItem `gorm:"foreignKey:ListID" json:"items,omitempty"`
}

// Settings represents per-organisation system settings
type Settings struct {
	ID             uint      `gorm:"primaryKey" json:"id"`
	OrganizationID uint      `gorm:"uniqueIndex:idx_org_setting_key;index;not null;default:1" json:"organization_id"`
	Key            string    `gorm:"uniqueIndex:idx_org_setting_key;not null" json:"key"`
	Value          string    `json:"value"`
	Description    string    `json:"description"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// PublicHoliday — государственный праздник страны (общий справочник, без organization_id).
// Загружается из публичного календаря Google, запасной источник — Nager.Date (см. internal/calendar).
type PublicHoliday struct {
	ID          uint      `gorm:"primaryKey" json:"id"`
	CountryCode string    `gorm:"size:2;not null;uniqueIndex:idx_public_holiday" json:"country_code"`
	Date        time.Time `gorm:"type:date;not null;uniqueIndex:idx_public_holiday;index" json:"date"`
	Name        string    `gorm:"not null;uniqueIndex:idx_public_holiday" json:"name"`
	LocalName   string    `json:"local_name,omitempty"`
	Source      string    `json:"source"` // google | nager
	FetchedAt   time.Time `json:"fetched_at"`
}

// HolidaySync — когда и откуда последний раз загружали праздники страны.
type HolidaySync struct {
	ID          uint      `gorm:"primaryKey" json:"id"`
	CountryCode string    `gorm:"size:2;uniqueIndex;not null" json:"country_code"`
	Source      string    `json:"source"`
	Status      string    `json:"status"` // ok | error
	Error       string    `json:"error,omitempty"`
	Count       int       `json:"count"`
	FetchedAt   time.Time `json:"fetched_at"`
}

// Виды особых дней сотрудника.
const (
	DayOverrideVacation = "vacation" // отпуск (с–по), вычитается из дней отпуска
	DayOverrideDayOff   = "day_off"  // отгул / выходной по договорённости
	DayOverrideWork     = "work"     // рабочий день вместо выходного или праздника
)

// StaffDayOverride — особый день сотрудника, который отмечает наниматель.
type StaffDayOverride struct {
	ID             uint      `gorm:"primaryKey" json:"id"`
	OrganizationID uint      `gorm:"index;not null" json:"organization_id"`
	UserID         uint      `gorm:"index;not null" json:"user_id"`
	Kind           string    `gorm:"not null" json:"kind"`
	StartDate      time.Time `gorm:"type:date;not null;index" json:"start_date"`
	EndDate        time.Time `gorm:"type:date;not null;index" json:"end_date"`
	Note           string    `json:"note,omitempty"`
	Paid           *bool     `json:"paid,omitempty"` // для отгула: оплачивается или нет; nil — не указано
	// Lang — язык, на котором написана заметка (models/lang.go); nil — неизвестен.
	Lang      *string   `gorm:"type:varchar(8)" json:"lang,omitempty"`
	CreatedBy uint      `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// RecipeComment — комментарии к рецептам убраны (24.12.2026): маршрутов нет, никто не читает и не пишет.
// Модель держит таблицу recipe_comments и чистку её строк; удалить вместе с таблицей следующим релизом.
type RecipeComment struct {
	ID             uint      `gorm:"primaryKey" json:"id"`
	OrganizationID uint      `gorm:"index;not null;default:1" json:"organization_id"`
	RecipeID       uint      `gorm:"not null" json:"recipe_id"`
	Comment        string    `gorm:"type:text" json:"comment"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// legacyTypeCategory — task_type задач планировщика, которым ставится системная категория.
var legacyTypeCategory = map[string]bool{
	"meal":      true,
	"cleaning":  true,
	"childcare": true,
}

// BeforeCreate проставляет категорию задачам планировщика (еда/уборка/ребёнок),
// чтобы новые задачи сразу имели иконку и важность категории.
func (t *ScheduleTask) BeforeCreate(tx *gorm.DB) error {
	if t.TaskCategoryID != nil {
		return nil
	}
	if !legacyTypeCategory[t.TaskType] {
		return nil
	}
	orgID := t.OrganizationID
	if orgID == 0 {
		orgID = 1
	}
	var cat TaskCategory
	if err := tx.Session(&gorm.Session{NewDB: true}).
		Where("organization_id = ? AND system_key = ?", orgID, t.TaskType).
		First(&cat).Error; err == nil {
		t.TaskCategoryID = &cat.ID
	}
	return nil
}

// PetCategoryKey — системная категория «Питомцы» (05.12.2026): задачи регулярных про питомцев с иконкой лапы,
// а не «Другое». Заводится в доме, когда в нём появляется первая такая задача, — домам без питомцев не нужна.
const PetCategoryKey = "pet"

// EnsurePetCategory — номер категории «Питомцы» дома; нет — заводит (своя категория с тем же названием становится
// ею). Можно звать внутри транзакции: создаёт без ошибки при гонке (ON CONFLICT), поэтому транзакция не ломается.
// Так назвали системную категорию другого вида («Другое» переименовали) — её не трогаем: nil, задача уйдёт в «Другое».
func EnsurePetCategory(db *gorm.DB, orgID uint) *uint {
	var cat TaskCategory
	if db.Where("organization_id = ? AND system_key = ?", orgID, PetCategoryKey).First(&cat).Error == nil {
		return &cat.ID
	}
	const name = "Питомцы"
	if db.Where("organization_id = ? AND name = ?", orgID, name).First(&cat).Error == nil {
		if cat.SystemKey != "" {
			return nil
		}
		db.Model(&cat).Update("system_key", PetCategoryKey)
		return &cat.ID
	}
	cat = TaskCategory{OrganizationID: orgID, Name: name, Icon: "paw", Color: "#B08968", IsDefault: true,
		SystemKey: PetCategoryKey, SortOrder: 4, Priority: "normal"}
	db.Clauses(clause.OnConflict{DoNothing: true}).Create(&cat)
	if cat.ID != 0 {
		return &cat.ID
	}
	if db.Where("organization_id = ? AND name = ? AND system_key = ?", orgID, name, PetCategoryKey).First(&cat).Error == nil {
		return &cat.ID
	}
	return nil
}

// RecurringTask — повторяющаяся задача нанимателя («полить цветы по средам»).
// В конкретный день она превращается в обычную ScheduleTask (task_type=custom)
// при первом открытии этого дня (см. handlers.materializeRecurring).
type RecurringTask struct {
	ID               uint   `gorm:"primaryKey" json:"id"`
	OrganizationID   uint   `gorm:"index;not null" json:"organization_id"`
	Title            string `gorm:"not null" json:"title"`
	Description      string `json:"description"`
	Time             string `json:"time"`     // HH:MM или пусто — «когда удобно»
	EndTime          string `json:"end_time"` // HH:MM — конец промежутка
	Priority         string `json:"priority,omitempty"`
	TaskCategoryID   *uint  `gorm:"index" json:"task_category_id,omitempty"`
	AssignedToUserID *uint  `gorm:"index" json:"assigned_to_user_id,omitempty"`
	// Дни недели через запятую, ISO: 1 = Пн … 7 = Вс
	Weekdays  string    `gorm:"not null" json:"weekdays"`
	StartDate time.Time `gorm:"not null" json:"start_date"`
	Active    bool      `gorm:"default:true" json:"active"`
	// Перенесено в регулярную задачу «Ритма дома»: старый генератор такую запись больше не ставит в день.
	MigratedRoutineID *uint     `gorm:"index" json:"migrated_routine_id,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`

	TaskCategory *TaskCategory `gorm:"foreignKey:TaskCategoryID" json:"task_category,omitempty"`
}

// RecurringTaskSkip — день, в который повторяющуюся задачу удалили вручную:
// больше не создаём её в этот день.
type RecurringTaskSkip struct {
	ID              uint      `gorm:"primaryKey"`
	RecurringTaskID uint      `gorm:"uniqueIndex:idx_recurring_skip"`
	Date            time.Time `gorm:"uniqueIndex:idx_recurring_skip"`
}

// UnknownActiveMin — сколько минут считать, когда у рецепта не знаем ни активного времени, ни подготовки с готовкой.
const UnknownActiveMin = 60

// PlanActiveMin — активное время для бюджета минут автоплана (PRD 8.4). Неизвестное считаем пессимистично:
// подготовка + готовка, а без них — UnknownActiveMin. known = false — число оценочное.
func (r Recipe) PlanActiveMin() (minutes int, known bool) {
	if r.ActiveMin != nil {
		return *r.ActiveMin, true
	}
	if t := r.PrepTime + r.CookTime; t > 0 {
		return t, false
	}
	return UnknownActiveMin, false
}
