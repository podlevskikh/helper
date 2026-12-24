package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/photostore"
	"podlevskikh/awesomeProject/internal/recipephoto"
	"podlevskikh/awesomeProject/internal/recipestore"
)

// Фото готового блюда в рецепте (docs/work/recipe-photos/PRD.md во фронте). Файлы — в закрытом бакете: телефон кладёт
// их туда сам по временным ссылкам на запись, сервер выдаёт ссылки, проверяет лимиты и записывает строки.

const (
	MaxPhotoBytes      = 5 * 1024 * 1024 // файл фото
	MaxThumbBytes      = 1 * 1024 * 1024 // миниатюра
	MaxPhotosPerRecipe = recipephoto.MaxPerRecipe
	MaxPhotosPerHome   = recipephoto.MaxPerHome
	// Начатые и не подтверждённые за час загрузки: не больше 6 на рецепт и 30 на дом (409 too_many_pending),
	// чтобы ссылками на запись нельзя было набить бакет файлами, которые никто не подтвердит.
	MaxPendingPerRecipe = 6
	MaxPendingPerHome   = 30
	photoPutTTL         = 5 * time.Minute // ссылка на запись
	photoGetTTL         = time.Hour       // ссылка на чтение
	photoUploadTTL      = time.Hour       // начатая загрузка ждёт подтверждения (уборка — каждый час)
	maxPhotoSide        = 20000
	// Приложение уменьшает фото до 1600 по длинной стороне, миниатюру — до 400; с запасом на округление.
	// Больше — не из приложения (и «бомба» для телефонов, которые её откроют).
	maxPhotoLongSide = 1700
	maxThumbLongSide = 480
	// photoHeadBytes — сколько байт начала файла читаем, чтобы найти размеры в заголовке JPEG.
	photoHeadBytes = 256 * 1024
	storeTimeout   = 15 * time.Second
)

// PhotoView — фото в ответе: временные ссылки на чтение (час), размеры, порядок.
type PhotoView struct {
	ID       uint   `json:"id"`
	URL      string `json:"url"`
	ThumbURL string `json:"thumb_url"`
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	Position int    `json:"position"`
}

// recipeWithPhotos — рецепт в ответе приложения: поля рецепта как были, "photos" (всегда массив) и то, что считаем при
// чтении: чего для него нет на кухне и с какими рецептами он связан.
type recipeWithPhotos struct {
	models.Recipe
	Photos []PhotoView `json:"photos"`
	// Missing — группы «Что нужно», где на кухне точно нет ни одной вещи; всегда массив.
	Missing kitchen.Needs `json:"missing"`
	// BaseRecipe — основа, из которой собирают блюдо (null — обычное или основу убрали); UsedIn — у основы: блюда из неё.
	BaseRecipe *recipestore.IDName  `json:"base_recipe"`
	UsedIn     []recipestore.IDName `json:"used_in"`
}

func photoView(ctx context.Context, store photostore.Store, p models.RecipePhoto) (PhotoView, bool) {
	full, err := store.PresignGet(ctx, p.Key, photoGetTTL)
	if err != nil {
		log.Printf("photos: ссылка на фото %d: %v", p.ID, err)
		return PhotoView{}, false
	}
	thumb, err := store.PresignGet(ctx, p.ThumbKey, photoGetTTL)
	if err != nil {
		log.Printf("photos: ссылка на миниатюру %d: %v", p.ID, err)
		return PhotoView{}, false
	}
	return PhotoView{ID: p.ID, URL: full, ThumbURL: thumb, Width: p.Width, Height: p.Height, Position: p.Position}, true
}

// recipePhotos — фото рецептов дома одним запросом: recipeIDs == nil — всех рецептов дома (список), иначе — этих.
// Бакета нет — запроса нет, у всех рецептов пусто.
func recipePhotos(c *gin.Context, db *gorm.DB, store photostore.Store, orgID uint, recipeIDs []uint) map[uint][]PhotoView {
	out := map[uint][]PhotoView{}
	if store == nil {
		return out
	}
	q := db.Where("organization_id = ?", orgID)
	if recipeIDs != nil {
		if len(recipeIDs) == 0 {
			return out
		}
		q = q.Where("recipe_id IN ?", recipeIDs)
	}
	var rows []models.RecipePhoto
	if err := q.Order("recipe_id, position, id").Find(&rows).Error; err != nil {
		log.Printf("photos: фото рецептов дома %d: %v", orgID, err)
		return out
	}
	for _, p := range rows {
		if v, ok := photoView(c.Request.Context(), store, p); ok {
			out[p.RecipeID] = append(out[p.RecipeID], v)
		}
	}
	return out
}

func withPhotos(r models.Recipe, photos map[uint][]PhotoView, k kitchen.Kitchen, links recipestore.Links) recipeWithPhotos {
	out := recipeWithPhotos{Recipe: r, Photos: photos[r.ID], Missing: k.Missing(r.Needs), BaseRecipe: links.Base, UsedIn: links.UsedIn}
	if out.Photos == nil {
		out.Photos = []PhotoView{}
	}
	if out.UsedIn == nil {
		out.UsedIn = []recipestore.IDName{}
	}
	return out
}

// oneRecipeWithPhotos — рецепт с его фото (один запрос к фото), кухней и связями.
func oneRecipeWithPhotos(c *gin.Context, db *gorm.DB, store photostore.Store, r models.Recipe) recipeWithPhotos {
	links, err := recipestore.LinksOf(db, r)
	if err != nil {
		log.Printf("recipes: связи рецепта %d: %v", r.ID, err) // рецепт важнее строки «из основы»
	}
	return withPhotos(r, recipePhotos(c, db, store, r.OrganizationID, []uint{r.ID}), models.LoadKitchen(db, r.OrganizationID), links)
}

func photosOff(c *gin.Context) {
	c.JSON(http.StatusServiceUnavailable, gin.H{"error": "photos are not available yet", "code": "photos_off"})
}

// recipeInHome — есть ли рецепт в доме из запроса. Нет — 404, как у остальных маршрутов с :id.
func (h *AdminHandler) recipeInHome(c *gin.Context, id uint) bool {
	var n int64
	if err := h.orgDB(c).Model(&models.Recipe{}).Where("id = ?", id).Count(&n).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return false
	}
	if n == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Recipe not found"})
		return false
	}
	return true
}

// limitsError — лимиты 3 на рецепт и 300 на дом: ответ 409 и true, если упёрлись.
func limitsError(c *gin.Context, recipe, home int64) bool {
	switch {
	case recipe >= MaxPhotosPerRecipe:
		c.JSON(http.StatusConflict, gin.H{"error": "a recipe can have up to 3 photos", "code": "recipe_full"})
	case home >= MaxPhotosPerHome:
		c.JSON(http.StatusConflict, gin.H{"error": "a home can have up to 300 photos", "code": "home_full"})
	default:
		return false
	}
	return true
}

func tooBig(c *gin.Context) {
	c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "photo up to 5 MB, thumbnail up to 1 MB, JPEG only", "code": "too_big"})
}

func uploadMissing(c *gin.Context, status int) {
	c.JSON(status, gin.H{"error": "upload not found or expired, start again", "code": "upload_missing"})
}

// CreatePhotoUpload — POST /admin/api/recipes/:id/photos/uploads: ссылки на запись фото и миниатюры (5 минут).
// В ссылках подписаны тип image/jpeg и точный размер: другой файл бакет не примет.
func (h *AdminHandler) CreatePhotoUpload(c *gin.Context) {
	id := middleware.ID(c, "id")
	if !h.recipeInHome(c, id) {
		return
	}
	if h.Photos == nil {
		photosOff(c)
		return
	}
	var in struct {
		Bytes      int64 `json:"bytes"`
		ThumbBytes int64 `json:"thumb_bytes"`
		Width      int   `json:"width"`
		Height     int   `json:"height"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "bytes, thumb_bytes, width and height are required", "code": "bad_input"})
		return
	}
	if in.Bytes < 1 || in.Bytes > MaxPhotoBytes || in.ThumbBytes < 1 || in.ThumbBytes > MaxThumbBytes {
		tooBig(c)
		return
	}
	if in.Width < 1 || in.Height < 1 || in.Width > maxPhotoSide || in.Height > maxPhotoSide {
		c.JSON(http.StatusBadRequest, gin.H{"error": "width and height must be 1–20000", "code": "bad_input"})
		return
	}
	orgID := h.orgID(c)
	nRecipe, nHome, err := recipephoto.Counts(h.db, orgID, id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	if limitsError(c, nRecipe, nHome) {
		return
	}
	var pRecipe, pHome int64
	// Незавершённые за час и любые, чья ссылка на запись ещё действует (по ней можно положить файл и после подтверждения).
	now := time.Now()
	if err := h.db.Raw(`SELECT count(*) FILTER (WHERE recipe_id = ?), count(*) FROM recipe_photo_uploads
		WHERE organization_id = ? AND created_at > ? AND (done_at IS NULL OR created_at > ?)`,
		id, orgID, now.Add(-photoUploadTTL), now.Add(-photoPutTTL)).Row().Scan(&pRecipe, &pHome); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	if pRecipe >= MaxPendingPerRecipe || pHome >= MaxPendingPerHome {
		c.JSON(http.StatusConflict, gin.H{"error": "too many unfinished uploads, try again in an hour", "code": "too_many_pending"})
		return
	}
	full, thumb := photostore.NewKeys(orgID, id)
	userID := middleware.MustMembership(c).UserID
	up := models.RecipePhotoUpload{ID: photostore.NewToken(), OrganizationID: orgID, RecipeID: id, Key: full, ThumbKey: thumb,
		Bytes: in.Bytes, ThumbBytes: in.ThumbBytes, Width: in.Width, Height: in.Height, CreatedByID: &userID}
	ctx := c.Request.Context()
	putFull, err := h.Photos.PresignPut(ctx, full, photostore.JPEG, in.Bytes, photoPutTTL)
	if err != nil {
		log.Printf("photos: ссылка на запись: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "storage error"})
		return
	}
	putThumb, err := h.Photos.PresignPut(ctx, thumb, photostore.JPEG, in.ThumbBytes, photoPutTTL)
	if err != nil {
		log.Printf("photos: ссылка на запись: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "storage error"})
		return
	}
	if err := h.db.Create(&up).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"upload_id": up.ID, "url": putFull, "thumb_url": putThumb,
		"headers": gin.H{"Content-Type": photostore.JPEG}})
}

// photoSources — откуда фото (для метрики recipe_photo_added); другое значение в событие не пишем.
var photoSources = set("camera", "library", "file")

// ConfirmPhoto — POST /admin/api/recipes/:id/photos: файлы в бакете, проверяем их и записываем фото. Ответ 201 — фото.
func (h *AdminHandler) ConfirmPhoto(c *gin.Context) {
	id := middleware.ID(c, "id")
	if !h.recipeInHome(c, id) {
		return
	}
	if h.Photos == nil {
		photosOff(c)
		return
	}
	var in struct {
		UploadID string `json:"upload_id"`
		Source   string `json:"source"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || in.UploadID == "" || len(in.UploadID) > 64 {
		uploadMissing(c, http.StatusNotFound)
		return
	}
	orgID := h.orgID(c)
	var up models.RecipePhotoUpload
	if err := h.db.Where("id = ? AND organization_id = ? AND recipe_id = ? AND created_at > ? AND done_at IS NULL", in.UploadID, orgID, id,
		time.Now().Add(-photoUploadTTL)).First(&up).Error; err != nil {
		uploadMissing(c, http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), storeTimeout)
	defer cancel()
	for _, k := range []string{up.Key, up.ThumbKey} {
		_, ok, err := h.Photos.Head(ctx, k)
		if err != nil {
			log.Printf("photos: проверка файла: %v", err)
			c.JSON(http.StatusBadGateway, gin.H{"error": "storage error", "code": "storage_error"})
			return
		}
		if !ok {
			uploadMissing(c, http.StatusBadRequest)
			return
		}
	}
	// Фото живёт под новым ключом, на который нет ссылки на запись: по старой ссылке (она действует ещё минуты)
	// проверенный файл уже не подменить. Проверяем копии.
	fullKey, thumbKey := photostore.NewKeys(orgID, id)
	dropCopies := func() { h.deleteObjects(fullKey, thumbKey) }
	for _, kk := range [][2]string{{up.Key, fullKey}, {up.ThumbKey, thumbKey}} {
		if err := h.Photos.Copy(ctx, kk[0], kk[1]); err != nil {
			log.Printf("photos: копия файла: %v", err)
			dropCopies()
			c.JSON(http.StatusBadGateway, gin.H{"error": "storage error", "code": "storage_error"})
			return
		}
	}
	full, w, ht, bad, err := h.checkPhotoFile(ctx, fullKey, MaxPhotoBytes, maxPhotoLongSide)
	var thumbBad bool
	if err == nil && !bad {
		_, _, _, thumbBad, err = h.checkPhotoFile(ctx, thumbKey, MaxThumbBytes, maxThumbLongSide)
	}
	if err != nil {
		log.Printf("photos: проверка файла: %v", err)
		dropCopies()
		c.JSON(http.StatusBadGateway, gin.H{"error": "storage error", "code": "storage_error"})
		return
	}
	if bad || thumbBad {
		dropCopies()
		h.db.Model(&models.RecipePhotoUpload{}).Where("id = ? AND done_at IS NULL", up.ID).Update("done_at", time.Now())
		h.deleteObjects(up.Key, up.ThumbKey)
		tooBig(c)
		return
	}

	photo := models.RecipePhoto{OrganizationID: orgID, RecipeID: id, Key: fullKey, ThumbKey: thumbKey,
		Width: w, Height: ht, Bytes: full.Size, CreatedByID: up.CreatedByID}
	err = recipephoto.Add(h.db, &photo, func(tx *gorm.DB) error {
		res := tx.Model(&models.RecipePhotoUpload{}).Where("id = ? AND done_at IS NULL", up.ID).Update("done_at", time.Now())
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 { // ту же загрузку уже подтвердили
			return gorm.ErrRecordNotFound
		}
		return nil
	})
	// Отказ по лимиту — откат: загрузка остаётся, можно удалить старое фото и подтвердить снова. Копии не нужны.
	if err != nil {
		dropCopies()
	} else {
		h.deleteObjects(up.Key, up.ThumbKey)
	}
	switch {
	case errors.Is(err, recipephoto.ErrRecipeFull):
		limitsError(c, MaxPhotosPerRecipe, 0)
		return
	case errors.Is(err, recipephoto.ErrHomeFull):
		limitsError(c, 0, MaxPhotosPerHome)
		return
	case errors.Is(err, gorm.ErrRecordNotFound):
		uploadMissing(c, http.StatusNotFound)
		return
	case err != nil:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	props := map[string]any{}
	if photoSources[in.Source] {
		props["source"] = in.Source
	}
	trackEvent(h.db, eventWho{c: c, home: orgID, role: memberRole(c), day: true}, "recipe_photo_added", props)
	v, _ := photoView(c.Request.Context(), h.Photos, photo)
	c.JSON(http.StatusCreated, v)
}

// DeletePhoto — DELETE /admin/api/recipes/:id/photos/:photo_id: строка сразу, файлы — следом (не вышло — уберёт уборка).
func (h *AdminHandler) DeletePhoto(c *gin.Context) {
	id := middleware.ID(c, "id")
	if !h.recipeInHome(c, id) {
		return
	}
	var p models.RecipePhoto
	if err := h.orgDB(c).Where("recipe_id = ?", id).First(&p, middleware.ID(c, "photo_id")).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Photo not found"})
		return
	}
	if err := h.db.Delete(&models.RecipePhoto{}, p.ID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	h.deleteObjects(p.Key, p.ThumbKey)
	c.Status(http.StatusNoContent)
}

// deleteObjects — удалить файлы из бакета, если он подключён. Ошибка — в журнал: оставшиеся файлы без строки уберёт уборка.
func (h *AdminHandler) deleteObjects(keys ...string) {
	if h.Photos == nil {
		return
	}
	deleteObjects(h.Photos, keys...)
}

func deleteObjects(store photostore.Store, keys ...string) int {
	ctx, cancel := context.WithTimeout(context.Background(), storeTimeout)
	defer cancel()
	n := 0
	for _, k := range keys {
		if err := store.Delete(ctx, k); err != nil {
			log.Printf("photos: удаление файла: %v", err)
			continue
		}
		n++
	}
	return n
}

// purgeHomePhotos — дом удалён: все его файлы (org/<дом>/) удаляются в фоне. Не вышло — уберёт ночная уборка (пункт c).
func purgeHomePhotos(store photostore.Store, orgIDs []uint) {
	for _, id := range orgIDs {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		objs, err := store.List(ctx, fmt.Sprintf("org/%d/", id))
		cancel()
		if err != nil {
			log.Printf("photos: файлы удалённого дома: %v", err)
			continue
		}
		keys := make([]string, 0, len(objs))
		for _, o := range objs {
			keys = append(keys, o.Key)
		}
		if n := deleteObjects(store, keys...); n > 0 {
			log.Printf("photos: удалённый дом — удалено файлов %d из %d", n, len(keys))
		}
	}
}

// checkPhotoFile — файл в бакете: размер, тип, JPEG по содержимому, стороны ≤ maxSide. bad=true — файл не годится;
// err — бакет недоступен.
func (h *AdminHandler) checkPhotoFile(ctx context.Context, key string, maxBytes int64, maxSide int) (obj photostore.Object, w, ht int, bad bool, err error) {
	obj, ok, err := h.Photos.Head(ctx, key)
	if err != nil || !ok {
		return obj, 0, 0, !ok, err
	}
	if obj.Size < 1 || obj.Size > maxBytes || photostore.BaseType(obj.ContentType) != photostore.JPEG {
		return obj, 0, 0, true, nil
	}
	// Тип в заголовке ставит тот, кто загружает: смотрим в сам файл.
	head, err := h.Photos.ReadPrefix(ctx, key, photoHeadBytes)
	if err != nil {
		return obj, 0, 0, false, err
	}
	w, ht, ok = photostore.JPEGSize(head)
	if !ok || w > maxSide || ht > maxSide {
		return obj, 0, 0, true, nil
	}
	return obj, w, ht, false, nil
}
