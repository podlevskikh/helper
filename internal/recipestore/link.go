package recipestore

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode"

	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipeimport"
	"podlevskikh/awesomeProject/internal/recipelog"
	"podlevskikh/awesomeProject/internal/routines"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// MaxLinkRecipes — рецептов за одно сохранение из «Рецепта по ссылке».
const MaxLinkRecipes = 10

// LinkRecipe — отмеченный рецепт из «Рецепта по ссылке»: человек его видел и мог поправить.
type LinkRecipe struct {
	Name         string          `json:"name"`
	ShortName    string          `json:"short_name"`
	Description  string          `json:"description"`
	Ingredients  string          `json:"ingredients"`
	Instructions string          `json:"instructions"`
	PrepTime     int             `json:"prep_time"`
	CookTime     int             `json:"cook_time"`
	Kcal         int             `json:"kcal"`
	SourceURL    string          `json:"source_url"`
	VideoURL     string          `json:"video_url"`
	DishTypeID   *uint           `json:"dish_type_id"`
	Needs        json.RawMessage `json:"needs"` // kitchen.Needs; нет или null — не проверен
}

// LinkResult — что сохранили; Existing — названия, которые в доме уже есть (их пропустили).
type LinkResult struct {
	ImportID  uint       `json:"import_id"` // 0 — добавлять было нечего
	Created   int        `json:"created"`
	Recipes   []IDName   `json:"recipes"`
	Existing  []string   `json:"existing"`
	UndoUntil *time.Time `json:"undo_until"`
}

// recipe — проверка одного рецепта: теми же пределами, что у загрузки списком.
func (in LinkRecipe) recipe() (models.Recipe, *Error) {
	bad := func(code string) (models.Recipe, *Error) {
		return models.Recipe{}, fail(http.StatusBadRequest, code, "bad recipe: "+code)
	}
	for _, s := range []*string{&in.Name, &in.ShortName, &in.Description, &in.Ingredients, &in.Instructions} {
		*s = printable(*s)
	}
	name := strings.Join(strings.Fields(in.Name), " ")
	lines := strings.Split(strings.TrimSpace(in.Ingredients), "\n")
	switch {
	case name == "" || len([]rune(name)) > recipeimport.MaxName:
		return bad("bad_name")
	case strings.TrimSpace(in.Ingredients) == "" || len(lines) > maxIngredients:
		return bad("bad_ingredients")
	case len([]rune(in.Description)) > maxDescription || len([]rune(in.Instructions)) > maxInstructions:
		return bad("too_long")
	case in.Kcal < 0 || in.Kcal > MaxKcal:
		return bad("bad_kcal")
	case in.PrepTime < 0 || in.PrepTime > recipeimport.MaxActiveMin || in.CookTime < 0 || in.CookTime > recipeimport.MaxActiveMin:
		return bad("bad_time")
	}
	for i := range lines {
		if lines[i] = strings.TrimSpace(lines[i]); len([]rune(lines[i])) > maxLine {
			return bad("too_long")
		}
	}
	short, e := ShortName(in.ShortName)
	if e != nil {
		return models.Recipe{}, e
	}
	r := models.Recipe{Name: name, ShortName: short, Description: strings.TrimSpace(in.Description), Ingredients: strings.Join(lines, "\n"),
		Instructions: strings.TrimSpace(in.Instructions), PrepTime: in.PrepTime, CookTime: in.CookTime, Kcal: in.Kcal, Servings: 1,
		FamilyMember: "all", IsActive: true}
	for _, l := range []struct {
		from string
		to   *string
	}{{in.SourceURL, &r.SourceURL}, {in.VideoURL, &r.VideoURL}} {
		if strings.TrimSpace(l.from) == "" {
			continue
		}
		u, ok := recipeimport.CleanURL(l.from)
		if !ok {
			return bad("bad_source_url")
		}
		*l.to = u
	}
	if len(in.Needs) > 0 && string(in.Needs) != "null" {
		n, err := kitchen.ParseNeeds(in.Needs)
		if err != nil {
			return bad("bad_needs")
		}
		r.Needs = n
	}
	return r, nil
}

// printable — без управляющих знаков (NUL Postgres не примет) и без знаков, которые переставляют текст на экране.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' || unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
		return r
	}, s)
}

// SaveLink — сохранить отмеченные рецепты одной загрузкой: видна в «Рецептах», отменяется сутки.
// Рецепт с названием, которое в доме уже есть, пропускаем: второе нажатие подряд ничего не задвоит.
func SaveLink(db *gorm.DB, orgID uint, who Actor, list []LinkRecipe) (*LinkResult, *Error) {
	if len(list) == 0 || len(list) > MaxLinkRecipes {
		return nil, fail(http.StatusBadRequest, "bad_count", "1–10 recipes")
	}
	recipes := make([]models.Recipe, 0, len(list))
	for _, in := range list {
		r, e := in.recipe()
		if e != nil {
			return nil, e
		}
		if in.DishTypeID != nil && *in.DishTypeID != 0 {
			r.DishTypeID = in.DishTypeID
		}
		recipes = append(recipes, r)
	}
	res := &LinkResult{Recipes: []IDName{}, Existing: []string{}}
	var failed *Error
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := recipelog.Tag(tx, recipelog.CauseRecipeEdit, recipelog.ReasonRecipeAdd); err != nil {
			return err
		}
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").First(&models.Organization{}, orgID).Error; err != nil {
			return err
		}
		h, byName, e := loadHome(tx, orgID)
		if e != nil {
			failed = e
			return e
		}
		imp := models.RecipeImport{OrganizationID: orgID, UserID: who.UserID, UserName: who.Name, Source: SourceLink}
		lang := models.AuthorLang(tx, who.UserID)
		for _, r := range recipes {
			if r.DishTypeID != nil {
				if _, ok := h.typeIDs[*r.DishTypeID]; !ok {
					failed = fail(http.StatusBadRequest, "bad_dish_type", "unknown dish_type_id")
					return failed
				}
			}
			k := recipeimport.NormalizeName(r.Name)
			if _, ok := byName[k]; ok || k == "" {
				res.Existing = append(res.Existing, r.Name)
				continue
			}
			if imp.ID == 0 {
				if err := tx.Create(&imp).Error; err != nil {
					return err
				}
			}
			r.OrganizationID, r.Lang, r.ImportID, r.UpdatedByID, r.UpdatedByName = orgID, lang, &imp.ID, &who.UserID, who.Name
			SettleStorage(&r, nil, h.typeName(r.DishTypeID))
			if err := Create(tx, &r); err != nil {
				return err
			}
			byName[k] = r
			res.Recipes = append(res.Recipes, IDName{r.ID, r.Name})
		}
		if imp.ID == 0 {
			return nil
		}
		imp.Created, imp.Skipped = len(res.Recipes), len(res.Existing)
		until := imp.CreatedAt.Add(UndoWindow)
		res.ImportID, res.Created, res.UndoUntil = imp.ID, imp.Created, &until
		return tx.Save(&imp).Error
	})
	if failed != nil {
		return nil, failed
	}
	if err != nil {
		return nil, dbFail(err)
	}
	routines.FillRecipes(db, orgID)
	return res, nil
}
