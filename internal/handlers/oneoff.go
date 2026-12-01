package handlers

import (
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"
	"podlevskikh/awesomeProject/internal/routines"
)

func samePtr(a, b *uint) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

// dayOffTask — разовая в плане выходного (отдельно от items: сборки до 6 ждут там только регулярные).
type dayOffTask struct {
	TaskID         uint   `json:"task_id"`
	Title          string `json:"title"`
	Description    string `json:"description"`
	Priority       string `json:"priority,omitempty"`
	TaskCategoryID *uint  `json:"task_category_id,omitempty"`
	Time           string `json:"time"`
	EndTime        string `json:"end_time"`
	AssigneeID     uint   `json:"assignee_id"`
	Assignee       string `json:"assignee"`
	OwnerID        uint   `json:"owner_id"` // к кому перешла: кто поставил или основной админ
	Owner          string `json:"owner"`
	Action         string `json:"action"` // me | user | move | skip
	UserID         *uint  `json:"user_id,omitempty"`
	TargetDate     string `json:"target_date,omitempty"`
	CanMove        bool   `json:"can_move"`
	MoveDate       string `json:"move_date,omitempty"`
	Kept           bool   `json:"kept,omitempty"` // поставили на выходной намеренно: на самом помощнике, в счёт не входит
}

func dayOffTasks(db *gorm.DB, orgID uint, date time.Time) ([]dayOffTask, error) {
	list, err := routines.PlanTasks(db, orgID, date)
	if err != nil {
		return nil, err
	}
	names := map[uint]string{}
	name := func(id uint) string {
		if _, ok := names[id]; !ok && id != 0 {
			names[id] = notify.MemberName(db, orgID, id)
		}
		return names[id]
	}
	next := map[uint]string{}
	out := []dayOffTask{}
	for _, x := range list {
		mv, ok := next[x.From]
		if !ok {
			if d, found := routines.NextWorkday(db, orgID, x.From, date); found {
				mv = day10(d)
			}
			next[x.From] = mv
		}
		if !x.CanMove() {
			mv = ""
		}
		it := dayOffTask{TaskID: x.Task.ID, Title: x.Task.Title, Description: x.Task.Description, Priority: x.Task.Priority,
			TaskCategoryID: x.Task.TaskCategoryID, Time: x.Task.Time, EndTime: x.Task.EndTime, AssigneeID: x.From, Assignee: name(x.From),
			OwnerID: x.Owner, Owner: name(x.Owner), Action: x.Action, UserID: x.UserID, CanMove: mv != "", MoveDate: mv, Kept: x.Kept}
		if x.TargetDate != nil {
			it.TargetDate = day10(*x.TargetDate)
		}
		out = append(out, it)
	}
	return out, nil
}

// PUT /admin/api/tasks/:id/day-decision {date, action, user_id} — кто сделает разовую отдыхающего в этот день.
// Задачи может не быть в расписании («не делаем») — тогда её находим по решению, в пределах дома.
func (h *AdminHandler) SetTaskDayDecision(c *gin.Context) {
	if !routines.OneOffExists(h.db, h.orgID(c), middleware.ID(c, "id")) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Task not found"})
		return
	}
	var in struct {
		Date   string `json:"date"`
		Action string `json:"action"`
		UserID *uint  `json:"user_id"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		bad(c, "bad_json", err.Error())
		return
	}
	date, ok := parseDayParam(c, in.Date)
	if !ok {
		return
	}
	orgID, actor := h.orgID(c), currentUserID(c)
	if date.Before(clock.OrgToday(h.db, orgID)) {
		bad(c, "past_date", "the day has passed")
		return
	}
	res, err := routines.DecideTask(h.db, orgID, middleware.ID(c, "id"), date, in.Action, in.UserID, actor)
	switch {
	case errors.Is(err, routines.ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "Task not found"})
		return
	case errors.Is(err, routines.ErrNotInPlan), errors.Is(err, routines.ErrAssigneeWorks), errors.Is(err, routines.ErrAlreadyDone),
		errors.Is(err, routines.ErrNoWorkday), errors.Is(err, routines.ErrCannotMove), errors.Is(err, routines.ErrBadUser), errors.Is(err, routines.ErrBadAction), errors.Is(err, routines.ErrNoOwner):
		bad(c, err.Error(), "the decision can't be applied")
		return
	case err != nil:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	notify.TaskHanded(h.db, actor, &res.Task, res.Was, res.Now, res.From)
	c.JSON(http.StatusOK, gin.H{"task_id": res.Task.ID, "date": day10(date), "action": res.Action, "user_id": res.UserID, "target_date": res.TargetDate})
}

// syncTaskDay — задачу поставили на другой день или другому: выходной нового дня учитываем сразу.
func (h *AdminHandler) syncTaskDay(t *models.ScheduleTask, actor uint) {
	var s models.DailySchedule
	if h.db.First(&s, t.ScheduleID).Error == nil {
		var others []routines.TaskChange // о самой задаче скажет TaskUpdated
		for _, x := range routines.SyncTasks(h.db, t.OrganizationID, s.Date, s.Date) {
			if x.Task.ID != t.ID {
				others = append(others, x)
			}
		}
		pushTaskChanges(h.db, t.OrganizationID, actor, others)
	}
}

// taskDayOff — выходной изменили: разовые этих дней — к тем, кто их теперь делает.
// Возвращает, сколько разовых перешло к actor, — «На вас N разовых задач».
func taskDayOff(db *gorm.DB, orgID, actor uint, from, to time.Time) int {
	list := routines.SyncTasks(db, orgID, from, to)
	pushTaskChanges(db, orgID, actor, list)
	mine := 0
	for _, x := range list {
		if x.Now == actor && !x.Back {
			mine++
		}
	}
	return mine
}

// pushTaskChanges — пуши о том, что сверка сменила исполнителя (только задачи на сегодня и завтра):
//   - перешла к тому, кто поставил, а выходной поставил не он (решение владелицы 01.12.2026) — сразу ему;
//   - вернулась помощнику, который снова работает, — «новая задача»; у кого забрали (кому отдавали) — «задачу убрали».
//
// actor 0 — сверка при чтении дня или в воркере (праздник узнали позже): о завтрашнем скажет итог дня, пишем только о сегодня.
func pushTaskChanges(db *gorm.DB, orgID, actor uint, list []routines.TaskChange) {
	for _, x := range list {
		t := x.Task
		if x.Back {
			if actor == 0 && !x.Date.Equal(clock.Day(clock.OrgToday(db, orgID))) {
				continue
			}
			was := x.Was
			if was == x.Owner {
				was = 0
			}
			notify.TaskHanded(db, actor, &t, was, x.Now, 0)
			continue
		}
		if x.Now != actor {
			notify.TaskFromRest(db, orgID, &t, x.Was, x.Now, x.Date, actor == 0)
		}
	}
}
