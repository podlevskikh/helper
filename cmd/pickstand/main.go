// Command pickstand — стенд сравнения подборов меню (разбор 16.12.2026, docs/меню-без-отходов/разбор-подбора-16-12.md).
//
// snap — снять входы ядра (weekplan.Input) для недель всех домов с едой из базы, только чтение:
//
//	DATABASE_URL=postgres://… go run ./cmd/pickstand snap -from 2026-04-06 -weeks 4 -out DIR
//
// В снимках только номера и ключи продуктов, без названий и имён; держать вне git.
//
// run — собрать план по каждому снимку этим подбором и посчитать метрики (weekplan.Measure):
//
//	go run ./cmd/pickstand run -in DIR [-json out.json]
//
// diff — сравнить два результата run (старый и новый подбор), итог по всем неделям:
//
//	go run ./cmd/pickstand diff old.json new.json
//
// Старый подбор против нового на одних снимках — scripts/pickstand.sh.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/weekplan"
)

func main() {
	if len(os.Args) < 2 {
		fail("команда: snap | run | diff")
	}
	switch os.Args[1] {
	case "snap":
		snap(os.Args[2:])
	case "run":
		run(os.Args[2:])
	case "diff":
		diff(os.Args[2:])
	default:
		fail("команда: snap | run | diff")
	}
}

func snap(args []string) {
	fs := flag.NewFlagSet("snap", flag.ExitOnError)
	from := fs.String("from", "", "первый понедельник, 2006-01-02")
	weeks := fs.Int("weeks", 4, "сколько недель")
	out := fs.String("out", "", "папка для снимков")
	_ = fs.Parse(args)
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" || *from == "" || *out == "" {
		fail("нужны DATABASE_URL, -from и -out")
	}
	start, err := time.Parse(time.DateOnly, *from)
	if err != nil || start.Weekday() != time.Monday {
		fail("-from: понедельник в виде 2006-01-02")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		fail("база: %v", err)
	}
	var orgs []uint
	if err := db.Model(&models.Routine{}).Where("kind = ? AND active = ?", models.RoutineFood, true).
		Distinct("organization_id").Order("organization_id").Pluck("organization_id", &orgs).Error; err != nil {
		fail("дома: %v", err)
	}
	if err := os.MkdirAll(*out, 0o700); err != nil {
		fail("%v", err)
	}
	n := 0
	for _, org := range orgs {
		for i := 0; i < *weeks; i++ {
			w := start.AddDate(0, 0, 7*i)
			in, err := plans.SnapshotInput(db, org, w)
			if err != nil {
				fail("дом %d, неделя %s: %v", org, w.Format(time.DateOnly), err)
			}
			if len(in.Slots) == 0 {
				continue
			}
			b, _ := json.Marshal(in)
			name := filepath.Join(*out, fmt.Sprintf("org%d-%s.json", org, w.Format(time.DateOnly)))
			if err := os.WriteFile(name, b, 0o600); err != nil {
				fail("%v", err)
			}
			n++
		}
	}
	fmt.Printf("снимков: %d (домов с едой: %d)\n", n, len(orgs))
}

type result struct {
	Week    string           `json:"week"`
	Quality weekplan.Quality `json:"quality"`
}

func run(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	dir := fs.String("in", "", "папка со снимками")
	out := fs.String("json", "", "куда записать результат")
	_ = fs.Parse(args)
	files, _ := filepath.Glob(filepath.Join(*dir, "*.json"))
	sort.Strings(files)
	if len(files) == 0 {
		fail("снимков нет в %q", *dir)
	}
	var res []result
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			fail("%v", err)
		}
		var in weekplan.Input
		if err := json.Unmarshal(b, &in); err != nil {
			fail("%s: %v", f, err)
		}
		p := weekplan.Build(in)
		res = append(res, result{Week: strings.TrimSuffix(filepath.Base(f), ".json"), Quality: weekplan.Measure(in, p)})
	}
	if *out != "" {
		b, _ := json.MarshalIndent(res, "", " ")
		if err := os.WriteFile(*out, b, 0o600); err != nil {
			fail("%v", err)
		}
	}
	print1(res)
}

func load(name string) []result {
	b, err := os.ReadFile(name)
	if err != nil {
		fail("%v", err)
	}
	var r []result
	if err := json.Unmarshal(b, &r); err != nil {
		fail("%s: %v", name, err)
	}
	return r
}

// totals — сумма метрик по неделям (средняя оценка — средняя по неделям с оценками).
func totals(rs []result) map[string]float64 {
	t := map[string]float64{}
	rated := 0
	for _, r := range rs {
		v := reflect.ValueOf(r.Quality)
		for i := 0; i < v.NumField(); i++ {
			name := strings.Split(v.Type().Field(i).Tag.Get("json"), ",")[0]
			switch f := v.Field(i); f.Kind() {
			case reflect.Int:
				t[name] += float64(f.Int())
			case reflect.Float64:
				if f.Float() > 0 {
					t[name] += f.Float()
					rated++
				}
			}
		}
	}
	if rated > 0 {
		t["avg_rating"] /= float64(rated)
	}
	return t
}

func names() []string {
	var out []string
	tp := reflect.TypeOf(weekplan.Quality{})
	for i := 0; i < tp.NumField(); i++ {
		out = append(out, strings.Split(tp.Field(i).Tag.Get("json"), ",")[0])
	}
	return out
}

func print1(rs []result) {
	t := totals(rs)
	fmt.Printf("недель: %d\n", len(rs))
	for _, n := range names() {
		fmt.Printf("  %-22s %8.2f\n", n, t[n])
	}
}

func diff(args []string) {
	if len(args) != 2 {
		fail("diff old.json new.json")
	}
	a, b := load(args[0]), load(args[1])
	ta, tb := totals(a), totals(b)
	fmt.Printf("недель: %d / %d\n%-22s %9s %9s %9s\n", len(a), len(b), "метрика", "было", "стало", "разница")
	for _, n := range names() {
		fmt.Printf("%-22s %9.2f %9.2f %+9.2f\n", n, ta[n], tb[n], tb[n]-ta[n])
	}
}

func fail(f string, a ...any) {
	fmt.Fprintf(os.Stderr, "pickstand: "+f+"\n", a...)
	os.Exit(2)
}
