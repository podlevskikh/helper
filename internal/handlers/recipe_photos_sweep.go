package handlers

import (
	"context"
	"log"
	"strconv"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/photostore"
)

// PhotoSweep — что убрала ночная уборка фото (только числа).
type PhotoSweep struct {
	Uploads, Orphans, Objects, Failed int
}

// photoSweepAge — моложе этого файлы в бакете не трогаем: их могут прямо сейчас загружать или подтверждать.
const photoSweepAge = 24 * time.Hour

// bucketNotOurs — похоже, что база сервера — не та, что у бакета: из старых (старше суток) фото базы в бакете нет и
// половины, или в базе фото нет совсем, а файлов в бакете много. Файлы, положенные кем-то, на это не влияют.
func bucketNotOurs(db *gorm.DB, objects []photostore.Object) (bool, string) {
	inBucket := make(map[string]bool, len(objects))
	for _, o := range objects {
		inBucket[o.Key] = true
	}
	var keys []string
	if err := db.Raw("SELECT key FROM recipe_photos WHERE created_at < ? ORDER BY id DESC LIMIT 200",
		time.Now().Add(-photoSweepAge)).Scan(&keys).Error; err != nil {
		return true, "не прочитать фото базы"
	}
	if len(keys) == 0 {
		var n int64
		if err := db.Raw("SELECT count(*) FROM recipe_photos").Scan(&n).Error; err != nil {
			return true, "не прочитать фото базы"
		}
		if n == 0 && len(objects) > 200 {
			return true, "в базе нет фото, а в бакете файлов " + strconv.Itoa(len(objects))
		}
		return false, ""
	}
	found := 0
	for _, k := range keys {
		if inBucket[k] {
			found++
		}
	}
	if found*2 < len(keys) {
		return true, "из " + strconv.Itoa(len(keys)) + " фото базы в бакете " + strconv.Itoa(found)
	}
	return false, ""
}

// RunPhotoSweep — раз в сутки на ведущем сервере (cmd/server):
//
//	(a) начатые и не подтверждённые за час загрузки — строки и их файлы (это же — каждый час, RunPhotoUploadSweep);
//	(b) фото рецептов, которых больше нет (удалили карточкой, через ИИ, отменой загрузки, с домом или аккаунтом), — строки и файлы;
//	(c) файлы под org/, на которые не ссылается ни одна строка, старше суток.
//
// Бакета нет — ничего не делает. Строки удаляются раньше файлов: файл, который не удалось удалить, найдёт пункт (c).
func RunPhotoSweep(db *gorm.DB, store photostore.Store, now time.Time) PhotoSweep {
	var r PhotoSweep
	if store == nil {
		return r
	}
	drop := func(keys []string) {
		ok := deleteObjects(store, keys...)
		r.Failed += len(keys) - ok
	}

	// (a)
	r.Uploads, r.Failed = RunPhotoUploadSweep(db, store, now)

	// (b) пачками до конца: удалённые рецепты не должны копиться быстрее, чем их убирают.
	for i := 0; i < 200; i++ {
		var orphans []models.RecipePhoto
		if err := db.Raw(`SELECT * FROM recipe_photos p WHERE NOT EXISTS
			(SELECT 1 FROM recipes r WHERE r.id = p.recipe_id AND r.organization_id = p.organization_id) LIMIT 5000`).
			Scan(&orphans).Error; err != nil {
			log.Printf("photo sweep: orphans: %v", err)
			break
		}
		if len(orphans) == 0 {
			break
		}
		var ids []uint
		var keys []string
		for _, p := range orphans {
			ids = append(ids, p.ID)
			keys = append(keys, p.Key, p.ThumbKey)
		}
		if err := db.Where("id IN ?", ids).Delete(&models.RecipePhoto{}).Error; err != nil {
			log.Printf("photo sweep: orphans: %v", err)
			break
		}
		r.Orphans += len(orphans)
		drop(keys)
	}

	// (c) Список бакета — до списка строк: файл, загруженный между двумя запросами, моложе суток и не тронут.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	objects, err := store.List(ctx, "org/")
	if err != nil {
		log.Printf("photo sweep: list: %v", err)
	} else {
		known := map[string]bool{}
		for _, q := range []string{
			// Сначала загрузки: подтверждение между запросами переносит ключ из загрузок в фото — увидим его хоть где-то.
			"SELECT key FROM recipe_photo_uploads UNION ALL SELECT thumb_key FROM recipe_photo_uploads",
			"SELECT key FROM recipe_photos UNION ALL SELECT thumb_key FROM recipe_photos",
		} {
			var keys []string
			if err := db.Raw(q).Scan(&keys).Error; err != nil {
				log.Printf("photo sweep: keys: %v", err)
				return r // без полного списка строк удалять файлы нельзя
			}
			for _, k := range keys {
				known[k] = true
			}
		}
		var stray []string
		for _, o := range objects {
			if !known[o.Key] && !o.Modified.IsZero() && o.Modified.Before(now.Add(-photoSweepAge)) {
				stray = append(stray, o.Key)
			}
		}
		// Предохранитель от чужой базы (копия, другой сервер с ключами этого бакета): у такой базы фото в бакете нет.
		// Признак — не число «ничьих» файлов (его может накрутить кто угодно), а то, что фото из базы в бакете не нашлись.
		if wrong, why := bucketNotOurs(db, objects); wrong {
			log.Printf("photo sweep: лишние файлы не удаляю — %s (проверить, та ли база у сервера)", why)
			stray = nil
		}
		ok := deleteObjects(store, stray...)
		r.Objects, r.Failed = ok, r.Failed+len(stray)-ok
	}
	log.Printf("photo sweep: загрузки %d, фото без рецепта %d, лишние файлы %d, не удалось удалить файлов %d",
		r.Uploads, r.Orphans, r.Objects, r.Failed)
	return r
}

// photoSweepBatch — сколько начатых загрузок удаляем за один запрос.
const photoSweepBatch = 500

// RunPhotoUploadSweep — каждый час на ведущем сервере: начатые загрузки старше photoUploadTTL, пачками, пока не кончатся.
// Файлы удаляем только у строк, которые удалил сам запрос (RETURNING): загрузку, которую в ту же секунду подтвердили,
// не трогаем. Бакета нет — ничего не делает.
func RunPhotoUploadSweep(db *gorm.DB, store photostore.Store, now time.Time) (uploads, failed int) {
	if store == nil {
		return 0, 0
	}
	cutoff := now.Add(-photoUploadTTL)
	for i := 0; i < 1000; i++ {
		var rows []struct{ Key, ThumbKey string }
		if err := db.Raw(`DELETE FROM recipe_photo_uploads WHERE created_at < ? AND id IN
			(SELECT id FROM recipe_photo_uploads WHERE created_at < ? ORDER BY created_at LIMIT ?)
			RETURNING key, thumb_key`, cutoff, cutoff, photoSweepBatch).Scan(&rows).Error; err != nil {
			log.Printf("photo sweep: uploads: %v", err)
			break
		}
		if len(rows) == 0 {
			break
		}
		keys := make([]string, 0, 2*len(rows))
		for _, x := range rows {
			keys = append(keys, x.Key, x.ThumbKey)
		}
		uploads += len(rows)
		failed += len(keys) - deleteObjects(store, keys...)
	}
	return uploads, failed
}
