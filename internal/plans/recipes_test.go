package plans

import (
	"os"
	"testing"

	"podlevskikh/awesomeProject/internal/database"
	"podlevskikh/awesomeProject/internal/models"
)

// Задача 14, H3: рецепт без сроков холодильника и морозилки попадает в ядро с общим пределом (как у пакета, models.PackLimit), а не
// с 0 («не в холодильник», «месяц»): иначе ядро планирует часть на завтра (и малышу) в морозилку, а заготовка кладёт её в
// холодильник, а детский пакет в плане лежит меньше, чем в запасе.
func TestRecipesFridgeDaysDefault(t *testing.T) {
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
	org := models.Organization{Name: "fridge days default"}
	db.Create(&org)
	two, six := 2, 6
	plain := models.Recipe{OrganizationID: org.ID, Name: "Без срока", IsActive: true}
	long := models.Recipe{OrganizationID: org.ID, Name: "Два дня", IsActive: true, FridgeDays: &two, FreezerMonths: &six}
	db.Create(&plain)
	db.Create(&long)
	g := &gathered{}
	if err := g.recipes(db, org.ID); err != nil {
		t.Fatal(err)
	}
	got := map[uint][2]int{}
	for _, r := range g.in.Recipes {
		got[r.ID] = [2]int{r.FridgeDays, r.FreezerMonths}
	}
	if got[plain.ID] != [2]int{models.FridgeDays, models.FreezerMonthsDefault} || got[long.ID] != [2]int{2, 6} {
		t.Errorf("сроки холодильника и морозилки в ядре: %v", got)
	}
}
