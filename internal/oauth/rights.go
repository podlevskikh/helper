package oauth

import (
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Права подключения (docs/work/mcp-home/PRD.md §7 во фронте): человек включает каждое сам, на экране согласия
// или в «Подключениях». Право хранится в подключении и читается на каждом вызове: выключили — не работает сразу.
// Право не больше роли: на каждом вызове берётся меньшее из двух.
const (
	RightTasks    = "tasks"    // задачи дня и «Распорядок»
	RightKitchen  = "kitchen"  // рецепты, меню и порции
	RightShopping = "shopping" // покупки
	RightTeam     = "team"     // команда и выходные
)

// rightCaps — что роль должна уметь, чтобы право вообще работало. Порядок — как на экране (order).
var rightCaps = map[string][]middleware.Capability{
	Scope:         {middleware.CapManageRecipes},
	RightTasks:    {middleware.CapManageSchedule, middleware.CapManageRoutines},
	RightKitchen:  {middleware.CapManageRecipes, middleware.CapManageSchedule},
	RightShopping: {middleware.CapManageShopping},
	RightTeam:     {middleware.CapManageTeam},
}

var rightOrder = []string{RightTasks, RightKitchen, Scope, RightShopping, RightTeam}

// onByDefault — включены на экране согласия, если приложение их попросило. Права, с которыми уходят имена людей
// (задачи, команда), человек включает сам.
var onByDefault = map[string]bool{Scope: true, RightKitchen: true, RightShopping: true}

// enabled — права, которые включены на сервере (MCP_RIGHTS="tasks,kitchen,shopping,team"). Прежнее recipes работает всегда.
// Выключили — право перестаёт работать и у тех, кто его уже дал.
func enabled() map[string]bool {
	out := map[string]bool{Scope: true}
	for _, r := range strings.Split(os.Getenv("MCP_RIGHTS"), ",") {
		r = strings.TrimSpace(r)
		if _, known := rightCaps[r]; known {
			out[r] = true
		}
	}
	return out
}

// Offered — что показываем на экране согласия и в «Подключениях». Рецепты входят в «Рецепты и меню»:
// когда оно включено, отдельного права на рецепты не предлагаем.
func Offered() []string {
	on := enabled()
	out := []string{}
	for _, r := range rightOrder {
		if on[r] && !(r == Scope && on[RightKitchen]) {
			out = append(out, r)
		}
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func roleAllows(m *models.Membership, right string) bool {
	caps, known := rightCaps[right]
	if !known {
		return false
	}
	for _, c := range caps {
		if !middleware.Can(m, c) {
			return false
		}
	}
	return true
}

// effective — права, которые работают сейчас: даны человеком, включены на сервере и по роли.
func effective(scope string, m *models.Membership) []string {
	on := enabled()
	given := strings.Fields(scope)
	out := []string{}
	for _, r := range rightOrder {
		if contains(given, r) && on[r] && roleAllows(m, r) {
			out = append(out, r)
		}
	}
	return out
}

var (
	errRights = errors.New("bad rights")
	errStale  = errors.New("rights changed")
)

// chosen — что человек включил: только из allowed, хотя бы одно, без повторов.
func chosen(in, allowed []string) ([]string, error) {
	if len(in) > len(rightOrder) {
		return nil, errRights
	}
	out := []string{}
	for _, r := range rightOrder {
		if contains(in, r) {
			out = append(out, r)
		}
	}
	for _, r := range in {
		if !contains(allowed, r) {
			return nil, errRights
		}
	}
	if len(out) == 0 {
		return nil, errRights
	}
	if contains(out, RightKitchen) { // рецепты уже внутри
		kept := out[:0]
		for _, r := range out {
			if r != Scope {
				kept = append(kept, r)
			}
		}
		out = kept
	}
	return out, nil
}

// withOffline — строка прав подключения; offline_access остаётся, если его просили.
func withOffline(rights []string, was string) string {
	if contains(strings.Fields(was), ScopeOffline) {
		rights = append(append([]string{}, rights...), ScopeOffline)
	}
	return strings.Join(rights, " ")
}

type rightView struct {
	Key string `json:"key"`
	On  bool   `json:"on"`
}

// requestRights — переключатели экрана согласия. asked — что попросило приложение (пусто — ничего не уточнило).
func requestRights(asked string) []rightView {
	given := strings.Fields(asked)
	out := []rightView{}
	for _, r := range Offered() {
		// Просит рецепты — попросило и «Рецепты и меню»: для человека это один переключатель.
		want := len(given) == 0 || contains(given, r) || (r == RightKitchen && contains(given, Scope))
		out = append(out, rightView{Key: r, On: want && onByDefault[r]})
	}
	return out
}

// setRights — PUT /me/connections/:id/rights {rights}: «Подключения» → что можно этому приложению. Только своё подключение.
func (s *Server) setRights(c *gin.Context) {
	uid := c.GetUint(middleware.ContextKeyUserID)
	id := middleware.ID(c, "id")
	var in struct {
		Rights []string `json:"rights"`
		// Was — что было на экране: право, выключенное тем временем с другого устройства, устаревшая вкладка не вернёт.
		Was *[]string `json:"was"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBody)
	notFound := func() { c.JSON(http.StatusNotFound, gin.H{"error": "connection not found"}) }
	var mine int64
	s.DB.Model(&models.OAuthGrant{}).Where("id = ? AND user_id = ? AND revoked_at IS NULL", id, uid).Count(&mine)
	if mine == 0 { // сначала подключение: чужое — 404, а не ошибка ввода
		notFound()
		return
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "rights is required", "code": "bad_rights"})
		return
	}
	var g models.OAuthGrant
	more := false
	err := s.DB.Transaction(func(tx *gorm.DB) error {
		// Две правки сразу и «Отключить» навстречу: вторая ждёт и видит итог первой.
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND user_id = ? AND revoked_at IS NULL", id, uid).First(&g).Error; err != nil {
			return err
		}
		if _, ok := (&Server{DB: tx}).activeGrant(g.ID); !ok {
			return gorm.ErrRecordNotFound
		}
		if in.Was != nil && strings.Join(*in.Was, " ") != strings.Join((&Server{DB: tx}).rightsOf(g), " ") {
			return errStale
		}
		allowed := Offered()
		if contains(strings.Fields(g.Scope), Scope) {
			allowed = append(allowed, Scope) // прежнее «только рецепты» можно оставить как есть
		}
		rights, err := chosen(in.Rights, allowed)
		if err != nil {
			return err
		}
		for _, r := range rights {
			more = more || !contains(strings.Fields(g.Scope), r)
		}
		g.Scope = withOffline(rights, g.Scope)
		return tx.Model(&models.OAuthGrant{}).Where("id = ?", g.ID).Update("scope", g.Scope).Error
	})
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		notFound()
	case errors.Is(err, errStale):
		c.JSON(http.StatusConflict, gin.H{"error": "the rights have changed, reload", "code": "stale"})
	case errors.Is(err, errRights):
		c.JSON(http.StatusBadRequest, gin.H{"error": "choose at least one right of the offered ones", "code": "bad_rights"})
	case err != nil:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "server error"})
	default:
		if more {
			s.announce(c.Request, g, true)
		}
		c.JSON(http.StatusOK, gin.H{"id": g.ID, "scope": g.Scope, "rights": s.rightsOf(g), "offered": Offered()})
	}
}

// mayMail — письмо о новых правах: об одном и том же наборе — раз в сутки (наборов мало, почту переключателем не засыпать),
// а новый набор объявляем всегда.
func (s *Server) mayMail(grant uint, rights string, now time.Time) bool {
	s.annMu.Lock()
	defer s.annMu.Unlock()
	if s.announced == nil {
		s.announced = map[string]time.Time{}
	}
	for k, t := range s.announced {
		if now.Sub(t) > 24*time.Hour {
			delete(s.announced, k)
		}
	}
	key := strconv.FormatUint(uint64(grant), 10) + " " + rights
	if _, done := s.announced[key]; done {
		return false
	}
	s.announced[key] = now
	return true
}

// rightsOf — что работает у подключения сейчас.
func (s *Server) rightsOf(g models.OAuthGrant) []string {
	var m models.Membership
	if s.DB.Where("user_id = ? AND organization_id = ? AND status = ?", g.UserID, g.OrgID, models.MembershipActive).First(&m).Error != nil {
		return []string{}
	}
	return effective(g.Scope, &m)
}
