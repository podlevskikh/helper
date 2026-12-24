// Package recipestore — рецепты дома как действия: загрузка списком (предпросмотр, сохранение, отмена),
// правка, удаление. Общее для API приложения (/admin/api/recipe-imports) и MCP-сервера (/mcp).
// Права (manage_recipes) и дом проверяет вызывающий; здесь — только данные одного дома.
package recipestore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/ingredientai"
	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/recipeimport"
	"podlevskikh/awesomeProject/internal/recipelog"
	"podlevskikh/awesomeProject/internal/routines"
	"podlevskikh/awesomeProject/internal/shopping"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// UndoWindow — сколько после загрузки работает «Отменить загрузку».
const UndoWindow = 24 * time.Hour

// Источники загрузки.
const (
	SourceText = "text" // «Загрузить списком» в старых версиях приложения
	SourceCSV  = "csv"  // файл CSV
	SourceMCP  = "mcp"  // из чата с подключённым ИИ-приложением
	SourceLink = "link" // «Рецепт по ссылке», несколько сразу
)

// Error — ошибка для ответа: HTTP-код, машинный код и (необязательно) подробности.
type Error struct {
	Status int
	Code   string
	Msg    string
	Extra  map[string]any
}

func (e *Error) Error() string { return e.Msg }

func fail(status int, code, msg string) *Error { return &Error{Status: status, Code: code, Msg: msg} }

// dbFail — ошибка базы: подробности — в журнал, наружу — только «server error».
func dbFail(err error) *Error {
	log.Printf("recipestore: %v", err)
	return fail(http.StatusInternalServerError, "server_error", "server error")
}

// Лимиты правки — как у загрузки текстом.
const (
	maxDescription  = 2000
	maxInstructions = 20000
	maxIngredients  = 100
	maxLine         = 300
	maxTags         = 30
)

// Actor — кто делает: человек и как его показывать в «Изменено: …».
type Actor struct {
	UserID uint
	Name   string // уже с пометкой источника, например «Татьяна · ChatGPT»
}

// Decision — решение по рецепту из загрузки.
type Decision struct {
	Index       int    `json:"index"`
	Action      string `json:"action"` // create | replace | skip
	DishTypeID  *uint  `json:"dish_type_id"`
	NewDishType string `json:"new_dish_type"` // создать тип с таким названием (или взять, если уже есть)
}

// ImportInput — текст по шаблону и решения.
type ImportInput struct {
	Text              string     `json:"text"`
	DefaultDishTypeID *uint      `json:"default_dish_type_id"`
	DryRun            bool       `json:"dry_run"`
	Decisions         []Decision `json:"decisions"`
}

// IDName — ссылка на объект в ответе.
type IDName struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

// PreviewItem — рецепт из текста с тем, что о нём известно в доме.
type PreviewItem struct {
	recipeimport.Item
	Status      string  `json:"status"` // new | duplicate | error
	DuplicateOf *IDName `json:"duplicate_of"`
	DishType    *IDName `json:"dish_type"`     // тип дома: из текста или «для всех без типа»
	NewDishType string  `json:"new_dish_type"` // в тексте тип, которого в доме нет — предложим создать
	// Что нужно: из текста; строки нет, а рецепт в доме уже есть — его метки (замена их не тронет). null — не проверен.
	Needs   kitchen.Needs `json:"needs"`
	Missing kitchen.Needs `json:"missing"` // чего из этого на кухне точно нет; загрузку не останавливает
}

// Preview — ответ предпросмотра.
type Preview struct {
	Items   []PreviewItem  `json:"items"`
	Summary map[string]int `json:"summary"`
	Max     int            `json:"max"`
}

// Result — ответ сохранения.
type Result struct {
	ImportID  uint      `json:"import_id"`
	Created   int       `json:"created"`
	Replaced  int       `json:"replaced"`
	Skipped   int       `json:"skipped"`
	Recipes   []IDName  `json:"recipes"`
	UndoUntil time.Time `json:"undo_until"`
	Source    string    `json:"source"`
	// MissingCount — для скольких загруженных рецептов на кухне чего-то нет: сами в меню они не попадут.
	MissingCount int `json:"missing_count"`
	// NeedsSet — сколько рецептов получили «Что нужно» из текста: для статистики.
	NeedsSet NeedsSet `json:"-"`
}

type house struct {
	lang    *string // язык того, кто загружает: им помечаем новые рецепты и типы блюд (models/lang.go)
	items   []PreviewItem
	types   map[string]models.DishType // по нормализованному названию
	typeIDs map[uint]models.DishType
	// Продукты рецептов дома: предупреждения similar_product и not_english (recipeimport.HomeProducts).
	products *recipeimport.HomeProducts
}

// loadHome — типы блюд дома и рецепты по нормализованному названию.
func loadHome(db *gorm.DB, orgID uint) (*house, map[string]models.Recipe, *Error) {
	h := &house{types: map[string]models.DishType{}, typeIDs: map[uint]models.DishType{}, products: recipeimport.NewHomeProducts()}
	byName := map[string]models.Recipe{}
	var recipes []models.Recipe
	if err := db.Where("organization_id = ?", orgID).Select("id", "name", "ingredients", "needs").Order("id").Find(&recipes).Error; err != nil {
		return nil, nil, dbFail(err)
	}
	for _, r := range recipes {
		h.products.AddRecipe(r.Ingredients)
		k := recipeimport.NormalizeName(r.Name)
		if _, ok := byName[k]; !ok {
			byName[k] = r
		}
	}
	var types []models.DishType
	if err := db.Where("organization_id = ?", orgID).Order("position, id").Find(&types).Error; err != nil {
		return nil, nil, dbFail(err)
	}
	for _, t := range types {
		h.types[recipeimport.NormalizeName(t.Name)] = t
		h.typeIDs[t.ID] = t
	}
	return h, byName, nil
}

// typeByName — тип блюда дома по названию; нет такого — создать.
func (h *house) typeByName(tx *gorm.DB, orgID uint, name string) (*uint, error) {
	k := recipeimport.NormalizeName(name)
	if t, ok := h.types[k]; ok {
		return &t.ID, nil
	}
	var pos int
	tx.Model(&models.DishType{}).Where("organization_id = ?", orgID).Select("coalesce(max(position), 0)").Scan(&pos)
	t := models.DishType{OrganizationID: orgID, Name: name, Position: pos + 1, Lang: h.lang}
	if err := tx.Create(&t).Error; err != nil {
		return nil, err
	}
	h.types[k] = t
	return &t.ID, nil
}

// typeName — название типа блюда дома по id (и только что созданного загрузкой): справочнику сроков.
func (h *house) typeName(id *uint) string {
	if id == nil {
		return ""
	}
	if t, ok := h.typeIDs[*id]; ok {
		return t.Name
	}
	for _, t := range h.types {
		if t.ID == *id {
			return t.Name
		}
	}
	return ""
}

// newRecipe — рецепт из загрузки: на всех; «готовим сейчас» — как в тексте (по умолчанию да).
func newRecipe(orgID uint, who Actor, lang *string, it recipeimport.Item, typeID *uint, importID uint) models.Recipe {
	r := models.Recipe{OrganizationID: orgID, Lang: lang, Name: it.Name, ShortName: it.ShortName, Description: it.Description,
		Ingredients: it.Ingredients, Instructions: it.Instructions, PrepTime: it.PrepTime, CookTime: it.CookTime,
		Servings: it.Servings, Kcal: it.Kcal, FamilyMember: "all", Tags: it.Tags, VideoURL: it.VideoURL, SourceURL: it.SourceURL,
		IsActive: it.CookingNow, DishTypeID: typeID, ImportID: &importID, UpdatedByID: &who.UserID, UpdatedByName: who.Name}
	setPlan(&r, it.Plan) // разбор уже проверил пределы
	return r
}

// Create — сохранить новый рецепт (загрузка списком, CSV, форма нового рецепта). У is_active в базе default:true,
// и GORM не пишет false при вставке: «Сейчас готовим: нет» ставим вторым шагом в той же транзакции.
func Create(tx *gorm.DB, r *models.Recipe) error {
	active := r.IsActive
	if err := tx.Create(r).Error; err != nil {
		return err
	}
	if active {
		return nil
	}
	// «Сейчас готовим: нет» — рецепт сразу убран (руками): в меню его ещё нет, заменять нечего.
	now := clock.Now()
	r.IsActive, r.RemovedAt, r.RemovedReason = false, &now, RemovedManual
	return tx.Model(r).UpdateColumns(map[string]any{"is_active": false, "removed_at": now, "removed_reason": RemovedManual}).Error
}

func load(db *gorm.DB, orgID uint, in ImportInput) (*house, *Error) {
	if strings.TrimSpace(in.Text) == "" {
		return nil, fail(http.StatusBadRequest, "empty", "text is empty")
	}
	if len(in.Text) > recipeimport.MaxBytes {
		e := fail(http.StatusRequestEntityTooLarge, "too_large", "text is too large")
		e.Extra = map[string]any{"max_bytes": recipeimport.MaxBytes}
		return nil, e
	}
	items := recipeimport.Parse(in.Text)
	if len(items) == 0 {
		return nil, fail(http.StatusBadRequest, "no_recipes", "no recipes found")
	}
	if len(items) > recipeimport.MaxRecipes {
		e := fail(http.StatusRequestEntityTooLarge, "too_many", "too many recipes")
		e.Extra = map[string]any{"max": recipeimport.MaxRecipes, "found": len(items)}
		return nil, e
	}
	ptrs := make([]*recipeimport.Item, len(items))
	for i := range items {
		ptrs[i] = &items[i]
	}
	hintChecks(db, ptrs)

	h, byName, e := loadHome(db, orgID)
	if e != nil {
		return nil, e
	}
	var def *IDName
	if in.DefaultDishTypeID != nil && *in.DefaultDishTypeID != 0 {
		t, ok := h.typeIDs[*in.DefaultDishTypeID]
		if !ok {
			return nil, fail(http.StatusBadRequest, "bad_dish_type", "unknown dish_type_id")
		}
		def = &IDName{t.ID, t.Name}
	}

	for i := range items {
		h.products.Check(&items[i])
	}
	k := models.LoadKitchen(db, orgID)
	for _, it := range items {
		p := PreviewItem{Item: it, Status: "new"}
		if r, ok := byName[recipeimport.NormalizeName(it.Name)]; ok && it.Name != "" {
			p.DuplicateOf = &IDName{r.ID, r.Name}
			p.Status = "duplicate"
			p.Needs = r.Needs
		}
		if it.Needs != nil {
			p.Needs = *it.Needs
		}
		p.Missing = k.Missing(p.Needs)
		if !it.OK() {
			p.Status = "error"
		}
		if it.DishType != "" {
			if t, ok := h.types[recipeimport.NormalizeName(it.DishType)]; ok {
				p.DishType = &IDName{t.ID, t.Name}
			} else {
				p.NewDishType = it.DishType
			}
		} else {
			p.DishType = def
		}
		h.items = append(h.items, p)
	}
	return h, nil
}

// PreviewImport — разбор без сохранения.
func PreviewImport(db *gorm.DB, orgID uint, in ImportInput) (*Preview, *Error) {
	h, e := load(db, orgID, in)
	if e != nil {
		return nil, e
	}
	sum := map[string]int{"new": 0, "duplicate": 0, "error": 0}
	for _, it := range h.items {
		sum[it.Status]++
	}
	return &Preview{Items: h.items, Summary: sum, Max: recipeimport.MaxRecipes}, nil
}

// DefaultDecisions — как в приложении без правок: новые — загружать, дубли и ошибки — пропускать.
func DefaultDecisions(p *Preview) []Decision {
	out := make([]Decision, 0, len(p.Items))
	for _, it := range p.Items {
		a := "skip"
		if it.Status == "new" {
			a = "create"
		}
		out = append(out, Decision{Index: it.Index, Action: a})
	}
	return out
}

// SaveImport — сохранить по решениям одной транзакцией. Ничего не сохранилось — 400 nothing_to_save.
func SaveImport(db *gorm.DB, orgID uint, who Actor, in ImportInput, source string) (*Result, *Error) {
	h, e := load(db, orgID, in)
	if e != nil {
		return nil, e
	}
	if len(in.Decisions) == 0 {
		return nil, fail(http.StatusBadRequest, "no_decisions", "decisions are required")
	}
	dec := map[int]Decision{}
	for _, d := range in.Decisions {
		if d.Index < 1 || d.Index > len(h.items) {
			return nil, fail(http.StatusBadRequest, "bad_decision", "decision index out of range")
		}
		switch d.Action {
		case "create", "replace", "skip":
		default:
			return nil, fail(http.StatusBadRequest, "bad_decision", "unknown action")
		}
		if d.DishTypeID != nil && *d.DishTypeID != 0 {
			if _, ok := h.typeIDs[*d.DishTypeID]; !ok {
				return nil, fail(http.StatusBadRequest, "bad_dish_type", "unknown dish_type_id")
			}
		}
		if len([]rune(strings.TrimSpace(d.NewDishType))) > 60 {
			return nil, fail(http.StatusBadRequest, "bad_dish_type", "dish type name is too long")
		}
		dec[d.Index] = d
	}
	if source == "" {
		source = SourceText
	}

	imp := models.RecipeImport{OrganizationID: orgID, UserID: who.UserID, UserName: who.Name, Source: source}
	h.lang = models.AuthorLang(db, who.UserID)
	var saved []IDName
	k, missing := models.LoadKitchen(db, orgID), 0
	var needsSet NeedsSet
	errNothing := errors.New("nothing to save")
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := recipelog.Tag(tx, recipelog.CauseRecipeEdit, recipelog.ReasonRecipeAdd); err != nil {
			return err
		}
		if err := tx.Create(&imp).Error; err != nil {
			return err
		}
		// Тип блюда: выбранный, новый по названию, из текста, «для всех без типа».
		typeFor := func(it PreviewItem, d Decision) (*uint, error) {
			if d.DishTypeID != nil && *d.DishTypeID != 0 {
				return d.DishTypeID, nil
			}
			name := strings.TrimSpace(d.NewDishType)
			if name == "" && d.DishTypeID == nil && it.DishType == nil {
				name = it.NewDishType
			}
			if name != "" {
				return h.typeByName(tx, orgID, name)
			}
			if d.DishTypeID == nil && it.DishType != nil {
				return &it.DishType.ID, nil
			}
			return nil, nil // явно «без типа» (dish_type_id: 0)
		}

		// Заменяемые рецепты — под замок все сразу, по номеру: до batches.Lock первого «Сейчас готовим: нет»
		// (порядок замков как у «Убрать»), и оценка между чтением и записью не потеряется.
		var replaced []uint
		for _, it := range h.items {
			if d, ok := dec[it.Index]; ok && d.Action == "replace" && it.DuplicateOf != nil && it.Status != "error" {
				replaced = append(replaced, it.DuplicateOf.ID)
			}
		}
		if len(replaced) > 0 {
			var locked []uint
			if err := tx.Model(&models.Recipe{}).Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("organization_id = ? AND id IN ?", orgID, replaced).Order("id").Pluck("id", &locked).Error; err != nil {
				return err
			}
		}
		for _, it := range h.items {
			d, ok := dec[it.Index]
			if !ok || d.Action == "skip" || it.Status == "error" {
				imp.Skipped++
				continue
			}
			typeID, err := typeFor(it, d)
			if err != nil {
				return err
			}
			if it.DuplicateOf != nil {
				if d.Action != "replace" {
					imp.Skipped++ // дубль по умолчанию пропускаем
					continue
				}
				var r models.Recipe
				if err := tx.Where("organization_id = ?", orgID).First(&r, it.DuplicateOf.ID).Error; err != nil {
					return err
				}
				// Заменяем текст; оценка, заметки и ротации остаются; «готовим сейчас» — только если строка есть в тексте.
				prev := r
				r.Description, r.Ingredients, r.Instructions = it.Description, it.Ingredients, it.Instructions
				r.PrepTime, r.CookTime, r.Servings, r.Tags = it.PrepTime, it.CookTime, it.Servings, it.Tags
				if it.Kcal > 0 {
					r.Kcal = it.Kcal // в загрузке калорий нет — прежние не стираем
				}
				if it.ShortName != "" {
					r.ShortName = it.ShortName // так же: нет строки — прежнее короткое название остаётся
				}
				if it.VideoURL != "" {
					r.VideoURL = it.VideoURL
				}
				if it.SourceURL != "" {
					r.SourceURL = it.SourceURL
				}
				if typeID != nil {
					r.DishTypeID = typeID
				}
				setPlan(&r, it.Plan) // поля автоплана — только те, что есть в тексте
				SaidNoFreezer(&r, it.Plan)
				SettleStorage(&r, &prev, h.typeName(r.DishTypeID))
				r.UpdatedByID, r.UpdatedByName = &who.UserID, who.Name
				r.Lang = h.lang // текст заменён загруженным
				if err := tx.Omit("MealTimes").Save(&r).Error; err != nil {
					return err
				}
				// «Сейчас готовим» в тексте: нет — убрать (с заменой в меню), да — вернуть убранный.
				if it.CookingSet && !it.CookingNow && r.IsActive {
					if _, err := Remove(tx, &r, RemovedManual); err != nil {
						return err
					}
				} else if it.CookingSet && it.CookingNow && !r.IsActive {
					if err := Restore(tx, &r); err != nil {
						return err
					}
				}
				imp.Replaced++
				saved = append(saved, IDName{r.ID, r.Name})
				if !k.Cookable(r.Needs) {
					missing++
				}
				needsSet.count(it.Item.Needs)
				continue
			}
			r := newRecipe(orgID, who, h.lang, it.Item, typeID, imp.ID)
			SaidNoFreezer(&r, it.Plan)
			SettleStorage(&r, nil, h.typeName(typeID))
			if err := Create(tx, &r); err != nil {
				return err
			}
			imp.Created++
			saved = append(saved, IDName{r.ID, r.Name})
			if !k.Cookable(r.Needs) {
				missing++
			}
			needsSet.count(it.Item.Needs)
		}
		if imp.Created+imp.Replaced == 0 {
			return errNothing
		}
		return tx.Save(&imp).Error
	})
	if errors.Is(err, errNothing) {
		return nil, fail(http.StatusBadRequest, "nothing_to_save", "nothing to save")
	}
	if err != nil {
		return nil, dbFail(err)
	}
	routines.FillRecipes(db, orgID)
	return &Result{ImportID: imp.ID, Created: imp.Created, Replaced: imp.Replaced, Skipped: imp.Skipped,
		Recipes: saved, UndoUntil: imp.CreatedAt.Add(UndoWindow), Source: source,
		MissingCount: missing, NeedsSet: needsSet}, nil
}

// UndoImport — удалить рецепты, созданные загрузкой (сутки). Заменённые не откатываются.
func UndoImport(db *gorm.DB, orgID, importID uint) (deleted int, replaced int, e *Error) {
	var imp models.RecipeImport
	if err := db.Where("organization_id = ?", orgID).First(&imp, importID).Error; err != nil {
		return 0, 0, fail(http.StatusNotFound, "not_found", "Import not found")
	}
	if imp.UndoneAt != nil {
		return 0, 0, fail(http.StatusGone, "undo_done", "already undone")
	}
	if time.Since(imp.CreatedAt) > UndoWindow {
		return 0, 0, fail(http.StatusGone, "undo_expired", "undo window has passed")
	}
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := recipelog.Tag(tx, recipelog.CauseRecipeEdit, recipelog.ReasonImportUndo); err != nil {
			return err
		}
		// Строки рецептов — под замок все сразу, до batches.Lock в Delete (порядок замков как у «Убрать»).
		var recipes []models.Recipe
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("organization_id = ? AND import_id = ?", imp.OrganizationID, imp.ID).
			Order("id").Find(&recipes).Error; err != nil {
			return err
		}
		for _, r := range recipes {
			if err := Delete(tx, r); err != nil {
				return err
			}
			deleted++
		}
		now := time.Now()
		return tx.Model(&imp).Update("undone_at", &now).Error
	})
	if err != nil {
		return 0, 0, dbFail(err)
	}
	return deleted, imp.Replaced, nil
}

// RecentImports — загрузки дома за последние сутки, которые ещё можно отменить (новые сверху).
func RecentImports(db *gorm.DB, orgID uint) ([]models.RecipeImport, error) {
	var list []models.RecipeImport
	err := db.Where("organization_id = ? AND undone_at IS NULL AND created > 0 AND created_at > ?", orgID, time.Now().Add(-UndoWindow)).
		Order("created_at DESC").Limit(10).Find(&list).Error
	return list, err
}

// Delete удаляет рецепт и всё, что на него ссылается: ротации приёмов пищи, блюда задач (meal_recipes),
// замены на день, старое поле schedule_tasks.recipe_id, блюда «Ритма дома» на день, заметки.
// Рецепт в доме сначала убирается (Remove): с завтрашнего дня в меню похожее блюдо, а не пустое. Сегодня и прошлое
// замены не получают; ссылки на удалённую строку у них снимаются (иначе ключ на несуществующий рецепт).
// Замки — в том же порядке, что у «Убрать» и оценки: строка рецепта, потом batches.Lock (иначе взаимная блокировка).
func Delete(tx *gorm.DB, recipe models.Recipe) error {
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("organization_id = ?", recipe.OrganizationID).
		First(&recipe, recipe.ID).Error; err != nil {
		return err
	}
	if _, err := Remove(tx, &recipe, RemovedManual); err != nil {
		return err
	}
	// На два раза: партии этого блюда отменяются, пока у задач ещё видно, что стояло.
	if err := batches.Lock(tx, recipe.OrganizationID); err != nil {
		return err
	}
	if err := batches.DropRecipe(tx, recipe.ID); err != nil {
		return err
	}
	if err := tx.Model(&recipe).Association("MealTimes").Clear(); err != nil {
		return err
	}
	for _, q := range []string{
		"DELETE FROM meal_recipes WHERE recipe_id = ?",
		"UPDATE schedule_tasks SET recipe_id = NULL WHERE recipe_id = ?",
		"UPDATE task_dishes SET recipe_id = NULL WHERE recipe_id = ?",
	} {
		if err := tx.Exec(q, recipe.ID).Error; err != nil {
			return err
		}
	}
	// Замены блюд на день, где участвовал рецепт («Вернуть» к удалённому рецепту невозможно).
	if err := tx.Exec("DELETE FROM meal_swaps WHERE original_recipe_id = ? OR current_recipe_id = ?", recipe.ID, recipe.ID).Error; err != nil {
		return err
	}
	if err := tx.Where("recipe_id = ?", recipe.ID).Delete(&models.RecipeComment{}).Error; err != nil {
		return err
	}
	if err := tx.Delete(&recipe).Error; err != nil {
		return err
	}
	// План недели: с завтрашнего дня слоты удалённого рецепта — похожее блюдо, как у убранного (recipe-cleanup).
	if _, err := plans.ReplaceGone(tx, recipe.OrganizationID, tomorrow(tx, recipe.OrganizationID)); err != nil {
		return err
	}
	// Партии и покупки — по тому, что осталось в днях (как после Remove).
	if err := batches.SyncTx(tx, recipe.OrganizationID); err != nil {
		return err
	}
	return shopping.SyncTx(tx, recipe.OrganizationID, nil)
}

// MaxKcal — предел ккал на порцию (как в загрузке списком).
const MaxKcal = recipeimport.MaxKcal

// ShortName — проверить короткое название (подпись под фото): лишние пробелы убираем, пусто — убрать,
// длиннее recipeimport.MaxShortName — 400 bad_short_name.
func ShortName(s string) (string, *Error) {
	short, ok := recipeimport.ShortName(s)
	if !ok {
		return "", fail(http.StatusBadRequest, "bad_short_name", fmt.Sprintf("short_name must be up to %d characters", recipeimport.MaxShortName))
	}
	return short, nil
}

// Patch — правка рецепта: меняются только переданные поля (nil — не трогаем).
type Patch struct {
	Name              *string   `json:"name,omitempty"`
	ShortName         *string   `json:"short_name,omitempty"` // подпись под фото в сетке; "" — убрать
	Description       *string   `json:"description,omitempty"`
	Ingredients       *[]string `json:"ingredients,omitempty"` // по продукту на строку: «Творог — 200 г»
	Instructions      *string   `json:"instructions,omitempty"`
	PrepTime          *int      `json:"prep_time,omitempty"`
	CookTime          *int      `json:"cook_time,omitempty"`
	Servings          *int      `json:"servings,omitempty"`
	Kcal              *int      `json:"kcal,omitempty"` // ккал на порцию; 0 — убрать
	Tags              *[]string `json:"tags,omitempty"`
	VideoURL          *string   `json:"video_url,omitempty"`
	SourceURL         *string   `json:"source_url,omitempty"`
	DishTypeID        *uint     `json:"dish_type_id,omitempty"` // 0 — без типа
	IsActive          *bool     `json:"is_active,omitempty"`    // false — убрать (с заменой в меню), true — вернуть
	recipeimport.Plan           // поля автоплана; 0 у чисел — «неизвестно»; needs — см. Plan.Needs
	// Партия и основа (P15) — как пришли в JSON: nil — не трогаем, null — убрать. Проверяет SetKitchen.
	Batch    json.RawMessage `json:"batch,omitempty"`
	MadeFrom json.RawMessage `json:"made_from,omitempty"`
}

// Editable — можно ли менять рецепт извне (MCP). Сейчас все рецепты дома внесены людьми;
// когда появится общая база рецептов (вариант E), её рецепты будут только для чтения.
func Editable(r models.Recipe) bool { return true }

// Update — правка рецепта дома по Patch. Возвращает обновлённый рецепт.
// Рецепт читается под замком строки в транзакции правки: Save всех колонок не затрёт оценку или «Убрать», сделанные
// одновременно, а замки идут в том же порядке, что у «Убрать» (строка, потом batches.Lock).
func Update(db *gorm.DB, orgID, recipeID uint, who Actor, p Patch) (*models.Recipe, *Error) {
	var r models.Recipe
	var failed *Error
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := recipelog.Tag(tx, recipelog.CauseRecipeEdit, recipelog.ReasonRecipeEdit); err != nil {
			return err
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("organization_id = ?", orgID).First(&r, recipeID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				failed = fail(http.StatusNotFound, "not_found", "Recipe not found")
				return failed
			}
			return err
		}
		before := r
		if e := apply(tx, orgID, &r, p); e != nil {
			failed = e
			return e
		}
		MarkFixed(before, &r)
		SetTextLang(tx, before, &r, who.UserID)
		r.UpdatedByID, r.UpdatedByName = &who.UserID, who.Name
		if err := tx.Omit("MealTimes").Save(&r).Error; err != nil {
			return err
		}
		if err := batches.RenameDish(tx, r, before.Name); err != nil {
			return err
		}
		return SetInHome(tx, &r, p.IsActive)
	})
	if failed != nil {
		return nil, failed
	}
	if err != nil {
		return nil, dbFail(err)
	}
	routines.FillRecipes(db, orgID)
	return &r, nil
}

// MaxBulk — сколько рецептов UpdateMany меняет за раз (то же число — в описании update_recipes в mcpserver).
const MaxBulk = 100

// BulkPatch — правка одного рецепта в UpdateMany.
type BulkPatch struct {
	ID    uint
	Patch Patch
}

// UpdateMany — правка нескольких рецептов дома одной транзакцией: всё или ничего.
// Ошибка в одном — в Extra его номер в списке (index, с 1) и id. Порядок ответа — как в списке.
func UpdateMany(db *gorm.DB, orgID uint, who Actor, list []BulkPatch) ([]models.Recipe, *Error) {
	if len(list) == 0 {
		return nil, fail(http.StatusBadRequest, "bad_input", "nothing to change")
	}
	if len(list) > MaxBulk {
		e := fail(http.StatusRequestEntityTooLarge, "too_many", fmt.Sprintf("up to %d recipes per call, split the list", MaxBulk))
		e.Extra = map[string]any{"max": MaxBulk, "found": len(list)}
		return nil, e
	}
	ids := make([]uint, 0, len(list))
	seen := map[uint]bool{}
	for _, x := range list {
		if seen[x.ID] {
			e := fail(http.StatusBadRequest, "bad_input", "the same recipe twice in one call")
			e.Extra = map[string]any{"id": x.ID}
			return nil, e
		}
		seen[x.ID] = true
		ids = append(ids, x.ID)
	}
	out := make([]models.Recipe, 0, len(list))
	var failed *Error
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := recipelog.Tag(tx, recipelog.CauseRecipeEdit, recipelog.ReasonRecipeEdit); err != nil {
			return err
		}
		// Все строки — под замок сразу, по номеру: до batches.Lock первого «убрать» (порядок замков как у «Убрать»).
		var found []models.Recipe
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("organization_id = ? AND id IN ?", orgID, ids).
			Order("id").Find(&found).Error; err != nil {
			return err
		}
		byID := make(map[uint]models.Recipe, len(found))
		for _, r := range found {
			byID[r.ID] = r
		}
		var missing []uint
		for _, id := range ids {
			if _, ok := byID[id]; !ok {
				missing = append(missing, id)
			}
		}
		if len(missing) > 0 {
			failed = fail(http.StatusNotFound, "not_found", "some recipes are not found in this home")
			failed.Extra = map[string]any{"ids": missing}
			return failed
		}
		for i, x := range list {
			r := byID[x.ID]
			before := r
			if e := apply(tx, orgID, &r, x.Patch); e != nil {
				e.Extra = map[string]any{"index": i + 1, "id": x.ID}
				failed = e
				return e
			}
			MarkFixed(before, &r)
			SetTextLang(tx, before, &r, who.UserID)
			r.UpdatedByID, r.UpdatedByName = &who.UserID, who.Name
			if err := tx.Omit("MealTimes").Save(&r).Error; err != nil {
				return err
			}
			if err := batches.RenameDish(tx, r, before.Name); err != nil {
				return err
			}
			if err := SetInHome(tx, &r, x.Patch.IsActive); err != nil {
				return err
			}
			out = append(out, r)
		}
		return nil
	})
	if failed != nil {
		return nil, failed
	}
	if err != nil {
		return nil, dbFail(err)
	}
	routines.FillRecipes(db, orgID)
	return out, nil
}

// apply — проверить правку и перенести в рецепт (без сохранения).
func apply(db *gorm.DB, orgID uint, r *models.Recipe, p Patch) *Error {
	if !Editable(*r) {
		return fail(http.StatusForbidden, "read_only", "this recipe can't be edited")
	}
	prev := *r
	if p.Name != nil {
		n := strings.TrimSpace(*p.Name)
		if n == "" || len([]rune(n)) > recipeimport.MaxName {
			return fail(http.StatusBadRequest, "bad_name", "name must be 1–120 characters")
		}
		r.Name = n
	}
	if p.ShortName != nil {
		short, e := ShortName(*p.ShortName)
		if e != nil {
			return e
		}
		r.ShortName = short
	}
	if p.Description != nil {
		if len([]rune(*p.Description)) > maxDescription {
			return fail(http.StatusBadRequest, "too_long", "description is too long")
		}
		r.Description = strings.TrimSpace(*p.Description)
	}
	if p.Ingredients != nil {
		lines := recipeimport.NormalizeIngredients(*p.Ingredients)
		if len(lines) == 0 {
			return fail(http.StatusBadRequest, "no_ingredients", "ingredients can't be empty")
		}
		if len(lines) > maxIngredients {
			return fail(http.StatusBadRequest, "too_long", "too many ingredients")
		}
		for _, l := range lines {
			if len([]rune(l)) > maxLine {
				return fail(http.StatusBadRequest, "too_long", "an ingredient line is too long")
			}
		}
		r.Ingredients = strings.Join(lines, "\n")
	}
	if p.Instructions != nil {
		if len([]rune(*p.Instructions)) > maxInstructions {
			return fail(http.StatusBadRequest, "too_long", "instructions are too long")
		}
		r.Instructions = strings.TrimSpace(*p.Instructions)
	}
	minutes := func(v *int, field string, dst *int) *Error {
		if v == nil {
			return nil
		}
		if *v < 0 || *v > 24*60 {
			return fail(http.StatusBadRequest, "bad_number", field+" must be 0–1440 minutes")
		}
		*dst = *v
		return nil
	}
	if e := minutes(p.PrepTime, "prep_time", &r.PrepTime); e != nil {
		return e
	}
	if e := minutes(p.CookTime, "cook_time", &r.CookTime); e != nil {
		return e
	}
	if p.Servings != nil {
		if *p.Servings < 1 || *p.Servings > 100 {
			return fail(http.StatusBadRequest, "bad_number", "servings must be 1–100")
		}
		r.Servings = *p.Servings
	}
	if p.Kcal != nil {
		if *p.Kcal < 0 || *p.Kcal > MaxKcal {
			return fail(http.StatusBadRequest, "bad_number", "kcal must be 0–5000")
		}
		r.Kcal = *p.Kcal
	}
	if p.Tags != nil {
		if len(*p.Tags) > maxTags {
			return fail(http.StatusBadRequest, "too_long", "too many tags")
		}
		var tags []string
		for _, t := range *p.Tags {
			if t = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(t), "#")); t != "" {
				if len([]rune(t)) > 60 {
					return fail(http.StatusBadRequest, "too_long", "a tag is too long")
				}
				tags = append(tags, t)
			}
		}
		r.Tags = strings.Join(tags, ", ")
	}
	link := func(v *string, field string, dst *string) *Error {
		if v == nil {
			return nil
		}
		if strings.TrimSpace(*v) == "" {
			*dst = ""
			return nil
		}
		u, ok := recipeimport.CleanURL(*v)
		if !ok {
			return fail(http.StatusBadRequest, "bad_link", field+" must be an http(s) link")
		}
		*dst = u
		return nil
	}
	if e := link(p.VideoURL, "video_url", &r.VideoURL); e != nil {
		return e
	}
	if e := link(p.SourceURL, "source_url", &r.SourceURL); e != nil {
		return e
	}
	if p.DishTypeID != nil {
		if *p.DishTypeID == 0 {
			r.DishTypeID = nil
		} else {
			var n int64
			db.Model(&models.DishType{}).Where("id = ? AND organization_id = ?", *p.DishTypeID, orgID).Count(&n)
			if n == 0 {
				return fail(http.StatusBadRequest, "bad_dish_type", "unknown dish_type_id")
			}
			id := *p.DishTypeID
			r.DishTypeID = &id
		}
	}
	// is_active (в доме / убран) — не здесь: после сохранения, SetInHome (с заменой в меню).
	if e := ApplyPlan(r, p.Plan); e != nil {
		return e
	}
	if e := SetKitchen(db, r, KitchenFields{Batch: p.Batch, MadeFrom: p.MadeFrom}); e != nil {
		return e
	}
	SaidNoFreezer(r, p.Plan)
	SettleStorage(r, &prev, DishTypeName(db.Where("organization_id = ?", orgID), r.DishTypeID))
	return nil
}

// ActorName — имя для «Изменено: …»: имя человека и, если не из приложения, откуда.
func ActorName(name, via string) string {
	name = strings.TrimSpace(name)
	if via == "" {
		return name
	}
	if name == "" {
		return via
	}
	return fmt.Sprintf("%s · %s", name, via)
}

// hintChecks — подсказки модели к «проверьте продукты», если ИИ-чистка включена (ingredientai); иначе ничего не делает.
// Ждём не дольше ingredientai.timeout на всю загрузку; не успели — часть продуктов без подсказки.
func hintChecks(db *gorm.DB, items []*recipeimport.Item) {
	if _, ok := ingredientai.FromEnv(); !ok {
		return
	}
	var names []string
	for _, it := range items {
		for _, w := range it.Warnings {
			if w.Code == recipeimport.WarnCheck {
				names = append(names, w.Names...)
			}
		}
	}
	fixes := ingredientai.Suggest(context.Background(), db, names)
	if len(fixes) == 0 {
		return
	}
	for _, it := range items {
		for i := range it.Warnings {
			w := &it.Warnings[i]
			if w.Code != recipeimport.WarnCheck {
				continue
			}
			for _, n := range w.Names {
				if f, ok := fixes[n]; ok {
					if w.Fixes == nil {
						w.Fixes = map[string]string{}
					}
					w.Fixes[n] = f
				}
			}
		}
	}
}
