// Package photoimport — разовая загрузка готовых картинок в рецепты одного дома (фото из курса для дома владелицы,
// cmd/photos-import, docs/ops/photos.md). Картинка уменьшается и пережимается в JPEG здесь же, кладётся в бакет
// с тем же устройством ключей и записывается тем же путём с лимитами, что и фото из приложения (recipephoto.Add).
// Событий аналитики нет: это не действие человека в приложении.
package photoimport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	_ "image/png" // PNG из курса
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // WebP со страниц сайтов

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/photostore"
	"podlevskikh/awesomeProject/internal/recipephoto"
)

const (
	FullSide    = 1600 // длинная сторона фото, как в приложении
	ThumbSide   = 400  // длинная сторона миниатюры
	Quality     = 80
	maxFileSize = 50 << 20 // исходный файл
	maxPixels   = 100_000_000
	maxPhoto    = 5 << 20 // как у фото из приложения
	maxThumb    = 1 << 20
)

// Entry — строка манифеста: какой рецепт и какой файл (путь от папки манифеста или абсолютный).
type Entry struct {
	RecipeID uint   `json:"recipe_id"`
	File     string `json:"file"`
}

// LoadManifest — JSON-массив Entry; пути файлов — от папки манифеста.
func LoadManifest(path string) ([]Entry, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var es []Entry
	if err := json.Unmarshal(raw, &es); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	dir := filepath.Dir(path)
	for i := range es {
		if es[i].RecipeID == 0 || strings.TrimSpace(es[i].File) == "" {
			return nil, fmt.Errorf("manifest: строка %d — нужны recipe_id и file", i+1)
		}
		if !filepath.IsAbs(es[i].File) {
			es[i].File = filepath.Join(dir, es[i].File)
		}
	}
	return es, nil
}

// Options — что делать.
type Options struct {
	OrgID   uint
	Entries []Entry
	Apply   bool // false — только проверить и посчитать (ничего не пишет ни в базу, ни в бакет)
	Replace bool // у рецепта уже есть фото — заменить их (без флага такой рецепт пропускается)
}

// Report — номера рецептов по итогу (без ключей, ссылок и названий).
type Report struct {
	Added     []uint // записано (в пробном прогоне — было бы записано)
	Replaced  []uint // у этих рецептов старые фото убраны
	HasPhotos []uint // пропущены: фото уже есть, а --replace нет
	NotInHome []uint // рецепта нет в этом доме
	BadFile   []uint // файл не прочитался или это не картинка
	Limit     []uint // упёрлись в 3 на рецепт или 300 на дом
	Failed    []uint // сбой бакета или базы
}

// Process — картинка → JPEG фото (длинная сторона до 1600) и миниатюра (до 400), качество 80, без метаданных:
// кодировщик JPEG пишет только пиксели. Прозрачное — на белом. Меньше не увеличиваем.
func Process(data []byte) (full, thumb []byte, w, h int, err error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, nil, 0, 0, err
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width*cfg.Height > maxPixels {
		return nil, nil, 0, 0, errors.New("image too large")
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, nil, 0, 0, err
	}
	fullImg := scale(src, FullSide)
	if full, err = encode(fullImg); err != nil {
		return nil, nil, 0, 0, err
	}
	if thumb, err = encode(scale(src, ThumbSide)); err != nil {
		return nil, nil, 0, 0, err
	}
	if len(full) > maxPhoto || len(thumb) > maxThumb {
		return nil, nil, 0, 0, errors.New("encoded photo too big")
	}
	b := fullImg.Bounds()
	return full, thumb, b.Dx(), b.Dy(), nil
}

func scale(src image.Image, side int) image.Image {
	sb := src.Bounds()
	w, h := sb.Dx(), sb.Dy()
	if long := max(w, h); long > side {
		w, h = max(1, w*side/long), max(1, h*side/long)
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, sb, draw.Over, nil)
	return dst
}

func encode(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: Quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Run проходит манифест. Рецепт, у которого фото уже были до запуска, пропускается (или, с Replace, его старые фото
// заменяются новыми — убираются вместе с первой новой записью). Несколько строк на один рецепт — несколько фото.
// Ошибка — только если не прочитать базу; остальное — в Report.
func Run(ctx context.Context, db *gorm.DB, store photostore.Store, opt Options) (Report, error) {
	var r Report
	if opt.OrgID == 0 {
		return r, errors.New("org is required")
	}
	if store == nil && opt.Apply {
		return r, errors.New("photo storage is not configured (PHOTOS_*)")
	}
	inHome := map[uint]bool{}
	var ids []uint
	if err := db.Model(&models.Recipe{}).Where("organization_id = ?", opt.OrgID).Pluck("id", &ids).Error; err != nil {
		return r, err
	}
	for _, id := range ids {
		inHome[id] = true
	}
	had := map[uint]int64{}
	var rows []struct {
		RecipeID uint
		N        int64
	}
	if err := db.Raw("SELECT recipe_id, count(*) AS n FROM recipe_photos WHERE organization_id = ? GROUP BY recipe_id", opt.OrgID).
		Scan(&rows).Error; err != nil {
		return r, err
	}
	var homeCount int64
	for _, x := range rows {
		had[x.RecipeID] = x.N
		homeCount += x.N
	}
	cleared := map[uint]bool{} // у рецепта уже убрали старые фото (Replace)
	counts := map[uint]int64{} // пробный прогон: сколько фото у рецепта стало бы
	for id, n := range had {
		counts[id] = n
	}

	for _, e := range opt.Entries {
		rid := e.RecipeID
		switch {
		case !inHome[rid]:
			r.NotInHome = append(r.NotInHome, rid)
			continue
		case had[rid] > 0 && !opt.Replace:
			r.HasPhotos = append(r.HasPhotos, rid)
			continue
		}
		data, err := readFile(e.File)
		if err != nil {
			r.BadFile = append(r.BadFile, rid)
			continue
		}
		full, thumb, w, h, err := Process(data)
		if err != nil {
			r.BadFile = append(r.BadFile, rid)
			continue
		}
		replace := opt.Replace && had[rid] > 0 && !cleared[rid]
		if !opt.Apply {
			// Пробный прогон: те же лимиты по числам до запуска и уже «записанному» в этом прогоне.
			cnt, home := counts[rid], homeCount
			if replace {
				home, cnt = home-cnt, 0
			}
			if cnt >= recipephoto.MaxPerRecipe || home >= recipephoto.MaxPerHome {
				r.Limit = append(r.Limit, rid)
				continue
			}
			if replace {
				cleared[rid] = true
				r.Replaced = append(r.Replaced, rid)
			}
			counts[rid], homeCount = cnt+1, home+1
			r.Added = append(r.Added, rid)
			continue
		}

		key, thumbKey := photostore.NewKeys(opt.OrgID, rid)
		if err := upload(ctx, store, key, full); err != nil {
			r.Failed = append(r.Failed, rid)
			continue
		}
		if err := upload(ctx, store, thumbKey, thumb); err != nil {
			drop(store, key)
			r.Failed = append(r.Failed, rid)
			continue
		}
		var oldKeys []string
		p := models.RecipePhoto{OrganizationID: opt.OrgID, RecipeID: rid, Key: key, ThumbKey: thumbKey, Width: w, Height: h,
			Bytes: int64(len(full))}
		err = recipephoto.Add(db, &p, func(tx *gorm.DB) error {
			if !replace {
				return nil
			}
			var old []models.RecipePhoto
			if err := tx.Where("organization_id = ? AND recipe_id = ?", opt.OrgID, rid).Find(&old).Error; err != nil {
				return err
			}
			for _, o := range old {
				oldKeys = append(oldKeys, o.Key, o.ThumbKey)
			}
			return tx.Where("organization_id = ? AND recipe_id = ?", opt.OrgID, rid).Delete(&models.RecipePhoto{}).Error
		})
		if err != nil {
			drop(store, key, thumbKey)
			if errors.Is(err, recipephoto.ErrRecipeFull) || errors.Is(err, recipephoto.ErrHomeFull) {
				r.Limit = append(r.Limit, rid)
			} else {
				r.Failed = append(r.Failed, rid)
			}
			continue
		}
		if replace {
			cleared[rid] = true
			r.Replaced = append(r.Replaced, rid)
			drop(store, oldKeys...) // не удалилось — уберёт ночная уборка
		}
		r.Added = append(r.Added, rid)
	}
	return r, nil
}

func readFile(path string) ([]byte, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || st.Size() > maxFileSize {
		return nil, errors.New("not a regular file or too big")
	}
	return os.ReadFile(path)
}

func upload(ctx context.Context, store photostore.Store, key string, data []byte) error {
	c, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	return store.Upload(c, key, photostore.JPEG, data)
}

func drop(store photostore.Store, keys ...string) {
	c, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, k := range keys {
		_ = store.Delete(c, k)
	}
}

// Lines — отчёт для печати: числа и номера рецептов, без ключей и ссылок.
func (r Report) Lines(apply bool) []string {
	verb := "записано"
	if !apply {
		verb = "будет записано (пробный прогон, ничего не записано)"
	}
	var out []string
	for _, x := range []struct {
		what string
		ids  []uint
	}{
		{verb, r.Added}, {"заменены старые фото у рецептов", r.Replaced}, {"пропущено: фото уже есть (нужен --replace)", r.HasPhotos},
		{"пропущено: рецепта нет в этом доме", r.NotInHome}, {"пропущено: файл не картинка или не читается", r.BadFile},
		{"пропущено: лимит 3 на рецепт или 300 на дом", r.Limit}, {"сбой бакета или базы", r.Failed},
	} {
		out = append(out, fmt.Sprintf("%s: %d%s", x.what, len(x.ids), idList(x.ids)))
	}
	return out
}

func idList(ids []uint) string {
	if len(ids) == 0 {
		return ""
	}
	s := append([]uint(nil), ids...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	parts := make([]string, len(s))
	for i, id := range s {
		parts[i] = fmt.Sprint(id)
	}
	return " — рецепты " + strings.Join(parts, ", ")
}
