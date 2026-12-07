// photos-import — разовая загрузка картинок в рецепты одного дома (фото из курса для дома владелицы).
// Как запускать на проде — docs/ops/photos.md, «Фото из курса для дома владелицы».
//
//	go run ./cmd/photos-import --org 12 --manifest photos.json            # пробный прогон: ничего не пишет
//	go run ./cmd/photos-import --org 12 --manifest photos.json --apply    # записать
//
// Манифест — JSON-массив [{"recipe_id": 101, "file": "img/101.png"}], пути — от папки манифеста; JPEG, PNG, WebP.
// Окружение: PHOTOS_* (как у сервера) и адрес базы (DATABASE_URL или переменная из --db-env).
// Печатает только числа и номера рецептов: ни адреса базы, ни ключей, ни ссылок.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"podlevskikh/awesomeProject/internal/photoimport"
	"podlevskikh/awesomeProject/internal/photostore"
)

func main() {
	org := flag.Uint("org", 0, "номер дома (обязательно)")
	manifest := flag.String("manifest", "", "JSON-манифест [{recipe_id, file}] (обязательно)")
	apply := flag.Bool("apply", false, "записать (без флага — пробный прогон)")
	dryRun := flag.Bool("dry-run", true, "пробный прогон (по умолчанию); --apply его отменяет")
	replace := flag.Bool("replace", false, "у рецепта уже есть фото — заменить (без флага — пропустить)")
	dbEnv := flag.String("db-env", "DATABASE_URL", "из какой переменной окружения взять адрес базы")
	flag.Parse()
	_ = dryRun
	if *org == 0 || *manifest == "" {
		fail("нужны --org и --manifest")
	}
	dsn := strings.TrimSpace(os.Getenv(*dbEnv))
	if dsn == "" {
		fail("переменная " + *dbEnv + " пуста")
	}
	store := photostore.FromEnvForTool()
	if store == nil && *apply {
		fail("бакет не настроен: нужны PHOTOS_BUCKET, PHOTOS_ENDPOINT, PHOTOS_ACCESS_KEY_ID, PHOTOS_SECRET_ACCESS_KEY")
	}
	entries, err := photoimport.LoadManifest(*manifest)
	if err != nil {
		fail("манифест: " + err.Error())
	}
	// Без журнала gorm: в нём были бы запросы с ключами файлов. Миграций не запускаем — только чтение и запись строк.
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		fail("база недоступна") // текст ошибки может содержать адрес базы
	}
	if sqlDB, err := db.DB(); err == nil {
		defer sqlDB.Close()
	}
	var name string
	if err := db.Raw("SELECT name FROM organizations WHERE id = ?", *org).Scan(&name).Error; err != nil {
		fail("база недоступна")
	} else if name == "" {
		fail(fmt.Sprintf("дома %d нет", *org))
	}
	mode := "пробный прогон"
	if *apply {
		mode = "запись"
	}
	fmt.Printf("дом %d, строк в манифесте %d, режим: %s, замена: %v\n", *org, len(entries), mode, *replace)
	rep, err := photoimport.Run(context.Background(), db, store, photoimport.Options{
		OrgID: *org, Entries: entries, Apply: *apply, Replace: *replace})
	if err != nil {
		fail("не прочитать рецепты дома")
	}
	for _, l := range rep.Lines(*apply) {
		fmt.Println(l)
	}
	if len(rep.Failed) > 0 {
		os.Exit(1)
	}
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "photos-import:", msg)
	os.Exit(2)
}
