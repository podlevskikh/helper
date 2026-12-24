package server

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// Планы эталонных недель «от базы» (03-тесты, 4.10): дом, где «Посуда и техника» не заполнена, получает ровно те же
// планы, что до фильтра по посуде. Эталон снят на коде до фильтра (be180308); REG-00 проверяет то же у ядра.
// Номера строк базы заданы: от них зависят seed и ключи слотов. Всё — в транзакции, которая откатывается.

const planBaselineFile = "internal/server/testdata/plan_baseline.txt"

// baselineHome — дом с завтраком, обедом из двух блюд, ужином, детской едой, готовкой впрок, запасом и продуктами
// дома; понедельник и вторник этой недели уже заведены. reversed — рецепты вставлены в обратном порядке.
func baselineHome(t *testing.T, tx *gorm.DB, org uint, reversed bool) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	base := org * 1000
	date := func(s string) time.Time {
		d, err := time.Parse(time.DateOnly, s)
		must(err)
		return d
	}
	num := func(n int) *int { return &n }
	owner, helper := base+1, base+2
	for _, id := range []uint{owner, helper} {
		must(tx.Create(&models.User{ID: id, Email: fmt.Sprintf("base-%d@test.local", id), PasswordHash: "x", Name: "Т"}).Error)
	}
	must(tx.Create(&models.Organization{ID: org, Name: "Эталон", OwnerUserID: owner, Timezone: "Europe/Nicosia", KidStockEnabled: true}).Error)
	must(tx.Create(&models.Membership{ID: base + 1, UserID: owner, OrganizationID: org, Role: models.RoleOwner, Status: models.MembershipActive,
		DaysOff: "-", HolidayCountry: "-"}).Error)
	must(tx.Create(&models.Membership{ID: base + 2, UserID: helper, OrganizationID: org, Role: models.RoleHelper, Status: models.MembershipActive,
		DaysOff: "7", HolidayCountry: "-"}).Error)
	types := map[string]uint{}
	for i, n := range []string{"Завтрак", "Обед", "Ужин", "Перекус", "Гарнир"} {
		types[n] = base + uint(i) + 1
		must(tx.Create(&models.DishType{ID: types[n], OrganizationID: org, Name: n, Position: i}).Error)
	}
	products := []string{"Курица — 300 г", "Лосось — 250 г", "Говядина — 300 г", "Шпинат — 100 г", "Рис — 150 г", "Грибы — 200 г", "Яйца — 3 шт"}
	proteins := []string{"chicken", "fish", "beef", "legumes", "eggs"}
	bases := []string{"rice", "pasta", "potato", "grain", "none"}
	formats := []string{"soup", "stew", "bake", "pan"}
	var recipes []models.Recipe
	for i := range 45 {
		typ := []string{"Завтрак", "Обед", "Ужин", "Ужин", "Обед", "Перекус", "Обед", "Ужин", "Гарнир"}[i%9]
		dt := types[typ]
		r := models.Recipe{ID: base + 100 + uint(i), OrganizationID: org, Name: fmt.Sprintf("Блюдо %02d", i), DishTypeID: &dt, IsActive: true,
			Ingredients: products[i%7] + "\n" + products[(i*3+1)%7], PrepTime: 5 + i%4*5, CookTime: 10 + i%5*10, Servings: 1 + i%7,
			ActiveMin: num(10 + i%6*8), MakeAhead: i%2 == 0, FreezerOK: i%3 != 1, FreezerMonths: num(1 + i%3),
			FridgeDays: num(1 + i%4), KeepsDays: num([]int{0, 1, 3, 3}[i%4]), Rating: float64([]int{0, 5, 3, 4, 0, 2, 5}[i%7]),
			Protein: proteins[i%5], Base: bases[(i/2)%5], Format: formats[i%4], Heavy: i%6 == 5, Audience: "family"}
		if i%4 == 1 {
			r.ActiveMin = nil
		}
		recipes = append(recipes, r)
	}
	for i := range recipes {
		at := i
		if reversed {
			at = len(recipes) - 1 - i
		}
		must(tx.Create(&recipes[at]).Error)
	}
	start := date("2026-11-02")
	routine := func(n uint, r models.Routine, dishes ...models.RoutineDish) uint {
		r.ID, r.OrganizationID, r.Active, r.CreatedBy, r.StartDate, r.AnchorDate = base+n, org, true, owner, start, start
		r.RepeatKind, r.TimeMode = models.RepeatWeekdays, "exact"
		if r.Weekdays == "" {
			r.Weekdays = "1,2,3,4,5,6,7"
		}
		if r.Kind == "" {
			r.Kind, r.AssignedToUserID = models.RoutineFood, helper
		}
		if r.FeedMode == "" {
			r.FeedMode = models.FeedCook
		}
		must(tx.Omit("Dishes", "Checklist").Create(&r).Error)
		for i, d := range dishes {
			d.ID, d.RoutineID, d.Position = base+n*10+uint(i), r.ID, i+1
			must(tx.Create(&d).Error)
		}
		return r.ID
	}
	routine(1, models.Routine{Title: "Завтрак", Times: `["08:30"]`}, models.RoutineDish{DishTypeID: types["Завтрак"], Servings: 4})
	routine(2, models.Routine{Title: "Обед", Times: `["13:00"]`}, models.RoutineDish{DishTypeID: types["Обед"], Servings: 4},
		models.RoutineDish{DishTypeID: types["Гарнир"], Servings: 4})
	dinner := routine(3, models.Routine{Title: "Ужин", Times: `["19:00"]`}, models.RoutineDish{DishTypeID: types["Ужин"], Servings: 4,
		ExtraDishTypes: models.IDList{types["Обед"]}})
	routine(4, models.Routine{Title: "Ужин Алисы", Times: `["18:00"]`, ForKid: true, FeedMode: models.FeedFromMeal, FeedFromRoutineID: &dinner},
		models.RoutineDish{DishTypeID: types["Ужин"], Servings: 1, ExtraDishTypes: models.IDList{types["Обед"]}})
	routine(5, models.Routine{Title: "Обед Алисы", Times: `["12:00"]`, ForKid: true, FeedMode: models.FeedStock},
		models.RoutineDish{DishTypeID: types["Обед"], Servings: 1})
	routine(6, models.Routine{Title: "Перекус", Times: `["16:00"]`, ForKid: true, FeedMode: models.FeedStock},
		models.RoutineDish{DishTypeID: types["Перекус"], Servings: 1})
	routine(7, models.Routine{Title: "Готовка впрок", Kind: models.RoutinePrep, AssignedToUserID: owner, Weekdays: "3,7", Times: `["10:00"]`, DurationMin: 180})
	// Понедельник и вторник заведены: ужин и завтрак показаны.
	for d, day := range []string{"2026-11-16", "2026-11-17"} {
		s := models.DailySchedule{ID: base + uint(d) + 1, OrganizationID: org, Date: date(day), Generated: true}
		must(tx.Create(&s).Error)
		for i, m := range []struct {
			title, at, typ string
			routine        uint
			recipe         uint
		}{{"Завтрак", "08:30", "Завтрак", base + 1, base + 100 + uint(9*d)}, {"Обед", "13:00", "Обед", base + 2, base + 101 + uint(9*d)},
			{"Ужин", "19:00", "Ужин", base + 3, base + 102 + uint(9*d)}} {
			task := models.ScheduleTask{ID: base + uint(d*10+i) + 1, OrganizationID: org, ScheduleID: s.ID, TaskType: "meal", Time: m.at, Title: m.title,
				AssignedToUserID: &helper, RoutineID: &m.routine, Servings: 4}
			must(tx.Create(&task).Error)
			dt := types[m.typ]
			must(tx.Create(&models.TaskDish{ID: base + uint(d*10+i) + 1, TaskID: task.ID, Position: 1, RecipeID: &m.recipe, DishTypeID: &dt}).Error)
		}
	}
	best := date("2027-01-20")
	for i, p := range []struct {
		recipe     uint
		halves     models.Halves
		beforeSalt bool
	}{{base + 102, 4, false}, {base + 101, 4, false}, {base + 104, 1, true}, {base + 105, 1, true}} {
		must(tx.Create(&models.Cook{ID: base + uint(i) + 1, OrganizationID: org, RecipeID: p.recipe, RecipeName: "Запас", Date: date("2026-11-10"),
			Total: p.halves, State: models.CookCooked}).Error)
		must(tx.Create(&models.Batch{ID: base + uint(i) + 1, OrganizationID: org, CookID: base + uint(i) + 1, RecipeID: p.recipe, Label: "Запас", EatDate: date("2026-11-10"),
			Servings: p.halves, Place: models.PlaceFreezer, State: models.BatchCooked, BestBefore: &best, BeforeSalt: p.beforeSalt}).Error)
	}
	useBy := date("2026-11-20")
	must(tx.Create(&models.PantryItem{ID: base + 1, OrganizationID: org, Product: "Лосось", Key: "лосось", BoughtOn: &start, UseBy: &useBy, Source: "manual"}).Error)
	rules := plans.DefaultRules()
	rules.Autoplan = true
	must(plans.SaveRules(tx, org, rules))
}

// baselinePlans — недели дома org по два раза (пересборка с другим seed): строка на слот и на готовку, хеш ядра.
func baselinePlans(t *testing.T, db *gorm.DB, org uint, reversed bool, more func(tx *gorm.DB)) string {
	t.Helper()
	var out strings.Builder
	tx := db.Begin()
	defer tx.Rollback()
	baselineHome(t, tx, org, reversed)
	if more != nil {
		more(tx)
	}
	codes := func(rs []weekplan.Reason) string {
		l := make([]string, len(rs))
		for i, r := range rs {
			l[i] = r.Code
		}
		return strings.Join(l, ",")
	}
	for _, week := range []string{"2026-11-16", "2026-11-23", "2026-11-30"} {
		w, _ := time.Parse(time.DateOnly, week)
		for range 2 {
			p, err := plans.Build(tx, org, w, 0)
			if err != nil {
				t.Fatalf("дом %d, неделя %s: %v", org, week, err)
			}
			raw, _ := json.Marshal(p.Core)
			fmt.Fprintf(&out, "== дом %d неделя %s версия %d %x\n", org, week, p.Row.Version, sha256.Sum256(raw))
			for _, s := range p.Core.Slots {
				fmt.Fprintf(&out, "%s %d %s %s\n", s.Key, s.RecipeID, s.Source.Kind, codes(s.Reasons))
			}
			for _, c := range p.Core.Cooks {
				fmt.Fprintf(&out, "cook %s %d %s\n", c.ID, c.RecipeID, codes(c.Reasons))
			}
		}
	}
	return out.String()
}

const baselineOrg, baselineFlagOrg = 990001, 990002

func baselineAll(t *testing.T, e *env, reversed bool, more func(org uint) func(tx *gorm.DB)) string {
	out := ""
	for _, org := range []uint{baselineOrg, baselineFlagOrg} {
		var f func(tx *gorm.DB)
		if more != nil {
			f = more(org)
		}
		out += baselinePlans(t, e.db, org, reversed, f)
	}
	return out
}

// firstDiff — первая разная строка двух текстов.
func firstDiff(a, b string) string {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := range min(len(x), len(y)) {
		if x[i] != y[i] {
			return fmt.Sprintf("строка %d:\n  было  %s\n  стало %s", i+1, x[i], y[i])
		}
	}
	return fmt.Sprintf("строк %d и %d", len(x), len(y))
}

// Пустая карточка посуды — планы те же, что до фильтра; порядок рецептов в базе на план не влияет.
// Эталон переснимают только вместе с осознанной сменой подбора: UPDATE_PLAN_BASELINE=1.
func TestPlanBaselineNoEquipment(t *testing.T) {
	e := newEnv(t, 1000)
	withNow(t, "2026-11-16T07:00:00Z")
	t.Cleanup(features.SetPrepLinkHomes(baselineFlagOrg))
	got := baselineAll(t, e, false, nil)
	if os.Getenv("UPDATE_PLAN_BASELINE") == "1" {
		if err := os.WriteFile(planBaselineFile, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(planBaselineFile)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("план дома без посуды изменился: %s", firstDiff(string(want), got))
	}
	if rev := baselineAll(t, e, true, nil); rev != got {
		t.Errorf("порядок рецептов в базе изменил план: %s", firstDiff(got, rev))
	}
}
