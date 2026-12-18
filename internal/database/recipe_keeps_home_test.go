package database

import (
	"os"
	"testing"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipeterms"
)

// SVC-05: разметка её дома ставит keeps_days (manual) и штуки только её рецептам по id; ручное, уже заданные штуки и
// рецепт другого дома с тем же id в разметке не трогает; updated_at не меняется; повторный запуск ничего не меняет.
func TestHomeRecipeMarks(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("REQUIRE_DB") == "1" {
			t.Fatal("TEST_DATABASE_URL не задан, а REQUIRE_DB=1")
		}
		t.Skip("TEST_DATABASE_URL не задан")
	}
	if err := Initialize(url); err != nil {
		t.Fatal(err)
	}
	home, other := models.Organization{Name: "keeps home"}, models.Organization{Name: "keeps other"}
	DB.Create(&home)
	DB.Create(&other)
	ip := func(n int) *int { return &n }
	mk := func(org uint, name string, keeps *int, source string, pieces *int) models.Recipe {
		r := models.Recipe{OrganizationID: org, Name: name}
		if err := DB.Create(&r).Error; err != nil {
			t.Fatal(err)
		}
		DB.Model(&r).UpdateColumns(map[string]any{"keeps_days": keeps, "keeps_source": source, "pieces_per_serving": pieces})
		DB.First(&r, r.ID)
		return r
	}
	estimated := mk(home.ID, "Котлеты", ip(3), recipeterms.Estimated, nil)
	empty := mk(home.ID, "Вафли", nil, "", nil)
	manual := mk(home.ID, "Плов", ip(2), recipeterms.Manual, nil)
	ownPieces := mk(home.ID, "Сырники", ip(1), recipeterms.Estimated, ip(4))
	notListed := mk(home.ID, "Суп", ip(3), recipeterms.Estimated, nil)
	foreign := mk(other.ID, "Чужие котлеты", ip(3), recipeterms.Estimated, nil)
	marks := []homeRecipeMark{
		{estimated.ID, 1, 2}, {empty.ID, 3, 0}, {manual.ID, 0, 0}, {ownPieces.ID, 3, 5}, {foreign.ID, 0, 3},
	}
	for i := 0; i < 2; i++ {
		if err := DB.Transaction(func(tx *gorm.DB) error {
			if err := markHomeKeeps(tx, home.ID, marks); err != nil {
				return err
			}
			return markHomePieces(tx, home.ID, marks)
		}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(before models.Recipe, keeps int, source string, pieces *int) {
		t.Helper()
		var r models.Recipe
		DB.First(&r, before.ID)
		if r.KeepsDays == nil || *r.KeepsDays != keeps || r.KeepsSource != source {
			t.Errorf("%s: keeps %v/%q, ждали %d/%q", r.Name, r.KeepsDays, r.KeepsSource, keeps, source)
		}
		if (r.PiecesPerServing == nil) != (pieces == nil) || pieces != nil && *r.PiecesPerServing != *pieces {
			t.Errorf("%s: штук %v, ждали %v", r.Name, r.PiecesPerServing, pieces)
		}
		if !r.UpdatedAt.Equal(before.UpdatedAt) {
			t.Errorf("%s: updated_at сдвинулся", r.Name)
		}
	}
	check(estimated, 1, recipeterms.Manual, ip(2))
	check(empty, 3, recipeterms.Manual, nil)
	check(manual, 2, recipeterms.Manual, nil)
	check(ownPieces, 3, recipeterms.Manual, ip(4))
	check(notListed, 3, recipeterms.Estimated, nil)
	check(foreign, 3, recipeterms.Estimated, nil)
}

// Разметка сама по себе: id без повторов, дни — 0…3, штуки — от 0 до разумного.
func TestOwnerHomeMarksTable(t *testing.T) {
	seen := map[uint]bool{}
	for _, m := range ownerHomeMarks {
		if seen[m.id] {
			t.Errorf("рецепт %d размечен дважды", m.id)
		}
		seen[m.id] = true
		if m.days < 0 || m.days > 3 {
			t.Errorf("рецепт %d: keeps_days %d вне 0…3", m.id, m.days)
		}
		if m.pieces < 0 || m.pieces > 12 {
			t.Errorf("рецепт %d: штук в порции %d", m.id, m.pieces)
		}
	}
	if len(ownerHomeMarks) == 0 {
		t.Error("разметка пустая")
	}
}
