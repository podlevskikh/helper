package handlers

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/shopping"
)

// ── Покупки под меню: маршруты сборок 3–5 (новые — shopping.go) ─────────────

// MenuMaxDays — на сколько дней вперёд планировщик собирает меню.
const MenuMaxDays = shopping.MaxDays

func menuDays(s string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 1 || n > MenuMaxDays {
		return 0, false
	}
	return n, true
}

// menuFrom — с какого дня собирать («Добавить в покупки» после утверждения недели); пусто — с сегодня. Дальше, чем
// утверждают недели, — ошибка: каждый такой день пришлось бы заводить.
func (h *HelperHandler) menuFrom(c *gin.Context, s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, true
	}
	d, err := time.Parse("2006-01-02", s)
	if err != nil || d.After(clock.OrgToday(h.db, h.orgID(c)).AddDate(0, 0, shopping.MaxAhead)) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "from must be a date (YYYY-MM-DD) within 4 weeks"})
		return time.Time{}, false
	}
	return d, true
}

func (h *HelperHandler) menuRange(c *gin.Context, n int) (time.Time, time.Time, time.Time) {
	org := h.orgID(c)
	now := clock.OrgNow(h.db, org)
	from := clock.Day(now)
	return from, from.AddDate(0, 0, n-1), now
}

// GET /shopping-lists/menu?days=N — меню с сегодня на N дней (по умолчанию 4).
func (h *HelperHandler) GetShoppingMenu(c *gin.Context) {
	n := 4
	if q := c.Query("days"); q != "" {
		var ok bool
		if n, ok = menuDays(q); !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": "days must be 1..7"})
			return
		}
	}
	from, to, now := h.menuRange(c, n)
	days, err := menu.Menu(h.db, h.orgID(c), from, to, now)
	if err != nil {
		serverError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"from":     from.Format("2006-01-02"),
		"to":       to.Format("2006-01-02"),
		"days":     days,
		"max_days": MenuMaxDays,
	})
}

// POST /shopping-lists/from-menu {days} — сборки 3–5: ещё не добавленные дни — в живой список.
func (h *HelperHandler) CreateShoppingListFromMenu(c *gin.Context) {
	var body struct {
		Days int `json:"days"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	n, ok := menuDays(strconv.Itoa(body.Days))
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "days must be 1..7"})
		return
	}
	h.shopFresh(c)
	if h.shopDo(c, func(s *shopping.Session) error {
		_, err := s.Collect(n, "old-"+strconv.FormatInt(time.Now().UnixNano(), 36))
		return err
	}) {
		h.writeLive(c, http.StatusCreated)
	}
}
