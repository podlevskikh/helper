package scheduler

import (
	"log"
	"time"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/features"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// Ночная проверка готового (NEW-02, PRD «еда без лишнего» 1.1, метрика «выброшенное и залежалое»): раз в день на дом с
// флагом пачки, после readyCheckHour по часам дома, считаем по плану, без отметок:
//   - fridge_window — порции в холодильнике без еды, у которых вчера кончилось окно (П-1): их выбросили;
//   - freezer_stale — заготовки без еды дольше 4 недель (П-5): план ставит их первыми, выбросить может только человек.
// Пишем событие ready_discarded на причину (и с нулём: по нулю видно, что проверка шла). Порция холодильника без еды —
// ещё и строка в журнале: сигнал нам, что где-то путь потерял еду.

// readyCheckHour — с какого часа по времени дома проверяем вчерашний день.
const readyCheckHour = 3

// RunReadyCheck — раз в час на ведущем сервере: дома с флагом, у которых уже readyCheckHour, — проверка за вчера.
func (s *Scheduler) RunReadyCheck() {
	for _, org := range features.PrepLinkHomes() {
		s.readyCheck(org, clock.Now())
	}
}

// ReadyCounts — итог проверки дома: сколько порций (в порциях, ½ = 0.5) и строк.
type ReadyCounts struct {
	FridgeServings float64
	FridgePacks    int
	StaleServings  float64
	StalePacks     int
}

func (s *Scheduler) readyCheck(org uint, now time.Time) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("ready check: org %d: panic: %v", org, r)
		}
	}()
	loc := clock.OrgLocation(s.db, org)
	local := now.In(loc)
	if local.Hour() < readyCheckHour {
		return
	}
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	yesterday := today.AddDate(0, 0, -1)
	res := s.db.Exec(`INSERT INTO ready_checks (organization_id, day, created_at) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, org, yesterday, now)
	if res.Error != nil || res.RowsAffected == 0 {
		if res.Error != nil {
			log.Printf("ready check: org %d: %v", org, res.Error)
		}
		return
	}
	c := ReadyCheckCounts(s, org, today)
	if c.FridgePacks > 0 {
		log.Printf("ready check: org %d: %d fridge portions (%.1f servings) ended without a meal on %s", org, c.FridgePacks,
			c.FridgeServings, yesterday.Format(time.DateOnly))
	}
	if TrackEvent == nil {
		return
	}
	TrackEvent(s.db, org, "ready_discarded", map[string]any{"reason": "fridge_window", "servings": c.FridgeServings, "packs": c.FridgePacks})
	TrackEvent(s.db, org, "ready_discarded", map[string]any{"reason": "freezer_stale", "servings": c.StaleServings, "packs": c.StalePacks})
}

// ReadyCheckCounts — проверка дома на утро today (полночь UTC даты дома): холодильник без еды с окном, кончившимся
// вчера; морозилка без еды, приготовленная раньше чем за 4 недели до today.
func ReadyCheckCounts(s *Scheduler, org uint, today time.Time) ReadyCounts {
	var out ReadyCounts
	var fridge []models.Batch
	s.db.Where("organization_id = ? AND place = ? AND state = ? AND eat_task_id IS NULL AND best_before = ?", org,
		models.PlaceFridge, models.BatchInStock, today.AddDate(0, 0, -1)).Find(&fridge)
	for _, b := range fridge {
		out.FridgePacks++
		out.FridgeServings += float64(b.Servings) / 2
	}
	var stale []struct {
		Servings models.Halves `gorm:"column:servings_half"`
	}
	s.db.Raw(`SELECT b.servings_half FROM batches b LEFT JOIN cooks c ON c.id = b.cook_id
		WHERE b.organization_id = ? AND b.place = ? AND b.state = ? AND b.eat_task_id IS NULL
		  AND COALESCE(c.date, b.created_at::date) < ?`, org, models.PlaceFreezer, models.BatchInStock,
		today.AddDate(0, 0, -7*weekplan.FreezerWeeks)).Scan(&stale)
	for _, b := range stale {
		out.StalePacks++
		out.StaleServings += float64(b.Servings) / 2
	}
	return out
}
