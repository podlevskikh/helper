package recipestore

import (
	"net/http"
	"time"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipeimport"
	"podlevskikh/awesomeProject/internal/recipelog"
	"podlevskikh/awesomeProject/internal/routines"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// CSVRow — строка таблицы, которую не загрузили.
type CSVRow struct {
	Row  int    `json:"row"`
	Name string `json:"name"`
}

// CSVResult — что получилось: добавили, не подошло под формат, уже есть в доме.
type CSVResult struct {
	ImportID uint     `json:"import_id"` // 0 — добавлять было нечего
	Created  int      `json:"created"`
	Recipes  []IDName `json:"recipes"`
	BadRows  []CSVRow `json:"bad_rows"`
	Existing []CSVRow `json:"existing_rows"`
	// Сохранённые рецепты с продуктами, которые сервер не узнал («chiken»): проверить и поправить.
	Check []CSVCheck `json:"check_rows"`
	// Сохранённые рецепты, где названия продуктов расходятся с домом. Отдельно от check_rows: старый экран их не знает.
	Names []CSVNames `json:"name_rows"`
	// MissingCount — как у Result; UnreadNeeds — рецепты, где «Нужно» не поняли (сохранены, метки не записаны).
	MissingCount int         `json:"missing_count"`
	UnreadNeeds  []CSVUnread `json:"needs_rows"`
	UndoUntil    *time.Time  `json:"undo_until"`
	NeedsSet     NeedsSet    `json:"-"` // как у Result
}

// CSVUnread — сохранённый рецепт и слово в «Нужно», которое не поняли.
type CSVUnread struct {
	Row   int    `json:"row"`
	ID    uint   `json:"id"`
	Name  string `json:"name"`
	Value string `json:"value"`
}

// CSVCheck — сохранённый рецепт и продукты в нём, которые стоит проверить.
type CSVCheck struct {
	Row      int      `json:"row"`
	ID       uint     `json:"id"`
	Name     string   `json:"name"`
	Products []string `json:"products"`
	// Fixes — подсказки модели: продукт → как, скорее всего, правильно (если ИИ-чистка включена).
	Fixes map[string]string `json:"fixes,omitempty"`
}

// CSVNames — сохранённый рецепт, где названия продуктов расходятся с домом: похожий продукт в доме уже есть под
// другим названием (similar_product) или название не латиницей в английском доме (not_english).
type CSVNames struct {
	Row        int          `json:"row"`
	ID         uint         `json:"id"`
	Name       string       `json:"name"`
	Similar    []CSVSimilar `json:"similar"`
	NotEnglish []string     `json:"not_english"`
}

// CSVSimilar — «Salmon»: в доме есть «Salmon fillet» (12 рецептов).
type CSVSimilar struct {
	Name    string `json:"name"`
	Product string `json:"product"`
	Recipes int    `json:"recipes"`
}

// ImportCSV — загрузить таблицу: подошедшие строки сохраняем сразу, остальные пропускаем (решение владелицы 30.11.2026).
// Рецепт с таким же названием пропускаем, нового типа блюда нет в доме — создаём. Отмена — сутки.
func ImportCSV(db *gorm.DB, orgID uint, who Actor, data []byte) (*CSVResult, *Error) {
	if len(data) > recipeimport.MaxBytes {
		return nil, fail(http.StatusRequestEntityTooLarge, "too_large", "file is too large")
	}
	rows, err := recipeimport.ParseCSV(data)
	if err != nil {
		return nil, fail(http.StatusBadRequest, "bad_file", "not a recipe table")
	}
	if len(rows) > recipeimport.MaxRecipes {
		return nil, fail(http.StatusRequestEntityTooLarge, "too_many", "too many recipes")
	}
	ptrs := make([]*recipeimport.Item, 0, len(rows))
	for i := range rows {
		if rows[i].OK {
			ptrs = append(ptrs, &rows[i].Item)
		}
	}
	hintChecks(db, ptrs) // до транзакции: модель может думать секунды
	res := &CSVResult{Recipes: []IDName{}, BadRows: []CSVRow{}, Existing: []CSVRow{}, Check: []CSVCheck{}, Names: []CSVNames{},
		UnreadNeeds: []CSVUnread{}}
	kit := models.LoadKitchen(db, orgID)
	var failed *Error
	txErr := db.Transaction(func(tx *gorm.DB) error {
		if err := recipelog.Tag(tx, recipelog.CauseRecipeEdit, recipelog.ReasonRecipeAdd); err != nil {
			return err
		}
		// Два нажатия подряд не задвоят рецепты: вторая загрузка ждёт первую и видит её рецепты.
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").First(&models.Organization{}, orgID).Error; err != nil {
			return err
		}
		h, byName, e := loadHome(tx, orgID)
		if e != nil {
			failed = e
			return e
		}
		imp := models.RecipeImport{OrganizationID: orgID, UserID: who.UserID, UserName: who.Name, Source: SourceCSV}
		h.lang = models.AuthorLang(tx, who.UserID)
		for _, row := range rows {
			it := row.Item
			k := recipeimport.NormalizeName(it.Name)
			if !row.OK || k == "" {
				res.BadRows = append(res.BadRows, CSVRow{row.Row, it.Name})
				continue
			}
			if _, ok := byName[k]; ok {
				res.Existing = append(res.Existing, CSVRow{row.Row, it.Name})
				continue
			}
			if imp.ID == 0 {
				if err := tx.Create(&imp).Error; err != nil {
					return err
				}
			}
			typeID, err := h.typeByName(tx, orgID, it.DishType)
			if err != nil {
				return err
			}
			r := newRecipe(orgID, who, h.lang, it, typeID, imp.ID)
			if err := Create(tx, &r); err != nil {
				return err
			}
			byName[k] = r
			res.Recipes = append(res.Recipes, IDName{r.ID, r.Name})
			if !kit.Cookable(r.Needs) {
				res.MissingCount++
			}
			res.NeedsSet.count(it.Needs)
			for _, w := range it.Warnings {
				if w.Code == recipeimport.WarnPlanValue && w.Field == "needs" {
					res.UnreadNeeds = append(res.UnreadNeeds, CSVUnread{row.Row, r.ID, r.Name, w.Value})
				}
			}
			h.products.Check(&it)
			check, names := csvChecks(row.Row, r, it.Warnings)
			if len(check.Products) > 0 {
				res.Check = append(res.Check, check)
			}
			if len(names.Similar)+len(names.NotEnglish) > 0 {
				res.Names = append(res.Names, names)
			}
		}
		if imp.ID == 0 {
			return nil
		}
		imp.Created, imp.Skipped = len(res.Recipes), len(res.BadRows)+len(res.Existing)
		until := imp.CreatedAt.Add(UndoWindow)
		res.ImportID, res.Created, res.UndoUntil = imp.ID, imp.Created, &until
		return tx.Save(&imp).Error
	})
	if failed != nil {
		return nil, failed
	}
	if txErr != nil {
		return nil, dbFail(txErr)
	}
	routines.FillRecipes(db, orgID)
	return res, nil
}

// csvChecks — что проверить в сохранённом рецепте: неузнанные продукты; названия, расходящиеся с домом.
func csvChecks(row int, r models.Recipe, warnings []recipeimport.Issue) (CSVCheck, CSVNames) {
	c := CSVCheck{Row: row, ID: r.ID, Name: r.Name}
	n := CSVNames{Row: row, ID: r.ID, Name: r.Name, Similar: []CSVSimilar{}, NotEnglish: []string{}}
	for _, w := range warnings {
		switch w.Code {
		case recipeimport.WarnCheck:
			c.Products, c.Fixes = w.Names, w.Fixes
		case recipeimport.WarnSimilar:
			n.Similar = append(n.Similar, CSVSimilar{w.Value, w.Product, w.Recipes})
		case recipeimport.WarnNotEnglish:
			n.NotEnglish = append(n.NotEnglish, w.Names...)
		}
	}
	return c, n
}
