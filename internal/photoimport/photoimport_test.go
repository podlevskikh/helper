package photoimport

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/database"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/photostore"
)

// PHOTO-14: разовая загрузка фото из курса (cmd/photos-import).

func testDB(t *testing.T) *gorm.DB {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("REQUIRE_DB") == "1" {
			t.Fatal("TEST_DATABASE_URL не задан, а REQUIRE_DB=1")
		}
		t.Skip("TEST_DATABASE_URL не задан")
	}
	if err := database.Initialize(url); err != nil {
		t.Fatal(err)
	}
	db := database.DB
	t.Cleanup(func() {
		if s, err := db.DB(); err == nil {
			_ = s.Close()
		}
	})
	return db
}

func uniq() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func home(t *testing.T, db *gorm.DB) uint {
	t.Helper()
	u := models.User{Email: "imp-" + uniq() + "@test.local", PasswordHash: "x", Name: "Импорт"}
	if err := db.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	o := models.Organization{Name: "Дом импорта", OwnerUserID: u.ID}
	if err := db.Create(&o).Error; err != nil {
		t.Fatal(err)
	}
	return o.ID
}

func recipe(t *testing.T, db *gorm.DB, org uint) uint {
	t.Helper()
	r := models.Recipe{OrganizationID: org, Name: "Рецепт " + uniq()}
	if err := db.Create(&r).Error; err != nil {
		t.Fatal(err)
	}
	return r.ID
}

func writePNG(t *testing.T, path string, w, h int) {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.NRGBA{uint8(x), uint8(y), 120, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeJPEG(t *testing.T, path string, w, h int) {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h)), nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func photos(db *gorm.DB, rid uint) []models.RecipePhoto {
	var ps []models.RecipePhoto
	db.Where("recipe_id = ?", rid).Order("position").Find(&ps)
	return ps
}

func TestImport(t *testing.T) {
	db := testDB(t)
	org, other := home(t, db), home(t, db)
	big, small, full, has, foreign := recipe(t, db, org), recipe(t, db, org), recipe(t, db, org), recipe(t, db, org), recipe(t, db, other)
	db.Create(&models.RecipePhoto{OrganizationID: org, RecipeID: has, Key: "org/old.jpg", ThumbKey: "org/old_thumb.jpg"})

	dir := t.TempDir()
	writePNG(t, filepath.Join(dir, "big.png"), 3000, 2000)
	writeJPEG(t, filepath.Join(dir, "small.jpg"), 800, 600)
	if err := os.WriteFile(filepath.Join(dir, "bad.png"), []byte("not an image"), 0o600); err != nil {
		t.Fatal(err)
	}
	var es []Entry
	add := func(rid uint, file string) { es = append(es, Entry{RecipeID: rid, File: file}) }
	add(big, "big.png")
	add(small, "small.jpg")
	for i := 0; i < 4; i++ { // четвёртое — сверх 3 на рецепт
		add(full, "small.jpg")
	}
	add(has, "small.jpg")
	add(foreign, "small.jpg")
	add(small, "bad.png")
	add(small, "missing.png")
	raw, _ := json.Marshal(es)
	man := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(man, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := LoadManifest(man)
	if err != nil || entries[0].File != filepath.Join(dir, "big.png") {
		t.Fatalf("манифест: %v %v", entries, err)
	}

	f := photostore.NewFake()
	countRows := func() int64 {
		var n int64
		db.Model(&models.RecipePhoto{}).Where("organization_id = ?", org).Count(&n)
		return n
	}

	// Пробный прогон: ничего не пишет, отчёт — как у настоящего.
	rep, err := Run(context.Background(), db, f, Options{OrgID: org, Entries: entries})
	if err != nil {
		t.Fatal(err)
	}
	if countRows() != 1 || len(f.Keys()) != 0 {
		t.Fatalf("пробный прогон записал: строк %d, файлов %d", countRows(), len(f.Keys()))
	}
	check := func(name string, rep Report) {
		t.Helper()
		if len(rep.Added) != 5 || len(rep.Limit) != 1 || rep.Limit[0] != full || fmt.Sprint(rep.HasPhotos) != fmt.Sprint([]uint{has}) ||
			fmt.Sprint(rep.NotInHome) != fmt.Sprint([]uint{foreign}) || len(rep.BadFile) != 2 || len(rep.Failed) != 0 {
			t.Errorf("%s: %+v", name, rep)
		}
	}
	check("пробный прогон", rep)

	// Запись.
	rep, err = Run(context.Background(), db, f, Options{OrgID: org, Entries: entries, Apply: true})
	if err != nil {
		t.Fatal(err)
	}
	check("запись", rep)
	bp := photos(db, big)
	if len(bp) != 1 || bp[0].Width != 1600 || bp[0].Height != 1066 || bp[0].CreatedByID != nil {
		t.Fatalf("большое фото: %+v", bp)
	}
	if sp := photos(db, small); len(sp) != 1 || sp[0].Width != 800 || sp[0].Height != 600 {
		t.Errorf("маленькое не увеличиваем: %+v", sp)
	}
	if fp := photos(db, full); len(fp) != 3 || fp[2].Position != 2 {
		t.Errorf("3 на рецепт: %+v", fp)
	}
	if len(photos(db, foreign)) != 0 || len(photos(db, has)) != 1 {
		t.Error("тронут рецепт чужого дома или рецепт с фото")
	}
	body, th := f.Content(bp[0].Key), f.Content(bp[0].ThumbKey)
	if !photostore.IsJPEG(body) || bytes.Contains(body, []byte("Exif")) {
		t.Error("фото не JPEG или с EXIF")
	}
	if cfg, err := jpeg.DecodeConfig(bytes.NewReader(th)); err != nil || cfg.Width != 400 || cfg.Height != 266 {
		t.Errorf("миниатюра: %+v %v", cfg, err)
	}
	if want := fmt.Sprintf("org/%d/recipes/%d/", org, big); len(bp[0].Key) <= len(want) || bp[0].Key[:len(want)] != want {
		t.Errorf("ключ: %s", bp[0].Key)
	}
	if n := countRows(); n != 1+5 {
		t.Errorf("строк: %d", n)
	}
	var events int64
	db.Model(&models.AppEvent{}).Where("name = ? AND organization_id = ?", "recipe_photo_added", org).Count(&events)
	if events != 0 {
		t.Errorf("событий recipe_photo_added: %d", events)
	}

	// Замена: у рецепта с фото старые уходят, новые встают с позиции 0.
	f.Put("org/old.jpg", 1, "image/jpeg")
	rep, err = Run(context.Background(), db, f, Options{OrgID: org, Entries: []Entry{{has, filepath.Join(dir, "small.jpg")},
		{has, filepath.Join(dir, "big.png")}}, Apply: true, Replace: true})
	if err != nil || len(rep.Added) != 2 || fmt.Sprint(rep.Replaced) != fmt.Sprint([]uint{has}) {
		t.Fatalf("замена: %+v %v", rep, err)
	}
	if hp := photos(db, has); len(hp) != 2 || hp[0].Key == "org/old.jpg" || hp[0].Position != 0 || hp[1].Position != 1 {
		t.Errorf("после замены: %+v", hp)
	}
	if f.Has("org/old.jpg") {
		t.Error("старый файл не удалён")
	}

	// Без бакета записать нельзя; чужой дом — рецепты пропускаются.
	if _, err := Run(context.Background(), db, nil, Options{OrgID: org, Entries: entries, Apply: true}); err == nil {
		t.Error("запись без бакета")
	}
	rep, _ = Run(context.Background(), db, f, Options{OrgID: other, Entries: []Entry{{big, filepath.Join(dir, "big.png")}}, Apply: true})
	if fmt.Sprint(rep.NotInHome) != fmt.Sprint([]uint{big}) || len(rep.Added) != 0 {
		t.Errorf("рецепт чужого дома: %+v", rep)
	}
	for _, l := range rep.Lines(true) {
		if bytes.Contains([]byte(l), []byte("org/")) || bytes.Contains([]byte(l), []byte("http")) {
			t.Errorf("в отчёте ключи или ссылки: %s", l)
		}
	}
}

// Дом на 300 фото: запись упирается в лимит дома, и в пробном прогоне тоже.
func TestImportHomeLimit(t *testing.T) {
	db := testDB(t)
	org := home(t, db)
	rid := recipe(t, db, org)
	other := recipe(t, db, org)
	rows := make([]models.RecipePhoto, 0, 299)
	for i := 0; i < 299; i++ {
		rows = append(rows, models.RecipePhoto{OrganizationID: org, RecipeID: other, Key: fmt.Sprintf("k%d", i), ThumbKey: "t"})
	}
	if err := db.CreateInBatches(&rows, 100).Error; err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeJPEG(t, filepath.Join(dir, "a.jpg"), 100, 100)
	es := []Entry{{rid, filepath.Join(dir, "a.jpg")}, {rid, filepath.Join(dir, "a.jpg")}}
	f := photostore.NewFake()
	for _, apply := range []bool{false, true} {
		rep, err := Run(context.Background(), db, f, Options{OrgID: org, Entries: es, Apply: apply})
		if err != nil || len(rep.Added) != 1 || len(rep.Limit) != 1 {
			t.Errorf("apply=%v: %+v %v", apply, rep, err)
		}
	}
	if len(f.Keys()) != 2 {
		t.Errorf("файлов в бакете: %d (отказанное фото должно удалиться)", len(f.Keys()))
	}
}
