package mcpserver

import (
	"fmt"
	"strings"
	"time"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/oauth"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// «Команда и выходные»: кто в доме, рабочие дни, отгулы, отпуска, постоянные выходные. Роли, приглашения, удаление людей,
// оплата отгулов, заметки, норма отпуска, страна праздников и прошедшие дни — только в приложении.

var teamRights = []string{oauth.RightTeam}

const instructionsTeam = `Team: helpers have days off and vacations. Past days can't be changed here. Roles, invitations and removing people are only in the app.`

type workdaysInput struct {
	PersonID uint   `json:"person_id"`
	From     string `json:"from" jsonschema:"YYYY-MM-DD"`
	To       string `json:"to" jsonschema:"YYYY-MM-DD, up to 62 days after from"`
}

type dayMarkInput struct {
	PersonID     uint   `json:"person_id"`
	Date         string `json:"date" jsonschema:"YYYY-MM-DD, today or later"`
	Works        bool   `json:"works,omitempty" jsonschema:"false — a day off, true — works on this day"`
	ConfirmToken string `json:"confirm_token,omitempty"`
}

type vacationInput struct {
	PersonID     uint   `json:"person_id"`
	From         string `json:"from" jsonschema:"YYYY-MM-DD, today or later"`
	To           string `json:"to" jsonschema:"YYYY-MM-DD"`
	ConfirmToken string `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
}

type removeMarkInput struct {
	PersonID     uint   `json:"person_id"`
	MarkID       uint   `json:"mark_id" jsonschema:"from get_workdays"`
	ConfirmToken string `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
}

type weeklyInput struct {
	PersonID     uint   `json:"person_id"`
	DaysOff      []int  `json:"days_off" jsonschema:"1 = Mon … 7 = Sun; at least one day must stay working"`
	ConfirmToken string `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
}

// helper — помощник этого дома: выходные бывают только у помощников.
func (s *srv) helper(w *who, id uint) (*models.Membership, *toolError) {
	m, e := s.member(w, id)
	if e == nil && m.Role != models.RoleHelper {
		return nil, &toolError{Code: "not_helper", Message: "Days off and vacations are kept only for helpers."}
	}
	return m, e
}

func (s *srv) memberPath(w *who, id uint, rest string) string {
	return fmt.Sprintf("/orgs/%d/members/%d%s", w.orgID, id, rest)
}

// routineLoad — сколько регулярных задач человека приходится на эти дни.
func (s *srv) tasksBetween(w *who, personID uint, from, to time.Time) int64 {
	var n int64
	s.db.Model(&models.ScheduleTask{}).Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND schedule_tasks.assigned_to_user_id = ? AND schedule_tasks.completed = ? AND ds.date >= ? AND ds.date <= ?",
			w.orgID, personID, false, from, to).Count(&n)
	return n
}

func markView(o models.StaffDayOverride) map[string]any {
	return map[string]any{"mark_id": o.ID, "kind": o.Kind, "from": o.StartDate.Format(dateFmt), "to": o.EndDate.Format(dateFmt)}
}

func (s *srv) addTeamTools(reg *registry) {
	tool(reg, teamRights, &mcp.Tool{Name: "get_workdays", Annotations: readOnly("Work days"),
		Description: "Work days and days off of a helper: weekly days off, public holidays, vacations, agreed days. Also the marks (mark_id) that can be removed."},
		func(w *who, in workdaysInput) *mcp.CallToolResult {
			if _, e := s.helper(w, in.PersonID); e != nil {
				return ref(e)
			}
			from, e := s.day(w, in.From, true)
			if e != nil {
				return ref(e)
			}
			to, err := time.Parse(dateFmt, strings.TrimSpace(in.To))
			if err != nil {
				return bad("to: YYYY-MM-DD")
			}
			if to.Before(from) || to.Sub(from) > 62*24*time.Hour {
				return bad("from … to: up to 62 days")
			}
			var days []struct {
				Date       string `json:"date"`
				Working    bool   `json:"working"`
				Reason     string `json:"reason"`
				Holiday    string `json:"holiday"`
				OverrideID *uint  `json:"override_id"`
			}
			if e := s.call(w, "GET", fmt.Sprintf("/orgs/%d/calendar?user_id=%d&from=%s&to=%s", w.orgID, in.PersonID, from.Format(dateFmt), to.Format(dateFmt)), nil, &days); e != nil {
				return ref(e)
			}
			out := []map[string]any{}
			for _, d := range days { // заметку и оплату не берём
				v := map[string]any{"date": d.Date, "works": d.Working}
				if d.Reason != "" {
					v["because"] = d.Reason
				}
				if d.Holiday != "" {
					v["holiday"] = d.Holiday
				}
				if d.OverrideID != nil {
					v["mark_id"] = *d.OverrideID
				}
				out = append(out, v)
			}
			return jsonResult(map[string]any{"person": s.person(w, in.PersonID), "days": out})
		})

	tool(reg, teamRights, &mcp.Tool{Name: "set_day_off", Annotations: writes("Day off or work day", true),
		Description: "Agree a day off or a work day for a helper on one date. It replaces another agreed day for that date (a vacation stays); then the first call returns needs_confirmation."},
		func(w *who, in dayMarkInput) *mcp.CallToolResult {
			m, e := s.helper(w, in.PersonID)
			if e != nil {
				return ref(e)
			}
			d, e := s.day(w, in.Date, false)
			if e != nil {
				return ref(e)
			}
			kind := models.DayOverrideDayOff
			if in.Works {
				kind = models.DayOverrideWork
			}
			var old []models.StaffDayOverride
			if s.db.Where("organization_id = ? AND user_id = ? AND start_date <= ? AND end_date >= ?", w.orgID, m.UserID, d, d).Find(&old).Error != nil {
				return dbError()
			}
			if len(old) > 0 {
				marks := []map[string]any{}
				for _, o := range old {
					if o.Kind != models.DayOverrideVacation && o.Kind == kind {
						return errResult(toolError{Code: "already_there", Message: "It is already agreed for this date."})
					}
					if o.Kind != models.DayOverrideVacation && (o.Paid != nil || o.Note != "") {
						return errResult(toolError{Code: "only_in_app", Message: "This day has details that can be changed only in the app."})
					}
					marks = append(marks, markView(o))
				}
				args := []any{in.PersonID, in.Date, in.Works, marks}
				if in.ConfirmToken == "" {
					return s.needsConfirmation(w, "set_day_off", args, map[string]any{"there_now": marks}, "There is already an agreement for this date.")
				}
				if !s.confirms.take(in.ConfirmToken, w.grantID, "set_day_off", args, time.Now()) {
					return errResult(confirmationExpired)
				}
			}
			return s.addMark(w, m, kind, d, d)
		})

	tool(reg, teamRights, &mcp.Tool{Name: "set_vacation", Annotations: writes("Vacation", true),
		Description: "Add a helper's vacation. The first call returns needs_confirmation: how many tasks they have in these days."},
		func(w *who, in vacationInput) *mcp.CallToolResult {
			m, e := s.helper(w, in.PersonID)
			if e != nil {
				return ref(e)
			}
			from, e := s.day(w, in.From, false)
			if e != nil {
				return ref(e)
			}
			to, err := time.Parse(dateFmt, strings.TrimSpace(in.To))
			if err != nil || to.Before(from) || to.Sub(from) > 60*24*time.Hour {
				return bad("to: YYYY-MM-DD, not before from, up to 60 days")
			}
			var old []models.StaffDayOverride
			if s.db.Where("organization_id = ? AND user_id = ? AND start_date <= ? AND end_date >= ?", w.orgID, m.UserID, to, from).Order("id").Find(&old).Error != nil {
				return dbError()
			}
			marks := []map[string]any{}
			for _, o := range old {
				if o.Kind == models.DayOverrideVacation && !o.StartDate.After(from) && !o.EndDate.Before(to) {
					return errResult(toolError{Code: "already_there", Message: "There is already a vacation for these days."})
				}
				marks = append(marks, markView(o))
			}
			args := []any{in.PersonID, from, to, marks}
			if in.ConfirmToken == "" {
				return s.needsConfirmation(w, "set_vacation", args, map[string]any{"there_now": marks, "person": s.person(w, m.UserID), "from": from.Format(dateFmt), "to": to.Format(dateFmt),
					"tasks_already_planned": s.tasksBetween(w, m.UserID, from, to)}, "Routine tasks of these days go to whoever set them up until you decide otherwise.")
			}
			if !s.confirms.take(in.ConfirmToken, w.grantID, "set_vacation", args, time.Now()) {
				return errResult(confirmationExpired)
			}
			return s.addMark(w, m, models.DayOverrideVacation, from, to)
		})

	tool(reg, teamRights, &mcp.Tool{Name: "remove_day_mark", Annotations: writes("Remove a day off or vacation", true),
		Description: "Remove an agreed day off, work day or vacation that hasn't started yet. The first call returns needs_confirmation."},
		func(w *who, in removeMarkInput) *mcp.CallToolResult {
			m, e := s.helper(w, in.PersonID)
			if e != nil {
				return ref(e)
			}
			var o models.StaffDayOverride
			res := s.db.Where("organization_id = ? AND user_id = ?", w.orgID, m.UserID).Limit(1).Find(&o, in.MarkID)
			if res.Error != nil {
				return dbError()
			}
			if res.RowsAffected == 0 {
				return notFound("mark", in.MarkID)
			}
			if o.StartDate.Before(s.today(w)) {
				return errResult(toolError{Code: "past_date", Message: "It has already started or passed; it can be changed only in the app."})
			}
			if o.Paid != nil || o.Note != "" {
				return errResult(toolError{Code: "only_in_app", Message: "This mark has details that can be changed only in the app."})
			}
			args := []any{in.PersonID, in.MarkID, markView(o)}
			if in.ConfirmToken == "" {
				return s.needsConfirmation(w, "remove_day_mark", args, map[string]any{"person": s.person(w, m.UserID), "will_remove": markView(o)}, "It will be removed.")
			}
			if !s.confirms.take(in.ConfirmToken, w.grantID, "remove_day_mark", args, time.Now()) {
				return errResult(confirmationExpired)
			}
			if b := s.limited(w, limitTeam); b != nil {
				return b
			}
			if e := s.call(w, "DELETE", s.memberPath(w, m.UserID, fmt.Sprintf("/day-overrides/%d", o.ID)), nil, nil); e != nil {
				return ref(e)
			}
			return jsonResult(map[string]any{"removed": markView(o)})
		})

	tool(reg, teamRights, &mcp.Tool{Name: "set_weekly_days_off", Annotations: writes("Weekly days off", true),
		Description: "Change a helper's weekly days off from today on. The first call returns needs_confirmation."},
		func(w *who, in weeklyInput) *mcp.CallToolResult {
			m, e := s.helper(w, in.PersonID)
			if e != nil {
				return ref(e)
			}
			if len(in.DaysOff) > 7 {
				return bad("days_off: 1 = Mon … 7 = Sun")
			}
			if in.DaysOff == nil {
				in.DaysOff = []int{}
			}
			now := weekdayList(m.DaysOff)
			args := []any{in.PersonID, in.DaysOff, now}
			if in.ConfirmToken == "" {
				return s.needsConfirmation(w, "set_weekly_days_off", args, map[string]any{"person": s.person(w, m.UserID), "now": now, "will_be": in.DaysOff},
					"Weekly days off will change from today; tasks of those days go to whoever set them up.")
			}
			if !s.confirms.take(in.ConfirmToken, w.grantID, "set_weekly_days_off", args, time.Now()) {
				return errResult(confirmationExpired)
			}
			if b := s.limited(w, limitTeam); b != nil {
				return b
			}
			if e := s.call(w, "PATCH", s.memberPath(w, m.UserID, "/schedule-settings"), map[string]any{"days_off": in.DaysOff}, nil); e != nil {
				return ref(e)
			}
			return jsonResult(map[string]any{"person": s.person(w, m.UserID), "days_off": in.DaysOff})
		})
}

func (s *srv) addMark(w *who, m *models.Membership, kind string, from, to time.Time) *mcp.CallToolResult {
	if b := s.limited(w, limitTeam); b != nil {
		return b
	}
	var o models.StaffDayOverride
	if e := s.call(w, "POST", s.memberPath(w, m.UserID, "/day-overrides"), map[string]any{"kind": kind,
		"start_date": from.Format(dateFmt), "end_date": to.Format(dateFmt)}, &o); e != nil {
		return ref(e)
	}
	return jsonResult(map[string]any{"person": s.person(w, m.UserID), "mark": markView(o)})
}
