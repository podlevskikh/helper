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

	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/photostore"
)

// Фото готового блюда в рецепте (docs/work/recipe-photos/PRD.md во фронте). Файлы — в закрытом бакете: телефон кладёт
// их туда сам по временным ссылкам на запись, сервер выдаёт ссылки, проверяет лимиты и записывает строки.

const (
	MaxPhotoBytes      = 5 * 1024 * 1024 // файл фото
	MaxThumbBytes      = 1 * 1024 * 1024 // миниатюра
	MaxPhotosPerRecipe = 3
	MaxPhotosPerHome   = 300
	// Начатые и не подтверждённые за час загрузки: не больше 6 на рецепт и 30 на дом (409 too_many_pending),
	// чтобы ссылками на запись нельзя было набить бакет файлами, которые никто не подтвердит.
	MaxPendingPerRecipe = 6
	MaxPendingPerHome   = 30
	photoPutTTL         = 5 * time.Minute // ссылка на запись
	photoGetTTL         = time.Hour       // ссылка на чтение
	photoUploadTTL      = time.Hour       // начатая загрузка ждёт подтверждения (уборка — каждый час)
	maxPhotoSide        = 20000
	storeTimeout        = 15 * time.Second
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

// recipeWithPhotos — рецепт в ответе приложения: поля рецепта как были и "photos" (всегда массив).
type recipeWithPhotos struct {
	models.Recipe
	Photos []PhotoView `json:"photos"`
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

func withPhotos(r models.Recipe, photos map[uint][]PhotoView) recipeWithPhotos {
	ps := photos[r.ID]
	if ps == nil {
		ps = []PhotoView{}
	}
	return recipeWithPhotos{Recipe: r, Photos: ps}
}

// oneRecipeWithPhotos — рецепт с его фото (один запрос к фото).
func oneRecipeWithPhotos(c *gin.Context, db *gorm.DB, store photostore.Store, r models.Recipe) recipeWithPhotos {
	return withPhotos(r, recipePhotos(c, db, store, r.OrganizationID, []uint{r.ID}))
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

// photoCounts — сколько фото у рецепта и во всём доме (подтверждённых).
func photoCounts(db *gorm.DB, orgID, recipeID uint) (recipe, home int64, err error) {
	err = db.Raw(`SELECT count(*) FILTER (WHERE recipe_id = ?), count(*) FROM recipe_photos WHERE organization_id = ?`,
		recipeID, orgID).Row().Scan(&recipe, &home)
	return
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
	nRecipe, nHome, err := photoCounts(h.db, orgID, id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "database error"})
		return
	}
	if limitsError(c, nRecipe, nHome) {
		return
	}
	var pRecipe, pHome int64
	if err := h.db.Raw(`SELECT count(*) FILTER (WHERE recipe_id = ?), count(*) FROM recipe_photo_uploads
		WHERE organization_id = ? AND created_at > ?`, id, orgID, time.Now().Add(-photoUploadTTL)).Row().Scan(&pRecipe, &pHome); err != nil {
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

var errPhotoLimit = errors.New("photo limit")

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
	if err := h.db.Where("id = ? AND organization_id = ? AND recipe_id = ? AND created_at > ?", in.UploadID, orgID, id,
		time.Now().Add(-photoUploadTTL)).First(&up).Error; err != nil {
		uploadMissing(c, http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), storeTimeout)
	defer cancel()
	full, okFull, err := h.Photos.Head(ctx, up.Key)
	if err != nil {
		log.Printf("photos: проверка файла: %v", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "storage error", "code": "storage_error"})
		return
	}
	thumb, okThumb, err := h.Photos.Head(ctx, up.ThumbKey)
	if err != nil {
		log.Printf("photos: проверка миниатюры: %v", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "storage error", "code": "storage_error"})
		return
	}
	if !okFull || !okThumb {
		uploadMissing(c, http.StatusBadRequest)
		return
	}
	bad := full.Size > MaxPhotoBytes || thumb.Size > MaxThumbBytes || full.Size < 1 || thumb.Size < 1 ||
		photostore.BaseType(full.ContentType) != photostore.JPEG || photostore.BaseType(thumb.ContentType) != photostore.JPEG
	// Тип в заголовке ставит тот, кто загружает: смотрим и на начало файла (сигнатура JPEG).
	for _, k := range []string{up.Key, up.ThumbKey} {
		if bad {
			break
		}
		head, err := h.Photos.ReadPrefix(ctx, k, 3)
		if err != nil {
			log.Printf("photos: начало файла: %v", err)
			c.JSON(http.StatusBadGateway, gin.H{"error": "storage error", "code": "storage_error"})
			return
		}
		bad = !photostore.IsJPEG(head)
	}
	if bad {
		h.db.Where("id = ?", up.ID).Delete(&models.RecipePhotoUpload{})
		h.deleteObjects(up.Key, up.ThumbKey)
		tooBig(c)
		return
	}

	var photo models.RecipePhoto
	var nRecipe, nHome int64
	err = h.db.Transaction(func(tx *gorm.DB) error {
		// Подтверждения одного дома — по очереди: два параллельных не обойдут лимиты 3 и 300.
		if err := tx.Exec("SELECT pg_advisory_xact_lock(?::int, ?::int)", photoLockSpace, int32(orgID)).Error; err != nil {
			return err
		}
		res := tx.Where("id = ?", up.ID).Delete(&models.RecipePhotoUpload{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 { // ту же загрузку уже подтвердили
			return gorm.ErrRecordNotFound
		}
		var err error
		if nRecipe, nHome, err = photoCounts(tx, orgID, id); err != nil {
			return err
		}
		if nRecipe >= MaxPhotosPerRecipe || nHome >= MaxPhotosPerHome {
			return errPhotoLimit // откат: загрузка остаётся, можно удалить старое фото и подтвердить снова
		}
		var next int
		if err := tx.Raw("SELECT COALESCE(MAX(position), -1) + 1 FROM recipe_photos WHERE organization_id = ? AND recipe_id = ?",
			orgID, id).Row().Scan(&next); err != nil {
			return err
		}
		photo = models.RecipePhoto{OrganizationID: orgID, RecipeID: id, Key: up.Key, ThumbKey: up.ThumbKey,
			Width: up.Width, Height: up.Height, Bytes: full.Size, Position: next, CreatedByID: up.CreatedByID}
		return tx.Create(&photo).Error
	})
	switch {
	case errors.Is(err, errPhotoLimit):
		limitsError(c, nRecipe, nHome)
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

// photoLockSpace — первая половина ключа pg_advisory_xact_lock для фото (вторая — дом).
const photoLockSpace = 7301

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
