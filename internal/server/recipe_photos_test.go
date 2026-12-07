package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/handlers"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/photostore"
	"podlevskikh/awesomeProject/internal/scheduler"
)

// Фото готового блюда в рецепте (docs/work/recipe-photos/PRD.md во фронте). Бакет — photostore.Fake.

func newPhotoEnv(t *testing.T) (*env, *photostore.Fake) {
	t.Helper()
	e := newEnv(t, 1000)
	f := photostore.NewFake()
	e.r = NewRouter(Deps{DB: e.db, Sched: scheduler.NewScheduler(e.db), Photos: f})
	return e, f
}

const okPhoto, okThumb = 250_000, 30_000

func photoRecipe(e *env, org uint, name string) uint {
	r := models.Recipe{OrganizationID: org, Name: name}
	if err := e.db.Create(&r).Error; err != nil {
		e.t.Fatal(err)
	}
	return r.ID
}

// startUpload — POST …/photos/uploads; ответ и строка загрузки (ключи файлов).
func startUpload(e *env, a acct, recipe uint, bytes, thumb int) (*httptest.ResponseRecorder, models.RecipePhotoUpload) {
	e.t.Helper()
	w := e.do(req{method: "POST", path: fmt.Sprintf("/admin/api/recipes/%d/photos/uploads", recipe), token: a.Token, org: a.Org,
		body: map[string]any{"bytes": bytes, "thumb_bytes": thumb, "width": 1600, "height": 1200}})
	var up models.RecipePhotoUpload
	if w.Code == 200 {
		id, _ := e.json(w)["upload_id"].(string)
		e.db.Where("id = ?", id).First(&up)
	}
	return w, up
}

// addPhoto — загрузка, файлы «легли» в бакет, подтверждение. Ответ подтверждения.
func addPhoto(e *env, f *photostore.Fake, a acct, recipe uint, source string) *httptest.ResponseRecorder {
	e.t.Helper()
	w, up := startUpload(e, a, recipe, okPhoto, okThumb)
	if w.Code != 200 {
		e.t.Fatalf("загрузка: %d %s", w.Code, w.Body.String())
	}
	f.Put(up.Key, okPhoto, "image/jpeg")
	f.Put(up.ThumbKey, okThumb, "image/jpeg")
	return confirm(e, a, recipe, up.ID, source)
}

func confirm(e *env, a acct, recipe uint, uploadID, source string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.do(req{method: "POST", path: fmt.Sprintf("/admin/api/recipes/%d/photos", recipe), token: a.Token, org: a.Org,
		body: map[string]any{"upload_id": uploadID, "source": source}})
}

func photosOf(t *testing.T, m map[string]any) []map[string]any {
	t.Helper()
	raw, ok := m["photos"].([]any)
	if !ok {
		t.Fatalf("нет массива photos: %v", m)
	}
	var out []map[string]any
	for _, p := range raw {
		out = append(out, p.(map[string]any))
	}
	return out
}

// PHOTO-04, ANL-22: загрузка и подтверждение, порядок, три ответа с рецептом, удаление, событие recipe_photo_added.
func TestRecipePhotosFlow(t *testing.T) {
	e, f := newPhotoEnv(t)
	o := e.owner("photo")
	h := e.member(o, "helper", "photo")
	rid := photoRecipe(e, o.Org, "Плов")

	w, up := startUpload(e, h, rid, okPhoto, okThumb)
	e.expect("помощник начинает загрузку", w, 200)
	m := e.json(w)
	id, _ := m["upload_id"].(string)
	if len(id) < 22 || up.ID != id || up.RecipeID != rid || up.OrganizationID != o.Org {
		t.Fatalf("загрузка: %v %+v", m, up)
	}
	if hd, _ := m["headers"].(map[string]any); hd["Content-Type"] != "image/jpeg" {
		t.Errorf("headers: %v", m["headers"])
	}
	prefix := fmt.Sprintf("org/%d/recipes/%d/", o.Org, rid)
	if !strings.HasPrefix(up.Key, prefix) || up.ThumbKey != strings.TrimSuffix(up.Key, ".jpg")+"_thumb.jpg" {
		t.Errorf("ключи: %s %s", up.Key, up.ThumbKey)
	}
	if p := f.Presigned[up.Key]; p.Size != okPhoto || p.ContentType != "image/jpeg" || !strings.Contains(m["url"].(string), up.Key) ||
		!strings.Contains(m["url"].(string), "ttl=300") {
		t.Errorf("ссылка на фото: %v %+v", m["url"], p)
	}
	if p := f.Presigned[up.ThumbKey]; p.Size != okThumb || !strings.Contains(m["thumb_url"].(string), up.ThumbKey) {
		t.Errorf("ссылка на миниатюру: %v %+v", m["thumb_url"], p)
	}
	// Подтвердить до загрузки файлов — 400 upload_missing; загрузка остаётся.
	w = confirm(e, h, rid, id, "camera")
	if w.Code != 400 || e.json(w)["code"] != "upload_missing" {
		t.Fatalf("без файлов: %d %s", w.Code, w.Body.String())
	}
	f.Put(up.Key, okPhoto, "image/jpeg")
	f.Put(up.ThumbKey, okThumb, "image/jpeg")
	w = confirm(e, h, rid, id, "camera")
	e.expect("подтверждение", w, 201)
	first := e.json(w)
	// Фото — под новым ключом в той же папке (PHOTO-24); файлы загрузки удалены.
	if first["position"] != 0.0 || first["width"] != 1600.0 || first["height"] != 1200.0 || first["id"] == nil ||
		!strings.Contains(first["url"].(string), prefix) || strings.Contains(first["url"].(string), up.Key) ||
		!strings.Contains(first["thumb_url"].(string), "_thumb.jpg") || !strings.Contains(first["url"].(string), "ttl=3600") {
		t.Fatalf("фото: %v", first)
	}
	if f.Has(up.Key) || f.Has(up.ThumbKey) {
		t.Error("файлы загрузки остались")
	}
	if n := e.db.Model(&models.RecipePhotoUpload{}).Where("id = ? AND done_at IS NOT NULL", id).Find(&[]models.RecipePhotoUpload{}).RowsAffected; n != 1 {
		t.Error("строка загрузки без отметки «завершена» (PHOTO-27)")
	}
	e.expect("повторное подтверждение", confirm(e, h, rid, id, "camera"), 404)
	e.expect("второе фото", addPhoto(e, f, o, rid, "library"), 201)
	third := e.json(addPhoto(e, f, o, rid, "weird-source"))
	if third["position"] != 2.0 {
		t.Fatalf("третье фото: %v", third)
	}

	// Четвёртое — нельзя ни начать, ни подтвердить.
	w, _ = startUpload(e, o, rid, okPhoto, okThumb)
	if w.Code != 409 || e.json(w)["code"] != "recipe_full" {
		t.Fatalf("четвёртое фото: %d %s", w.Code, w.Body.String())
	}

	// Три ответа с рецептом — фото по порядку.
	check := func(name string, m map[string]any) {
		t.Helper()
		ps := photosOf(t, m)
		if len(ps) != 3 || ps[0]["id"] != first["id"] || ps[2]["id"] != third["id"] || ps[1]["position"] != 1.0 {
			t.Errorf("%s: %v", name, ps)
		}
	}
	check("карточка", e.json(e.do(req{method: "GET", path: fmt.Sprintf("/admin/api/recipes/%d", rid), token: h.Token, org: o.Org})))
	check("помощник", e.json(e.do(req{method: "GET", path: fmt.Sprintf("/helper/api/recipes/%d", rid), token: h.Token, org: o.Org})))
	w = e.do(req{method: "GET", path: "/admin/api/recipes", token: h.Token, org: o.Org})
	var list []map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	other := photoRecipe(e, o.Org, "Без фото")
	for _, r := range list {
		if r["id"] == float64(rid) {
			check("список", r)
		}
	}
	w = e.do(req{method: "GET", path: "/admin/api/recipes", token: h.Token, org: o.Org})
	list = nil
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	for _, r := range list {
		if r["id"] == float64(other) && len(photosOf(t, r)) != 0 {
			t.Errorf("рецепт без фото: %v", r["photos"])
		}
	}
	// Правка рецепта отвечает рецептом с фото.
	w = e.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/recipes/%d", rid), token: h.Token, org: o.Org, body: map[string]any{"name": "Плов"}})
	e.expect("правка", w, 200)
	check("правка", e.json(w))

	// Удаление: строка и файлы.
	var p models.RecipePhoto
	e.db.First(&p, uint(first["id"].(float64)))
	w = e.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/recipes/%d/photos/%d", rid, p.ID), token: h.Token, org: o.Org})
	e.expect("удалить фото", w, 204)
	if f.Has(p.Key) || f.Has(p.ThumbKey) {
		t.Error("файлы удалённого фото остались")
	}
	e.expect("удалить ещё раз", e.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/recipes/%d/photos/%d", rid, p.ID), token: h.Token, org: o.Org}), 404)
	// Фото другого рецепта по адресу этого — 404.
	var p2 models.RecipePhoto
	e.db.Where("recipe_id = ?", rid).First(&p2)
	e.expect("фото не этого рецепта", e.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/recipes/%d/photos/%d", other, p2.ID), token: h.Token, org: o.Org}), 404)
	if ps := photosOf(t, e.json(e.do(req{method: "GET", path: fmt.Sprintf("/admin/api/recipes/%d", rid), token: o.Token, org: o.Org}))); len(ps) != 2 {
		t.Errorf("после удаления: %v", ps)
	}

	// ANL-22: recipe_photo_added — только source из списка и роль; без названий, ссылок и номеров рецептов.
	var evs []models.AppEvent
	e.db.Where("name = ? AND organization_id = ?", "recipe_photo_added", o.Org).Order("id").Find(&evs)
	if len(evs) != 3 {
		t.Fatalf("событий recipe_photo_added: %d", len(evs))
	}
	sources := []any{}
	for _, ev := range evs {
		var props map[string]any
		_ = json.Unmarshal([]byte(ev.Props), &props)
		sources = append(sources, props["source"])
		low := strings.ToLower(ev.Props)
		for _, bad := range []string{"плов", "bucket", "org/", "recipe", "url"} {
			if strings.Contains(low, bad) {
				t.Errorf("в событии лишнее (%s): %s", bad, ev.Props)
			}
		}
	}
	if fmt.Sprint(sources) != "[camera library <nil>]" || evs[0].Role != "helper" || evs[1].Role != "owner" {
		t.Errorf("события: source %v, роли %s %s", sources, evs[0].Role, evs[1].Role)
	}
}

// PHOTO-05: размеры и тип — при начале загрузки и после проверки файлов в бакете.
func TestRecipePhotoSizeAndType(t *testing.T) {
	e, f := newPhotoEnv(t)
	o := e.owner("photosize")
	rid := photoRecipe(e, o.Org, "Суп")
	for _, c := range [][2]int{{5*1024*1024 + 1, okThumb}, {okPhoto, 1024*1024 + 1}, {0, okThumb}, {okPhoto, 0}} {
		w, _ := startUpload(e, o, rid, c[0], c[1])
		if w.Code != 413 || e.json(w)["code"] != "too_big" {
			t.Errorf("%v: %d %s", c, w.Code, w.Body.String())
		}
	}
	w, _ := startUpload(e, o, rid, 5*1024*1024, 1024*1024)
	e.expect("ровно 5 МБ и 1 МБ", w, 200)

	for name, put := range map[string]func(up models.RecipePhotoUpload){
		"больше 5 МБ": func(up models.RecipePhotoUpload) {
			f.Put(up.Key, 5*1024*1024+1, "image/jpeg")
			f.Put(up.ThumbKey, okThumb, "image/jpeg")
		},
		"миниатюра больше 1 МБ": func(up models.RecipePhotoUpload) {
			f.Put(up.Key, okPhoto, "image/jpeg")
			f.Put(up.ThumbKey, 1024*1024+1, "image/jpeg")
		},
		"PNG": func(up models.RecipePhotoUpload) {
			f.Put(up.Key, okPhoto, "image/png")
			f.Put(up.ThumbKey, okThumb, "image/jpeg")
		},
	} {
		w, up := startUpload(e, o, rid, okPhoto, okThumb)
		e.expect(name+": начало", w, 200)
		put(up)
		w = confirm(e, o, rid, up.ID, "file")
		if w.Code != 413 || e.json(w)["code"] != "too_big" {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
		if f.Has(up.Key) || f.Has(up.ThumbKey) {
			t.Errorf("%s: файлы не удалены", name)
		}
	}
	var n int64
	e.db.Model(&models.RecipePhoto{}).Where("recipe_id = ?", rid).Count(&n)
	if n != 0 {
		t.Errorf("записались фото: %d", n)
	}
}

// PHOTO-06: загрузка чужого дома, другого рецепта или старше часа — 404 upload_missing; чужой рецепт — 404.
func TestRecipePhotoUploadScope(t *testing.T) {
	e, f := newPhotoEnv(t)
	a := e.owner("photoA")
	b := e.owner("photoB")
	ra := photoRecipe(e, a.Org, "А")
	ra2 := photoRecipe(e, a.Org, "А2")
	rb := photoRecipe(e, b.Org, "Б")
	w, up := startUpload(e, a, ra, okPhoto, okThumb)
	e.expect("начало", w, 200)
	f.Put(up.Key, okPhoto, "image/jpeg")
	f.Put(up.ThumbKey, okThumb, "image/jpeg")

	for name, w := range map[string]*httptest.ResponseRecorder{
		"другой рецепт": confirm(e, a, ra2, up.ID, "camera"),
		"чужой дом":     confirm(e, b, rb, up.ID, "camera"),
		"пусто":         confirm(e, a, ra, "", "camera"),
	} {
		if w.Code != 404 || e.json(w)["code"] != "upload_missing" {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	e.expect("рецепт чужого дома — начать", e.do(req{method: "POST", path: fmt.Sprintf("/admin/api/recipes/%d/photos/uploads", ra), token: b.Token, org: b.Org,
		body: map[string]any{"bytes": okPhoto, "thumb_bytes": okThumb, "width": 1, "height": 1}}), 404)
	e.expect("рецепт чужого дома — подтвердить", confirm(e, b, ra, up.ID, "camera"), 404)

	e.db.Model(&models.RecipePhotoUpload{}).Where("id = ?", up.ID).UpdateColumn("created_at", time.Now().Add(-25*time.Hour))
	if w := confirm(e, a, ra, up.ID, "camera"); w.Code != 404 || e.json(w)["code"] != "upload_missing" {
		t.Errorf("старше суток: %d %s", w.Code, w.Body.String())
	}
	e.db.Model(&models.RecipePhotoUpload{}).Where("id = ?", up.ID).UpdateColumn("created_at", time.Now())
	e.expect("своя загрузка", confirm(e, a, ra, up.ID, "camera"), 201)
	var p models.RecipePhoto
	e.db.Where("recipe_id = ?", ra).First(&p)
	e.expect("удалить фото чужого дома", e.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/recipes/%d/photos/%d", rb, p.ID), token: b.Token, org: b.Org}), 404)
	if !f.Has(p.Key) {
		t.Error("файл чужого дома удалён")
	}
}

// PHOTO-07: 300 фото на дом; лимиты проверяются и при подтверждении, в том числе параллельном.
func TestRecipePhotoLimits(t *testing.T) {
	e, f := newPhotoEnv(t)
	o := e.owner("photolimit")
	rid := photoRecipe(e, o.Org, "Рецепт")
	other := photoRecipe(e, o.Org, "Другой")
	rows := make([]models.RecipePhoto, 0, 299)
	for i := 0; i < 299; i++ {
		rows = append(rows, models.RecipePhoto{OrganizationID: o.Org, RecipeID: other, Key: fmt.Sprintf("k%d", i), ThumbKey: fmt.Sprintf("t%d", i)})
	}
	if err := e.db.CreateInBatches(&rows, 100).Error; err != nil {
		t.Fatal(err)
	}
	// 299 в доме: начать можно двоим, подтвердить — одному.
	_, up1 := startUpload(e, o, rid, okPhoto, okThumb)
	_, up2 := startUpload(e, o, rid, okPhoto, okThumb)
	for _, up := range []models.RecipePhotoUpload{up1, up2} {
		f.Put(up.Key, okPhoto, "image/jpeg")
		f.Put(up.ThumbKey, okThumb, "image/jpeg")
	}
	e.expect("300-е фото", confirm(e, o, rid, up1.ID, "file"), 201)
	w := confirm(e, o, rid, up2.ID, "file")
	if w.Code != 409 || e.json(w)["code"] != "home_full" {
		t.Fatalf("301-е при подтверждении: %d %s", w.Code, w.Body.String())
	}
	if n := e.db.Where("id = ?", up2.ID).Find(&[]models.RecipePhotoUpload{}).RowsAffected; n != 1 {
		t.Error("отказ по лимиту съел загрузку")
	}
	w, _ = startUpload(e, o, rid, okPhoto, okThumb)
	if w.Code != 409 || e.json(w)["code"] != "home_full" {
		t.Fatalf("301-е: %d %s", w.Code, w.Body.String())
	}

	// Параллельно: у рецепта 2 фото, два подтверждения — одно проходит, второе 409 recipe_full.
	e.db.Where("organization_id = ? AND recipe_id = ?", o.Org, other).Delete(&models.RecipePhoto{})
	r2 := photoRecipe(e, o.Org, "Параллельный")
	for i := 0; i < 2; i++ {
		e.expect("фото", addPhoto(e, f, o, r2, "camera"), 201)
	}
	var ups []models.RecipePhotoUpload
	for i := 0; i < 2; i++ {
		_, up := startUpload(e, o, r2, okPhoto, okThumb)
		f.Put(up.Key, okPhoto, "image/jpeg")
		f.Put(up.ThumbKey, okThumb, "image/jpeg")
		ups = append(ups, up)
	}
	codes := make([]int, 2)
	var wg sync.WaitGroup
	for i, up := range ups {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = confirm(e, o, r2, up.ID, "camera").Code
		}()
	}
	wg.Wait()
	if !(codes[0] == 201 && codes[1] == 409 || codes[0] == 409 && codes[1] == 201) {
		t.Errorf("параллельные подтверждения: %v", codes)
	}
	var n int64
	e.db.Model(&models.RecipePhoto{}).Where("recipe_id = ?", r2).Count(&n)
	if n != 3 {
		t.Errorf("фото у рецепта: %d", n)
	}
}

// PHOTO-09: список рецептов — фото всех рецептов одним запросом.
func TestRecipePhotosListOneQuery(t *testing.T) {
	e, f := newPhotoEnv(t)
	o := e.owner("photolist")
	for i := 0; i < 4; i++ {
		rid := photoRecipe(e, o.Org, fmt.Sprintf("Рецепт %d", i))
		e.expect("фото", addPhoto(e, f, o, rid, "camera"), 201)
	}
	var mu sync.Mutex
	queries := 0
	if err := e.db.Callback().Query().After("gorm:query").Register("test:photo_queries", func(db *gorm.DB) {
		if db.Statement.Table == "recipe_photos" {
			mu.Lock()
			queries++
			mu.Unlock()
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer e.db.Callback().Query().Remove("test:photo_queries")
	w := e.do(req{method: "GET", path: "/admin/api/recipes", token: o.Token, org: o.Org})
	e.expect("список", w, 200)
	var list []map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	if len(list) != 4 {
		t.Fatalf("рецептов: %d", len(list))
	}
	for _, r := range list {
		if len(photosOf(t, r)) != 1 {
			t.Errorf("фото: %v", r["photos"])
		}
	}
	if queries != 1 {
		t.Errorf("запросов к recipe_photos: %d, ждали 1", queries)
	}
}

// PHOTO-10: бакет не подключён — рецепты с "photos": [], загрузка — 503 photos_off.
func TestRecipePhotosOff(t *testing.T) {
	e := newEnv(t, 1000)
	o := e.owner("photooff")
	rid := photoRecipe(e, o.Org, "Без бакета")
	e.db.Create(&models.RecipePhoto{OrganizationID: o.Org, RecipeID: rid, Key: "k", ThumbKey: "t"})
	for _, p := range []string{fmt.Sprintf("/admin/api/recipes/%d", rid), fmt.Sprintf("/helper/api/recipes/%d", rid)} {
		w := e.do(req{method: "GET", path: p, token: o.Token, org: o.Org})
		if !strings.Contains(w.Body.String(), `"photos":[]`) {
			t.Errorf("%s: %s", p, w.Body.String())
		}
	}
	w := e.do(req{method: "GET", path: "/admin/api/recipes", token: o.Token, org: o.Org})
	if !strings.Contains(w.Body.String(), `"photos":[]`) || strings.Contains(w.Body.String(), `"photos":null`) {
		t.Errorf("список: %.300s", w.Body.String())
	}
	w = e.do(req{method: "POST", path: "/admin/api/recipes", token: o.Token, org: o.Org, body: map[string]any{"name": "Новый"}})
	if w.Code != 201 || !strings.Contains(w.Body.String(), `"photos":[]`) {
		t.Errorf("создание: %d %.300s", w.Code, w.Body.String())
	}
	w, _ = startUpload(e, o, rid, okPhoto, okThumb)
	if w.Code != 503 || e.json(w)["code"] != "photos_off" {
		t.Errorf("загрузка без бакета: %d %s", w.Code, w.Body.String())
	}
	if w := confirm(e, o, rid, "x", "camera"); w.Code != 503 || e.json(w)["code"] != "photos_off" {
		t.Errorf("подтверждение без бакета: %d %s", w.Code, w.Body.String())
	}
	if r := handlers.RunPhotoSweep(e.db, nil, time.Now()); r != (handlers.PhotoSweep{}) {
		t.Errorf("уборка без бакета: %+v", r)
	}
	var n int64
	e.db.Model(&models.RecipePhoto{}).Where("recipe_id = ?", rid).Count(&n)
	if n != 1 {
		t.Error("уборка без бакета удалила строки")
	}
}

// PHOTO-11: ночная уборка — старые загрузки, фото удалённых рецептов, лишние файлы; свежее не трогает.
func TestRecipePhotoSweep(t *testing.T) {
	e, f := newPhotoEnv(t)
	o := e.owner("photosweep")
	live := photoRecipe(e, o.Org, "Живой")
	gone := photoRecipe(e, o.Org, "Удалим")
	old := time.Now().Add(-25 * time.Hour)
	key := func(r uint, s string) string { return fmt.Sprintf("org/%d/recipes/%d/%s.jpg", o.Org, r, s) }

	mkUpload := func(id string, at time.Time) models.RecipePhotoUpload {
		up := models.RecipePhotoUpload{ID: id + uniq(), OrganizationID: o.Org, RecipeID: live, Key: key(live, id), ThumbKey: key(live, id+"_thumb"),
			Bytes: 1, ThumbBytes: 1, CreatedAt: at}
		e.db.Create(&up)
		f.PutAt(up.Key, 1, "image/jpeg", at)
		f.PutAt(up.ThumbKey, 1, "image/jpeg", at)
		return up
	}
	staleUp := mkUpload("stale", old)
	freshUp := mkUpload("fresh", time.Now())
	mkPhoto := func(r uint, s string) models.RecipePhoto {
		p := models.RecipePhoto{OrganizationID: o.Org, RecipeID: r, Key: key(r, s), ThumbKey: key(r, s+"_thumb")}
		e.db.Create(&p)
		f.PutAt(p.Key, 1, "image/jpeg", old)
		f.PutAt(p.ThumbKey, 1, "image/jpeg", old)
		return p
	}
	livePhoto := mkPhoto(live, "live")
	orphan := mkPhoto(gone, "orphan")
	e.expect("удалить рецепт", e.do(req{method: "DELETE", path: fmt.Sprintf("/admin/api/recipes/%d", gone), token: o.Token, org: o.Org}), 200)
	f.PutAt(key(live, "stray-old"), 1, "image/jpeg", old)
	f.PutAt(key(live, "stray-new"), 1, "image/jpeg", time.Now())
	f.PutAt("other/outside.jpg", 1, "image/jpeg", old) // вне org/ — не наше

	r := handlers.RunPhotoSweep(e.db, f, time.Now())
	if r.Uploads < 1 || r.Orphans < 1 || r.Objects < 1 {
		t.Errorf("уборка: %+v", r)
	}
	exists := func(m any, where string, args ...any) bool {
		return e.db.Model(m).Where(where, args...).Find(&[]map[string]any{}).RowsAffected == 1
	}
	if exists(&models.RecipePhotoUpload{}, "id = ?", staleUp.ID) || f.Has(staleUp.Key) || f.Has(staleUp.ThumbKey) {
		t.Error("старая загрузка осталась")
	}
	if !exists(&models.RecipePhotoUpload{}, "id = ?", freshUp.ID) || !f.Has(freshUp.Key) || !f.Has(freshUp.ThumbKey) {
		t.Error("свежую загрузку убрали")
	}
	if exists(&models.RecipePhoto{}, "id = ?", orphan.ID) || f.Has(orphan.Key) || f.Has(orphan.ThumbKey) {
		t.Error("фото удалённого рецепта осталось")
	}
	if !exists(&models.RecipePhoto{}, "id = ?", livePhoto.ID) || !f.Has(livePhoto.Key) || !f.Has(livePhoto.ThumbKey) {
		t.Error("живое фото убрали")
	}
	if f.Has(key(live, "stray-old")) {
		t.Error("лишний старый файл остался")
	}
	if !f.Has(key(live, "stray-new")) || !f.Has("other/outside.jpg") {
		t.Error("убрали свежий файл или файл вне org/")
	}
}

// PHOTO-13: ИИ-приложение видит только число фото, без ссылок.
func TestRecipePhotosMCPCount(t *testing.T) {
	x := newMCPHome(t, "mcpphoto")
	rid := photoRecipe(x.env, x.o.Org, "Фото-рецепт")
	for i := 0; i < 2; i++ {
		x.db.Create(&models.RecipePhoto{OrganizationID: x.o.Org, RecipeID: rid, Key: fmt.Sprintf("org/secret-%d.jpg", i), ThumbKey: "t"})
	}
	if rec := x.ok("get_recipe", map[string]any{"id": rid}); rec["photos"] != 2.0 {
		t.Errorf("get_recipe: photos = %v", rec["photos"])
	}
	txt, isErr := x.tool(x.tok, "find_recipes", map[string]any{"query": "Фото-рецепт"})
	if isErr || !strings.Contains(txt, `"photos": 2`) || strings.Contains(txt, "secret") {
		t.Errorf("find_recipes: %s", txt)
	}
	if txt, _ := x.tool(x.tok, "get_recipe", map[string]any{"id": rid}); strings.Contains(txt, "secret") || strings.Contains(txt, "http") && strings.Contains(txt, "org/") {
		t.Errorf("get_recipe отдал ключи: %s", txt)
	}
}

// PHOTO-08: не подтверждённых за час загрузок — не больше 6 на рецепт и 30 на дом (409 too_many_pending).
func TestRecipePhotoPendingCap(t *testing.T) {
	e, _ := newPhotoEnv(t)
	o := e.owner("photopending")
	rid := photoRecipe(e, o.Org, "Рецепт")
	for i := 0; i < 6; i++ {
		w, _ := startUpload(e, o, rid, okPhoto, okThumb)
		e.expect(fmt.Sprintf("загрузка %d", i+1), w, 200)
	}
	w, _ := startUpload(e, o, rid, okPhoto, okThumb)
	if w.Code != 409 || e.json(w)["code"] != "too_many_pending" {
		t.Fatalf("7-я загрузка рецепта: %d %s", w.Code, w.Body.String())
	}
	// Загрузки старше часа не считаются.
	e.db.Model(&models.RecipePhotoUpload{}).Where("recipe_id = ?", rid).UpdateColumn("created_at", time.Now().Add(-61*time.Minute))
	w, _ = startUpload(e, o, rid, okPhoto, okThumb)
	e.expect("после часа", w, 200)

	// На дом — 30.
	ups := make([]models.RecipePhotoUpload, 0, 29)
	for i := 0; i < 29; i++ {
		other := photoRecipe(e, o.Org, fmt.Sprintf("Другой %d", i))
		ups = append(ups, models.RecipePhotoUpload{ID: fmt.Sprintf("pend-%d-%s", i, uniq()), OrganizationID: o.Org, RecipeID: other,
			Key: "k", ThumbKey: "t", Bytes: 1, ThumbBytes: 1})
	}
	if err := e.db.Create(&ups).Error; err != nil {
		t.Fatal(err)
	}
	r2 := photoRecipe(e, o.Org, "Тридцать первый")
	w, _ = startUpload(e, o, r2, okPhoto, okThumb)
	if w.Code != 409 || e.json(w)["code"] != "too_many_pending" {
		t.Fatalf("31-я загрузка дома: %d %s", w.Code, w.Body.String())
	}
	// Чужой дом не задет.
	b := e.owner("photopendingB")
	w, _ = startUpload(e, b, photoRecipe(e, b.Org, "Б"), okPhoto, okThumb)
	e.expect("другой дом", w, 200)
}

// PHOTO-05: в файле с типом image/jpeg внутри не JPEG (нет FF D8 FF) — 413 too_big, файлы удалены.
func TestRecipePhotoJPEGSignature(t *testing.T) {
	e, f := newPhotoEnv(t)
	o := e.owner("photomagic")
	rid := photoRecipe(e, o.Org, "Рецепт")
	png := []byte{0x89, 'P', 'N', 'G'}
	for _, which := range []string{"фото", "миниатюра"} {
		w, up := startUpload(e, o, rid, okPhoto, okThumb)
		e.expect(which+": начало", w, 200)
		f.Put(up.Key, okPhoto, "image/jpeg")
		f.Put(up.ThumbKey, okThumb, "image/jpeg")
		if which == "фото" {
			f.SetHead(up.Key, png)
		} else {
			f.SetHead(up.ThumbKey, []byte{0xFF, 0xD8})
		}
		w = confirm(e, o, rid, up.ID, "file")
		if w.Code != 413 || e.json(w)["code"] != "too_big" {
			t.Errorf("%s: %d %s", which, w.Code, w.Body.String())
		}
		if f.Has(up.Key) || f.Has(up.ThumbKey) {
			t.Errorf("%s: файлы не удалены", which)
		}
	}
	e.expect("настоящий JPEG", addPhoto(e, f, o, rid, "file"), 201)
}

// PHOTO-11: ежечасная уборка загрузок — пачками до конца; файлы — только удалённых ею строк.
func TestRecipePhotoUploadSweepBatches(t *testing.T) {
	e, f := newPhotoEnv(t)
	o := e.owner("photobatch")
	rid := photoRecipe(e, o.Org, "Рецепт")
	old := time.Now().Add(-2 * time.Hour)
	tag := uniq()
	var ups []models.RecipePhotoUpload
	for i := 0; i < 1100; i++ {
		k := fmt.Sprintf("org/%d/recipes/%d/b%s-%d", o.Org, rid, tag, i)
		ups = append(ups, models.RecipePhotoUpload{ID: fmt.Sprintf("b%s-%d", tag, i), OrganizationID: o.Org, RecipeID: rid,
			Key: k + ".jpg", ThumbKey: k + "_thumb.jpg", Bytes: 1, ThumbBytes: 1, CreatedAt: old})
		f.PutAt(k+".jpg", 1, "image/jpeg", old)
		f.PutAt(k+"_thumb.jpg", 1, "image/jpeg", old)
	}
	if err := e.db.CreateInBatches(&ups, 200).Error; err != nil {
		t.Fatal(err)
	}
	w, fresh := startUpload(e, o, rid, okPhoto, okThumb)
	e.expect("свежая загрузка", w, 200)
	f.Put(fresh.Key, okPhoto, "image/jpeg")
	// Файл, у которого строки загрузки уже нет (подтвердили), уборка загрузок не трогает.
	keep := fmt.Sprintf("org/%d/recipes/%d/confirmed-%s.jpg", o.Org, rid, tag)
	f.PutAt(keep, 1, "image/jpeg", old)

	n, failed := handlers.RunPhotoUploadSweep(e.db, f, time.Now())
	if n < 1100 || failed != 0 {
		t.Errorf("убрано %d, не удалось %d", n, failed)
	}
	var left int64
	e.db.Model(&models.RecipePhotoUpload{}).Where("id LIKE ?", "b"+tag+"-%").Count(&left)
	if left != 0 {
		t.Errorf("осталось старых загрузок: %d", left)
	}
	if f.Has(ups[0].Key) || f.Has(ups[1099].ThumbKey) {
		t.Error("файлы старых загрузок остались")
	}
	if !f.Has(fresh.Key) || !f.Has(keep) {
		t.Error("уборка тронула свежую загрузку или файл без строки загрузки")
	}
	if w := confirm(e, o, rid, ups[5].ID, "file"); w.Code != 404 {
		t.Errorf("подтвердить убранную: %d", w.Code)
	}
}

// PHOTO-12: дом удалили вместе с аккаунтом — его файлы удаляются сразу (в фоне), чужие — нет.
func TestRecipePhotoHomeDeletionPurge(t *testing.T) {
	e, f := newPhotoEnv(t)
	o := e.owner("photopurge")
	b := e.owner("photopurgeB")
	e.expect("фото", addPhoto(e, f, o, photoRecipe(e, o.Org, "Рецепт"), "camera"), 201)
	e.expect("фото другого дома", addPhoto(e, f, b, photoRecipe(e, b.Org, "Б"), "camera"), 201)
	mine := fmt.Sprintf("org/%d/", o.Org)
	count := func(prefix string) int {
		n := 0
		for _, k := range f.Keys() {
			if strings.HasPrefix(k, prefix) {
				n++
			}
		}
		return n
	}
	if count(mine) != 2 {
		t.Fatalf("файлов дома: %d", count(mine))
	}
	e.expect("удалить аккаунт с домом", e.do(req{method: "DELETE", path: "/auth/me", token: o.Token,
		body: map[string]any{"password": o.Password, "delete_home": true}}), 204)
	deadline := time.Now().Add(5 * time.Second)
	for count(mine) > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if count(mine) != 0 {
		t.Errorf("файлы удалённого дома остались: %d", count(mine))
	}
	if count(fmt.Sprintf("org/%d/", b.Org)) != 2 {
		t.Error("удалены файлы другого дома")
	}
}

// PHOTO-24: подтверждённое фото — копия под новым ключом. Ссылка на запись ещё действует минуты, но по ней
// перезаписывается только файл загрузки, а не фото.
func TestRecipePhotoNoSwapAfterConfirm(t *testing.T) {
	e, f := newPhotoEnv(t)
	o := e.owner("photoswap")
	rid := photoRecipe(e, o.Org, "Борщ")
	w, up := startUpload(e, o, rid, okPhoto, okThumb)
	e.expect("загрузка", w, 200)
	f.Put(up.Key, okPhoto, "image/jpeg")
	f.Put(up.ThumbKey, okThumb, "image/jpeg")
	e.expect("подтверждение", confirm(e, o, rid, up.ID, "camera"), 201)
	var p models.RecipePhoto
	e.db.Where("recipe_id = ?", rid).First(&p)
	if p.Key == up.Key || p.ThumbKey == up.ThumbKey || !strings.HasPrefix(p.Key, fmt.Sprintf("org/%d/recipes/%d/", o.Org, rid)) {
		t.Fatalf("ключи фото: %s %s (загрузка %s)", p.Key, p.ThumbKey, up.Key)
	}
	// Перезапись по старой ссылке — новый файл под ключом загрузки; фото не меняется.
	f.Put(up.Key, okPhoto, "image/jpeg")
	f.SetHead(up.Key, []byte("<html>"))
	if !f.Has(p.Key) || !photostore.IsJPEG(f.Content(p.Key)) && !headIsJPEG(t, f, p.Key) {
		t.Error("фото изменилось после перезаписи загрузки")
	}
}

func headIsJPEG(t *testing.T, f *photostore.Fake, key string) bool {
	t.Helper()
	b, err := f.ReadPrefix(context.Background(), key, 3)
	return err == nil && photostore.IsJPEG(b)
}

// PHOTO-25: размеры — из самого файла, не из слов приложения; больше, чем делает приложение, — 413 (защита телефонов
// от «бомбы» на экране рецептов).
func TestRecipePhotoDimensionsFromFile(t *testing.T) {
	e, f := newPhotoEnv(t)
	o := e.owner("photodims")
	rid := photoRecipe(e, o.Org, "Сырники")
	add := func(full, thumb []byte) *httptest.ResponseRecorder {
		w, up := startUpload(e, o, rid, okPhoto, okThumb) // приложение говорит 1600×1200
		e.expect("загрузка", w, 200)
		f.Put(up.Key, okPhoto, "image/jpeg")
		f.Put(up.ThumbKey, okThumb, "image/jpeg")
		f.SetHead(up.Key, full)
		f.SetHead(up.ThumbKey, thumb)
		return confirm(e, o, rid, up.ID, "library")
	}
	w := add(photostore.FakeJPEG(1200, 1600), photostore.FakeJPEG(300, 400))
	e.expect("портретное фото", w, 201)
	if m := e.json(w); m["width"] != 1200.0 || m["height"] != 1600.0 {
		t.Errorf("размеры не из файла: %v", m)
	}
	w = add(photostore.FakeJPEG(4000, 3000), photostore.FakeJPEG(400, 300))
	if w.Code != 413 {
		t.Errorf("фото 4000 px: %d %s", w.Code, w.Body.String())
	}
	w = add(photostore.FakeJPEG(1600, 1200), photostore.FakeJPEG(1600, 1200))
	if w.Code != 413 {
		t.Errorf("миниатюра 1600 px: %d %s", w.Code, w.Body.String())
	}
	var n int64
	e.db.Model(&models.RecipePhoto{}).Where("recipe_id = ?", rid).Count(&n)
	if n != 1 {
		t.Errorf("фото в рецепте: %d, ждали 1", n)
	}
	for _, k := range f.Keys() {
		var c int64
		e.db.Model(&models.RecipePhoto{}).Where("key = ? OR thumb_key = ?", k, k).Count(&c)
		if c == 0 {
			t.Errorf("лишний файл после отказа: %s", k)
		}
	}
}

// PHOTO-26, PHOTO-28: уборка удаляет «ничьи» файлы, сколько бы их ни набросали (накрутить их — не повод её выключать),
// но не трогает бакет, если база — чужая: старые фото базы в бакете не нашлись.
func TestRecipePhotoSweepSafetyCap(t *testing.T) {
	e, f := newPhotoEnv(t)
	o := e.owner("photocap")
	rid := photoRecipe(e, o.Org, "Каша")
	old := time.Now().Add(-48 * time.Hour)
	own := models.RecipePhoto{OrganizationID: o.Org, RecipeID: rid, Key: fmt.Sprintf("org/%d/recipes/%d/own.jpg", o.Org, rid),
		ThumbKey: fmt.Sprintf("org/%d/recipes/%d/own_thumb.jpg", o.Org, rid), CreatedAt: old}
	e.db.Create(&own)
	t.Cleanup(func() { e.db.Delete(&own) }) // база общая для пакета: старое фото сбило бы уборку в других тестах
	f.PutAt(own.Key, 1, "image/jpeg", old)
	f.PutAt(own.ThumbKey, 1, "image/jpeg", old)
	for i := 0; i < 300; i++ {
		f.PutAt(fmt.Sprintf("org/%d/recipes/%d/junk%d.jpg", o.Org, rid, i), 1, "image/jpeg", old)
	}
	r := handlers.RunPhotoSweep(e.db, f, time.Now())
	if r.Objects != 300 || !f.Has(own.Key) || !f.Has(own.ThumbKey) || len(f.Keys()) != 2 {
		t.Fatalf("накрученные файлы: %+v, осталось %d", r, len(f.Keys()))
	}

	// Чужая база: фото базы в бакете нет — бакет не трогаем.
	f2 := photostore.NewFake()
	for i := 0; i < 300; i++ {
		f2.PutAt(fmt.Sprintf("org/%d/recipes/%d/prod%d.jpg", o.Org, rid, i), 1, "image/jpeg", old)
	}
	r = handlers.RunPhotoSweep(e.db, f2, time.Now())
	if r.Objects != 0 || len(f2.Keys()) != 300 {
		t.Fatalf("чужой бакет: %+v, осталось %d", r, len(f2.Keys()))
	}
}

// PHOTO-27: строка загрузки живёт до часовой уборки и после подтверждения или отказа: то, что положат по ещё живой
// ссылке на запись, уборка удалит; повторно подтвердить нельзя; в счёт «начатых» идёт, пока ссылка действует.
func TestRecipePhotoUploadRowOutlivesConfirm(t *testing.T) {
	e, f := newPhotoEnv(t)
	o := e.owner("photodone")
	rid := photoRecipe(e, o.Org, "Суп")
	w, up := startUpload(e, o, rid, okPhoto, okThumb)
	e.expect("загрузка", w, 200)
	f.Put(up.Key, okPhoto, "image/jpeg")
	f.Put(up.ThumbKey, okThumb, "image/jpeg")
	e.expect("подтверждение", confirm(e, o, rid, up.ID, "camera"), 201)
	e.expect("повторно", confirm(e, o, rid, up.ID, "camera"), 404)
	var row models.RecipePhotoUpload
	if err := e.db.Where("id = ?", up.ID).First(&row).Error; err != nil || row.DoneAt == nil {
		t.Fatalf("строка загрузки: %v %+v", err, row)
	}
	// Отказ (не JPEG) — тоже остаётся, с отметкой.
	w, bad := startUpload(e, o, rid, okPhoto, okThumb)
	e.expect("загрузка 2", w, 200)
	f.Put(bad.Key, okPhoto, "image/jpeg")
	f.Put(bad.ThumbKey, okThumb, "image/jpeg")
	f.SetHead(bad.Key, []byte("<html>"))
	e.expect("отказ", confirm(e, o, rid, bad.ID, "camera"), 413)
	// По живым ссылкам положили ещё (после подтверждения и после отказа).
	f.Put(up.Key, okPhoto, "image/jpeg")
	f.Put(bad.ThumbKey, okThumb, "image/jpeg")
	// Обе завершённые загрузки моложе 5 минут — в счёте начатых: 6 на рецепт → ещё 4.
	for i := 0; i < 4; i++ {
		w, _ := startUpload(e, o, rid, okPhoto, okThumb)
		e.expect("загрузка в пределах", w, 200)
	}
	w, _ = startUpload(e, o, rid, okPhoto, okThumb)
	if w.Code != 409 {
		t.Fatalf("седьмая загрузка за 5 минут: %d", w.Code)
	}
	// Через два часа уборка удаляет строки и всё по их ключам.
	handlers.RunPhotoUploadSweep(e.db, f, time.Now().Add(2*time.Hour))
	if f.Has(up.Key) || f.Has(bad.ThumbKey) {
		t.Error("файлы, положенные по старым ссылкам, остались")
	}
	var n int64
	e.db.Model(&models.RecipePhotoUpload{}).Where("organization_id = ?", o.Org).Count(&n)
	if n != 0 {
		t.Errorf("строк загрузок осталось %d", n)
	}
}

// PHOTO-29: база не раздувается одним запросом — тело /admin/api не больше 512 КБ, текст рецепта и комментария ограничен.
func TestRecipeTextLimits(t *testing.T) {
	e, _ := newPhotoEnv(t)
	o := e.owner("textcap")
	post := func(path string, body map[string]any) int {
		return e.do(req{method: "POST", path: path, token: o.Token, org: o.Org, body: body}).Code
	}
	if c := post("/admin/api/recipes", map[string]any{"name": "Норм", "instructions": strings.Repeat("я", 5000)}); c != 201 {
		t.Fatalf("обычный рецепт: %d", c)
	}
	if c := post("/admin/api/recipes", map[string]any{"name": "Длинный", "instructions": strings.Repeat("я", 20001)}); c != 400 {
		t.Errorf("приготовление 20001 знак: %d", c)
	}
	if c := post("/admin/api/recipes", map[string]any{"name": "Огромный", "ingredients": strings.Repeat("a", 600*1024)}); c != 400 {
		t.Errorf("тело 600 КБ: %d", c)
	}
	rid := photoRecipe(e, o.Org, "С комментарием")
	if c := post(fmt.Sprintf("/admin/api/recipes/%d/comments", rid), map[string]any{"comment": strings.Repeat("к", 4001)}); c != 400 {
		t.Errorf("комментарий 4001 знак: %d", c)
	}
	var n int64
	e.db.Model(&models.Recipe{}).Where("organization_id = ? AND name IN ?", o.Org, []string{"Длинный", "Огромный"}).Count(&n)
	if n != 0 {
		t.Errorf("длинные рецепты записались: %d", n)
	}
}
