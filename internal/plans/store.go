package plans

import (
	"encoding/json"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// Ошибки хранения плана.
var (
	ErrVersion  = errors.New("version_conflict") // план уже изменился: клиент перечитывает (409, PRD 6.5)
	ErrNotFound = gorm.ErrRecordNotFound
	ErrState    = errors.New("bad_state") // действие не для этого состояния плана
)

// Plan — план недели: строка, ответ ядра и закреплённые слоты.
type Plan struct {
	Row     models.WeekPlan
	Core    weekplan.Plan
	Pinned  map[weekplan.SlotKey]bool
	Rebuild []weekplan.Reason
	Pending []Pending
	// atOf — время слота так, как его пишет задача дня ("" у еды без времени; в ядре это полночь).
	atOf map[weekplan.SlotKey]string
}

// Pending — ждёт ответа владелицы (С5): день заготовки не состоялся.
type Pending struct {
	Kind      string    `json:"kind"` // prep_missed
	Date      string    `json:"date"`
	RoutineID uint      `json:"routine_id"`
	Deadline  time.Time `json:"deadline"` // без ответа — сам (перенос, иначе пересборка)
	// CanMove — день переноса, если успеваем до первой еды, которая от него зависит.
	MoveTo string `json:"move_to,omitempty"`
}

// PendingPrepMissed — день заготовки не состоялся.
const PendingPrepMissed = "prep_missed"

// lockWeek — замок «дом + неделя» до конца транзакции: сборку, правку и утверждение одной недели ведут по очереди
// (у LockDay ключ — та же дата со знаком плюс, у недели — минус: не пересекаются).
func lockWeek(tx *gorm.DB, org uint, week time.Time) error {
	key := week.Year()*10000 + int(week.Month())*100 + week.Day()
	if err := tx.Exec("SET LOCAL lock_timeout = '10s'").Error; err != nil {
		return err
	}
	return tx.Exec("SELECT pg_advisory_xact_lock(?::int, ?::int)", int32(org), -key).Error
}

// Monday — понедельник недели дня d.
func Monday(d time.Time) time.Time {
	d = time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)
	return d.AddDate(0, 0, -((int(d.Weekday()) + 6) % 7))
}

// find — план недели в состоянии state (nil — нет).
func find(db *gorm.DB, org uint, week time.Time, state string) (*Plan, error) {
	var row models.WeekPlan
	if err := db.Where("organization_id = ? AND week = ? AND state = ?", org, Monday(week), state).Limit(1).Find(&row).Error; err != nil {
		return nil, err
	}
	if row.ID == 0 {
		return nil, nil
	}
	return read(db, row)
}

// Load — план дома по id.
func Load(db *gorm.DB, org, id uint) (*Plan, error) {
	var row models.WeekPlan
	if err := db.Where("organization_id = ?", org).First(&row, id).Error; err != nil {
		return nil, err
	}
	return read(db, row)
}

func read(db *gorm.DB, row models.WeekPlan) (*Plan, error) {
	p := &Plan{Row: row, Pinned: map[weekplan.SlotKey]bool{}, atOf: map[weekplan.SlotKey]string{}}
	p.Core = weekplan.Plan{Week: wdate(row.Week.UTC()), Seed: uint64(row.Seed), Slots: []weekplan.SlotPlan{}, Cooks: []weekplan.Cook{}}
	if err := unjson(row.Minutes, &p.Core.Minutes); err != nil {
		return nil, err
	}
	if err := unjson(row.Warnings, &p.Core.Warnings); err != nil {
		return nil, err
	}
	if err := unjson(row.Rebuild, &p.Rebuild); err != nil {
		return nil, err
	}
	if err := unjson(row.Pending, &p.Pending); err != nil {
		return nil, err
	}
	var slots []models.WeekPlanSlot
	if err := db.Where("week_plan_id = ?", row.ID).Order("date, time, routine_id, position").Find(&slots).Error; err != nil {
		return nil, err
	}
	for _, s := range slots {
		sp := weekplan.SlotPlan{Key: weekplan.SlotKey{RoutineID: s.RoutineID, Date: wdate(s.Date.UTC()), Time: wclock(s.Time), Position: s.Position},
			Servings: weekplan.Halves(s.Servings), ForKid: s.ForKid, Fixed: s.Fixed,
			Source: weekplan.Source{Kind: weekplan.SourceKind(s.Source), CookID: s.CookKey, Place: weekplan.Place(s.Place), BeforeSalt: s.BeforeSalt}}
		if s.RecipeID != nil {
			sp.RecipeID = *s.RecipeID
		}
		if s.PackID != nil {
			sp.Source.PackID = *s.PackID
		}
		if err := unjson(s.Reasons, &sp.Reasons); err != nil {
			return nil, err
		}
		if s.Pinned {
			p.Pinned[sp.Key] = true
		}
		p.atOf[sp.Key] = s.Time
		p.Core.Slots = append(p.Core.Slots, sp)
	}
	var cooks []models.WeekPlanCook
	if err := db.Where("week_plan_id = ?", row.ID).Order("date, ready_by, key").Find(&cooks).Error; err != nil {
		return nil, err
	}
	for _, c := range cooks {
		w := weekplan.Cook{ID: c.Key, RecipeID: c.RecipeID, Mode: weekplan.Mode(c.Mode), Date: wdate(c.Date.UTC()),
			Start: wclock(c.Start), ReadyBy: wclock(c.ReadyBy), Total: weekplan.Halves(c.Total), ActiveMin: c.ActiveMin,
			PersonID: c.PersonID, Fixed: c.Fixed}
		if c.SlotRoutineID != nil {
			w.Slot = &weekplan.SlotKey{RoutineID: *c.SlotRoutineID, Date: w.Date, Time: wclock(c.SlotTime), Position: c.SlotPosition}
			p.atOf[*w.Slot] = c.SlotTime
		}
		if err := unjson(c.Parts, &w.Parts); err != nil {
			return nil, err
		}
		if err := unjson(c.Packs, &w.Packs); err != nil {
			return nil, err
		}
		if err := unjson(c.Reasons, &w.Reasons); err != nil {
			return nil, err
		}
		if err := unjson(c.Base, &w.Base); err != nil {
			return nil, err
		}
		p.Core.Cooks = append(p.Core.Cooks, w)
	}
	return p, nil
}

func unjson(raw string, dst any) error {
	if raw == "" {
		return nil
	}
	return json.Unmarshal([]byte(raw), dst)
}

func tojson(v any) string {
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return "[]"
	}
	return string(b)
}

// times — время слота так, как его пишет задача дня: у еды без времени "" (в ядре это полночь).
type times map[weekplan.SlotKey]string

func (t times) of(k weekplan.SlotKey) string {
	if s, ok := t[k]; ok {
		return s
	}
	return k.Time.String()
}

// write — слоты и готовки плана заново, версия +1. expect — версия, которую видел клиент (0 — не проверять).
// Строка плана уже заблокирована вызывающим (lockWeek), поэтому сравнение версии надёжно.
func (p *Plan) write(tx *gorm.DB, expect int, at times) error {
	if expect != 0 && expect != p.Row.Version {
		return ErrVersion
	}
	p.Row.Minutes, p.Row.Warnings = tojson(p.Core.Minutes), tojson(p.Core.Warnings)
	p.Row.Rebuild, p.Row.Pending = tojson(p.Rebuild), tojson(p.Pending)
	p.Row.NeedsRebuild = len(p.Rebuild) > 0
	p.Row.Seed = int64(p.Core.Seed &^ (1 << 63))
	if p.Row.ID == 0 {
		p.Row.Version = 1
		if err := tx.Create(&p.Row).Error; err != nil {
			return err
		}
	} else {
		res := tx.Model(&models.WeekPlan{}).Where("id = ? AND version = ?", p.Row.ID, p.Row.Version).Updates(map[string]any{
			"version": p.Row.Version + 1, "state": p.Row.State, "seed": p.Row.Seed, "built_at": p.Row.BuiltAt,
			"approved_at": p.Row.ApprovedAt, "approved_by_user_id": p.Row.ApprovedByUserID, "auto_approved": p.Row.AutoApproved,
			"needs_rebuild": p.Row.NeedsRebuild, "rebuild": p.Row.Rebuild, "minutes": p.Row.Minutes,
			"warnings": p.Row.Warnings, "pending": p.Row.Pending, "prep_days": p.Row.PrepDays, "updated_at": time.Now()})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return ErrVersion
		}
		p.Row.Version++
		for _, m := range []any{&models.WeekPlanSlot{}, &models.WeekPlanCook{}} {
			if err := tx.Where("week_plan_id = ?", p.Row.ID).Delete(m).Error; err != nil {
				return err
			}
		}
	}
	slots := make([]models.WeekPlanSlot, 0, len(p.Core.Slots))
	for _, sp := range p.Core.Slots {
		s := models.WeekPlanSlot{WeekPlanID: p.Row.ID, RoutineID: sp.Key.RoutineID, Date: tdate(sp.Key.Date), Time: at.of(sp.Key),
			Position: sp.Key.Position, Servings: models.Halves(sp.Servings), ForKid: sp.ForKid, Source: string(sp.Source.Kind),
			CookKey: sp.Source.CookID, Place: string(sp.Source.Place), BeforeSalt: sp.Source.BeforeSalt, Fixed: sp.Fixed,
			Pinned: p.Pinned[sp.Key], Reasons: tojson(sp.Reasons)}
		if sp.RecipeID != 0 {
			id := sp.RecipeID
			s.RecipeID = &id
		}
		if sp.Source.PackID != 0 {
			id := sp.Source.PackID
			s.PackID = &id
		}
		slots = append(slots, s)
	}
	if len(slots) > 0 {
		if err := tx.CreateInBatches(&slots, 200).Error; err != nil {
			return err
		}
	}
	cooks := make([]models.WeekPlanCook, 0, len(p.Core.Cooks))
	for _, c := range p.Core.Cooks {
		w := models.WeekPlanCook{WeekPlanID: p.Row.ID, Key: c.ID, RecipeID: c.RecipeID, Mode: string(c.Mode), Date: tdate(c.Date),
			Start: c.Start.String(), ReadyBy: c.ReadyBy.String(), Total: models.Halves(c.Total), ActiveMin: c.ActiveMin,
			PersonID: c.PersonID, Parts: tojson(c.Parts), Packs: tojson(c.Packs), Fixed: c.Fixed, Reasons: tojson(c.Reasons)}
		if c.Base != nil {
			w.Base = tojson(c.Base)
		}
		if c.Slot == nil {
			w.Start = c.Start.String()
		} else {
			rid := c.Slot.RoutineID
			w.SlotRoutineID, w.SlotTime, w.SlotPosition, w.Start = &rid, at.of(*c.Slot), c.Slot.Position, ""
		}
		cooks = append(cooks, w)
	}
	if len(cooks) > 0 {
		if err := tx.CreateInBatches(&cooks, 200).Error; err != nil {
			return err
		}
	}
	return nil
}

// lockRow — строка плана под замком (FOR UPDATE) внутри транзакции.
func lockRow(tx *gorm.DB, org, id uint) (*Plan, error) {
	var row models.WeekPlan
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("organization_id = ?", org).First(&row, id).Error; err != nil {
		return nil, err
	}
	return read(tx, row)
}

// Covering — утверждённый план недели дня date (nil — нет).
func Covering(db *gorm.DB, org uint, date time.Time) (*models.WeekPlan, error) {
	var row models.WeekPlan
	err := db.Where("organization_id = ? AND week = ? AND state = ?", org, Monday(date), models.PlanApproved).Limit(1).Find(&row).Error
	if err != nil || row.ID == 0 {
		return nil, err
	}
	return &row, nil
}
