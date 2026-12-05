package handlers

import (
	"encoding/json"
	"net/http"
	"sort"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
)

// Напоминание «настроить день нового помощника» (helper/docs/work/member-setup/PRD.md, кейсы TEAM-SETUP-*).
// День помощника — это выходные и повторяющиеся задачи «Распорядка». Шаги считает сервер, поэтому
// карточка на «Доме», блок на карточке человека и метка в «Команде дома» одинаковы на всех устройствах.

// DaySetup — что осталось настроить. nil — напоминать не о чем.
type DaySetup struct {
	DaysOff  bool `json:"days_off"` // выходные выбрали в приглашении или на карточке
	Routines bool `json:"routines"` // на человеке есть хотя бы одна повторяющаяся задача
	Done     int  `json:"done"`
	Total    int  `json:"total"`
	Hidden   bool `json:"hidden"` // карточку на «Доме» закрыли крестиком; блок и метка остаются
}

// daySetupFor — шаги для участника. Напоминаем только помощнику, который вступил по приглашению после
// появления функции (DaySetupFrom), пока не сделаны оба шага. Админу и участнику выходные не нужны.
func daySetupFor(mb models.Membership, routines int) *DaySetup {
	if mb.DaySetupFrom == nil || mb.Role != models.RoleHelper || mb.Status != models.MembershipActive {
		return nil
	}
	s := DaySetup{DaysOff: mb.DaysOffSetAt != nil, Routines: routines > 0, Total: 2, Hidden: mb.DaySetupHiddenAt != nil}
	for _, ok := range []bool{s.DaysOff, s.Routines} {
		if ok {
			s.Done++
		}
	}
	if s.Done == s.Total {
		return nil
	}
	return &s
}

// MemberRoutines — повторяющиеся задачи человека для строки «Распорядок» на его карточке:
// сколько их и первые названия по времени дня («4 задачи · завтрак, прогулка, стирка»).
type MemberRoutines struct {
	Count  int      `json:"count"`
	Titles []string `json:"titles"`
}

// routineTitlesShown — сколько названий отдаём для строки: дальше «…».
const routineTitlesShown = 3

// memberRoutines — включённые повторяющиеся задачи дома по исполнителям. Задачи с меткой («няня») стоят на том,
// кто собирал день, и считаются его: метка снимается, когда человек вступает (takeLabelledTasks).
func memberRoutines(db *gorm.DB, orgID uint) (map[uint]*MemberRoutines, error) {
	var rows []struct {
		AssignedToUserID uint
		Title            string
		TimeMode         string
		Times            string
		ID               uint
	}
	if err := db.Model(&models.Routine{}).Select("assigned_to_user_id", "title", "time_mode", "times", "id").
		Where("organization_id = ? AND active", orgID).Find(&rows).Error; err != nil {
		return nil, err
	}
	// По времени дня: сначала задачи со временем, потом «в течение дня»; при равенстве — кто раньше заведён.
	first := func(mode, times string) string {
		var l []string
		if mode == models.TimeAny || json.Unmarshal([]byte(times), &l) != nil || len(l) == 0 {
			return "99:99"
		}
		return l[0]
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := first(rows[i].TimeMode, rows[i].Times), first(rows[j].TimeMode, rows[j].Times)
		if a != b {
			return a < b
		}
		return rows[i].ID < rows[j].ID
	})
	out := map[uint]*MemberRoutines{}
	for _, r := range rows {
		m := out[r.AssignedToUserID]
		if m == nil {
			m = &MemberRoutines{Titles: []string{}}
			out[r.AssignedToUserID] = m
		}
		m.Count++
		if len(m.Titles) < routineTitlesShown {
			m.Titles = append(m.Titles, r.Title)
		}
	}
	return out, nil
}

// HideDaySetup — крестик на карточке «… теперь в команде» на «Доме»: карточка пропадает у всех админов
// на всех устройствах. Блок на карточке человека и метка в «Команде дома» остаются, пока всё не настроено.
// POST /orgs/:orgId/members/:userId/day-setup/hide  (manage_team)
func (h *StaffCalendarHandler) HideDaySetup(c *gin.Context) {
	m, ok := h.targetMember(c)
	if !ok {
		return
	}
	if err := h.db.Model(&models.Membership{}).Where("id = ? AND day_setup_hidden_at IS NULL", m.ID).
		UpdateColumn("day_setup_hidden_at", time.Now()).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.Status(http.StatusNoContent)
}
