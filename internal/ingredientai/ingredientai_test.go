package ingredientai_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/database"
	"podlevskikh/awesomeProject/internal/ingredientai"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipeimport"
	"podlevskikh/awesomeProject/internal/recipestore"
)

// RIMP-19: подсказки модели к «проверьте продукты» — выключены без ключа и лимита, кэш, лимит за месяц.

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
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// fake — модель: «chiken…» → «Chicken…», остальное без изменений; считает вызовы и строки.
type fake struct{ calls, lines int }

func (f *fake) ask(_ context.Context, key string, lines []string) ([]string, int64, int64, error) {
	if key != "test-key" {
		return nil, 0, 0, errors.New("ключ не тот")
	}
	f.calls++
	f.lines += len(lines)
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = strings.Replace(l, "Chiken", "Chicken", 1)
	}
	return out, 1000, 500, nil
}

func on(t *testing.T, f *fake) {
	t.Helper()
	t.Setenv("INGREDIENT_AI", "on")
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	t.Setenv("INGREDIENT_AI_MONTHLY_USD", "5")
	old := ingredientai.Ask
	ingredientai.Ask = f.ask
	t.Cleanup(func() { ingredientai.Ask = old })
}

func TestOffWithoutKeyOrLimit(t *testing.T) {
	db := testDB(t)
	f := &fake{}
	on(t, f)
	for _, env := range []string{"INGREDIENT_AI", "ANTHROPIC_API_KEY", "INGREDIENT_AI_MONTHLY_USD"} {
		t.Run(env, func(t *testing.T) {
			t.Setenv(env, "")
			if got := ingredientai.Suggest(context.Background(), db, []string{"Chiken " + uniq()}); got != nil {
				t.Errorf("без %s подсказок быть не должно: %v", env, got)
			}
		})
	}
	if f.calls != 0 {
		t.Errorf("без настроек модель не зовём, а вызовов %d", f.calls)
	}
}

func TestSuggestCachesAndCountsSpend(t *testing.T) {
	db := testDB(t)
	f := &fake{}
	on(t, f)
	u := uniq()
	typo, ok := "Chiken "+u, "Rice "+u
	got := ingredientai.Suggest(context.Background(), db, []string{typo, ok, typo, " "})
	if len(got) != 1 || got[typo] != "Chicken "+u {
		t.Fatalf("подсказка только к опечатке: %v", got)
	}
	if f.calls != 1 || f.lines != 2 {
		t.Errorf("один запрос на две разные строки: вызовов %d, строк %d", f.calls, f.lines)
	}
	again := ingredientai.Suggest(context.Background(), db, []string{typo, ok})
	if f.calls != 1 || again[typo] != "Chicken "+u {
		t.Errorf("второй раз — из кэша: вызовов %d, %v", f.calls, again)
	}
	var fix models.IngredientFix
	if err := db.Where("line = ?", ok).First(&fix).Error; err != nil || fix.Fix != ok {
		t.Errorf("«без подсказки» тоже в кэше: %+v %v", fix, err)
	}
	var call models.IngredientAICall
	db.Order("id desc").First(&call)
	if call.Lines != 2 || call.InputTokens != 1000 || call.USD < 0.00034 || call.USD > 0.00036 {
		t.Errorf("расход: %+v (1000 × $0,10/М + 500 × $0,50/М = $0,00035)", call)
	}
}

func TestMonthlyLimitStopsCalls(t *testing.T) {
	db := testDB(t)
	f := &fake{}
	on(t, f)
	big := models.IngredientAICall{Lines: 1, USD: 1e6}
	if err := db.Create(&big).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Delete(&big) })
	if got := ingredientai.Suggest(context.Background(), db, []string{"Chiken " + uniq()}); len(got) != 0 || f.calls != 0 {
		t.Errorf("лимит исчерпан — модель не зовём: вызовов %d, %v", f.calls, got)
	}
}

func TestModelErrorKeepsImport(t *testing.T) {
	db := testDB(t)
	on(t, &fake{})
	ingredientai.Ask = func(context.Context, string, []string) ([]string, int64, int64, error) {
		return nil, 0, 0, errors.New("сеть")
	}
	if got := ingredientai.Suggest(context.Background(), db, []string{"Chiken " + uniq()}); len(got) != 0 {
		t.Errorf("ошибка модели — без подсказок: %v", got)
	}
}

func TestImportPreviewShowsFixes(t *testing.T) {
	db := testDB(t)
	f := &fake{}
	on(t, f)
	u := models.User{Email: "ai-" + uniq() + "@test.local", PasswordHash: "x", Name: "ИИ"}
	if err := db.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	o := models.Organization{Name: "Дом ИИ", OwnerUserID: u.ID}
	if err := db.Create(&o).Error; err != nil {
		t.Fatal(err)
	}
	typo := "Chiken zq" + uniq()
	p, e := recipestore.PreviewImport(db, o.ID, recipestore.ImportInput{Text: "## Салат " + uniq() + "\n\nIngredients:\n" + typo +
		" — 100 g\nКурица — 100 г\n\nHow to cook:\n1. Cook."})
	if e != nil || len(p.Items) != 1 {
		t.Fatalf("предпросмотр: %+v %+v", p, e)
	}
	for _, w := range p.Items[0].Warnings {
		if w.Code == recipeimport.WarnCheck {
			if w.Fixes[typo] != strings.Replace(typo, "Chiken", "Chicken", 1) {
				t.Errorf("подсказка к %q: %v", typo, w.Fixes)
			}
			return
		}
	}
	t.Errorf("нет check_product: %+v", p.Items[0].Warnings)
}
