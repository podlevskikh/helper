package database

import (
	"os"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// WP-14: «для малыша» из устаревшего family_member переходит в audience = child, остальные — «для всех».
func TestRecipesAudienceMigration(t *testing.T) {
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
	org := models.Organization{Name: "audience test"}
	DB.Create(&org)
	baby := models.Recipe{OrganizationID: org.ID, Name: "Пюре", FamilyMember: "baby"}
	all := models.Recipe{OrganizationID: org.ID, Name: "Плов", FamilyMember: "all"}
	adult := models.Recipe{OrganizationID: org.ID, Name: "Острый суп", FamilyMember: "adult"}
	for _, r := range []*models.Recipe{&baby, &all, &adult} {
		if err := DB.Create(r).Error; err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := recipesAudience(DB); err != nil {
			t.Fatal(err)
		}
	}
	want := map[uint]string{baby.ID: "child", all.ID: "family", adult.ID: "family"}
	for id, a := range want {
		var r models.Recipe
		DB.First(&r, id)
		if r.Audience != a {
			t.Fatalf("рецепт %s: audience %q, ждали %q", r.Name, r.Audience, a)
		}
	}
}
