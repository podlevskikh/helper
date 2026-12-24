package handlers

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"podlevskikh/awesomeProject/internal/batches"
	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
	"podlevskikh/awesomeProject/internal/photostore"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/recipeimport"
	"podlevskikh/awesomeProject/internal/recipelog"
	"podlevskikh/awesomeProject/internal/recipestore"
	"podlevskikh/awesomeProject/internal/routines"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type AdminHandler struct {
	db *gorm.DB
	// FillDays дособирает ближайшие дни дома (новая зона уборки сразу попадает в расписание).
	FillDays func(orgID uint)
	// RefreshCleaning пересобирает уборку ближайших дней (зону изменили или удалили).
	RefreshCleaning func(orgID uint)
	// RefreshMeals обновляет еду ближайших дней (приём пищи добавили, изменили или удалили).
	RefreshMeals func(orgID uint)
	// Photos — бакет фото рецептов; nil — фото выключены (рецепты с "photos": [], загрузка — 503 photos_off).
	Photos photostore.Store
}

func NewAdminHandler(db *gorm.DB) *AdminHandler {
	return &AdminHandler{db: db}
}

// orgDB возвращает DB-сессию, скоупленную по organization_id из контекста.
func (h *AdminHandler) orgDB(c *gin.Context) *gorm.DB {
	m := middleware.MustMembership(c)
	return h.db.Where("organization_id = ?", m.OrganizationID)
}

// orgID извлекает OrganizationID из контекста.
func (h *AdminHandler) orgID(c *gin.Context) uint {
	return middleware.MustMembership(c).OrganizationID
}

// Recipe handlers

func (h *AdminHandler) GetRecipes(c *gin.Context) {
	var recipes []models.Recipe
	q := h.orgDB(c)
	// Убранные видит только тот, кто ведёт дом (раздел «Убранные», recipe-cleanup): помощнику их нет в списке.
	if !middleware.Can(middleware.MustMembership(c), middleware.CapManageRecipes) {
		q = q.Where("is_active = ?", true)
	}
	if err := q.Preload("MealTimes").Order("created_at DESC").Find(&recipes).Error; err != nil {
		serverError(c, err)
		return
	}
	// Фото всех рецептов дома — одним запросом, не по запросу на рецепт.
	photos := recipePhotos(c, h.db, h.Photos, h.orgID(c), nil)
	// Кухня — тоже один раз на список; связи с основами — по самому списку.
	k, links := models.LoadKitchen(h.db, h.orgID(c)), recipestore.LinksIn(recipes)
	out := make([]recipeWithPhotos, 0, len(recipes))
	for _, r := range recipes {
		out = append(out, withPhotos(r, photos, k, links[r.ID]))
	}
	c.JSON(http.StatusOK, out)
}

func (h *AdminHandler) GetRecipe(c *gin.Context) {
	id := middleware.ID(c, "id")
	var recipe models.Recipe
	if err := h.orgDB(c).Preload("MealTimes").First(&recipe, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Recipe not found"})
		return
	}
	c.JSON(http.StatusOK, oneRecipeWithPhotos(c, h.db, h.Photos, recipe))
}

// Пределы текста рецепта и комментария (знаков). У настоящих рецептов — до пары тысяч: это защита базы от раздувания.
const (
	maxRecipeText  = 20000 // состав, приготовление
	maxRecipeShort = 2000  // название, описание, теги, ссылки
)

func recipeTooLong(r models.Recipe) bool {
	if len([]rune(r.Ingredients)) > maxRecipeText || len([]rune(r.Instructions)) > maxRecipeText {
		return true
	}
	for _, s := range []string{r.Name, r.Description, r.Category, r.FamilyMember, r.Tags, r.ImageURL, r.VideoURL, r.SourceURL} {
		if len([]rune(s)) > maxRecipeShort {
			return true
		}
	}
	return false
}

func (h *AdminHandler) CreateRecipe(c *gin.Context) {
	var input struct {
		models.Recipe
		MealTimeIDs []uint `json:"meal_time_ids"`
		// «Сейчас готовим: нет» в форме старого приложения: false — рецепт сразу убран руками; нет поля — в доме.
		IsActive *bool `json:"is_active"`
		// Что нужно, партия и основа — сырыми: проверяет SetKitchen. Поля заслоняют одноимённые из models.Recipe.
		Needs    json.RawMessage `json:"needs"`
		Batch    json.RawMessage `json:"batch"`
		MadeFrom json.RawMessage `json:"made_from"`
		From     string          `json:"from"` // откуда метки: form | hint, только для статистики
		Link     bool            `json:"link"` // заполнен «По ссылке», только для статистики
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if recipeTooLong(input.Recipe) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "recipe text is too long", "code": "too_long"})
		return
	}
	recipe := input.Recipe
	// Номер и связи из тела не берём: gorm записал бы вложенное как есть, в обход своего дома. Связи — meal_time_ids.
	recipe.ID, recipe.MealTimes = 0, nil
	recipe.OrganizationID = h.orgID(c)
	recipe.ImportID = nil
	// Метки, партию и основу берём только через проверку (kitchen.Parse…), а не как пришли в теле.
	recipe.Needs, recipe.Batch, recipe.MadeFrom = nil, nil, nil
	// «Изменил …» ставит сервер при правке, не тело запроса; язык текста — тоже (язык интерфейса автора).
	recipe.UpdatedByID, recipe.UpdatedByName = nil, ""
	recipe.Lang = models.AuthorLang(h.db, currentUserID(c))
	// Новый рецепт — в доме, а is_active: false — убран руками сейчас (как в загрузке списком); когда убран, оценён и
	// поправлен, решает сервер, а не тело (recipe-cleanup).
	recipe.IsActive = input.IsActive == nil || *input.IsActive
	recipe.RemovedAt, recipe.RemovedReason, recipe.RatedAt, recipe.FixDoneAt = nil, "", nil, nil
	src, ok := cleanSource(recipe.SourceURL)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "source_url must be an http(s) link", "code": "bad_source_url"})
		return
	}
	recipe.SourceURL = src
	video, ok := cleanSource(recipe.VideoURL)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "video_url must be an http(s) link", "code": "bad_video_url"})
		return
	}
	recipe.VideoURL = video
	if recipe.Kcal < 0 || recipe.Kcal > recipestore.MaxKcal {
		c.JSON(http.StatusBadRequest, gin.H{"error": "kcal must be 0–5000", "code": "bad_kcal"})
		return
	}
	short, e := recipestore.ShortName(recipe.ShortName)
	if e != nil {
		c.JSON(e.Status, gin.H{"error": e.Msg, "code": e.Code})
		return
	}
	recipe.ShortName = short
	if !validRating(c, recipe.Rating) {
		return
	}
	if !h.validDishType(c, recipe.DishTypeID) {
		return
	}
	if recipe.DishTypeID != nil && *recipe.DishTypeID == 0 {
		recipe.DishTypeID = nil
	}
	// Поля автоплана: проверить; «для кого» от старого приложения (family_member) — в audience.
	plan := recipeimport.Plan{ActiveMin: recipe.ActiveMin, MakeAhead: &recipe.MakeAhead, FridgeDays: recipe.FridgeDays,
		FreezerMonths: recipe.FreezerMonths, VacuumMonths: recipe.FreezerMonthsVacuum, KidOK: &recipe.KidOK,
		KeepsDays: recipe.KeepsDays, PiecesPerServing: recipe.PiecesPerServing}
	// Источник keeps_days ставит сервер: присланный — ручной, нет — по классу блюда.
	recipe.KeepsSource = ""
	if recipe.FreezerOK { // «нет» по умолчанию не спорит со сроком: срок без «можно» включает морозилку, как в правке
		plan.FreezerOK = &recipe.FreezerOK
	}
	if recipe.Audience != "" {
		plan.Audience = &recipe.Audience
	}
	legacy := recipe.FamilyMember
	recipe.FamilyMember = ""
	if e := recipestore.ApplyPlan(&recipe, plan); e != nil {
		c.JSON(e.Status, gin.H{"error": e.Msg, "code": e.Code})
		return
	}
	if plan.Audience == nil {
		recipestore.LegacyAudience(&recipe, legacy)
	}
	if recipe.FamilyMember == "" {
		recipestore.SyncFamilyMember(&recipe)
	}
	if e := recipestore.SetKitchen(h.db, &recipe, recipestore.KitchenFields{Needs: input.Needs, Batch: input.Batch, MadeFrom: input.MadeFrom}); e != nil {
		storeError(c, e)
		return
	}
	// Сроки хранения: пустые — по справочнику («примерно»); источник присылать нельзя.
	recipe.StorageSource = ""
	recipestore.SettleStorage(&recipe, nil, recipestore.DishTypeName(h.orgDB(c), recipe.DishTypeID))

	// Create the recipe first
	rating := recipe.Rating
	recipe.Rating = 0
	if err := h.tagged(c, recipelog.CauseRecipeEdit, recipelog.ReasonRecipeAdd, func(tx *gorm.DB) error {
		if err := recipestore.Create(tx, &recipe); err != nil {
			return err
		}
		if rating == 0 {
			return nil
		}
		// Оценка в форме нового рецепта — по тому же правилу (1–2 — сразу убран; в меню его ещё нет).
		_, err := recipestore.Rate(tx, &recipe, rating)
		return err
	}); err != nil {
		serverError(c, err)
		return
	}

	// Associate meal times if provided
	if len(input.MealTimeIDs) > 0 {
		var mealTimes []models.MealTime
		if err := h.orgDB(c).Find(&mealTimes, input.MealTimeIDs).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to find meal times"})
			return
		}

		if err := h.db.Model(&recipe).Association("MealTimes").Replace(mealTimes); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to associate meal times"})
			return
		}
	}

	needsSet(c, h.db, recipe.OrganizationID, needsSource(input.From), countNeeds(recipe.Needs))
	if input.Link {
		recipesImported(c, h.db, recipe.OrganizationID, 1, "link")
	}

	// Новый рецепт сразу встаёт в уже заведённые дни, где у блюда этого типа рецепта нет.
	routines.FillRecipes(h.rdb(c, recipelog.CauseRecipeEdit), recipe.OrganizationID)

	// Reload recipe with associations
	h.db.Preload("MealTimes").First(&recipe, recipe.ID)

	c.JSON(http.StatusCreated, oneRecipeWithPhotos(c, h.db, h.Photos, recipe))
}

func (h *AdminHandler) UpdateRecipe(c *gin.Context) {
	id := middleware.ID(c, "id")
	var recipe models.Recipe

	if err := h.orgDB(c).First(&recipe, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Recipe not found"})
		return
	}
	// Снимок до любых правок (и ккал, короткого названия, источника): по нему MarkFixed видит правку текста.
	before := recipe

	var input struct {
		models.Recipe
		MealTimeIDs []uint `json:"meal_time_ids"`
		// Указатель: старые клиенты поле не шлют — источник не затираем.
		SourceURL *string `json:"source_url"`
		// Ккал на порцию — так же: нет поля — не трогаем, 0 — убрать.
		Kcal *int `json:"kcal"`
		// Короткое название (подпись под фото) — так же: нет поля — не трогаем, "" — убрать.
		ShortName *string `json:"short_name"`
		// Поля автоплана — так же (старое приложение их не знает): нет поля — не трогаем, 0 у чисел — «неизвестно».
		ActiveMin     *int    `json:"active_min"`
		MakeAhead     *bool   `json:"make_ahead"`
		FridgeDays    *int    `json:"fridge_days"`
		FreezerOK     *bool   `json:"freezer_ok"`
		FreezerMonths *int    `json:"freezer_months"`
		VacuumMonths  *int    `json:"freezer_months_vacuum"`
		KidOK         *bool   `json:"kid_ok"`
		Audience      *string `json:"audience"`
		// Сколько дней держит вкус (NEW-01) и штук на порцию: нет поля — не трогаем; новое значение keeps_days — ручное.
		KeepsDays        *int `json:"keeps_days"`
		PiecesPerServing *int `json:"pieces_per_serving"`
		// В доме / убран и оценка — тоже указатели: нет поля — не трогаем. is_active: false убирает рецепт (с заменой
		// в меню), true возвращает убранный — так делает старое приложение; новое убирает и возвращает своими маршрутами.
		IsActive *bool    `json:"is_active"`
		Rating   *float64 `json:"rating"`
		// Что нужно, партия и основа: нет поля — не трогаем (старое приложение), null — убрать.
		// Поля заслоняют одноимённые из models.Recipe: там «нет поля» и null не различить.
		Needs    json.RawMessage `json:"needs"`
		Batch    json.RawMessage `json:"batch"`
		MadeFrom json.RawMessage `json:"made_from"`
		From     string          `json:"from"` // откуда метки: form | hint, только для статистики
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if recipeTooLong(input.Recipe) || input.SourceURL != nil && len([]rune(*input.SourceURL)) > maxRecipeShort {
		c.JSON(http.StatusBadRequest, gin.H{"error": "recipe text is too long", "code": "too_long"})
		return
	}
	if input.SourceURL != nil {
		src, ok := cleanSource(*input.SourceURL)
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "source_url must be an http(s) link", "code": "bad_source_url"})
			return
		}
		recipe.SourceURL = src
	}
	if input.Kcal != nil {
		if *input.Kcal < 0 || *input.Kcal > recipestore.MaxKcal {
			c.JSON(http.StatusBadRequest, gin.H{"error": "kcal must be 0–5000", "code": "bad_kcal"})
			return
		}
		recipe.Kcal = *input.Kcal
	}
	if input.ShortName != nil {
		short, e := recipestore.ShortName(*input.ShortName)
		if e != nil {
			c.JSON(e.Status, gin.H{"error": e.Msg, "code": e.Code})
			return
		}
		recipe.ShortName = short
	}
	// Видео открывают все участники: только http(s). Старое значение, которое не меняли, правке не мешает.
	if input.VideoURL != recipe.VideoURL {
		video, ok := cleanSource(input.VideoURL)
		if !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "video_url must be an http(s) link", "code": "bad_video_url"})
			return
		}
		input.VideoURL = video
	}

	// Текст рецепта правит любой участник (CapEditRecipes): кто готовит, тот и уточняет состав и способ.
	recipe.Name = input.Name
	recipe.Description = input.Description
	recipe.Ingredients = input.Ingredients
	recipe.Instructions = input.Instructions
	recipe.Tags = input.Tags
	recipe.VideoURL = input.VideoURL
	recipe.PrepTime = input.PrepTime
	recipe.CookTime = input.CookTime
	recipe.Servings = input.Servings

	// Для кого блюдо, фото, «готовим сейчас» и приёмы пищи влияют на меню — только с CapManageRecipes.
	m := middleware.MustMembership(c)
	canManage := middleware.Can(m, middleware.CapManageRecipes)
	fixed := false
	// Оценка — «как нам понравилось»: одна на рецепт, ставит тот, кто ведёт дом (docs/work/recipe-rating). Помощник шлёт
	// старую оценку из формы — её молча оставляем как была.
	if !canManage {
		// «Активно, мин» — сколько стоять у плиты: лучше всех знает тот, кто готовит (план еды, решение 5).
		// Остальные поля «Впрок и малыш» решают меню — их помощник не меняет.
		if e := recipestore.ApplyPlan(&recipe, recipeimport.Plan{ActiveMin: input.ActiveMin}); e != nil {
			c.JSON(e.Status, gin.H{"error": e.Msg, "code": e.Code})
			return
		}
	}
	if canManage {
		if input.Rating != nil && !validRating(c, *input.Rating) {
			return
		}
		// Поправили текст — рецепт уходит из «Поправить» (recipe-cleanup).
		fixed = recipestore.MarkFixed(before, &recipe)
		// Поля автоплана решают, что попадёт в меню, — тоже только с CapManageRecipes.
		plan := recipeimport.Plan{ActiveMin: input.ActiveMin, MakeAhead: input.MakeAhead, FridgeDays: input.FridgeDays,
			FreezerOK: input.FreezerOK, FreezerMonths: input.FreezerMonths, VacuumMonths: input.VacuumMonths, KidOK: input.KidOK,
			Audience: input.Audience, KeepsDays: input.KeepsDays, PiecesPerServing: input.PiecesPerServing}
		if e := recipestore.ApplyPlan(&recipe, plan); e != nil {
			c.JSON(e.Status, gin.H{"error": e.Msg, "code": e.Code})
			return
		}
		if plan.Audience == nil {
			recipestore.LegacyAudience(&recipe, input.FamilyMember)
		}
		recipe.ImageURL = input.ImageURL
		// Тип блюда — только если прислали (старые клиенты поле не шлют — тип не затираем).
		if input.DishTypeID != nil {
			if !h.validDishType(c, input.DishTypeID) {
				return
			}
			recipe.DishTypeID = input.DishTypeID
			if *input.DishTypeID == 0 {
				recipe.DishTypeID = nil
			}
		}
	}

	recipestore.SetTextLang(h.db, before, &recipe, m.UserID)
	// Поправили сроки — они ручные; иначе пустые дополняем по справочнику (тип блюда мог смениться).
	storageEdited := recipestore.StorageEdited(&before, &recipe)
	recipestore.SettleStorage(&recipe, &before, recipestore.DishTypeName(h.orgDB(c), recipe.DishTypeID))

	var editor models.User
	if err := h.db.Select("id", "name").First(&editor, m.UserID).Error; err == nil {
		recipe.UpdatedByID = &editor.ID
		recipe.UpdatedByName = editor.Name
	}

	needsChanged := false
	err := h.tagged(c, recipelog.CauseRecipeEdit, recipelog.ReasonRecipeEdit, func(tx *gorm.DB) error {
		// Строка — под замок (как у «Убрать» и оценки), состояние — свежее: форма прочитана до транзакции, и Save всех
		// колонок не должен затереть оценку или «Убрать», сделанные между чтением и записью.
		cur, err := h.lockedRecipe(c, tx, recipe.ID)
		if err != nil {
			return err
		}
		recipestore.KeepState(&recipe, *cur, fixed)
		// Что нужно, партия и основа решают, что попадёт в меню: от остальных молча не берём, как другие поля меню.
		if canManage {
			if e := recipestore.SetKitchen(tx, &recipe, recipestore.KitchenFields{Needs: input.Needs, Batch: input.Batch, MadeFrom: input.MadeFrom}); e != nil {
				return e
			}
			needsChanged = !reflect.DeepEqual(cur.Needs, recipe.Needs)
		}
		if err := tx.Save(&recipe).Error; err != nil {
			return err
		}
		if err := batches.RenameDish(tx, recipe, cur.Name); err != nil {
			return err
		}
		if !canManage {
			return nil
		}
		wasRemoved := !recipe.IsActive
		if err := recipestore.SetInHome(tx, &recipe, input.IsActive); err != nil {
			return err
		}
		if wasRemoved && recipe.IsActive {
			return nil // вернули: оценка снята (как «Вернуть»), прежняя оценка из формы не возвращается
		}
		if input.Rating != nil && *input.Rating != recipe.Rating {
			_, err := recipestore.Rate(tx, &recipe, *input.Rating)
			return err
		}
		return nil
	})
	if errors.Is(err, errNoRecipe) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Recipe not found"})
		return
	}
	if bad := (*recipestore.Error)(nil); errors.As(err, &bad) {
		storeError(c, bad)
		return
	}
	if err != nil {
		serverError(c, err)
		return
	}

	if needsChanged {
		needsSet(c, h.db, recipe.OrganizationID, needsSource(input.From), countNeeds(recipe.Needs))
	}
	if storageEdited {
		was := before.StorageSource
		if was == "" {
			was = "unknown"
		}
		trackEvent(h.db, eventWho{c: c, home: recipe.OrganizationID, role: memberRole(c), day: true}, "recipe_storage_edited",
			map[string]any{"was": was})
	}

	// Update meal time associations
	if canManage && input.MealTimeIDs != nil {
		var mealTimes []models.MealTime
		if len(input.MealTimeIDs) > 0 {
			if err := h.orgDB(c).Find(&mealTimes, input.MealTimeIDs).Error; err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to find meal times"})
				return
			}
		}

		if err := h.db.Model(&recipe).Association("MealTimes").Replace(mealTimes); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update meal times"})
			return
		}
	}

	// Тип блюда или «готовим сейчас» поменялись — рецепт встаёт в дни, где блюда этого типа без рецепта.
	routines.FillRecipes(h.rdb(c, recipelog.CauseRecipeEdit), recipe.OrganizationID)

	// Reload recipe with associations
	h.db.Preload("MealTimes").First(&recipe, recipe.ID)

	c.JSON(http.StatusOK, oneRecipeWithPhotos(c, h.db, h.Photos, recipe))
}

// validRating — оценка рецепта: целые 0–5 звёзд, 0 — без оценки. Иначе — 400 bad_rating.
func validRating(c *gin.Context, r float64) bool {
	if r < 0 || r > 5 || r != float64(int(r)) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "rating must be a whole number 0–5", "code": "bad_rating"})
		return false
	}
	return true
}

// SetRecipeRating — поставить оценку одним касанием: вечерняя карточка дня или карточка рецепта (docs/work/recipe-rating,
// recipe-cleanup). Ставит rated_at и применяет правило: 1–2 убирает рецепт (с заменой в меню с завтра), 3–5 или 0 у
// убранного оценкой возвращает его. Текст и updated_at не трогает. Права — CapManageRecipes. Ответ — rateView.
func (h *AdminHandler) SetRecipeRating(c *gin.Context) {
	id := middleware.ID(c, "id")
	// Сначала — есть ли рецепт в этом доме: чужой номер — 404 при любом теле (как у остальных маршрутов с :id).
	var n int64
	if err := h.orgDB(c).Model(&models.Recipe{}).Where("id = ?", id).Count(&n).Error; err != nil {
		serverError(c, err)
		return
	}
	if n == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Recipe not found"})
		return
	}
	var input struct {
		Rating *float64 `json:"rating"`
	}
	if err := c.ShouldBindJSON(&input); err != nil || input.Rating == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "rating is required", "code": "bad_rating"})
		return
	}
	if !validRating(c, *input.Rating) {
		return
	}
	var res recipestore.RateResult
	r, ok := h.recipeChange(c, recipelog.ReasonRecipeEdit, func(tx *gorm.DB, r *models.Recipe) error {
		var err error
		res, err = recipestore.Rate(tx, r, *input.Rating)
		return err
	})
	if !ok {
		return
	}
	if res.Restored {
		routines.FillRecipes(h.rdb(c, recipelog.CauseRecipeEdit), r.OrganizationID)
	}
	c.JSON(http.StatusOK, rateView(r, res))
}

// DeleteRecipe — удалить рецепт насовсем. Строка рецепта — под замок первой (как у «Убрать» и оценки), потом
// recipestore.Delete берёт batches.Lock: обратный порядок давал взаимную блокировку.
func (h *AdminHandler) DeleteRecipe(c *gin.Context) {
	id := middleware.ID(c, "id")
	err := h.tagged(c, recipelog.CauseRecipeDelete, recipelog.ReasonRecipeGone, func(tx *gorm.DB) error {
		r, err := h.lockedRecipe(c, tx, id)
		if err != nil {
			return err
		}
		return recipestore.Delete(tx, *r)
	})
	if errors.Is(err, errNoRecipe) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Recipe not found"})
		return
	}
	if err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Recipe deleted"})
}

// MealTime handlers

func (h *AdminHandler) GetMealTimes(c *gin.Context) {
	var mealTimes []models.MealTime
	if err := h.orgDB(c).Preload("Recipes").Order("default_time").Find(&mealTimes).Error; err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, mealTimes)
}

func (h *AdminHandler) GetMealTime(c *gin.Context) {
	id := middleware.ID(c, "id")
	var mealTime models.MealTime

	if err := h.orgDB(c).Preload("Recipes").First(&mealTime, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Meal time not found"})
		return
	}

	c.JSON(http.StatusOK, mealTime)
}

func (h *AdminHandler) CreateMealTime(c *gin.Context) {
	var mealTime models.MealTime
	if err := c.ShouldBindJSON(&mealTime); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	mealTime.ID, mealTime.Recipes = 0, nil // вложенное из тела не пишем, см. CreateRecipe
	mealTime.OrganizationID = h.orgID(c)

	if err := h.db.Create(&mealTime).Error; err != nil {
		serverError(c, err)
		return
	}

	if h.RefreshMeals != nil {
		h.RefreshMeals(h.orgID(c))
	}
	c.JSON(http.StatusCreated, mealTime)
}

func (h *AdminHandler) UpdateMealTime(c *gin.Context) {
	id := middleware.ID(c, "id")
	var mealTime models.MealTime

	if err := h.orgDB(c).First(&mealTime, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Meal time not found"})
		return
	}

	var input struct {
		models.MealTime
		RecipeIDs []uint `json:"recipe_ids"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	input.MealTime.ID, input.MealTime.Recipes = mealTime.ID, nil // вложенное из тела не пишем; связи — recipe_ids
	input.MealTime.OrganizationID = mealTime.OrganizationID
	if err := h.db.Save(&input.MealTime).Error; err != nil {
		serverError(c, err)
		return
	}

	// Update recipe associations
	var recipes []models.Recipe
	if len(input.RecipeIDs) > 0 {
		if err := h.orgDB(c).Find(&recipes, input.RecipeIDs).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to find recipes"})
			return
		}
	}
	if err := h.db.Model(&input.MealTime).Association("Recipes").Replace(recipes); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update recipes"})
		return
	}

	h.db.Preload("Recipes").First(&input.MealTime, input.MealTime.ID)
	if h.RefreshMeals != nil {
		h.RefreshMeals(h.orgID(c))
	}
	c.JSON(http.StatusOK, input.MealTime)
}

func (h *AdminHandler) DeleteMealTime(c *gin.Context) {
	id := middleware.ID(c, "id")
	res := h.orgDB(c).Delete(&models.MealTime{}, id)
	if res.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": res.Error.Error()})
		return
	}
	if res.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Meal time not found"})
		return
	}
	if h.RefreshMeals != nil {
		h.RefreshMeals(h.orgID(c))
	}
	c.JSON(http.StatusOK, gin.H{"message": "Meal time deleted"})
}

// CleaningZone handlers

func (h *AdminHandler) GetCleaningZones(c *gin.Context) {
	var zones []models.CleaningZone
	if err := h.orgDB(c).Order("priority DESC").Find(&zones).Error; err != nil {
		serverError(c, err)
		return
	}
	// days — в какие дни недели (ISO 1..7) зона попадёт в расписание; workdays — рабочие дни дома.
	// Фронт показывает их как есть, а не считает сам.
	workdays := calendar.OrgWorkdays(h.db, h.orgID(c))
	type zoneView struct {
		models.CleaningZone
		Days     []int `json:"days"`
		Workdays []int `json:"workdays"`
	}
	out := make([]zoneView, len(zones))
	for i, z := range zones {
		out[i] = zoneView{z, calendar.CleaningDays(z.FrequencyPerWeek, z.ID, workdays), workdays}
	}
	c.JSON(http.StatusOK, out)
}

func (h *AdminHandler) GetCleaningZone(c *gin.Context) {
	var zone models.CleaningZone
	if err := h.orgDB(c).First(&zone, middleware.ID(c, "id")).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Cleaning zone not found"})
		return
	}
	c.JSON(http.StatusOK, zone)
}

// zoneInput — что можно задать у зоны уборки (организация и id — только с сервера).
type zoneInput struct {
	Name             string `json:"name"`
	Description      string `json:"description"`
	FrequencyPerWeek int    `json:"frequency_per_week"`
	Priority         string `json:"priority"`
}

func (in *zoneInput) validate() string {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return "name is required"
	}
	if in.FrequencyPerWeek < 1 || in.FrequencyPerWeek > 7 {
		return "frequency_per_week must be 1..7"
	}
	switch in.Priority {
	case "":
		in.Priority = "medium"
	case "high", "medium", "low":
	default:
		return "priority must be high|medium|low"
	}
	return ""
}

func (h *AdminHandler) CreateCleaningZone(c *gin.Context) {
	var in zoneInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if msg := in.validate(); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	zone := models.CleaningZone{
		OrganizationID:   h.orgID(c),
		Name:             in.Name,
		Description:      in.Description,
		FrequencyPerWeek: in.FrequencyPerWeek,
		Priority:         in.Priority,
	}
	if err := h.db.Create(&zone).Error; err != nil {
		serverError(c, err)
		return
	}
	if h.FillDays != nil {
		h.FillDays(zone.OrganizationID)
	}
	c.JSON(http.StatusCreated, zone)
}

func (h *AdminHandler) UpdateCleaningZone(c *gin.Context) {
	var zone models.CleaningZone
	if err := h.orgDB(c).First(&zone, middleware.ID(c, "id")).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Cleaning zone not found"})
		return
	}
	var in zoneInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if msg := in.validate(); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	zone.Name, zone.Description, zone.FrequencyPerWeek, zone.Priority = in.Name, in.Description, in.FrequencyPerWeek, in.Priority
	if err := h.db.Save(&zone).Error; err != nil {
		serverError(c, err)
		return
	}
	if h.RefreshCleaning != nil {
		h.RefreshCleaning(zone.OrganizationID)
	}
	c.JSON(http.StatusOK, zone)
}

func (h *AdminHandler) DeleteCleaningZone(c *gin.Context) {
	var zone models.CleaningZone
	if err := h.orgDB(c).First(&zone, middleware.ID(c, "id")).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Cleaning zone not found"})
		return
	}
	id := zone.ID

	// Clear many2many references in task_zones
	if err := h.db.Exec("DELETE FROM task_zones WHERE cleaning_zone_id = ?", id).Error; err != nil {
		log.Printf("Warning: failed to clear task_zones for zone %d: %v", id, err)
	}
	// Clear deprecated zone_id FK in schedule_tasks
	if err := h.db.Exec("UPDATE schedule_tasks SET zone_id = NULL WHERE zone_id = ?", id).Error; err != nil {
		log.Printf("Warning: failed to clear zone_id FK for zone %d: %v", id, err)
	}

	if err := h.db.Delete(&models.CleaningZone{}, id).Error; err != nil {
		serverError(c, err)
		return
	}
	if h.RefreshCleaning != nil {
		h.RefreshCleaning(h.orgID(c))
	}
	c.JSON(http.StatusOK, gin.H{"message": "Cleaning zone deleted"})
}

// ChildcareSchedule handlers

func (h *AdminHandler) GetChildcareSchedules(c *gin.Context) {
	var schedules []models.ChildcareSchedule

	// Normalize to UTC midnight so today's entries are always included
	startDate := clock.OrgToday(h.db, h.orgID(c))
	endDate := startDate.AddDate(0, 0, 60)

	if err := h.orgDB(c).Where("date >= ? AND date < ?", startDate, endDate).
		Order("date, start_time").Find(&schedules).Error; err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, schedules)
}

func (h *AdminHandler) GetChildcareSchedule(c *gin.Context) {
	id := middleware.ID(c, "id")
	var schedule models.ChildcareSchedule

	if err := h.orgDB(c).First(&schedule, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Childcare schedule not found"})
		return
	}

	c.JSON(http.StatusOK, schedule)
}

func (h *AdminHandler) CreateChildcareSchedule(c *gin.Context) {
	var schedule models.ChildcareSchedule
	if err := c.ShouldBindJSON(&schedule); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	schedule.ID = 0
	schedule.OrganizationID = h.orgID(c)

	if err := h.db.Create(&schedule).Error; err != nil {
		serverError(c, err)
		return
	}

	c.JSON(http.StatusCreated, schedule)
}

func (h *AdminHandler) UpdateChildcareSchedule(c *gin.Context) {
	id := middleware.ID(c, "id")
	var schedule models.ChildcareSchedule

	if err := h.orgDB(c).First(&schedule, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Childcare schedule not found"})
		return
	}
	keepID, keepOrg := schedule.ID, schedule.OrganizationID
	if err := c.ShouldBindJSON(&schedule); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	schedule.ID, schedule.OrganizationID = keepID, keepOrg

	if err := h.db.Save(&schedule).Error; err != nil {
		serverError(c, err)
		return
	}

	c.JSON(http.StatusOK, schedule)
}

func (h *AdminHandler) DeleteChildcareSchedule(c *gin.Context) {
	id := middleware.ID(c, "id")
	res := h.orgDB(c).Delete(&models.ChildcareSchedule{}, id)
	if res.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": res.Error.Error()})
		return
	}
	if res.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Childcare schedule not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Childcare schedule deleted"})
}

// Schedule management

func (h *AdminHandler) RegenerateSchedule(c *gin.Context) {
	daysStr := c.DefaultQuery("days", "7")
	days, err := strconv.Atoi(daysStr)
	if err != nil {
		days = 7
	}

	// This will be called from the main server with scheduler instance
	c.JSON(http.StatusOK, gin.H{"message": "Schedule regeneration triggered", "days": days})
}

// Task handlers

// UpdateTask updates a schedule task fields and its recipe associations.
func (h *AdminHandler) UpdateTask(c *gin.Context) {
	id := middleware.ID(c, "id")
	var task models.ScheduleTask
	if err := h.orgDB(c).Preload("Recipes").First(&task, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Task not found"})
		return
	}

	var input struct {
		Time        string `json:"time"`
		EndTime     string `json:"end_time"`
		Title       string `json:"title"`
		Description string `json:"description"`
		// RecipeIDs — nil: блюда не трогаем (правят важность, время, комментарий); [] — убрать все.
		RecipeIDs        *[]uint `json:"recipe_ids"`
		TaskCategoryID   *uint   `json:"task_category_id"`
		AssignedToUserID *uint   `json:"assigned_to_user_id"`
		// AssigneeSet — исполнителя выбирали в форме. Сборки до 6 его не шлют и у задачи на том, кто ведёт дом,
		// присылали пустого: перешедшую в выходной задачу это сделало бы «любому».
		AssigneeSet bool    `json:"assignee_set"`
		Priority    *string `json:"priority"`
		// Date — перенести разовую задачу на другой день (YYYY-MM-DD).
		Date *string `json:"date"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if !checkTaskRefs(c, h.db, h.orgID(c), input.TaskCategoryID, input.AssignedToUserID) {
		return
	}
	stood := dishIDs(task.Recipes)
	read := task // что видел этот запрос: исполнитель в форме мог быть ещё прежним
	var newDay *models.DailySchedule
	if input.Date != nil && *input.Date != "" {
		if task.TaskType != "custom" || task.RecurringTaskID != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "only one-off tasks can be moved", "code": "not_movable"})
			return
		}
		d, err := time.Parse("2006-01-02", *input.Date)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid date, use YYYY-MM-DD"})
			return
		}
		day, err := models.EnsureDailySchedule(h.db, h.orgID(c), clock.Day(d), false)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create schedule"})
			return
		}
		newDay = &day
	}
	var before models.ScheduleTask
	dropDecision := false
	// Пишем только своё и под блокировкой: за это время задачу могли отдать, перенести или убрать из дня («не делаем»).
	err := h.db.Transaction(func(tx *gorm.DB) error {
		cur, err := routines.LockOneOff(tx, h.orgID(c), task.ID)
		if err != nil {
			return err
		}
		before = *cur
		who := input.AssignedToUserID
		// Перешла при чтении или сейчас: выходной могли отменить между ними — личная не должна стать задачей «любому».
		if who == nil && !input.AssigneeSet && (cur.RestFromUserID != nil || read.RestFromUserID != nil) {
			who = cur.AssignedToUserID
		}
		if samePtr(who, read.AssignedToUserID) {
			who = cur.AssignedToUserID // в форме исполнителя не меняли, а его успели сменить — остаётся новый
		}
		upd := map[string]any{"time": input.Time, "end_time": input.EndTime, "title": input.Title, "description": input.Description,
			"task_category_id": input.TaskCategoryID}
		if input.Title != cur.Title || input.Description != cur.Description { // текст написан заново — на языке правящего
			upd["lang"] = models.AuthorLang(tx, currentUserID(c))
		}
		if input.Priority != nil {
			upd["priority"] = *input.Priority
		}
		schedule := cur.ScheduleID
		if newDay != nil {
			schedule = newDay.ID
			upd["schedule_id"] = schedule
		}
		// Исполнителя или день выбрали заново — выходной здесь больше ни при чём (или выбран намеренно).
		newAssignee := !samePtr(who, cur.AssignedToUserID)
		if newAssignee {
			upd["assigned_to_user_id"] = who
		}
		if cur.TaskType == "custom" && cur.RoutineID == nil && (newAssignee || schedule != cur.ScheduleID) {
			dropDecision = true
			from := cur.RestFromUserID
			if newAssignee {
				from = nil
				upd["rest_from_user_id"] = nil
			}
			kept := false
			if who != nil && from == nil {
				var s models.DailySchedule
				if err := tx.First(&s, schedule).Error; err != nil {
					return err
				}
				kept = routines.HelperRests(tx, h.orgID(c), *who, s.Date)
			}
			upd["rest_kept"] = kept
			if err := routines.DropTaskDecision(tx, cur.OrganizationID, cur.ID); err != nil {
				return err
			}
		}
		return tx.Model(&models.ScheduleTask{}).Where("id = ?", cur.ID).Updates(upd).Error
	})
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "Task not found"})
		return
	case err != nil:
		serverError(c, err)
		return
	}
	if err := h.db.First(&task, task.ID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Task not found"})
		return
	}
	if dropDecision {
		h.syncTaskDay(&task, currentUserID(c))
	}
	// Разовая готовка впрок (NEW-07): время, длительность или исполнитель поменялись — план недели сверяет её день.
	if task.TaskType == models.TaskPrep && task.RoutineID == nil && features.PrepLink(task.OrganizationID) &&
		(before.Time != task.Time || !samePtr(before.AssignedToUserID, task.AssignedToUserID)) {
		var sched models.DailySchedule
		if h.db.First(&sched, task.ScheduleID).Error == nil {
			plans.PrepChanged(h.db, task.OrganizationID, sched.Date)
		}
	}

	if input.RecipeIDs != nil && !h.replaceRecipes(c, &task, *input.RecipeIDs) {
		return
	}
	// Блюдо, день или приём пищи поменялись — партии и список покупок подстраиваются.
	if task.TaskType == "meal" {
		batches.SyncNow(h.db, task.OrganizationID)
		if err := syncShopping(c, h.db, task.OrganizationID); err != nil {
			log.Printf("shopping: sync after task %d: %v", task.ID, err)
		}
		if input.RecipeIDs != nil {
			warePlaced(c, h.db, task.OrganizationID, placedMeal, task.ID, slices.DeleteFunc(slices.Clone(*input.RecipeIDs),
				func(id uint) bool { return slices.Contains(stood, id) })...)
		}
	}

	// Перечитываем в чистую структуру: First в заполненную оставил бы прежние блюда.
	saved := models.ScheduleTask{}
	if err := h.db.Preload("Recipes").Preload("Recipe").First(&saved, task.ID).Error; err != nil {
		serverError(c, err)
		return
	}
	list := []models.ScheduleTask{saved}
	models.FillMealInfo(h.db, list)
	notify.TaskUpdated(h.db, currentUserID(c), &before, &list[0])
	c.JSON(http.StatusOK, list[0])
}

func dishIDs(rs []models.Recipe) []uint {
	out := make([]uint, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.ID)
	}
	return out
}

// replaceRecipes — блюда задачи: ровно ids. Ошибку отвечает сам и возвращает false.
func (h *AdminHandler) replaceRecipes(c *gin.Context, task *models.ScheduleTask, ids []uint) bool {
	var recipes []models.Recipe
	if len(ids) > 0 {
		if err := h.orgDB(c).Find(&recipes, ids).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to find recipes"})
			return false
		}
	}
	if err := h.tagged(c, recipelog.CauseMenu, recipelog.ReasonDishesSet, func(tx *gorm.DB) error {
		if err := tx.Model(task).Association("Recipes").Replace(recipes); err != nil {
			return err
		}
		return batches.NewDish(tx, task.ID)
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update recipes"})
		return false
	}
	// Also update the legacy RecipeID FK: set to first recipe if any
	task.RecipeID = nil
	if len(recipes) > 0 {
		task.RecipeID = &recipes[0].ID
	}
	h.db.Model(&models.ScheduleTask{}).Where("id = ?", task.ID).Update("recipe_id", task.RecipeID)
	return true
}

// GetTask returns a single task with its recipes and zones
func (h *AdminHandler) GetTask(c *gin.Context) {
	id := middleware.ID(c, "id")
	var task models.ScheduleTask

	batches.SyncNow(h.db, h.orgID(c))
	if err := h.orgDB(c).Preload("Recipes").Preload("Recipe").Preload("Zone").Preload("Zones").First(&task, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Task not found"})
		return
	}
	if hiddenFromMember(c, &task) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Task not found"})
		return
	}
	list := []models.ScheduleTask{task}
	models.FillMealInfo(h.db, list)
	c.JSON(http.StatusOK, list[0])
}

// AddRecipeToTask adds a recipe to a meal task
func (h *AdminHandler) AddRecipeToTask(c *gin.Context) {
	taskID := middleware.ID(c, "id")

	var input struct {
		RecipeID uint `json:"recipe_id"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Get the task
	var task models.ScheduleTask
	if err := h.orgDB(c).Preload("Recipes").First(&task, taskID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Task not found"})
		return
	}

	// Verify it's a meal task
	if task.TaskType != "meal" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Can only add recipes to meal tasks"})
		return
	}

	// Get the recipe
	var recipe models.Recipe
	if err := h.orgDB(c).First(&recipe, input.RecipeID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Recipe not found"})
		return
	}

	stood := hasDish(&task, recipe.ID)
	// Add recipe to task using Association; список покупок подстраивается сам.
	if err := h.tagged(c, recipelog.CauseMenu, recipelog.ReasonDishAdd, func(tx *gorm.DB) error {
		if err := batches.Lock(tx, task.OrganizationID); err != nil {
			return err
		}
		if err := tx.Model(&task).Association("Recipes").Append(&recipe); err != nil {
			return err
		}
		if err := batches.NewDish(tx, task.ID); err != nil {
			return err
		}
		if err := syncBatches(tx, task.OrganizationID); err != nil {
			return err
		}
		return syncShopping(c, tx, task.OrganizationID)
	}); err != nil {
		serverError(c, err)
		return
	}
	if !stood {
		warePlaced(c, h.db, task.OrganizationID, placedMeal, task.ID, recipe.ID)
	}

	// Reload task with recipes
	if err := h.db.Preload("Recipes").First(&task, taskID).Error; err != nil {
		serverError(c, err)
		return
	}

	c.JSON(http.StatusOK, task)
}

// RemoveRecipeFromTask removes a recipe from a meal task
func (h *AdminHandler) RemoveRecipeFromTask(c *gin.Context) {
	taskID := middleware.ID(c, "id")
	recipeID := middleware.ID(c, "recipe_id")

	// Get the task
	var task models.ScheduleTask
	if err := h.orgDB(c).Preload("Recipes").First(&task, taskID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Task not found"})
		return
	}

	// Get the recipe
	var recipe models.Recipe
	if err := h.orgDB(c).First(&recipe, recipeID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Recipe not found"})
		return
	}

	// Remove recipe from task; список покупок подстраивается сам.
	if err := h.tagged(c, recipelog.CauseMenu, recipelog.ReasonDishRemove, func(tx *gorm.DB) error {
		if err := batches.Lock(tx, task.OrganizationID); err != nil {
			return err
		}
		if err := tx.Model(&task).Association("Recipes").Delete(&recipe); err != nil {
			return err
		}
		if err := syncBatches(tx, task.OrganizationID); err != nil {
			return err
		}
		return syncShopping(c, tx, task.OrganizationID)
	}); err != nil {
		serverError(c, err)
		return
	}

	// Reload task with recipes
	if err := h.db.Preload("Recipes").First(&task, taskID).Error; err != nil {
		serverError(c, err)
		return
	}

	c.JSON(http.StatusOK, task)
}

// AddZoneToTask adds a cleaning zone to a cleaning task
func (h *AdminHandler) AddZoneToTask(c *gin.Context) {
	taskID := middleware.ID(c, "id")

	var input struct {
		ZoneID uint `json:"zone_id"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Get the task
	var task models.ScheduleTask
	if err := h.orgDB(c).Preload("Zones").First(&task, taskID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Task not found"})
		return
	}

	// Verify it's a cleaning task
	if task.TaskType != "cleaning" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Can only add zones to cleaning tasks"})
		return
	}

	// Get the zone
	var zone models.CleaningZone
	if err := h.orgDB(c).First(&zone, input.ZoneID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Zone not found"})
		return
	}

	// Add zone to task using Association
	if err := h.db.Model(&task).Association("Zones").Append(&zone); err != nil {
		serverError(c, err)
		return
	}

	// Reload task with zones
	if err := h.db.Preload("Zones").First(&task, taskID).Error; err != nil {
		serverError(c, err)
		return
	}

	c.JSON(http.StatusOK, task)
}

// RemoveZoneFromTask removes a cleaning zone from a cleaning task
func (h *AdminHandler) RemoveZoneFromTask(c *gin.Context) {
	taskID := middleware.ID(c, "id")
	zoneID := middleware.ID(c, "zone_id")

	// Get the task
	var task models.ScheduleTask
	if err := h.orgDB(c).Preload("Zones").First(&task, taskID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Task not found"})
		return
	}

	// Get the zone
	var zone models.CleaningZone
	if err := h.orgDB(c).First(&zone, zoneID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Zone not found"})
		return
	}

	// Remove zone from task
	if err := h.db.Model(&task).Association("Zones").Delete(&zone); err != nil {
		serverError(c, err)
		return
	}

	// Reload task with zones
	if err := h.db.Preload("Zones").First(&task, taskID).Error; err != nil {
		serverError(c, err)
		return
	}

	c.JSON(http.StatusOK, task)
}

// ── Custom Tasks ──────────────────────────────────────────────────────────────

// CreateCustomTask adds a one-off task to a specific date.
// Custom tasks survive schedule regeneration.
func (h *AdminHandler) CreateCustomTask(c *gin.Context) {
	var input struct {
		Date             string `json:"date"`
		Time             string `json:"time"`
		EndTime          string `json:"end_time"`
		Priority         string `json:"priority"`
		Title            string `json:"title"`
		Description      string `json:"description"`
		TaskCategoryID   *uint  `json:"task_category_id"`
		AssignedToUserID *uint  `json:"assigned_to_user_id"`
		// Разовая готовка впрок (NEW-07, дома пачки): task_type prep и длительность в минутах (0 — по умолчанию).
		TaskType    string `json:"task_type"`
		DurationMin int    `json:"duration_min"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	prep := input.TaskType == models.TaskPrep
	switch {
	case input.TaskType != "" && input.TaskType != "custom" && !prep,
		prep && !features.PrepLink(h.orgID(c)),
		input.DurationMin < 0 || input.DurationMin > 600:
		c.JSON(http.StatusBadRequest, gin.H{"error": "task_type must be custom or prep (prep-link homes), duration_min 0..600", "code": "bad_task_type"})
		return
	}
	if prep && input.Title == "" {
		input.Title = models.PrepTitle(models.LangStr(models.AuthorLang(h.db, currentUserID(c))))
	}
	if input.Title == "" || input.Date == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "date and title are required"})
		return
	}

	date, err := time.Parse("2006-01-02", input.Date)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid date format, use YYYY-MM-DD"})
		return
	}
	date = time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, time.UTC)
	if !checkTaskRefs(c, h.db, h.orgID(c), input.TaskCategoryID, input.AssignedToUserID) {
		return
	}

	// Find or create daily_schedule for this date
	schedule, err := models.EnsureDailySchedule(h.db, h.orgID(c), date, false)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to create schedule"})
		return
	}

	if prep { // постоянная готовка впрок встаёт в день с готовками плана: так видно, пустая ли она (ReplaceEmptyPrep)
		routines.MaterializeDay(h.db, h.orgID(c), &schedule, date)
	}
	taskType := "custom"
	if prep {
		taskType = models.TaskPrep
	}
	task := models.ScheduleTask{
		ScheduleID:       schedule.ID,
		OrganizationID:   h.orgID(c),
		TaskType:         taskType,
		Duration:         input.DurationMin,
		Time:             input.Time,
		EndTime:          input.EndTime,
		Priority:         input.Priority,
		Title:            input.Title,
		Description:      input.Description,
		TaskCategoryID:   input.TaskCategoryID,
		AssignedToUserID: input.AssignedToUserID,
		Completed:        false,
	}
	author := currentUserID(c)
	task.CreatedBy = &author
	task.Lang = models.AuthorLang(h.db, author)
	// Человека выбрали на его выходной — так и задумано, переходить задаче не нужно.
	task.RestKept = input.AssignedToUserID != nil && routines.HelperRests(h.db, h.orgID(c), *input.AssignedToUserID, date)
	errPrepExists := errors.New("prep_exists")
	err = h.db.Transaction(func(tx *gorm.DB) error {
		if prep { // в один день с другой готовкой впрок разовую не заводим; под замком дня — два запроса сразу не заведут две
			if err := routines.LockDay(tx, h.orgID(c), date); err != nil {
				return err
			}
			// Постоянную, которую никто не видит (пустая, CR-17), разовая заменяет на этот день; видимая — 409.
			ok, err := routines.ReplaceEmptyPrep(tx, h.orgID(c), date)
			if err != nil {
				return err
			}
			if !ok {
				return errPrepExists
			}
		}
		return tx.Create(&task).Error
	})
	if errors.Is(err, errPrepExists) {
		c.JSON(http.StatusConflict, gin.H{"error": "there is already a prep session that day", "code": "prep_exists"})
		return
	}
	if err != nil {
		serverError(c, err)
		return
	}
	notify.TaskCreated(h.db, currentUserID(c), &task)
	if prep {
		plans.PrepChanged(h.db, h.orgID(c), date) // готовки недели встают в новый день (черновик) или «нужно пересобрать»
	}
	c.JSON(http.StatusCreated, task)
}

// DeleteCustomTask removes a custom task by ID.
func (h *AdminHandler) DeleteCustomTask(c *gin.Context) {
	id := middleware.ID(c, "id")
	var task models.ScheduleTask
	if err := h.orgDB(c).First(&task, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Task not found"})
		return
	}
	// Свою разовую задачу — удалить; задачу из «Ритма дома» любого вида (еда, уборка, ребёнок…) —
	// убрать на этот день (решение владелицы 21.11.2026: еду отменяют так же, как остальное).
	// Разовая готовка впрок (NEW-07) удаляется так же, как своя задача.
	oneOffPrep := task.TaskType == models.TaskPrep && features.PrepLink(task.OrganizationID)
	if task.TaskType != "custom" && !oneOffPrep && task.RoutineID == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "only custom tasks can be deleted this way"})
		return
	}
	var day time.Time
	// Всё вместе и под блокировкой: параллельное «не делаем» не оставит слепок, из которого удалённая вернулась бы.
	err := h.tagged(c, recipelog.CauseTask, recipelog.ReasonTaskGone, func(tx *gorm.DB) error {
		cur, err := routines.LockOneOff(tx, task.OrganizationID, task.ID)
		if err != nil {
			return err
		}
		task = *cur
		var sched models.DailySchedule
		if err := tx.First(&sched, task.ScheduleID).Error; err != nil {
			return err
		}
		day = sched.Date
		// Повторяющаяся: запоминаем день, чтобы задача не появилась снова (перенесённую — и в том дне, откуда перенесли).
		if task.RecurringTaskID != nil {
			days := []time.Time{sched.Date}
			if from := routines.MovedFrom(tx, task.OrganizationID, task.ID); from != nil {
				days = append(days, *from)
			}
			for _, d := range days {
				skip := models.RecurringTaskSkip{RecurringTaskID: *task.RecurringTaskID, Date: utcDay(d)}
				if err := tx.Where(skip).FirstOrCreate(&skip).Error; err != nil {
					return err
				}
			}
		}
		// Из «Ритма дома» — так же: в этот день регулярную задачу больше не ставим.
		if task.RoutineID != nil {
			skip := models.RoutineSkip{RoutineID: *task.RoutineID, Date: utcDay(sched.Date)}
			if err := tx.Where(skip).FirstOrCreate(&skip).Error; err != nil {
				return err
			}
		}
		// Связи задачи: блюда, зоны, замены блюд — иначе останутся строки без задачи.
		if err := tx.Model(&task).Association("Recipes").Clear(); err != nil {
			return err
		}
		if err := tx.Model(&task).Association("Zones").Clear(); err != nil {
			return err
		}
		if err := tx.Where("task_id = ?", task.ID).Delete(&models.MealSwap{}).Error; err != nil {
			return err
		}
		if err := tx.Delete(&models.ScheduleTask{}, task.ID).Error; err != nil {
			return err
		}
		return routines.DropTaskDecision(tx, task.OrganizationID, task.ID)
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Task not found"})
		return
	}
	if err != nil {
		serverError(c, err)
		return
	}
	notify.TaskDeleted(h.db, currentUserID(c), &task)
	batches.SyncNow(h.db, task.OrganizationID) // отменили еду на два раза — второй день возвращает прежнее
	if task.TaskType == models.TaskPrep && features.PrepLink(task.OrganizationID) {
		plans.PrepChanged(h.db, task.OrganizationID, day)
	}
	c.JSON(http.StatusOK, gin.H{"message": "Custom task deleted"})
}

// validDishType — тип блюда этого дома (nil и 0 — без типа).
// cleanSource — пустая строка или ссылка http(s).
func cleanSource(v string) (string, bool) {
	if strings.TrimSpace(v) == "" {
		return "", true
	}
	return recipeimport.CleanURL(v)
}

func (h *AdminHandler) validDishType(c *gin.Context, id *uint) bool {
	if id == nil || *id == 0 {
		return true
	}
	var n int64
	h.db.Model(&models.DishType{}).Where("id = ? AND organization_id = ?", *id, h.orgID(c)).Count(&n)
	if n == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "unknown dish_type_id", "code": "bad_dish_type"})
		return false
	}
	return true
}
