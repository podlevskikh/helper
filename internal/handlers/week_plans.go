package handlers

import (
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/analytics"
	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/recipelog"
	"podlevskikh/awesomeProject/internal/scheduler"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// План недели (задача 09 автоплана, PRD 6.5–6.7, С5). Видят все в доме; собрать, править, утвердить, ответить на
// «День заготовки не состоялся» и менять «Кухню» — manage_routines (владелица и админ). «Не ела» — manage_stock
// (помощник тоже). Контракт — в docs/work/meal-plan/issues/09-plan-projection.md (## Comments).

// recipeCausePlan — подпись журнала рецептов для правок через план (проекция ставит свою: сборка дня).
const recipeCausePlan = recipelog.CauseMenu

// planError — ответ на ошибку плана: устаревшая версия и «уже в дне» — 409, неверный ввод — 400.
func planError(c *gin.Context, err error, current *plans.Plan) {
	switch {
	case errors.Is(err, plans.ErrVersion):
		body := gin.H{"error": "the plan has changed, reload it", "code": "version_conflict"}
		if current != nil {
			body["version"] = current.Row.Version
		}
		c.JSON(http.StatusConflict, body)
	case errors.Is(err, plans.ErrStale):
		c.JSON(http.StatusConflict, gin.H{"error": "the days changed since the draft was built, rebuild it", "code": "plan_stale"})
	case errors.Is(err, plans.ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
	default:
		for _, known := range []error{plans.ErrBadSlot, plans.ErrBadRecipe, plans.ErrSalty, plans.ErrNotPinnable,
			plans.ErrPastWeek, plans.ErrFarWeek, plans.ErrAutoplanOff, plans.ErrState, plans.ErrNoMove, plans.ErrBadRules, plans.ErrNotKidMeal} {
			if errors.Is(err, known) {
				bad(c, known.Error(), known.Error())
				return
			}
		}
		serverError(c, err)
	}
}

// planView — план с названиями и задачами дней (nil — null).
func (h *AdminHandler) planView(c *gin.Context, p *plans.Plan) (*plans.View, bool) {
	if p == nil {
		return nil, true
	}
	v, err := plans.ViewOf(h.db, p)
	if err != nil {
		serverError(c, err)
		return nil, false
	}
	if memberRole(c) == string(models.RoleHelper) { // помощник видит свои и ничьи задачи дня
		v.MarkHiddenPreps(currentUserID(c))
	}
	return v, true
}

func (h *AdminHandler) sendPlan(c *gin.Context, p *plans.Plan) {
	if v, ok := h.planView(c, p); ok {
		c.JSON(http.StatusOK, v)
	}
}

// weekParam — неделя по любой её дате (ГГГГ-ММ-ДД); пусто — следующая неделя по часам дома.
func (h *AdminHandler) weekParam(c *gin.Context, raw string) (time.Time, bool) {
	if raw == "" {
		return plans.Monday(clock.OrgToday(h.db, h.orgID(c)).AddDate(0, 0, 7)), true
	}
	d, err := time.Parse("2006-01-02", raw)
	if err != nil || plans.Monday(d).After(plans.Horizon(clock.OrgToday(h.db, h.orgID(c)))) {
		bad(c, "bad_week", "week must be YYYY-MM-DD, at most 4 weeks ahead")
		return time.Time{}, false
	}
	return plans.Monday(d), true
}

// GetWeekPlans — GET /admin/api/week-plans?week=ГГГГ-ММ-ДД: черновик и утверждённый план недели, правила «Кухни».
func (h *AdminHandler) GetWeekPlans(c *gin.Context) {
	week, ok := h.weekParam(c, c.Query("week"))
	if !ok {
		return
	}
	org := h.orgID(c)
	draft, approved, err := plans.Week(h.db, org, week)
	if err != nil {
		serverError(c, err)
		return
	}
	dv, ok := h.planView(c, draft)
	if !ok {
		return
	}
	av, ok := h.planView(c, approved)
	if !ok {
		return
	}
	rules := homeRules(h.db, org)
	var built time.Time
	if draft != nil {
		built = draft.Row.BuiltAt
	}
	at, why := scheduler.AutoApproveAt(h.db, org, week, rules, clock.OrgLocation(h.db, org), built)
	if !rules.ApproveAuto {
		// «Вручную»: само не утвердится. Срок отдаём прошедшим, а не пустым: пустой прежнее приложение посчитало бы само
		// по правилам и пообещало бы утвердить.
		at, why = time.Unix(0, 0).In(at.Location()), scheduler.ApproveByRules
	}
	c.JSON(http.StatusOK, gin.H{"week": week.Format("2006-01-02"), "draft": dv, "approved": av, "rules": rules,
		// NEW-09: когда черновик встанет сам (по часам дома) и почему: rules — по правилам «Кухни», shopping — накануне
		// обычной закупки.
		"auto_approve_at": at.Format(time.RFC3339), "auto_approve_reason": why})
}

// BuildWeekPlan — POST /admin/api/week-plans/build {week, version}: собрать или пересобрать черновик. version — версия
// плана, который видел клиент (черновик, нет его — утверждённый); 0 — плана ещё не было.
func (h *AdminHandler) BuildWeekPlan(c *gin.Context) {
	var in struct {
		Week    string `json:"week"`
		Version int    `json:"version"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		bad(c, "bad_json", err.Error())
		return
	}
	week, ok := h.weekParam(c, in.Week)
	if !ok {
		return
	}
	org := h.orgID(c)
	p, err := plans.Build(h.db, org, week, in.Version)
	if err != nil {
		var cur *plans.Plan
		if draft, approved, werr := plans.Week(h.db, org, week); werr == nil {
			cur = draft
			if cur == nil {
				cur = approved
			}
		}
		planError(c, err, cur)
		return
	}
	trackEvent(h.db, eventWho{c: c, home: org, role: memberRole(c), day: true}, "week_plan_built", map[string]any{"how": "manual"})
	if n := p.EmptyWare(); n > 0 {
		trackEvent(h.db, eventWho{c: c, home: org, role: memberRole(c), day: true}, "slot_empty_ware", map[string]any{"count": n})
	}
	h.sendPlan(c, p)
}

// Сборка и утверждение по расписанию (internal/scheduler, задача 10) пишут те же события с how = auto: без человека,
// «свой аккаунт» — по владельцу дома, как ночная сводка.
func init() {
	scheduler.TrackEvent = func(db *gorm.DB, org uint, name string, props map[string]any) {
		var internal bool
		db.Raw(`SELECT COALESCE(u.is_internal, false) FROM organizations o LEFT JOIN users u ON u.id = o.owner_user_id
			WHERE o.id = ?`, org).Scan(&internal)
		trackEvent(db, eventWho{home: org, day: true, common: &analytics.Common{Internal: internal}}, name, props)
	}
}

// loadPlan — план дома по :id (чужой — 404).
func (h *AdminHandler) loadPlan(c *gin.Context) (*plans.Plan, bool) {
	id, ok := pathID(c, "id")
	if !ok {
		return nil, false
	}
	p, err := plans.Load(h.db, h.orgID(c), id)
	if err != nil {
		planError(c, err, nil)
		return nil, false
	}
	return p, true
}

// ApproveWeekPlan — POST /admin/api/week-plans/:id/approve {version}: утвердить черновик. Дни недели становятся
// проекцией плана; в список покупок ничего не пишется (SHOP-48).
func (h *AdminHandler) ApproveWeekPlan(c *gin.Context) {
	p, ok := h.loadPlan(c)
	if !ok {
		return
	}
	var in struct {
		Version int `json:"version"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || in.Version == 0 {
		bad(c, "bad_version", "version is required")
		return
	}
	uid := currentUserID(c)
	out, err := plans.Approve(h.rdb(c, recipeCausePlan), h.orgID(c), p.Row.ID, in.Version, &uid, false)
	if err != nil && out == nil {
		fresh, _ := plans.Load(h.db, h.orgID(c), p.Row.ID)
		planError(c, err, fresh)
		return
	}
	if err != nil {
		// Утверждён, а день не встал целиком: сверка пометила «нужно пересобрать» — показываем план как есть.
		_ = c.Error(err)
	}
	trackEvent(h.db, eventWho{c: c, home: h.orgID(c), role: memberRole(c), day: true}, "week_plan_approved", map[string]any{"how": "manual"})
	h.sendPlan(c, out)
}

// EditWeekPlan — POST /admin/api/week-plans/:id/edit {version, action, slot, recipe_id}: «Заменить» (replace),
// «Оставить» (pin), снять закрепление (unpin). Слот уже в дне — 409 in_day с task_id: правят блюдо дня.
func (h *AdminHandler) EditWeekPlan(c *gin.Context) {
	p, ok := h.loadPlan(c)
	if !ok {
		return
	}
	var in struct {
		Version  int              `json:"version"`
		Action   string           `json:"action"`
		Slot     weekplan.SlotKey `json:"slot"`
		RecipeID uint             `json:"recipe_id"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		bad(c, "bad_json", err.Error())
		return
	}
	if in.Version == 0 {
		bad(c, "bad_version", "version is required")
		return
	}
	edit := plans.Edit{Action: in.Action, Slot: in.Slot, RecipeID: in.RecipeID}
	out, day, err := plans.EditPlan(h.rdb(c, recipeCausePlan), h.orgID(c), p.Row.ID, in.Version, edit)
	if errors.Is(err, plans.ErrInDay) && in.Action == "replace" && day.RecipeID != 0 {
		// Еда уже в дне (WP-63): «Заменить» в плане меняет блюдо дня сразу, как «Заменить» в дне, и закрепляет слот.
		if done, ok := h.swapInDay(c, p.Row.ID, day, edit); !ok {
			return
		} else if done {
			out, day, err = plans.EditPlan(h.rdb(c, recipeCausePlan), h.orgID(c), p.Row.ID, in.Version, edit)
		}
	}
	if errors.Is(err, plans.ErrInDay) {
		c.JSON(http.StatusConflict, gin.H{"error": "the meal is already in the day, change it there", "code": "in_day", "task_id": day.TaskID})
		return
	}
	if err != nil && out == nil {
		fresh, _ := plans.Load(h.db, h.orgID(c), p.Row.ID)
		planError(c, err, fresh)
		return
	}
	if err != nil {
		_ = c.Error(err)
	}
	if in.Action == "replace" && !slices.ContainsFunc(p.Core.Slots, func(sp weekplan.SlotPlan) bool {
		return sp.Key == in.Slot && sp.RecipeID == in.RecipeID // уже стояло — только закрепили
	}) {
		warePlaced(c, h.db, h.orgID(c), placedWeek, 0, in.RecipeID)
	}
	h.sendPlan(c, out)
}

// swapInDay — блюдо day.RecipeID в еде day.TaskID → edit.RecipeID (проверка рецепта по слоту плана — до замены).
// done — заменили; ok false — ответ уже отправлен. Блюдо не из рецептов еды (часть чужой готовки) — не меняем:
// останется 409 in_day, правят в дне.
func (h *AdminHandler) swapInDay(c *gin.Context, planID uint, day plans.InDay, edit plans.Edit) (done, ok bool) {
	if err := plans.CheckReplace(h.db, h.orgID(c), planID, edit.Slot, edit.RecipeID); err != nil {
		fresh, _ := plans.Load(h.db, h.orgID(c), planID)
		planError(c, err, fresh)
		return false, false
	}
	var task models.ScheduleTask
	if err := h.orgDB(c).Preload("Recipes").Preload("Recipe").First(&task, day.TaskID).Error; err != nil ||
		task.TaskType != "meal" || !hasDish(&task, day.RecipeID) || hasDish(&task, edit.RecipeID) {
		return false, true
	}
	var to models.Recipe
	if err := h.orgDB(c).First(&to, edit.RecipeID).Error; err != nil {
		return false, true
	}
	if err := h.swapDish(c, &task, day.RecipeID, to, orphanIn{}); err != nil {
		if errors.Is(err, errDishGone) {
			return false, true
		}
		serverError(c, err)
		return false, false
	}
	return true, true
}

// DiscardWeekPlan — POST /admin/api/week-plans/:id/discard {version}: «Оставить как было» (CR-20). Черновик рядом с
// утверждённым планом уходит, ответ — утверждённый план как был. Черновик недели без утверждённого — bad_state.
func (h *AdminHandler) DiscardWeekPlan(c *gin.Context) {
	p, ok := h.loadPlan(c)
	if !ok {
		return
	}
	var in struct {
		Version int `json:"version"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		bad(c, "bad_json", err.Error())
		return
	}
	kept, err := plans.Discard(h.db, h.orgID(c), p.Row.ID, in.Version)
	if err != nil {
		planError(c, err, p)
		return
	}
	h.sendPlan(c, kept)
}

// ResolvePrepMissed — POST /admin/api/week-plans/:id/prep-missed {routine_id, date, action: move|rebuild}: ответ на
// «День заготовки не состоялся» (С5). Без ответа через 2 часа решается само (plans.Tick).
func (h *AdminHandler) ResolvePrepMissed(c *gin.Context) {
	p, ok := h.loadPlan(c)
	if !ok {
		return
	}
	var in struct {
		RoutineID uint   `json:"routine_id"`
		Date      string `json:"date"`
		Action    string `json:"action"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		bad(c, "bad_json", err.Error())
		return
	}
	date, err := time.Parse("2006-01-02", in.Date)
	if err != nil || !plans.Monday(date).Equal(p.Row.Week.UTC()) {
		bad(c, "bad_date", "date must be YYYY-MM-DD within the plan week")
		return
	}
	if in.Action != plans.PrepMove && in.Action != plans.PrepRebuild {
		bad(c, "bad_action", "action must be move|rebuild")
		return
	}
	org := h.orgID(c)
	if err := plans.ResolvePrep(h.rdb(c, recipeCausePlan), org, in.RoutineID, date, in.Action); err != nil {
		planError(c, err, nil)
		return
	}
	fresh, err := plans.Load(h.db, org, p.Row.ID)
	if err != nil {
		planError(c, err, nil)
		return
	}
	h.sendPlan(c, fresh)
}

// kitchenRulesView — правила «Кухни» и флаг пачки «еда без лишнего» дома (prep_link, SVC-04): флаг считается на
// каждый запрос из PREP_LINK_HOMES и в JSON правил не хранится.
type kitchenRulesView struct {
	plans.Rules
	PrepLink bool `json:"prep_link"`
}

func kitchenRules(db *gorm.DB, org uint) kitchenRulesView {
	return kitchenRulesView{Rules: homeRules(db, org), PrepLink: features.PrepLink(org)}
}

// GetKitchenRules — GET /admin/api/kitchen-rules: правила «Кухни» (PRD 6.7) и prep_link.
func (h *AdminHandler) GetKitchenRules(c *gin.Context) {
	c.JSON(http.StatusOK, kitchenRules(h.db, h.orgID(c)))
}

// PutKitchenRules — PUT /admin/api/kitchen-rules {…правила, kid_simple_days?}: сохранить «Кухню». kid_simple_days —
// «Малыш на простом N дней» (0 — снять; С5): детские слоты этих дней без готовки, отданные им пакеты — в запас.
func (h *AdminHandler) PutKitchenRules(c *gin.Context) {
	org := h.orgID(c)
	in := struct {
		plans.Rules
		KidSimpleDays *int `json:"kid_simple_days"`
		// Vacuum закрывает поле правил: «не прислали» и false — разное (saveRules).
		Vacuum *bool `json:"vacuum"`
	}{Rules: plans.LoadRules(h.db, org)}
	until := in.Rules.KidSimpleUntil
	if err := c.ShouldBindJSON(&in); err != nil {
		bad(c, "bad_json", err.Error())
		return
	}
	in.Rules.KidSimpleUntil = until // «Малыш на простом» — только через kid_simple_days (границы, пакеты, пересборка)
	if !in.Rules.Valid() {
		bad(c, plans.ErrBadRules.Error(), "rules are out of range")
		return
	}
	if in.KidSimpleDays != nil && (*in.KidSimpleDays < 0 || *in.KidSimpleDays > 14) {
		bad(c, "bad_kid_simple_days", "kid_simple_days must be 0..14")
		return
	}
	if err := h.saveRules(org, in.Rules, in.Vacuum); err != nil {
		planError(c, err, nil)
		return
	}
	if in.KidSimpleDays != nil {
		if _, err := plans.KidSimple(h.rdb(c, recipeCausePlan), org, *in.KidSimpleDays); err != nil {
			planError(c, err, nil)
			return
		}
	}
	c.JSON(http.StatusOK, kitchenRules(h.db, org))
}

// SetRefused — POST /admin/api/tasks/:id/refused {recipe_id}: «Не ела» у блюда детской еды (С5); DELETE — снять.
// Ответ — сколько раз рецепт «не ела» за срок правила.
func (h *AdminHandler) SetRefused(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	var in struct {
		RecipeID uint `json:"recipe_id"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || in.RecipeID == 0 {
		bad(c, "bad_recipe", "recipe_id is required")
		return
	}
	org := h.orgID(c)
	var n int64
	var err error
	if c.Request.Method == http.MethodDelete {
		n, err = plans.Unrefuse(h.db, org, id, in.RecipeID)
	} else {
		uid := currentUserID(c)
		n, err = plans.Refuse(h.db, org, id, in.RecipeID, &uid)
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
		return
	}
	if err != nil {
		planError(c, err, nil)
		return
	}
	c.JSON(http.StatusOK, gin.H{"task_id": id, "recipe_id": in.RecipeID, "refusals": n})
}
