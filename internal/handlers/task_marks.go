package handlers

import (
	"log"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/analytics"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
)

// Отметки задач для метрик (план аналитики фронта, §3–§4): task_completed / task_uncompleted — только здесь,
// в Postgres; наружу — ночная сводка home_day_summary. «Активация» и «живые дома» считаются по отметкам
// помощника в приложении (source app | web), а не через ИИ-приложение (mcp).

// markSource — откуда отметка: ИИ-приложение (mcp), приложение на телефоне (app) или сайт (web).
func markSource(c *gin.Context) string {
	switch com := eventCommon(c, nil, 0); com.Client {
	case "mcp", "app":
		return com.Client
	}
	return "web"
}

// recordTaskMark — записать отметку или её снятие. Ошибка метрики не мешает отметке (только в журнал).
func recordTaskMark(c *gin.Context, db *gorm.DB, task *models.ScheduleTask, done bool, day time.Time) {
	role := ""
	if m, ok := c.Get(middleware.ContextKeyMembership); ok {
		if mb, ok := m.(*models.Membership); ok {
			role = string(mb.Role)
		}
	}
	saveTaskMark(db, task, currentUserID(c), role, markSource(c), done, day)
}

// markSourcePush — отметка кнопкой в уведомлении («Да, готово», «Уже готово»): POST /notify/done.
const markSourcePush = "push"

// saveTaskMark — строка task_marks: кто (userID, role), откуда (app | web | mcp | push).
func saveTaskMark(db *gorm.DB, task *models.ScheduleTask, userID uint, role, source string, done bool, day time.Time) {
	mark := models.TaskMark{
		OrganizationID: task.OrganizationID,
		TaskID:         task.ID,
		UserID:         userID,
		Role:           role,
		Source:         source,
		Done:           done,
		Routine:        task.RoutineID != nil || task.RecurringTaskID != nil,
		Backdated:      !day.IsZero() && clock.Day(day).Before(clock.OrgToday(db, task.OrganizationID)),
	}
	if err := db.Create(&mark).Error; err != nil {
		log.Printf("task_marks: %v", err)
	}
}

// ── Ночная сводка дома ─────────────────────────────────────────────────────

// summaryHour — с какого часа по времени дома отправляем сводку за вчера: день точно закончился,
// поздние отметки «до полуночи» уже пришли.
const summaryHour = 3

// summaryActiveDays — дома без отметок дольше этого и старше этого в сводку не попадают: мёртвые дома не шлём
// каждую ночь (бюджет событий, план §2).
const summaryActiveDays = 28

// RunHomeDaySummaries — раз в час на ведущем сервере: для домов, где уже summaryHour или позже, — сводка за вчера
// (один раз на дом и день: строка home_day_summaries). Ноль отметок тоже событие: по нему виден сбой после выкатки.
func RunHomeDaySummaries(db *gorm.DB) {
	since := time.Now().AddDate(0, 0, -summaryActiveDays)
	var homes []struct {
		ID       uint
		Timezone string
		Internal bool
		Helpers  int
	}
	if err := db.Raw(`SELECT o.id, o.timezone, COALESCE(u.is_internal, false) AS internal,
			(SELECT count(*) FROM memberships m WHERE m.organization_id = o.id AND m.role = 'helper' AND m.status = 'active') AS helpers
		FROM organizations o LEFT JOIN users u ON u.id = o.owner_user_id
		WHERE o.created_at > ? OR EXISTS (SELECT 1 FROM task_marks k WHERE k.organization_id = o.id AND k.created_at > ?)`,
		since, since).Scan(&homes).Error; err != nil {
		log.Printf("home_day_summary: %v", err)
		return
	}
	for _, h := range homes {
		loc := clock.LoadLocationOr(h.Timezone)
		now := time.Now().In(loc)
		if now.Hour() < summaryHour {
			continue
		}
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
		yesterday := today.AddDate(0, 0, -1)
		day := time.Date(yesterday.Year(), yesterday.Month(), yesterday.Day(), 0, 0, 0, 0, time.UTC)
		res := db.Exec(`INSERT INTO home_day_summaries (organization_id, day, created_at) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, h.ID, day, time.Now())
		if res.Error != nil || res.RowsAffected == 0 {
			continue
		}
		props := homeDayCounts(db, h.ID, yesterday, today)
		props["with_helper"] = h.Helpers > 0
		com := analytics.Common{Internal: h.Internal}
		trackEvent(db, eventWho{home: h.ID, day: true, common: &com}, "home_day_summary", props)
	}
}

// homeDayCounts — отметки дома за [from, to): сколько отмечено и снято, кем (помощник или админы) и откуда.
func homeDayCounts(db *gorm.DB, orgID uint, from, to time.Time) map[string]any {
	var r struct {
		Marks, Unmarks, ByHelper, ByAdmin, App, Web, MCP, Push, Backdated, Routine int
	}
	db.Raw(`SELECT count(*) FILTER (WHERE done) AS marks, count(*) FILTER (WHERE NOT done) AS unmarks,
			count(*) FILTER (WHERE done AND role = 'helper') AS by_helper,
			count(*) FILTER (WHERE done AND role IN ('owner', 'admin', 'manager')) AS by_admin,
			count(*) FILTER (WHERE done AND source = 'app') AS app, count(*) FILTER (WHERE done AND source = 'web') AS web,
			count(*) FILTER (WHERE done AND source = 'mcp') AS mcp, count(*) FILTER (WHERE done AND source = 'push') AS push,
			count(*) FILTER (WHERE done AND backdated) AS backdated, count(*) FILTER (WHERE done AND routine) AS routine
		FROM task_marks WHERE organization_id = ? AND created_at >= ? AND created_at < ?`, orgID, from, to).Scan(&r)
	return map[string]any{"marks": r.Marks, "unmarks": r.Unmarks, "by_helper": r.ByHelper, "by_admin": r.ByAdmin,
		"app": r.App, "web": r.Web, "mcp": r.MCP, "push": r.Push, "backdated": r.Backdated, "routine": r.Routine}
}
