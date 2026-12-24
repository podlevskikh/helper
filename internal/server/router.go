package server

import (
	"log"
	"os"
	"podlevskikh/awesomeProject/internal/observability"
	"strings"
	"time"

	"podlevskikh/awesomeProject/internal/database"
	"podlevskikh/awesomeProject/internal/handlers"
	"podlevskikh/awesomeProject/internal/mcpserver"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/notify"
	"podlevskikh/awesomeProject/internal/oauth"
	"podlevskikh/awesomeProject/internal/photostore"
	"podlevskikh/awesomeProject/internal/recipelink"
	"podlevskikh/awesomeProject/internal/recipelog"
	"podlevskikh/awesomeProject/internal/scheduler"
	"podlevskikh/awesomeProject/internal/social"
	"podlevskikh/awesomeProject/internal/support"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// apiMaxBody — предел тела запроса /admin/api и /helper/api (загрузка рецептов списком — 400 КБ, свой предел).
const apiMaxBody = 512 * 1024

// Deps — всё, что нужно роутеру. Тесты собирают тот же роутер, что и прод (с правами и лимитами).
type Deps struct {
	DB    *gorm.DB
	Sched *scheduler.Scheduler
	// Social — вход через Apple и Google; nil — из окружения.
	Social *social.Service
	// WebPush — уведомления в браузере; nil — выключены (нет ключа VAPID).
	WebPush *notify.WebPush
	// Photos — бакет фото рецептов (cmd/server: photostore.FromEnv); nil — фото выключены. Из окружения сам роутер
	// бакет не берёт: тест с ключами настоящего бакета в окружении удалял бы его файлы.
	Photos photostore.Store
	// Support — чат поддержки; nil — выключен.
	Support *support.Service
}

// NewRouter собирает все маршруты приложения.
func NewRouter(d Deps) *gin.Engine {
	db, sched := d.DB, d.Sched
	// Initialize Gin router
	// Как gin.Default, но журнал без строки запроса и токенов приглашений (observability.Logger).
	router := gin.New()
	router.Use(observability.Logger(), gin.Recovery())
	// gin.ClientIP не используем для лимитов (см. middleware.clientKey): не доверяем X-Forwarded-For по умолчанию.
	if err := router.SetTrustedProxies(nil); err != nil {
		log.Printf("trusted proxies: %v", err)
	}
	router.Use(observability.Middleware()...)
	router.Use(securityHeaders())
	router.Use(canonicalHost())
	router.Use(middleware.AppVersion())
	// 5xx на маршрутах человека → событие request_failed (аналитика сбоев, ANL-34). Человек и дом — из контекста,
	// который ставит authMw маршрута: смотрим после ответа.
	router.Use(handlers.ServerFailures(db))
	registerHealth(router, db)
	// До CORS: Apple возвращает форму с чужого адреса (Origin: https://appleid.apple.com), и CORS ответил бы 403.
	photos := d.Photos // бакет подключает только cmd/server; тесты без него — фото выключены
	chat := d.Support
	if chat == nil {
		chat = support.New(db, support.Config{}, nil)
	}
	authHandler := handlers.NewAuthHandler(db)
	authHandler.Photos = photos
	if authHandler.Social = d.Social; authHandler.Social == nil {
		authHandler.Social = social.FromEnv()
	}
	router.POST("/auth/apple/callback", authHandler.AppleCallback)

	// CORS — разрешаем web-origin Expo (WEB_ORIGIN env, через запятую; dev: http://localhost:8081).
	// Первый адрес используется в ссылках-приглашениях.
	var webOrigins []string
	for _, o := range strings.Split(os.Getenv("WEB_ORIGIN"), ",") {
		if o = strings.TrimSpace(o); o != "" {
			webOrigins = append(webOrigins, o)
		}
	}
	if len(webOrigins) == 0 {
		webOrigins = []string{"http://localhost:8081"}
	}
	appCORS := cors.New(cors.Config{
		AllowOrigins:     webOrigins,
		AllowMethods:     []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowHeaders:     []string{"Origin", "Content-Type", "Authorization", "X-Org-Id", "X-App-Version", "X-App-Features", "X-App-Platform", "X-App-PWA", "X-App-Device", "X-QR-Secret"},
		ExposeHeaders:    []string{"Content-Length"},
		AllowCredentials: true,
	})
	router.Use(func(c *gin.Context) {
		if connectorCORS(c) {
			return
		}
		appCORS(c)
	})

	// После CORS: и отказ браузер должен прочитать.
	router.Use(middleware.NumericIDs())

	// Глобальный предел тела запроса (защита от OOM на публичных маршрутах без своего лимита:
	// /auth/*, /invites/*, /orgs/*). Легитимные запросы малы: /admin/api и /helper/api дополнительно
	// режут до apiMaxBody, у /mcp и загрузки рецептов свои пределы. Фото грузятся прямо в бакет, не сюда.
	router.Use(middleware.MaxBody(1 << 20))

	// Load HTML templates from both web and web2 directories
	router.LoadHTMLGlob("web*/templates/*")

	// Serve static files
	router.Static("/static", "./web/static")
	router.Static("/static2", "./web2/static")

	// Initialize handlers
	adminHandler := handlers.NewAdminHandler(db)
	adminHandler.FillDays = func(orgID uint) {
		if err := sched.GenerateScheduleForOrgNextDays(orgID, 7); err != nil {
			log.Printf("Warning: schedule for org %d: %v", orgID, err)
		}
	}
	refreshCleaning := func(orgID uint) {
		if sched == nil {
			return
		}
		if err := sched.RefreshCleaning(orgID, 7); err != nil {
			log.Printf("Warning: refresh cleaning for org %d: %v", orgID, err)
		}
	}
	adminHandler.RefreshCleaning = refreshCleaning
	adminHandler.RefreshMeals = func(orgID uint) {
		if sched == nil {
			return
		}
		if err := sched.RefreshMeals(orgID, 7); err != nil {
			log.Printf("Warning: refresh meals for org %d: %v", orgID, err)
		}
	}
	helperHandler := handlers.NewHelperHandler(db)
	adminHandler.Photos, helperHandler.Photos = photos, photos
	inviteHandler := handlers.NewInviteHandler(db)
	teamHandler := handlers.NewTeamHandler(db)
	orgHandler := handlers.NewOrgHandler(db)
	staffCalHandler := handlers.NewStaffCalendarHandler(db)
	staffCalHandler.EnsureSchedule = func(date time.Time) {
		if err := sched.GenerateScheduleForDate(date); err != nil {
			log.Printf("Warning: schedule for %s: %v", date.Format("2006-01-02"), err)
		}
	}
	staffCalHandler.RefreshCleaning = refreshCleaning
	notificationsHandler := handlers.NewNotificationsHandler(db)
	notificationsHandler.Web = d.WebPush

	// Auth routes
	middleware.TokenVersionLookup = func(userID uint) (int, bool) {
		var v int
		res := db.Raw("SELECT token_version FROM users WHERE id = ?", userID).Scan(&v)
		return v, res.Error == nil && res.RowsAffected > 0
	}
	authMw := middleware.Auth()
	orgMw := middleware.OrgContext(db)

	// Защита от перебора паролей: неудачные попытки с одного адреса.
	loginLimit := middleware.RateLimit(middleware.RateLimitOptions{Max: 10, Per: 15 * time.Minute, OnlyFailures: true})
	registerLimit := middleware.RateLimit(middleware.RateLimitOptions{Max: 10, Per: time.Hour})
	// Рецепты и комментарии — с запасом для живого человека, но без потока, раздувающего базу.
	recipeCreateLimit := middleware.RateLimit(middleware.RateLimitOptions{Max: 200, Per: time.Hour, ByUser: true})
	// «Рецепт по ссылке»: сверх лимита недели (recipelink) — чтобы сервер не гоняли по чужим сайтам и не слали снимки потоком.
	recipeLinkLimit := middleware.RateLimit(middleware.RateLimitOptions{Max: 30, Per: time.Hour, ByUser: true})
	recipeLinkSaveLimit := middleware.RateLimit(middleware.RateLimitOptions{Max: 30, Per: time.Hour, ByUser: true}) // за раз до 10 рецептов
	recipeLinkAddrLimit := middleware.RateLimit(middleware.RateLimitOptions{Max: 60, Per: 24 * time.Hour})
	// Подсказка «Что нужно» зовётся, пока человек печатает рецепт: предел только от зацикленного клиента.
	suggestLimit := middleware.RateLimit(middleware.RateLimitOptions{Max: 600, Per: time.Hour, ByUser: true})
	// Каждая смена посуды пересобирает черновики недель: живому человеку хватит с запасом, зацикленному клиенту нет.
	kitchenLimit := middleware.RateLimit(middleware.RateLimitOptions{Max: 300, Per: time.Hour, ByUser: true})
	forgotLimit := middleware.RateLimit(middleware.RateLimitOptions{Max: 5, Per: 15 * time.Minute})
	// Письма при смене почты (запрос и «отправить ещё раз») — отдельный счётчик.
	emailLimit := middleware.RateLimit(middleware.RateLimitOptions{Max: 10, Per: 15 * time.Minute})
	// Ссылки из писем (проверка, подтверждение, отмена, откат) — свой счётчик неудач: истёкшая ссылка
	// или повторный клик не съедают попытки входа у всех за тем же адресом.
	linkLimit := middleware.RateLimit(middleware.RateLimitOptions{Max: 20, Per: 15 * time.Minute, OnlyFailures: true})

	// Обновление и выход: не вход, но без лимита их можно слать потоком (DoS/лог-шум). Запас большой для живого клиента.
	refreshLimit := middleware.RateLimit(middleware.RateLimitOptions{Max: 120, Per: 15 * time.Minute})

	// Вход через Apple, Google и код из письма (internal/handlers/social.go, email_code.go).
	codeLimit := middleware.RateLimit(middleware.RateLimitOptions{Max: 10, Per: 15 * time.Minute})
	// Потолок на весь сервер для маршрутов, шлющих письма посторонним адресам (коды входа, сброс пароля):
	// с ротацией IP можно исчерпать общую квоту почты и спамить чужие ящики. Запас много выше реальной нагрузки.
	emailGlobalLimit := middleware.RateLimit(middleware.RateLimitOptions{Max: 2000, Per: time.Hour, Global: true})
	nonceLimit := middleware.RateLimit(middleware.RateLimitOptions{Max: 60, Per: 15 * time.Minute})
	// Вход на сайт по QR (internal/handlers/qr_login.go): страница входа создаёт запрос раз в 60 с до 5 минут
	// и опрашивает его раз в 2 с; приложение шлёт код, «Войти» и «Отмена» (лимит подтверждений — в самом обработчике).
	qrCreateLimit := middleware.RateLimit(middleware.RateLimitOptions{Max: 60, Per: 15 * time.Minute})
	qrPollLimit := middleware.RateLimit(middleware.RateLimitOptions{Max: 600, Per: 15 * time.Minute})
	qrAppLimit := middleware.RateLimit(middleware.RateLimitOptions{Max: 60, Per: 15 * time.Minute, ByUser: true})

	// Подключение ИИ-приложений: OAuth (вход и согласие) и MCP-сервер /mcp (docs/work/recipes-mcp/PRD.md).
	oauthServer := oauth.New(db)
	oauth.Connected = handlers.MCPConnected(db)
	oauthServer.Register(router, authMw,
		middleware.RateLimit(middleware.RateLimitOptions{Max: 60, Per: time.Hour}),        // регистрация клиента: у облачных приложений один адрес на всех
		middleware.RateLimit(middleware.RateLimitOptions{Max: 60, Per: 15 * time.Minute}), // начало входа
		middleware.RateLimit(middleware.RateLimitOptions{Max: 60, Per: 15 * time.Minute, OnlyFailures: true}),
		middleware.RateLimit(middleware.RateLimitOptions{Max: 120, Per: 15 * time.Minute})) // отзыв токена: отвечает 200 на всё, считаем все запросы
	mcpHandler := gin.WrapH(mcpserver.Handler(db, oauthServer, router))
	router.POST("/mcp", mcpHandler)
	// Адрес открыли в браузере — страница с инструкцией (web_trust.go), если она есть в веб-сборке.
	router.GET("/mcp", mcpPage(fileExists("./webapp/mcp/en.html"), mcpHandler))
	router.DELETE("/mcp", mcpHandler)

	authGroup := router.Group("/auth")
	{
		authGroup.POST("/register", registerLimit, authHandler.Register)
		authGroup.POST("/login", loginLimit, authHandler.Login)
		authGroup.POST("/refresh", refreshLimit, authHandler.Refresh)
		authGroup.POST("/logout", refreshLimit, authHandler.Logout)
		authGroup.GET("/me", authMw, authHandler.Me)
		authGroup.PATCH("/me", authMw, authHandler.UpdateMe)
		authGroup.DELETE("/me", authMw, loginLimit, authHandler.DeleteMe)
		authGroup.GET("/me/homes", authMw, authHandler.MyHomes)
		authGroup.POST("/password", authMw, loginLimit, authHandler.ChangePassword)
		// Смена почты — с подтверждением по ссылке (internal/handlers/email_change.go).
		authGroup.GET("/email", authMw, authHandler.GetEmailChange)
		authGroup.POST("/email", authMw, emailLimit, loginLimit, authHandler.RequestEmailChange)
		authGroup.DELETE("/email", authMw, authHandler.CancelOwnEmailChange)
		authGroup.POST("/email/resend", authMw, emailLimit, authHandler.ResendEmailChange)
		authGroup.POST("/email/check", linkLimit, authHandler.CheckEmailChange)
		authGroup.POST("/email/confirm", linkLimit, authHandler.ConfirmEmailChange)
		authGroup.POST("/email/cancel", linkLimit, authHandler.CancelEmailChange)
		authGroup.POST("/email/revert", linkLimit, authHandler.RevertEmailChange)
		authGroup.GET("/providers", authHandler.Providers)
		authGroup.POST("/nonce", nonceLimit, authHandler.Nonce)
		authGroup.POST("/qr", qrCreateLimit, authHandler.CreateQR)
		authGroup.GET("/qr/:id", qrPollLimit, authHandler.PollQR)
		authGroup.POST("/qr/scan", authMw, qrAppLimit, authHandler.ScanQR)
		authGroup.POST("/qr/approve", authMw, qrAppLimit, authHandler.ApproveQR)
		authGroup.POST("/qr/decline", authMw, qrAppLimit, authHandler.DeclineQR)
		authGroup.POST("/social/:provider", loginLimit, authHandler.SocialSignIn)
		authGroup.POST("/code", emailGlobalLimit, codeLimit, authHandler.RequestCode)
		authGroup.POST("/code/verify", loginLimit, authHandler.VerifyCode)
		authGroup.POST("/ticket/signup", loginLimit, authHandler.TicketSignup)
		authGroup.POST("/ticket/link", loginLimit, authHandler.TicketLink)
		authGroup.GET("/methods", authMw, authHandler.Methods)
		authGroup.POST("/methods/:provider", authMw, loginLimit, authHandler.AddMethod)
		authGroup.DELETE("/methods/:provider", authMw, loginLimit, authHandler.RemoveMethod)
		authGroup.POST("/reauth/social/:provider", authMw, loginLimit, authHandler.ReauthSocial)
		authGroup.POST("/reauth/password", authMw, loginLimit, authHandler.ReauthPassword)
		authGroup.POST("/reauth/code", authMw, codeLimit, authHandler.ReauthCode)
		authGroup.POST("/reauth/code/verify", authMw, loginLimit, authHandler.ReauthCodeVerify)
		authGroup.POST("/password/forgot", emailGlobalLimit, forgotLimit, authHandler.ForgotPassword)
		authGroup.POST("/password/reset", loginLimit, authHandler.ResetPassword)
		authGroup.POST("/password/reset/check", loginLimit, authHandler.CheckResetToken)
	}

	// Устройства для пушей (без контекста дома: токен — на пользователя)
	meGroup := router.Group("/me", authMw)
	{
		meGroup.GET("/web-push", notificationsHandler.WebPushKey)
		meGroup.POST("/devices", notificationsHandler.RegisterDevice)
		meGroup.DELETE("/devices/:token", notificationsHandler.UnregisterDevice)
		// Экран приложения упал — коротко что случилось (лог и Sentry сервера).
		meGroup.POST("/client-errors", middleware.RateLimit(middleware.RateLimitOptions{Max: 30, Per: 15 * time.Minute}), handlers.ReportClientError)
		// «Сообщить об ошибке» — письмо в поддержку (docs/work/bug-report/PRD.md фронта).
		// Квота почты общая с кодами входа и сбросом пароля, поэтому пределов три: на аккаунт, на адрес и на весь сервер.
		meGroup.POST("/feedback",
			middleware.RateLimit(middleware.RateLimitOptions{Max: 5, Per: time.Hour, ByUser: true, RefundUnavailable: true}),
			middleware.RateLimit(middleware.RateLimitOptions{Max: 20, Per: time.Hour, RefundUnavailable: true}),
			middleware.RateLimit(middleware.RateLimitOptions{Max: 60, Per: time.Hour, Global: true, RefundUnavailable: true}),
			handlers.SendFeedback(db, chat))
		// Чат поддержки «Написать нам» (internal/support): только своя переписка, по номеру из входа.
		sup := handlers.NewSupportHandler(db, chat)
		meGroup.GET("/support", sup.Status)
		meGroup.GET("/support/thread", sup.Thread)
		meGroup.POST("/support/messages", middleware.RateLimit(middleware.RateLimitOptions{Max: 30, Per: time.Hour, ByUser: true, RefundUnavailable: true}), sup.Send)
		meGroup.POST("/support/photos", middleware.RateLimit(middleware.RateLimitOptions{Max: 60, Per: time.Hour, ByUser: true, RefundUnavailable: true}), sup.StartPhoto)
		meGroup.POST("/support/seen", sup.Seen)
	}
	// Вебхук бота поддержки: входа нет, право — два секрета (в адресе и в заголовке). Предел — на неверные секреты.
	router.POST("/telegram/support/:secret", middleware.RateLimit(middleware.RateLimitOptions{Max: 60, Per: 15 * time.Minute, OnlyFailures: true}),
		handlers.SupportWebhook(chat))

	// Открытый ключ для запечатанных секретов (scripts/seal-mail.sh)
	router.GET("/system/sealing-key", func(c *gin.Context) {
		c.JSON(200, gin.H{"public_key": database.SealingPublicKey()})
	})

	// Invite routes
	router.GET("/invites/:token", inviteHandler.GetInvite)
	// Принять приглашение — это и создать аккаунт: общий лимит с регистрацией (10 в час с адреса), иначе приглашениями
	// плодили бы аккаунты без счёта (у каждого свои лимиты на загрузку фото).
	router.POST("/invites/:token/accept", loginLimit, registerLimit, inviteHandler.AcceptInvite)
	// Присоединиться аккаунтом, в который уже вошли (без пароля). Перебор токенов — как у ссылок из писем.
	router.POST("/invites/:token/join", authMw, linkLimit, inviteHandler.JoinInvite)

	// События онбординга для метрик, без личных данных (internal/handlers/events.go).
	// Метка рекламы (utm_*) в только что созданный аккаунт (internal/handlers/attribution.go).
	router.POST("/auth/attribution", authMw, middleware.RateLimit(middleware.RateLimitOptions{Max: 10, Per: 15 * time.Minute, ByUser: true}),
		handlers.PostAttribution(db))
	router.POST("/events", authMw, middleware.RateLimit(middleware.RateLimitOptions{Max: 30, Per: 15 * time.Minute, ByUser: true}),
		middleware.RateLimit(middleware.RateLimitOptions{Max: 3000, Per: time.Hour, Global: true}), handlers.PostEvents(db))

	// Ещё один свой дом («Мои дома»): без дома в заголовке, вошедший становится в нём основным админом.
	// Анкета helperday.app/tool: счётчик нажатий без людей и подписка на письмо через неделю (двойное согласие).
	router.POST("/tool/event", middleware.RateLimit(middleware.RateLimitOptions{Max: 60, Per: 15 * time.Minute}),
		middleware.RateLimit(middleware.RateLimitOptions{Max: 3000, Per: time.Hour, Global: true}), handlers.ToolEvent(db))
	router.POST("/tool/subscribe", middleware.RateLimit(middleware.RateLimitOptions{Max: 5, Per: 15 * time.Minute}),
		middleware.RateLimit(middleware.RateLimitOptions{Max: 300, Per: time.Hour, Global: true}), handlers.ToolSubscribe(db))
	router.GET("/tool/confirm", middleware.RateLimit(middleware.RateLimitOptions{Max: 30, Per: 15 * time.Minute}), handlers.ToolConfirm(db))
	router.GET("/tool/unsubscribe", middleware.RateLimit(middleware.RateLimitOptions{Max: 30, Per: 15 * time.Minute}), handlers.ToolUnsubscribe(db))
	router.POST("/tool/unsubscribe", middleware.RateLimit(middleware.RateLimitOptions{Max: 30, Per: 15 * time.Minute}), handlers.ToolUnsubscribe(db))

	// Кнопка «Да, готово» / «Уже готово» в уведомлении (internal/handlers/notify_done.go): входа нет, право — одноразовый
	// токен из пуша (HMAC, одна задача и один человек). Перебрать подпись нельзя; предел — от повторов и мусора.
	// Без отдельного предела на неудачи: истёкшие кнопки (410) у нескольких помощников за одним адресом оператора
	// не должны блокировать верные нажатия.
	router.POST("/notify/done", middleware.RateLimit(middleware.RateLimitOptions{Max: 60, Per: 15 * time.Minute}), helperHandler.DoneFromPush)

	router.POST("/orgs", authMw, middleware.RateLimit(middleware.RateLimitOptions{Max: 20, Per: time.Hour}), authHandler.CreateHome)

	// Org routes (auth + org context required)
	orgsGroup := router.Group("/orgs", authMw, orgMw)
	{
		orgsGroup.PATCH("/:orgId", middleware.Require(middleware.CapManageSettings), authHandler.RenameHome)
		orgsGroup.POST("/:orgId/invites", middleware.Require(middleware.CapManageTeam),
			middleware.RateLimit(middleware.RateLimitOptions{Max: 30, Per: time.Hour, ByUser: true}), inviteHandler.CreateInvite)
		// Онбординг: день, собранный до аккаунта (internal/handlers/plan.go). Заводит регулярные задачи и типы блюд — только админы.
		orgsGroup.POST("/:orgId/plan", middleware.Require(middleware.CapManageRoutines), middleware.Require(middleware.CapManageRecipes),
			middleware.RateLimit(middleware.RateLimitOptions{Max: 20, Per: time.Hour, ByUser: true}), adminHandler.SavePlan)
		// Список команды видят и модераторы — имена и роли, чтобы ставить задачи людям (решение 21.11.2026).
		orgsGroup.GET("/:orgId/members", middleware.Require(middleware.CapManageSchedule), orgHandler.GetMembers)
		orgsGroup.PATCH("/:orgId/members/:userId", middleware.Require(middleware.CapManageTeam), teamHandler.UpdateMember)
		orgsGroup.DELETE("/:orgId/members/:userId", middleware.Require(middleware.CapManageTeam), teamHandler.RemoveMember)
		orgsGroup.POST("/:orgId/leave", teamHandler.Leave)
		orgsGroup.POST("/:orgId/transfer-ownership", loginLimit, middleware.Require(middleware.CapOwnHome), teamHandler.TransferOwnership)
		orgsGroup.GET("/:orgId/invites", middleware.Require(middleware.CapManageTeam), inviteHandler.ListInvites)
		orgsGroup.GET("/:orgId/invites/history", middleware.Require(middleware.CapManageTeam), inviteHandler.InviteHistory)
		orgsGroup.PATCH("/:orgId/invites/:id", middleware.Require(middleware.CapManageTeam), inviteHandler.UpdateInvite)
		orgsGroup.DELETE("/:orgId/invites/:id", middleware.Require(middleware.CapManageTeam), inviteHandler.RevokeInvite)

		// Выходные и праздники сотрудников
		manageTeam := middleware.Require(middleware.CapManageTeam)
		orgsGroup.GET("/:orgId/calendar", staffCalHandler.GetCalendar)
		orgsGroup.GET("/:orgId/members/:userId/schedule-settings", manageTeam, staffCalHandler.GetSettings)
		orgsGroup.PATCH("/:orgId/members/:userId/schedule-settings", manageTeam, staffCalHandler.UpdateSettings)
		orgsGroup.POST("/:orgId/members/:userId/day-setup/hide", manageTeam, staffCalHandler.HideDaySetup)
		orgsGroup.GET("/:orgId/members/:userId/day-overrides", manageTeam, staffCalHandler.ListOverrides)
		orgsGroup.POST("/:orgId/members/:userId/day-overrides", manageTeam, staffCalHandler.CreateOverride)
		orgsGroup.DELETE("/:orgId/members/:userId/day-overrides/:id", manageTeam, staffCalHandler.DeleteOverride)

		// M2: task categories
		orgsGroup.GET("/:orgId/task-categories", orgHandler.GetTaskCategories)
		orgsGroup.POST("/:orgId/task-categories", middleware.Require(middleware.CapManageSettings), orgHandler.CreateTaskCategory)
		orgsGroup.PUT("/:orgId/task-categories/:id", middleware.Require(middleware.CapManageSettings), orgHandler.UpdateTaskCategory)
		orgsGroup.DELETE("/:orgId/task-categories/:id", middleware.Require(middleware.CapManageSettings), orgHandler.DeleteTaskCategory)

		// Redesign v2: настройки организации (лимит задач высокой важности)
		orgsGroup.GET("/:orgId/settings", orgHandler.GetOrgSettings)
		orgsGroup.PUT("/:orgId/settings", middleware.Require(middleware.CapManageSettings), orgHandler.UpdateOrgSettings)

		// Уведомления: свои настройки в этом доме
		orgsGroup.GET("/:orgId/notification-prefs", notificationsHandler.GetPrefs)
		orgsGroup.PUT("/:orgId/notification-prefs", notificationsHandler.UpdatePrefs)
		orgsGroup.POST("/:orgId/notification-prefs/test", middleware.RateLimit(middleware.RateLimitOptions{Max: 5, Per: 10 * time.Minute}), notificationsHandler.SendTest)
	}

	// Веб-версия приложения (Expo) — по адресу /app. Старые интерфейсы /admin2 и /helper2
	// работали без входа и с новым API (нужна авторизация) уже не работают — ведём в новый.
	hasWebApp := handlers.RegisterWebApp(router, "./webapp")
	if hasWebApp {
		toApp := func(c *gin.Context) { c.Redirect(302, handlers.WebAppPrefix+"/") }
		router.GET("/admin2/", toApp)
		router.GET("/helper2/", toApp)
	} else {
		router.GET("/admin2/", func(c *gin.Context) {
			c.HTML(200, "admin2.html", nil)
		})
		router.GET("/helper2/", func(c *gin.Context) {
			c.HTML(200, "helper2.html", nil)
		})
	}

	// Admin routes
	admin := router.Group("/admin")
	{
		// Web pages
		admin.GET("/", func(c *gin.Context) {
			c.HTML(200, "admin.html", nil)
		})

		// API routes (auth + org required; RBAC через Require() на уровне хендлера)
		api := admin.Group("/api", authMw, orgMw, middleware.MaxBody(apiMaxBody), planSync(db))
		{
			// Recipes
			api.GET("/recipes", adminHandler.GetRecipes)
			api.GET("/recipes/:id", adminHandler.GetRecipe)
			api.POST("/recipes", middleware.Require(middleware.CapManageRecipes), recipeCreateLimit, adminHandler.CreateRecipe)
			// Что нужно рецепту и войдёт ли партия в посуду дома (готовка впрок, контракт §4.1 и §14.23).
			api.POST("/recipes/needs-suggest", middleware.Require(middleware.CapManageRecipes), suggestLimit, adminHandler.SuggestRecipeNeeds)
			api.GET("/recipes/:id/fit", adminHandler.RecipeFit)
			api.PUT("/recipes/:id", middleware.Require(middleware.CapEditRecipes), adminHandler.UpdateRecipe)
			api.PUT("/recipes/:id/rating", middleware.Require(middleware.CapManageRecipes), adminHandler.SetRecipeRating)
			// Убранные рецепты и «Поправить» (docs/work/recipe-cleanup во фронте): только тот, кто ведёт дом.
			api.GET("/recipes/:id/menu-use", middleware.Require(middleware.CapManageRecipes), adminHandler.GetRecipeMenuUse)
			api.POST("/recipes/:id/remove", middleware.Require(middleware.CapManageRecipes), adminHandler.RemoveRecipe)
			api.POST("/recipes/:id/restore", middleware.Require(middleware.CapManageRecipes), adminHandler.RestoreRecipe)
			api.POST("/recipes/:id/fix-done", middleware.Require(middleware.CapManageRecipes), adminHandler.RecipeFixDone)
			api.DELETE("/recipes/:id", middleware.Require(middleware.CapManageRecipes), adminHandler.DeleteRecipe)
			// Загрузка рецептов: файл CSV; текст — предпросмотр (dry_run) и сохранение (старые версии приложения); отмена — сутки.
			// «Рецепт по ссылке» (internal/recipelink): остаток, разбор, сохранение отмеченных.
			api.GET("/recipe-links", middleware.Require(middleware.CapManageRecipes), adminHandler.RecipeLinkStatus)
			api.POST("/recipe-links", middleware.Require(middleware.CapManageRecipes), recipeLinkLimit, recipeLinkAddrLimit,
				middleware.RaiseMaxBody(recipelink.MaxBody), adminHandler.ParseRecipeLink)
			api.POST("/recipe-links/save", middleware.Require(middleware.CapManageRecipes), recipeLinkSaveLimit, adminHandler.SaveRecipeLinks)
			api.GET("/recipe-imports", middleware.Require(middleware.CapManageRecipes), adminHandler.RecentRecipeImports)
			api.POST("/recipe-imports", middleware.Require(middleware.CapManageRecipes), adminHandler.ImportRecipes)
			api.POST("/recipe-imports/csv", middleware.Require(middleware.CapManageRecipes), adminHandler.ImportRecipesCSV)
			api.DELETE("/recipe-imports/:id", middleware.Require(middleware.CapManageRecipes), adminHandler.UndoRecipeImport)
			// Фото готового блюда (docs/work/recipe-photos/PRD.md во фронте): ссылки на запись в бакет, подтверждение, удаление.
			// Любой участник — как правка рецепта. Старая загрузка через сервер (без проверки размера и содержимого) убрана.
			api.POST("/recipes/:id/photos/uploads", middleware.Require(middleware.CapEditRecipes),
				middleware.RateLimit(middleware.RateLimitOptions{Max: 60, Per: time.Hour, ByUser: true, RefundUnavailable: true}),
				adminHandler.CreatePhotoUpload)
			photoLimit := middleware.RateLimit(middleware.RateLimitOptions{Max: 120, Per: time.Hour, ByUser: true, RefundUnavailable: true})
			api.POST("/recipes/:id/photos", middleware.Require(middleware.CapEditRecipes), photoLimit, adminHandler.ConfirmPhoto)
			api.DELETE("/recipes/:id/photos/:photo_id", middleware.Require(middleware.CapEditRecipes), photoLimit, adminHandler.DeletePhoto)

			// Meal times
			api.GET("/mealtimes", adminHandler.GetMealTimes)
			api.GET("/mealtimes/:id", adminHandler.GetMealTime)
			api.POST("/mealtimes", middleware.Require(middleware.CapManageSchedule), adminHandler.CreateMealTime)
			api.PUT("/mealtimes/:id", middleware.Require(middleware.CapManageSchedule), adminHandler.UpdateMealTime)
			api.DELETE("/mealtimes/:id", middleware.Require(middleware.CapManageSchedule), adminHandler.DeleteMealTime)

			// Cleaning zones
			api.GET("/zones", adminHandler.GetCleaningZones)
			api.GET("/zones/:id", adminHandler.GetCleaningZone)
			api.POST("/zones", middleware.Require(middleware.CapManageSchedule), adminHandler.CreateCleaningZone)
			api.PUT("/zones/:id", middleware.Require(middleware.CapManageSchedule), adminHandler.UpdateCleaningZone)
			api.DELETE("/zones/:id", middleware.Require(middleware.CapManageSchedule), adminHandler.DeleteCleaningZone)

			// Childcare schedules
			api.GET("/childcare", adminHandler.GetChildcareSchedules)
			api.GET("/childcare/:id", adminHandler.GetChildcareSchedule)
			api.POST("/childcare", middleware.Require(middleware.CapManageSchedule), adminHandler.CreateChildcareSchedule)
			api.PUT("/childcare/:id", middleware.Require(middleware.CapManageSchedule), adminHandler.UpdateChildcareSchedule)
			api.DELETE("/childcare/:id", middleware.Require(middleware.CapManageSchedule), adminHandler.DeleteChildcareSchedule)

			// Task management (менять расписание может только тот, у кого manage_schedule — не помощник)
			api.GET("/tasks/:id", adminHandler.GetTask)
			api.PUT("/tasks/:id", middleware.Require(middleware.CapManageSchedule), adminHandler.UpdateTask)
			api.PUT("/tasks/:id/day-decision", middleware.Require(middleware.CapManageSchedule), adminHandler.SetTaskDayDecision)
			api.POST("/tasks/:id/recipes", middleware.Require(middleware.CapManageSchedule), adminHandler.AddRecipeToTask)
			api.PUT("/tasks/:id/servings", middleware.Require(middleware.CapManageSchedule), adminHandler.SetTaskServings)
			api.POST("/tasks/:id/swap", middleware.Require(middleware.CapManageSchedule), adminHandler.SwapTaskRecipe)
			api.POST("/tasks/:id/swap/undo", middleware.Require(middleware.CapManageSchedule), adminHandler.UndoTaskSwap)
			// На два раза: приготовить блюдо и на другой день.
			api.GET("/tasks/:id/batch-days", middleware.Require(middleware.CapManageSchedule), adminHandler.BatchDays)
			api.PUT("/tasks/:id/batch", middleware.Require(middleware.CapManageSchedule), adminHandler.SetBatch)
			api.DELETE("/batches/:id", middleware.Require(middleware.CapManageSchedule), adminHandler.CancelBatch)
			api.POST("/batches/:id/answer", middleware.Require(middleware.CapViewSchedule), adminHandler.AnswerBatch) // помощник — о своей еде, когда настал второй день
			// День заготовки (задача 07 автоплана): видят все; готовки составляет тот, кто правит меню; отмечает помощник.
			api.GET("/tasks/:id/prep", middleware.Require(middleware.CapViewSchedule), adminHandler.GetPrep)
			api.GET("/tasks/:id/prep/meals", middleware.Require(middleware.CapManageSchedule), adminHandler.PrepMeals)
			api.POST("/tasks/:id/prep/cooks", middleware.Require(middleware.CapManageSchedule), adminHandler.AddPrepCook)
			api.DELETE("/prep-cooks/:id", middleware.Require(middleware.CapManageSchedule), adminHandler.RemovePrepCook)
			// Количество, выход из «не помещается», перенос и отмена — manage_routines (решение С3).
			api.PUT("/prep-cooks/:id", middleware.Require(middleware.CapManageRoutines), adminHandler.ChangePrepCook)
			api.PUT("/prep-cooks/:id/fit", middleware.Require(middleware.CapManageRoutines), adminHandler.SetPrepCookFit)
			api.GET("/tasks/:id/prep/days", middleware.Require(middleware.CapManageRoutines), adminHandler.PrepMoveDays)
			api.POST("/tasks/:id/prep/move", middleware.Require(middleware.CapManageRoutines), adminHandler.MovePrep)
			api.POST("/tasks/:id/prep/cancel", middleware.Require(middleware.CapManageRoutines), adminHandler.CancelPrep)
			api.POST("/prep-cooks/:id/done", middleware.Require(middleware.CapViewSchedule), adminHandler.PrepCookDone)
			api.DELETE("/prep-cooks/:id/done", middleware.Require(middleware.CapViewSchedule), adminHandler.PrepCookUndo)
			// Еда без лишнего (дома пачки): «Вышло меньше / больше» у любой готовки — отмечают все, кто видит её еду.
			api.GET("/cooks/:id/yield", middleware.Require(middleware.CapViewSchedule), adminHandler.CookYield)
			api.POST("/cooks/:id/yield", middleware.Require(middleware.CapViewSchedule), adminHandler.SetCookYield)
			api.POST("/cooks/:id/left", middleware.Require(middleware.CapViewSchedule), adminHandler.CookLeft)
			api.POST("/cooks/:id/yield/undo", middleware.Require(middleware.CapViewSchedule), adminHandler.UndoCookYield)
			api.POST("/cooks/:id/not-done", middleware.Require(middleware.CapViewSchedule), adminHandler.MarkCookNotDone)
			api.DELETE("/cooks/:id/not-done", middleware.Require(middleware.CapViewSchedule), adminHandler.UnmarkCookNotDone)
			api.POST("/cooks/:id/not-done/choice", middleware.Require(middleware.CapManageSchedule), adminHandler.ChooseCookNotDone)
			// Запас (задача 06 автоплана): видят все; положить, «Съели», «Выбросили» — manage_stock (и помощник);
			// отдать в еду — manage_schedule.
			api.GET("/stock", middleware.Require(middleware.CapViewSchedule), adminHandler.GetStock)
			api.POST("/stock", middleware.Require(middleware.CapManageStock), adminHandler.AddPack)
			api.POST("/stock/:id/close", middleware.Require(middleware.CapManageStock), adminHandler.ClosePack)
			api.POST("/stock/:id/reopen", middleware.Require(middleware.CapManageStock), adminHandler.ReopenPack)
			api.POST("/stock/:id/left", middleware.Require(middleware.CapManageStock), adminHandler.PackLeft)
			api.PUT("/stock/:id/type", middleware.Require(middleware.CapManageStock), adminHandler.SetPackType)
			api.GET("/stock/:id/meals", middleware.Require(middleware.CapManageSchedule), adminHandler.PackMeals)
			api.PUT("/stock/:id/meal", middleware.Require(middleware.CapManageSchedule), adminHandler.PutPack)
			api.GET("/tasks/:id/packs", middleware.Require(middleware.CapManageSchedule), adminHandler.TaskPacks)
			// План недели (задача 09 автоплана): видят все; собрать, править, утвердить, ответить на «День заготовки не
			// состоялся» и «Кухня» — manage_routines; «Не ела» — manage_stock (и помощник).
			api.GET("/week-plans", middleware.Require(middleware.CapViewSchedule), adminHandler.GetWeekPlans)
			api.POST("/week-plans/build", middleware.Require(middleware.CapManageRoutines), adminHandler.BuildWeekPlan)
			api.POST("/week-plans/:id/approve", middleware.Require(middleware.CapManageRoutines), adminHandler.ApproveWeekPlan)
			api.POST("/week-plans/:id/edit", middleware.Require(middleware.CapManageRoutines), adminHandler.EditWeekPlan)
			api.POST("/week-plans/:id/prep-missed", middleware.Require(middleware.CapManageRoutines), adminHandler.ResolvePrepMissed)
			// «Оставить как было» (CR-20): убрать черновик рядом с утверждённым планом.
			api.POST("/week-plans/:id/discard", middleware.Require(middleware.CapManageRoutines), adminHandler.DiscardWeekPlan)
			api.GET("/kitchen-rules", middleware.Require(middleware.CapViewSchedule), adminHandler.GetKitchenRules)
			api.PUT("/kitchen-rules", middleware.Require(middleware.CapManageRoutines), adminHandler.PutKitchenRules)
			// «Посуда и техника»: видят все, правит тот же, кто «Кухню».
			api.GET("/kitchen-equipment", middleware.Require(middleware.CapViewSchedule), adminHandler.GetKitchenEquipment)
			api.PUT("/kitchen-equipment", middleware.Require(middleware.CapManageRoutines), kitchenLimit, adminHandler.PutKitchenEquipment)
			api.POST("/kitchen-equipment/later", middleware.Require(middleware.CapManageRoutines), adminHandler.KitchenEquipmentLater)
			api.POST("/kitchen-equipment/recalculate", middleware.Require(middleware.CapManageRoutines), kitchenLimit, adminHandler.RecalculateKitchen)
			api.POST("/tasks/:id/refused", middleware.Require(middleware.CapManageStock), adminHandler.SetRefused)
			api.DELETE("/tasks/:id/refused", middleware.Require(middleware.CapManageStock), adminHandler.SetRefused)
			// «Дома» (задача 13 автоплана, PRD 6.8): видят все, у кого покупки; внести и поправить — manage_stock;
			// подсказка перед заменой блюда — manage_schedule, как замена.
			api.GET("/pantry", middleware.Require(middleware.CapViewShopping), adminHandler.GetPantry)
			api.POST("/pantry", middleware.Require(middleware.CapManageStock), adminHandler.AddPantryItem)
			api.PUT("/pantry/:id", middleware.Require(middleware.CapManageStock), adminHandler.UpdatePantryItem)
			api.GET("/tasks/:id/pantry", middleware.Require(middleware.CapManageSchedule), adminHandler.TaskPantry)
			api.DELETE("/tasks/:id/recipes/:recipe_id", middleware.Require(middleware.CapManageSchedule), adminHandler.RemoveRecipeFromTask)
			api.POST("/tasks/:id/zones", middleware.Require(middleware.CapManageSchedule), adminHandler.AddZoneToTask)
			api.DELETE("/tasks/:id/zones/:zone_id", middleware.Require(middleware.CapManageSchedule), adminHandler.RemoveZoneFromTask)

			// «Ритм дома»: регулярные задачи и типы блюд
			api.GET("/routines", middleware.Require(middleware.CapManageSchedule), adminHandler.GetRoutines)
			api.GET("/routines/day-off", middleware.Require(middleware.CapManageSchedule), adminHandler.GetRoutinesDayOff)
			api.GET("/routines/:id", middleware.Require(middleware.CapManageSchedule), adminHandler.GetRoutine)
			api.POST("/routines", middleware.Require(middleware.CapManageRoutines), adminHandler.CreateRoutine)
			api.PUT("/routines/:id", middleware.Require(middleware.CapManageRoutines), adminHandler.UpdateRoutine)
			api.PATCH("/routines/:id/active", middleware.Require(middleware.CapManageRoutines), adminHandler.SetRoutineActive)
			api.DELETE("/routines/:id", middleware.Require(middleware.CapManageRoutines), adminHandler.DeleteRoutine)
			api.PUT("/routines/:id/day-decision", middleware.Require(middleware.CapManageSchedule), adminHandler.SetRoutineDayDecision)
			// Журнал рецептов: кто и почему сменил блюдо в задаче или рецепт (RT-69).
			api.GET("/recipe-changes", middleware.Require(middleware.CapManageRoutines), adminHandler.GetRecipeChanges)
			api.GET("/dish-types", adminHandler.GetDishTypes)
			api.POST("/dish-types", middleware.Require(middleware.CapManageRecipes), adminHandler.CreateDishType)
			api.PUT("/dish-types/:id", middleware.Require(middleware.CapManageRecipes), adminHandler.UpdateDishType)
			api.DELETE("/dish-types/:id", middleware.Require(middleware.CapManageRecipes), adminHandler.DeleteDishType)

			// Custom one-off tasks
			api.POST("/custom-tasks", middleware.Require(middleware.CapManageSchedule), adminHandler.CreateCustomTask)
			api.DELETE("/custom-tasks/:id", middleware.Require(middleware.CapManageSchedule), adminHandler.DeleteCustomTask)
			api.GET("/recurring-tasks", adminHandler.GetRecurringTasks)
			api.POST("/recurring-tasks", middleware.Require(middleware.CapManageSchedule), adminHandler.CreateRecurringTask)
			api.DELETE("/recurring-tasks/:id", middleware.Require(middleware.CapManageSchedule), adminHandler.DeleteRecurringTask)

			// Schedule management
			// Пересборка ближайших дней своего дома (раньше любой вошедший стирал задачи всех домов).
			api.POST("/regenerate-schedule", middleware.Require(middleware.CapManageSchedule), func(c *gin.Context) {
				orgID := middleware.MustMembership(c).OrganizationID
				days := 7

				// Normalize to start of day so today's schedule is always included
				now := time.Now()
				today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
				endDate := today.AddDate(0, 0, days)

				log.Println("Clearing schedules from", today.Format("2006-01-02"), "to", endDate.Format("2006-01-02"))

				// Delete in correct order, but KEEP custom tasks (task_type = 'custom')
				// 1. Delete meal_recipes for non-custom tasks
				if err := db.Transaction(func(tx *gorm.DB) error {
					uid, _ := c.Get(middleware.ContextKeyUserID)
					id, _ := uid.(uint)
					if err := recipelog.TagAs(tx, recipelog.Actor{Kind: recipelog.ActorUser, UserID: id, Cause: recipelog.CauseRegenerate},
						recipelog.ReasonRegenerate); err != nil {
						return err
					}
					return tx.Exec(`DELETE FROM meal_recipes WHERE schedule_task_id IN (
					SELECT st.id FROM schedule_tasks st
					JOIN daily_schedules ds ON ds.id = st.schedule_id
					WHERE ds.organization_id = ? AND ds.date >= ? AND ds.date < ? AND st.task_type != 'custom'
				)`, orgID, today, endDate).Error
				}); err != nil {
					log.Printf("Warning: Failed to delete meal_recipes: %v", err)
				}

				// 2. Delete task_zones for non-custom tasks
				if err := db.Exec(`DELETE FROM task_zones WHERE schedule_task_id IN (
					SELECT st.id FROM schedule_tasks st
					JOIN daily_schedules ds ON ds.id = st.schedule_id
					WHERE ds.organization_id = ? AND ds.date >= ? AND ds.date < ? AND st.task_type != 'custom'
				)`, orgID, today, endDate).Error; err != nil {
					log.Printf("Warning: Failed to delete task_zones: %v", err)
				}

				// 3. Delete non-custom schedule_tasks
				if err := db.Exec(`DELETE FROM schedule_tasks
					WHERE task_type != 'custom'
					AND schedule_id IN (SELECT id FROM daily_schedules WHERE organization_id = ? AND date >= ? AND date < ?)`,
					orgID, today, endDate).Error; err != nil {
					log.Printf("Warning: Failed to delete schedule tasks: %v", err)
				}

				// 4. Delete daily_schedules that have no tasks left
				if err := db.Exec(`DELETE FROM daily_schedules
					WHERE organization_id = ? AND date >= ? AND date < ?
					AND id NOT IN (SELECT DISTINCT schedule_id FROM schedule_tasks)`,
					orgID, today, endDate).Error; err != nil {
					log.Printf("Warning: Failed to delete empty daily schedules: %v", err)
				}

				// 5. Reset generated=false on schedules that still exist (have custom tasks only)
				if err := db.Exec(`UPDATE daily_schedules SET generated = false
					WHERE organization_id = ? AND date >= ? AND date < ?`, orgID, today, endDate).Error; err != nil {
					log.Printf("Warning: Failed to reset generated flag: %v", err)
				}

				log.Println("Old schedules cleared, generating new schedules...")

				// Generate new schedules
				if err := sched.GenerateScheduleForOrgNextDays(orgID, days); err != nil {
					log.Printf("regenerate schedule for org %d: %v", orgID, err)
					c.JSON(500, gin.H{"error": "internal server error"})
					return
				}
				c.JSON(200, gin.H{"message": "Schedule regenerated successfully"})
			})
		}
	}

	// Helper routes
	helper := router.Group("/helper")
	{
		// Web pages
		helper.GET("/", func(c *gin.Context) {
			c.HTML(200, "helper.html", nil)
		})

		// API routes (auth + org required)
		api := helper.Group("/api", authMw, orgMw, middleware.MaxBody(apiMaxBody), planSync(db))
		{
			// Schedule
			api.GET("/schedule/today", helperHandler.GetTodaySchedule)
			api.GET("/schedule/date/:date", helperHandler.GetScheduleByDate)
			api.GET("/schedule/upcoming", helperHandler.GetUpcomingSchedules)

			// Tasks
			api.POST("/tasks/:id/complete", helperHandler.CompleteTask)
			api.POST("/tasks/:id/uncomplete", helperHandler.UncompleteTask)
			api.POST("/tasks/:id/checklist/:index", helperHandler.SetChecklistItem)

			// Shopping list
			// Старые /helper/api/shopping* (без списков и без проверки прав) удалены: клиент давно на /shopping-lists.

			// Списки покупок (раздел «Входящие»)
			viewShop := middleware.Require(middleware.CapViewShopping)
			manageShop := middleware.Require(middleware.CapManageShopping)
			// Один живой список (договор — docs/work/shopping/PRD.md во фронте).
			api.GET("/shopping", viewShop, helperHandler.GetShopping)
			api.POST("/shopping/items", manageShop, helperHandler.AddShoppingItem)
			api.PATCH("/shopping/items/:id", manageShop, helperHandler.EditShoppingItem)
			api.DELETE("/shopping/items/:id", manageShop, helperHandler.DeleteShoppingItem)
			api.POST("/shopping/items/:id/tick", manageShop, helperHandler.TickShoppingItem)
			api.POST("/shopping/items/:id/keep", manageShop, helperHandler.KeepShoppingItem)
			// «Кастрюля теперь есть?» меняет «Кухню», поэтому право — её, а не покупок.
			api.POST("/shopping/items/:id/equipment", middleware.Require(middleware.CapManageRoutines), helperHandler.AnswerShoppingEquipment)
			api.POST("/shopping/past/clear", manageShop, helperHandler.ClearShoppingPast)
			api.POST("/shopping/finish", manageShop, helperHandler.FinishShopping)
			api.GET("/shopping/history", viewShop, helperHandler.GetShoppingHistory)
			api.GET("/shopping/history/:id", viewShop, helperHandler.GetShoppingTrip)
			api.GET("/shopping/menu", viewShop, helperHandler.GetMenuPlan)
			api.POST("/shopping/menu", manageShop, helperHandler.AddMenuDays)
			api.POST("/shopping/pantry", manageShop, helperHandler.TakeFromPantry)
			// Сборки 3–5.
			api.GET("/shopping-lists", viewShop, helperHandler.GetShoppingLists)
			api.POST("/shopping-lists", manageShop, helperHandler.CreateShoppingList)
			api.GET("/shopping-lists/suggestions", viewShop, helperHandler.GetShoppingSuggestions)
			api.GET("/shopping-lists/menu", viewShop, helperHandler.GetShoppingMenu)
			api.POST("/shopping-lists/from-menu", manageShop, helperHandler.CreateShoppingListFromMenu)
			api.GET("/shopping-lists/:id", viewShop, helperHandler.GetShoppingListByID)
			api.DELETE("/shopping-lists/:id", manageShop, helperHandler.DeleteShoppingList)
			api.POST("/shopping-lists/:id/send", manageShop, helperHandler.SendShoppingList)
			api.POST("/shopping-lists/:id/viewed", viewShop, helperHandler.MarkShoppingListViewed)
			api.POST("/shopping-lists/:id/close", manageShop, helperHandler.CloseShoppingList)
			api.POST("/shopping-lists/:id/items", manageShop, helperHandler.AddShoppingListEntry)
			api.PATCH("/shopping-lists/:id/items/:itemId", manageShop, helperHandler.UpdateShoppingListEntry)
			api.DELETE("/shopping-lists/:id/items/:itemId", manageShop, helperHandler.DeleteShoppingListEntry)

			// Recipe details
			api.GET("/recipes/:id", helperHandler.GetRecipeDetails)

			// Childcare
			api.GET("/childcare/today", helperHandler.GetTodayChildcare)
			api.POST("/childcare/today", middleware.Require(middleware.CapManageSchedule), helperHandler.SaveTodayChildcare)
			api.DELETE("/childcare/today", middleware.Require(middleware.CapManageSchedule), helperHandler.DeleteTodayChildcare)
		}
	}

	// Главная: лендинг (landing/), без него — редирект в приложение
	router.GET("/.well-known/apple-app-site-association", handlers.AppleAppSiteAssociation)
	router.GET("/.well-known/change-password", changePassword)
	handlers.LandingViewRecorder = db // заходы на лендинг — событие landing_viewed
	if !handlers.RegisterLanding(router, "./landing") {
		router.GET("/", func(c *gin.Context) {
			if hasWebApp {
				c.Redirect(302, handlers.WebAppPrefix+"/")
				return
			}
			c.Redirect(302, "/helper")
		})
	}

	return router
}

// securityHeaders — защита от встраивания в чужие сайты (кликджекинг), подмены типа и http.
func securityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.Writer.Header()
		h.Set("X-Frame-Options", "DENY")
		// frame-ancestors — против кликджекинга; object-src/base-uri/form-action — безопасная защита
		// в глубину от внедрения (не ломают инлайновые скрипты SPA). Строгий script-src потребует хэшей/nonce
		// в сборке /app — отдельная задача; XSS в /tool/ закрыт в самом коде (экранирование + whitelist языков).
		h.Set("Content-Security-Policy", "frame-ancestors 'none'; object-src 'none'; base-uri 'self'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=(), magnetometer=(), gyroscope=(), accelerometer=()")
		if c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https" {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		c.Next()
	}
}
