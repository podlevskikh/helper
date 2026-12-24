package recipelink

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/database"
	"podlevskikh/awesomeProject/internal/models"
)

// Модель думает дольше, чем держим запрос: отвечаем «ещё читает», а повтор берёт готовое без второго обращения.
func TestSlowModel(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("REQUIRE_DB") != "" {
			t.Fatal("нет TEST_DATABASE_URL")
		}
		t.Skip("нет TEST_DATABASE_URL")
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
	t.Setenv("RECIPE_LINK", "on")
	t.Setenv("ANTHROPIC_API_KEY", "k")
	t.Setenv("RECIPE_LINK_MONTHLY_USD", "100000")
	t.Setenv("YOUTUBE_API_KEY", "")
	now := time.Now()
	org := models.Organization{Name: "Медленная"}
	user := models.User{Email: "slow-" + now.Format("150405.000000000") + "@test.local", EmailVerifiedAt: &now}
	if err := errors.Join(db.Create(&org).Error, db.Create(&user).Error); err != nil {
		t.Fatal(err)
	}
	calls := 0
	oldAsk, oldWait := ask, waitFor
	t.Cleanup(func() { ask, waitFor = oldAsk, oldWait })
	waitFor = 100 * time.Millisecond
	release := make(chan struct{})
	ask = func(context.Context, Config, question) ([]rawRecipe, usage, error) {
		calls++
		<-release
		return []rawRecipe{{Name: "Суп", Ingredients: []rawIng{{Name: "Вода"}}}}, usage{in: 1, out: 1, known: true}, nil
	}
	in, who := Input{URL: "https://instagram.com/reel/slow", Images: [][]byte{testPNG()}}, Who{org.ID, user.ID}
	if _, p := Parse(context.Background(), db, who, in); p == nil || p.Code != CodeReading {
		t.Fatalf("модель ещё думает: %+v", p)
	}
	close(release)
	waitFor = 5 * time.Second
	d, p := Parse(context.Background(), db, who, in)
	if p != nil || len(d) != 1 || calls != 1 {
		t.Fatalf("повтор: %+v %+v, обращений %d", d, p, calls)
	}
}
