package handlers

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
	"podlevskikh/awesomeProject/internal/recipelog"
)

// Журнал рецептов (models.RecipeChange, internal/recipelog): кто и почему поменял блюда в задачах дня и рецепты.

// recipeActor — кто меняет блюда этим запросом: человек в приложении или ИИ-приложение от его имени.
func recipeActor(c *gin.Context, cause string) recipelog.Actor {
	kind := recipelog.ActorUser
	if middleware.ViaMCP(c) {
		kind = recipelog.ActorMCP
	}
	return recipelog.Actor{Kind: kind, UserID: currentUserID(c), Cause: cause}
}

// rdb — база с действующим лицом запроса: транзакции routines, batches и recipestore подпишут им журнал.
func (h *AdminHandler) rdb(c *gin.Context, cause string) *gorm.DB {
	return recipelog.DB(h.db, recipeActor(c, cause))
}

// tagged — транзакция с подписью журнала: кто — из запроса, cause и reason — что делаем.
func (h *AdminHandler) tagged(c *gin.Context, cause, reason string, fn func(tx *gorm.DB) error) error {
	return h.db.Transaction(func(tx *gorm.DB) error {
		if err := recipelog.TagAs(tx, recipeActor(c, cause), reason); err != nil {
			return err
		}
		return fn(tx)
	})
}

// maxRecipeChanges — сколько строк журнала отдаём одним ответом.
const maxRecipeChanges = 5000

type recipeChangeView struct {
	models.RecipeChange
	Date      string `json:"date,omitempty"` // день задачи: YYYY-MM-DD
	ActorName string `json:"actor_name,omitempty"`
}

// GET /admin/api/recipe-changes?from=&to=&date=&task_id=&recipe_id=&format=csv — журнал рецептов дома.
// from/to — когда меняли (дни дома, по умолчанию последние 7), date — день задачи, recipe_id — был или стал этим.
func (h *AdminHandler) GetRecipeChanges(c *gin.Context) {
	orgID := h.orgID(c)
	loc := clock.OrgLocation(h.db, orgID)
	today := clock.OrgToday(h.db, orgID)
	from, to := today.AddDate(0, 0, -6), today
	for _, p := range []struct {
		key string
		dst *time.Time
	}{{"from", &from}, {"to", &to}} {
		if v := c.Query(p.key); v != "" {
			d, ok := parseDayParam(c, v)
			if !ok {
				return
			}
			*p.dst = d
		}
	}
	if to.Before(from) || to.Sub(from) > 400*24*time.Hour {
		bad(c, "bad_period", "from..to: up to 400 days")
		return
	}
	start := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, loc)
	end := time.Date(to.Year(), to.Month(), to.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, 1)
	q := h.db.Where("organization_id = ? AND created_at >= ? AND created_at < ?", orgID, start, end)
	if v := c.Query("date"); v != "" {
		d, ok := parseDayParam(c, v)
		if !ok {
			return
		}
		q = q.Where("task_date = ?", day10(d))
	}
	if v := c.Query("task_id"); v != "" {
		id, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			bad(c, "bad_task_id", "task_id: number")
			return
		}
		q = q.Where("task_id = ?", id)
	}
	if v := c.Query("recipe_id"); v != "" {
		id, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			bad(c, "bad_recipe_id", "recipe_id: number")
			return
		}
		q = q.Where("old_recipe_id = ? OR new_recipe_id = ?", id, id)
	}
	var rows []models.RecipeChange
	if err := q.Order("created_at DESC, id DESC").Limit(maxRecipeChanges).Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	names := map[uint]string{}
	out := make([]recipeChangeView, 0, len(rows))
	for _, r := range rows {
		v := recipeChangeView{RecipeChange: r}
		if r.ActorUserID != nil {
			n, ok := names[*r.ActorUserID]
			if !ok {
				n = notify.MemberName(h.db, orgID, *r.ActorUserID)
				names[*r.ActorUserID] = n
			}
			v.ActorName = n
		}
		v.CreatedAt = r.CreatedAt.In(loc)
		if r.TaskDate != nil {
			v.Date = day10(*r.TaskDate)
		}
		out = append(out, v)
	}
	if c.Query("format") != "csv" {
		c.JSON(http.StatusOK, gin.H{"from": day10(from), "to": day10(to), "changes": out, "truncated": len(rows) == maxRecipeChanges})
		return
	}
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="recipe-changes-%s-%s.csv"`, day10(from), day10(to)))
	c.Status(http.StatusOK)
	_, _ = c.Writer.Write([]byte("\xEF\xBB\xBF")) // BOM: Excel и Numbers откроют кириллицу
	w := csv.NewWriter(c.Writer)
	_ = w.Write([]string{"when", "task_date", "task", "task_id", "action", "old_recipe", "new_recipe", "fields", "actor", "actor_name", "cause", "reason"})
	for _, v := range out {
		task := ""
		if v.TaskID != 0 {
			task = strconv.FormatUint(uint64(v.TaskID), 10)
		}
		_ = w.Write([]string{v.CreatedAt.Format("2006-01-02 15:04:05"), v.Date, cell(v.TaskTitle), task, v.Action, cell(v.OldName),
			cell(v.NewName), v.Fields, v.ActorKind, cell(v.ActorName), v.Cause, v.Reason})
	}
	w.Flush()
}

// cell — текст из дома в CSV: «=», «+», «-», «@» в начале таблица приняла бы за формулу.
func cell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}
