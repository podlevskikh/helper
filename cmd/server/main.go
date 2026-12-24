package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"podlevskikh/awesomeProject/internal/analytics"
	"podlevskikh/awesomeProject/internal/calendar"
	"podlevskikh/awesomeProject/internal/costwatch"
	"podlevskikh/awesomeProject/internal/database"
	"podlevskikh/awesomeProject/internal/handlers"
	"podlevskikh/awesomeProject/internal/leader"
	"podlevskikh/awesomeProject/internal/mcpserver"
	"podlevskikh/awesomeProject/internal/mail"
	"podlevskikh/awesomeProject/internal/notify"
	"podlevskikh/awesomeProject/internal/observability"
	"podlevskikh/awesomeProject/internal/photostore"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/recipestore"
	"podlevskikh/awesomeProject/internal/scheduler"
	"podlevskikh/awesomeProject/internal/server"
	"podlevskikh/awesomeProject/internal/social"
	"podlevskikh/awesomeProject/internal/support"
)

func main() {
	// Get database URL from environment
	databaseURL := os.Getenv("DATABASE_URL")

	// Debug logging for Railway
	if databaseURL == "" {
		log.Println("WARNING: DATABASE_URL environment variable is not set")
	} else {
		// Log that we have DATABASE_URL (but don't log the actual value for security)
		log.Println("DATABASE_URL is set (length:", len(databaseURL), ")")
	}

	// Initialize database
	if err := database.Initialize(databaseURL); err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}

	db := database.GetDB()
	database.EnsureJWTSecret(db)
	database.EnsureSealingKeys(db)
	database.LoadSealedSecrets(database.SealedFile) // пароль почты, SENTRY_DSN — см. scripts/seal-*.sh
	defer observability.Init(server.CommitSHA())()

	// SIGTERM (выкатка, рестарт) → мягкая остановка: новые запросы не принимаем, начатые дожидаемся.
	ctx, stopSignals := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stopSignals()

	// Initialize scheduler
	sched := scheduler.NewScheduler(db)

	// Праздники стран: загружаем при старте (если ещё не загружены) и обновляем раз в сутки
	calendar.StartRefresher(db)

	// Письмо не ушло после всех попыток — в Sentry (без адреса получателя).
	mail.OnFailure = func(subject string, err error) {
		observability.CaptureMessage(fmt.Sprintf("mail: письмо «%s» не отправлено (код %d): %s", subject, mail.SMTPCode(err), mail.SafeError(err)))
	}

	// Пуш-уведомления: очередь → Expo (PUSH_DRY_RUN=1 — только в лог)
	var pushSender notify.Sender = notify.NewExpoClientFromEnv()
	if os.Getenv("PUSH_DRY_RUN") == "1" {
		pushSender = notify.LogSender{Printf: log.Printf}
	}
	pushWorker := &notify.Worker{DB: db, Sender: pushSender, EnsureDay: handlers.EnsureDay(db)}
	// Уведомления в браузере: только с ключом WEB_PUSH_VAPID_PRIVATE_KEY (docs/ops/web-push.md).
	webPush := notify.WebPushFromEnv()
	if webPush != nil {
		pushWorker.Web = webPush
		if os.Getenv("PUSH_DRY_RUN") == "1" {
			pushWorker.Web = notify.LogWebSender{Printf: log.Printf}
		}
	}

	socialLogin := social.FromEnv() // вход через Apple и Google — если заданы переменные
	analytics.Init()                // PostHog — только с POSTHOG_API_KEY (по умолчанию выключен)
	// Фото рецептов: закрытый бакет (docs/ops/photos.md). Нет переменных PHOTOS_* — фото выключены, остальное работает.
	photos := photostore.FromEnv()
	if photos == nil {
		log.Println("photos: бакет не настроен (PHOTOS_*) — фото рецептов выключены")
	} else {
		log.Println("photos: бакет подключён")
	}
	// Чат поддержки «Написать нам»: отвечаем из Telegram (docs/ops/support-chat.md). Нет SUPPORT_TG_* — выключен.
	support.SeedOwner(db)
	support.HookBase = "https://" + server.CanonicalHost
	if v := os.Getenv("SUPPORT_TG_HOOK_BASE"); v != "" { // локально, с cmd/tgstub
		support.HookBase = v
	}
	chat := support.New(db, support.ConfigFromEnv(), photos)
	chat.OnDelivered = handlers.SupportDelivered(db)
	if chat.On() {
		log.Println("support: чат включён")
	} else {
		log.Println("support: чат выключен (SUPPORT_TG_*)")
	}
	router := server.NewRouter(server.Deps{DB: db, Sched: sched, Social: socialLogin, WebPush: webPush, Photos: photos, Support: chat})

	// Get port from environment or use default
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.ListenAndServe() }()
	log.Printf("Starting server on :%s", port)

	// Фоновые задачи — только на ведущем сервере (во время выкатки работают две версии сразу).
	// Начальная сборка дней — уже после открытия порта: старт и healthcheck не ждут её.
	sqlDB, err := db.DB()
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	// Тревога о расходах (Railway, бакет фото, база) в Telegram и на почту — раз в час, docs/ops/alerts.md.
	costWatch := costwatch.FromEnv(photos, costwatch.PostgresSize(sqlDB))
	jobsDone := make(chan struct{})
	// Уборка фото: полная (фото удалённых рецептов, лишние файлы) — раз в сутки, после выкатки — сразу;
	// начатые и не подтверждённые за час загрузки — каждый час.
	var lastPhotoSweep time.Time
	photoSweep := func() {
		if photos == nil {
			return
		}
		if time.Since(lastPhotoSweep) >= 24*time.Hour {
			lastPhotoSweep = time.Now()
			handlers.RunPhotoSweep(db, photos, time.Now())
			return
		}
		if n, failed := handlers.RunPhotoUploadSweep(db, photos, time.Now()); n > 0 || failed > 0 {
			log.Printf("photo sweep: загрузки %d, не удалось удалить файлов %d", n, failed)
		}
	}
	go func() {
		defer close(jobsDone)
		leader.Run(ctx, sqlDB, leader.Name, func(jobCtx context.Context) {
			pushDone := make(chan struct{})
			go func() { defer close(pushDone); pushWorker.Run(jobCtx) }()
			chatDone := make(chan struct{})
			go func() { defer close(chatDone); chat.Run(jobCtx) }()
			defer func() { <-chatDone }()
			defer func() { <-pushDone }() // ведущим перестаём, только когда очередь пушей остановилась
			// guard — паника в одном шаге фоновых работ не должна ронять весь процесс (и API вместе с ним).
			guard := func(step string, f func()) {
				defer func() {
					if r := recover(); r != nil {
						log.Printf("recovered panic in scheduled job %q: %v", step, r)
					}
				}()
				f()
			}
			log.Println("Generating initial schedules...")
			// Разовые чистки — отдельными шагами: паника в них не должна оставить дом без расписаний на 7 дней.
			// Один раз после переноса «выключенных» в «убранные»: их места в меню с завтра — похожие блюда.
			guard("sweep-removed", func() { recipestore.SweepRemoved(db) })
			guard("sweep-removed-plans", func() { recipestore.SweepRemovedPlans(db) }) // убранные, что остались только в планах недели
			guard("initial", func() {
				if err := sched.GenerateScheduleForNextDays(7); err != nil {
					log.Printf("Warning: Failed to generate initial schedules: %v", err)
				}
				handlers.RunAuthJobs(db, socialLogin)
				handlers.RunRetention(db)
				handlers.RunShopping(db)
				if s3, ok := photos.(*photostore.S3); ok {
					ensurePhotosCORS(jobCtx, s3)
				}
				photoSweep()
				costWatch.Check(jobCtx)
			})
			// Забытые походы в магазин заканчиваются сами — проверяем чаще, чем раз в час.
			trips := time.NewTicker(10 * time.Minute)
			defer trips.Stop()
			calendar.CloseAll(db)
			// Каждый час: у домов разные часовые пояса, новый день дома собирается вскоре после его полуночи.
			ticker := time.NewTicker(time.Hour)
			defer ticker.Stop()
			for {
				select {
				case <-jobCtx.Done():
					return
				case <-trips.C:
					guard("trips", func() {
						handlers.RunShopping(db)
						sched.RunWeekPlans(jobCtx) // сборка и утверждение плана недели по «Кухне», напоминание накануне дня заготовки (10)
						plans.Tick(db)             // «день заготовки не состоялся» без ответа 2 часа; досверка утверждённых недель (09)
					})
				case <-ticker.C:
					guard("hourly", func() {
						handlers.RunAuthJobs(db, socialLogin)
						handlers.RunRetention(db)
						handlers.RunHomeDaySummaries(db) // ночная сводка дома (метрики, план аналитики §2)
						sched.RunReadyCheck()            // ночная проверка готового в домах с флагом пачки (NEW-02)
						handlers.RunToolMail(db)
						photoSweep()
						costWatch.Check(jobCtx)
						calendar.CloseAll(db)
						// Копии задач, которые могла поставить версия без блокировки дня (во время выкатки).
						if _, err := database.DedupeRoutineTasks(db, time.Now().AddDate(0, 0, -2)); err != nil {
							log.Printf("dedupe routine tasks: %v", err)
						}
						log.Println("Running daily schedule generation...")
						if err := sched.GenerateScheduleForNextDays(7); err != nil {
							log.Printf("Error in daily schedule generation: %v", err)
						}
					})
				}
			}
		})
	}()

	select {
	case err := <-serveErr:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("Failed to start server: %v", err)
		}
	case <-ctx.Done():
	}
	log.Println("Остановка: дожидаемся начатых запросов и писем…")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("shutdown: %v", err)
	}
	select {
	case <-jobsDone:
	case <-time.After(5 * time.Second):
		log.Println("shutdown: фоновые задачи не успели остановиться")
	}
	// Счётчики MCP за неполный час (mcp_summary) — до хвоста PostHog, чтобы ушли и туда.
	mcpserver.FlushUsage(db)
	// Хвост событий PostHog и Meta: Railway гасит сервер на каждой выкатке.
	analyticsCtx, analyticsCancel := context.WithTimeout(context.Background(), 8*time.Second)
	analytics.Close(analyticsCtx)
	analyticsCancel()
	if !mail.Wait(10 * time.Second) {
		log.Println("shutdown: не все письма успели уйти")
	}
	log.Println("Сервер остановлен")
}

// ensurePhotosCORS — веб-версия (helperday.app/app) кладёт фото прямо в бакет: бакету нужен CORS на эти адреса.
// PHOTOS_CORS_ORIGINS — через запятую; по умолчанию https://helperday.app и https://www.helperday.app. Ошибка — только в журнал.
func ensurePhotosCORS(ctx context.Context, s3 *photostore.S3) {
	var origins []string
	for _, o := range strings.Split(os.Getenv("PHOTOS_CORS_ORIGINS"), ",") {
		if o = strings.TrimSpace(o); o != "" {
			origins = append(origins, o)
		}
	}
	if len(origins) == 0 {
		origins = []string{"https://helperday.app", "https://www.helperday.app"}
	}
	c, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := s3.EnsureCORS(c, origins); err != nil {
		log.Printf("photos: CORS бакета не настроен: %v", err)
		return
	}
	log.Printf("photos: CORS бакета: %s", strings.Join(origins, ", "))
}
