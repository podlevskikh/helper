// Command plancheck — проверка перед релизом (scripts/release-check.sh, кейс MIG-09 во фронте): после миграций и
// разовых чисток каждый план недели (черновик и утверждённый, с текущей недели) во всех домах можно править и
// утверждать (plans.Audit). Печатает дом, план и причину — только номера, без названий и имён. Код выхода 1 — есть
// проблемы, 2 — проверка не дошла до конца.
//
// -seed (только локальная база): сначала собрать планы, как планировщик, в домах с едой, где их ещё нет: включить
// автоплан, собрать недели с текущей до горизонта и утвердить текущую и следующую. Прод-подобный шаблон снят до
// автоплана, и без этого проверять было бы нечего. Планы, которые уже есть в базе, проверяются как есть.
//
//	DATABASE_URL=postgres://… go run ./cmd/plancheck [-seed]
package main

import (
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
)

func main() {
	seed := flag.Bool("seed", false, "собрать и утвердить планы перед проверкой (только локальная база)")
	flag.Parse()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		fail("DATABASE_URL не задан")
	}
	if *seed && !local(dsn) {
		fail("-seed меняет данные: только для локальной копии")
	}
	// Без database.Initialize: миграции уже прошли на сервере проверки, здесь только читаем (и с -seed пишем планы).
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		fail("база: %v", err)
	}
	var orgs []uint
	if err := db.Model(&models.Organization{}).Order("id").Pluck("id", &orgs).Error; err != nil {
		fail("дома: %v", err)
	}
	var problems []plans.Problem
	if *seed {
		built, approved := 0, 0
		for _, org := range orgs {
			b, a, ps, err := seedOrg(db, org)
			if err != nil {
				fail("сборка планов, дом %d: %v", org, err)
			}
			built, approved, problems = built+b, approved+a, append(problems, ps...)
		}
		fmt.Printf("собрано планов: %d, утверждено: %d\n", built, approved)
	}
	checked, homes := 0, 0
	for _, org := range orgs {
		n, ps, err := plans.Audit(db, org)
		if err != nil {
			fail("проверка, дом %d: %v", org, err)
		}
		if n > 0 {
			homes++
		}
		checked += n
		problems = append(problems, ps...)
	}
	for _, p := range problems {
		fmt.Println("✗", p)
	}
	fmt.Printf("планов недели проверено: %d в %d домах, проблем: %d\n", checked, homes, len(problems))
	if checked == 0 {
		fmt.Println("✗ планов нет: проверять нечего (запустите с -seed)")
		os.Exit(1)
	}
	if len(problems) > 0 {
		os.Exit(1)
	}
}

// seedOrg — как планировщик (scheduler.weekPlan): дом с едой и без планов с текущей недели — автоплан включён, недели
// с текущей до горизонта собраны, текущая и следующая утверждены. Неделя, которую не собрать или не утвердить, —
// проблема. Дом, где планы уже есть, не трогаем: их проверяют как есть (так они лежали до миграций).
func seedOrg(db *gorm.DB, org uint) (built, approved int, out []plans.Problem, err error) {
	today := clock.OrgToday(db, org)
	first := plans.Monday(today)
	var food, existing int64
	if err := db.Model(&models.Routine{}).Where("organization_id = ? AND active = ? AND kind = ?", org, true,
		models.RoutineFood).Count(&food).Error; err != nil || food == 0 {
		return 0, 0, nil, err
	}
	if err := db.Model(&models.WeekPlan{}).Where("organization_id = ? AND state IN ? AND week >= ?", org,
		[]string{models.PlanDraft, models.PlanApproved}, first).Count(&existing).Error; err != nil || existing > 0 {
		return 0, 0, nil, err
	}
	if r := plans.LoadRules(db, org); !r.Autoplan {
		r.Autoplan = true
		if err := plans.SaveRules(db, org, r); err != nil {
			return 0, 0, nil, err
		}
	}
	for week := first; !week.After(plans.Horizon(today)); week = week.AddDate(0, 0, 7) {
		bad := func(state, what string, err error) {
			out = append(out, plans.Problem{Org: org, Week: week, State: state, Reason: fmt.Sprintf("%s: %v", what, err)})
		}
		p, err := plans.BuildNew(db, org, week)
		switch {
		case errors.Is(err, plans.ErrExists):
			draft, _, werr := plans.Week(db, org, week)
			if werr != nil {
				return built, approved, out, werr
			}
			p = draft // утверждённый уже есть — утверждать нечего
		case err != nil:
			bad(models.PlanDraft, "не собрать", err)
			continue
		default:
			built++
		}
		if p == nil || week.After(first.AddDate(0, 0, 7)) {
			continue
		}
		if _, err := plans.Approve(db, org, p.Row.ID, p.Row.Version, nil, true); err != nil {
			bad(models.PlanDraft, "не утвердить", err)
			continue
		}
		approved++
	}
	return built, approved, out, nil
}

// local — база на этой машине: -seed не должен дотянуться до прода.
func local(dsn string) bool {
	u, err := url.Parse(dsn)
	if err != nil {
		return false
	}
	switch u.Hostname() {
	case "localhost", "127.0.0.1", "::1":
		return true
	}
	return false
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "✗ plancheck: "+format+"\n", args...)
	os.Exit(2)
}
