package shopping

import (
	"encoding/json"
	"errors"
	"log"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/pantry"
)

// TripIdle — без новых отметок поход заканчивается сам.
const TripIdle = 2 * time.Hour

// Finished — законченный поход.
type Finished struct {
	TripID *uint `json:"trip_id"`
	Bought int   `json:"bought"`
	Total  int   `json:"total"`
	// Pantry — сколько купленного стало записями «Дома» (автоплан 6.8).
	Pantry int `json:"pantry,omitempty"`

	UserID *uint `json:"-"`
}

// Tick — отметка «куплено» (done) или её снятие. Первая отметка главная: чужую не перебиваем (TakenError);
// снять чужую можно только с force. at — когда отметили на телефоне (без связи отметка доходит позже).
func (s *Session) Tick(opID string, id uint, done bool, at time.Time, force bool) (models.ShoppingListItem, error) {
	var it models.ShoppingListItem
	if opID != "" {
		if op, ok, err := s.op(opID); err != nil {
			return it, err
		} else if ok {
			if op.Kind != "tick" || op.ItemID == nil || *op.ItemID != id {
				return it, ErrOpReused
			}
			err := s.tx.Where("organization_id = ?", s.Org).First(&it, id).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				err = ErrNotFound
			}
			return it, err
		}
	}
	p := s.active(id)
	if p == nil {
		var err error
		if p, err = s.gone(id, done); err != nil {
			return it, err
		}
		if p.ListID == nil || *p.ListID != s.Live.ID { // уже в истории и куплено мной
			return *p, nil
		}
	}
	if at.IsZero() || at.After(s.Now) || at.Before(s.Now.AddDate(0, 0, -30)) {
		at = s.Now
	}
	switch {
	case done && p.Purchased:
		if !sameUser(p.PurchasedByUserID, s.Actor) && p.PurchasedByUserID != nil {
			return it, &TakenError{UserID: p.PurchasedByUserID}
		}
		p.PurchasedByUserID = s.Actor
	case done:
		p.Purchased, p.PurchasedAt, p.PurchasedByUserID = true, &at, s.Actor
	case p.Purchased:
		if !sameUser(p.PurchasedByUserID, s.Actor) && p.PurchasedByUserID != nil && !force {
			return it, &TakenError{UserID: p.PurchasedByUserID}
		}
		p.Purchased, p.PurchasedAt, p.PurchasedByUserID = false, nil, nil
	}
	if done {
		p.PastAt = nil // купили пункт блока «Блюда уже прошли» (отметка без связи или старая сборка)
	}
	if err := s.save(p); err != nil {
		return it, err
	}
	if done && s.Actor != nil {
		if err := s.tx.Exec(`INSERT INTO shopping_trips (organization_id, user_id, started_at, last_mark_at, last_seen_at) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (organization_id, user_id) DO UPDATE SET started_at = LEAST(shopping_trips.started_at, EXCLUDED.started_at),
			last_mark_at = GREATEST(shopping_trips.last_mark_at, EXCLUDED.last_mark_at), last_seen_at = EXCLUDED.last_seen_at`,
			s.Org, *s.Actor, at, at, s.Now).Error; err != nil {
			return it, err
		}
	}
	if opID != "" {
		if err := s.saveOp(opID, "tick", &p.ID, ""); err != nil {
			return it, err
		}
	}
	return *p, nil
}

// OldTick — отметка из сборок 3–5: там нет вопроса про чужую отметку. Уже отмечено — не ошибка.
func (s *Session) OldTick(id uint, done bool) (models.ShoppingListItem, error) {
	if it := s.active(id); it != nil && it.Purchased == done {
		return *it, nil
	}
	return s.Tick("", id, done, time.Time{}, true)
}

// OldAmount — «сколько берём» из сборок 3–5: число в единице пункта → количество.
func (s *Session) OldAmount(id uint, amount float64) (string, error) {
	it := s.active(id)
	if it == nil {
		return "", ErrNotFound
	}
	return menu.Format(amount, it.Unit), nil
}

// gone — отметка пункта, которого в списке уже нет. Убранный купили (отметка без связи) — он возвращается в корзину;
// купленный мной и ушедший в историю — не ошибка; чужой — TakenError.
func (s *Session) gone(id uint, done bool) (*models.ShoppingListItem, error) {
	var it models.ShoppingListItem
	err := s.tx.Where("organization_id = ?", s.Org).First(&it, id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	switch {
	case it.RemovedAt != nil && done:
		s.revive(&it)
		return &it, nil
	case it.ListID != nil && *it.ListID != s.Live.ID && it.Purchased:
		if done && sameUser(it.PurchasedByUserID, s.Actor) {
			return &it, nil
		}
		return nil, &TakenError{UserID: it.PurchasedByUserID}
	}
	return nil, ErrNotFound
}

// Finish — «Закончить»: мои отметки уходят в историю, остальное остаётся. Отметок нет — записи нет.
func (s *Session) Finish(opID string) (Finished, error) {
	var f Finished
	if opID != "" {
		if op, ok, err := s.op(opID); err != nil {
			return f, err
		} else if ok {
			if op.Kind != "finish" {
				return f, ErrOpReused
			}
			return f, json.Unmarshal([]byte(op.Result), &f)
		}
	}
	f, err := s.finish(s.Actor, s.Now)
	if err != nil || opID == "" {
		return f, err
	}
	raw, _ := json.Marshal(f)
	return f, s.saveOp(opID, "finish", nil, string(raw))
}

// finish закрывает поход человека who (nil — отметки, автора которых уже нет).
func (s *Session) finish(who *uint, at time.Time) (Finished, error) {
	f := Finished{UserID: who}
	if who != nil {
		if err := s.tx.Where("organization_id = ? AND user_id = ?", s.Org, *who).Delete(&models.ShoppingTrip{}).Error; err != nil {
			return f, err
		}
	}
	var mine, left []*models.ShoppingListItem
	for _, it := range s.items {
		switch {
		case it.PastAt != nil: // блок «Блюда уже прошли» — не «не куплено»
		case !it.Purchased:
			left = append(left, it)
		case sameUser(it.PurchasedByUserID, who) || (who == nil && it.PurchasedByUserID == nil):
			mine = append(mine, it)
		}
	}
	f.Bought, f.Total = len(mine), len(mine)+len(left)
	if len(mine) == 0 {
		return f, nil
	}
	from, to := menuDates(mine)
	l := models.ShoppingList{OrganizationID: s.Org, ListDate: clock.Day(at.In(clock.OrgLocation(s.tx, s.Org))).Format(dateFormat),
		Status: models.ShoppingListClosed, SentAt: &at, ViewedAt: &at, ClosedAt: &at, ClosedByUserID: who, MenuFrom: from, MenuTo: to}
	if who != nil {
		l.CreatedByUserID = *who
	}
	if err := s.tx.Create(&l).Error; err != nil {
		return f, err
	}
	loc := clock.OrgLocation(s.tx, s.Org)
	home := make([]pantry.Bought, 0, len(mine))
	for _, it := range mine {
		it.ListID = &l.ID
		if err := s.save(it); err != nil {
			return f, err
		}
		if it.FromMenu {
			if err := s.bought(it); err != nil {
				return f, err
			}
		}
		if it.Equipment == "" { // посуда — не продукт: в «Дома» не кладём
			home = append(home, pantry.Bought{ItemID: it.ID, Name: it.Item, Key: s.productKeys(it)[0], Quantity: it.Quantity, Category: it.Category,
				Lang: it.Lang})
		}
		s.drop(it)
	}
	// Купленное скоропортящееся — в «Дома» со сроком по отделу (F-P1). День — день похода дома.
	var err error
	if f.Pantry, err = pantry.FromTrip(s.tx, s.Org, home, clock.Day(at.In(loc))); err != nil {
		return f, err
	}
	// «Не куплено, осталось в списке» — копии: сам пункт живёт дальше.
	for _, it := range sorted(left) {
		c := models.ShoppingListItem{OrganizationID: s.Org, ListID: &l.ID, Item: it.Item, Quantity: it.Quantity, Category: it.Category,
			AddedBy: it.AddedBy, AddedByUserID: it.AddedByUserID, Position: len(mine) + it.Position, FromMenu: it.FromMenu,
			NeedAmount: it.NeedAmount, BuyAmount: it.BuyAmount, Unit: it.Unit, Sources: it.Sources, SortAt: it.SortAt, CreatedAt: it.CreatedAt,
			Lang: it.Lang}
		if err := s.tx.Create(&c).Error; err != nil {
			return f, err
		}
	}
	// «Обычно есть дома, проверьте» — до первого похода.
	if err := s.tx.Model(&models.ShoppingNeed{}).Where("organization_id = ? AND pantry AND item_id IS NULL", s.Org).
		Update("hidden", true).Error; err != nil {
		return f, err
	}
	f.TripID = &l.ID
	return f, nil
}

// FinishAll — «Закрыть список» в сборках 3–5: заканчиваются походы всех, у кого есть отметки. Отметки без автора —
// закрывшему. Первой идёт запись закрывшего.
func (s *Session) FinishAll() ([]Finished, error) {
	for _, it := range s.items {
		if it.Purchased && it.PurchasedByUserID == nil {
			it.PurchasedByUserID = s.Actor
			if err := s.save(it); err != nil {
				return nil, err
			}
		}
	}
	who := []*uint{s.Actor}
	seen := map[uint]bool{}
	if s.Actor != nil {
		seen[*s.Actor] = true
	}
	for _, it := range s.items {
		if it.Purchased && !seen[*it.PurchasedByUserID] {
			seen[*it.PurchasedByUserID] = true
			id := *it.PurchasedByUserID
			who = append(who, &id)
		}
	}
	out := []Finished{}
	for _, w := range who {
		f, err := s.finish(w, s.Now)
		if err != nil {
			return nil, err
		}
		if f.TripID != nil {
			out = append(out, f)
		}
	}
	return out, nil
}

// expire заканчивает походы без новых отметок два часа и отметки людей, которых в доме уже нет.
func (s *Session) expire() ([]Finished, error) {
	old := s.Now.Add(-TripIdle)
	var trips []models.ShoppingTrip
	if err := s.tx.Where("organization_id = ?", s.Org).Order("id").Find(&trips).Error; err != nil {
		return nil, err
	}
	out := []Finished{}
	going := map[uint]bool{}
	for _, t := range trips {
		if t.LastSeenAt.After(old) {
			going[t.UserID] = true
			continue
		}
		id := t.UserID
		f, err := s.finish(&id, t.LastMarkAt)
		if err != nil {
			return nil, err
		}
		if f.TripID != nil {
			out = append(out, f)
		}
	}
	// Отметка без похода: автора удалили (или сняли поход вручную).
	type orphan struct {
		who *uint
		at  time.Time
	}
	orphans := map[uint]*orphan{}
	for _, it := range s.items {
		if !it.Purchased || (it.PurchasedByUserID != nil && going[*it.PurchasedByUserID]) {
			continue
		}
		var k uint
		if it.PurchasedByUserID != nil {
			k = *it.PurchasedByUserID
		}
		at := it.UpdatedAt
		if it.PurchasedAt != nil {
			at = *it.PurchasedAt
		}
		if o := orphans[k]; o == nil {
			orphans[k] = &orphan{it.PurchasedByUserID, at}
		} else if at.After(o.at) {
			o.at = at
		}
	}
	for _, o := range orphans {
		if o.at.After(old) {
			continue
		}
		f, err := s.finish(o.who, o.at)
		if err != nil {
			return nil, err
		}
		if f.TripID != nil {
			out = append(out, f)
		}
	}
	return out, nil
}

// Expire — авто-завершение походов дома; без блокировки, если заканчивать нечего.
func Expire(db *gorm.DB, org uint) ([]Finished, error) {
	old := clock.Now().Add(-TripIdle)
	var n int64
	err := db.Raw(`SELECT count(*) FROM (
		SELECT 1 FROM shopping_trips WHERE organization_id = ? AND last_seen_at <= ?
		UNION ALL
		SELECT 1 FROM shopping_list_items i JOIN shopping_lists l ON l.id = i.list_id AND l.status = 'open'
		WHERE i.organization_id = ? AND i.purchased AND COALESCE(i.purchased_at, i.updated_at) <= ?
		  AND NOT EXISTS (SELECT 1 FROM shopping_trips t WHERE t.organization_id = i.organization_id AND t.user_id = i.purchased_by_user_id)) x`,
		org, old, org, old).Scan(&n).Error
	if err != nil || n == 0 {
		return nil, err
	}
	var out []Finished
	err = Do(db, org, nil, func(s *Session) error {
		out, err = s.expire()
		return err
	})
	return out, err
}

// Stale — дома, где есть что заканчивать (для фонового прохода), и дома, куда прежняя версия во время выкатки успела
// записать черновик или пункт в уже слитый список.
func Stale(db *gorm.DB) (expire, drafts []uint) {
	old := clock.Now().Add(-TripIdle)
	// Дом мог удалить прежний сервер, который этих таблиц не знает: остатки уберёт уборка (retention.go), не мы.
	db.Raw(`SELECT DISTINCT organization_id FROM (
		SELECT organization_id FROM shopping_trips WHERE last_seen_at <= ?
		UNION ALL
		SELECT i.organization_id FROM shopping_list_items i JOIN shopping_lists l ON l.id = i.list_id AND l.status = 'open'
		WHERE i.purchased AND COALESCE(i.purchased_at, i.updated_at) <= ?) x
		WHERE organization_id IN (SELECT id FROM organizations) ORDER BY 1`, old, old).Scan(&expire)
	db.Raw(`SELECT DISTINCT organization_id FROM shopping_lists l WHERE (status = 'draft'
		OR (status = 'merged' AND EXISTS (SELECT 1 FROM shopping_list_items i WHERE i.list_id = l.id)))
		AND organization_id IN (SELECT id FROM organizations) ORDER BY 1`).Scan(&drafts)
	return expire, drafts
}

// Prune убирает служебное: повторы запросов, события «Изменений» и собранные блюда прошедших дней.
func Prune(db *gorm.DB) {
	old := clock.Now().AddDate(0, 0, -30)
	day := old.Format(dateFormat)
	// Продукт ещё в живом списке — доля блюда нужна, чтобы количество считалось верно.
	const notLive = `NOT EXISTS (SELECT 1 FROM shopping_list_items i JOIN shopping_lists l ON l.id = i.list_id AND l.status = 'open'
		WHERE i.id = shopping_needs.item_id)`
	for _, q := range []struct {
		sql string
		arg any
	}{
		{"DELETE FROM shopping_ops WHERE created_at < ?", old},
		{"DELETE FROM shopping_events WHERE created_at < ?", old},
		{"DELETE FROM shopping_needs WHERE dish_id IN (SELECT id FROM shopping_menu_dishes WHERE date < ?) AND " + notLive, day},
		{"DELETE FROM shopping_menu_dishes d WHERE date < ? AND NOT EXISTS (SELECT 1 FROM shopping_needs n WHERE n.dish_id = d.id)", day},
		{"DELETE FROM shopping_list_items WHERE list_id IS NULL AND removed_at < ?", old},
	} {
		if err := db.Exec(q.sql, q.arg).Error; err != nil {
			log.Printf("shopping: prune: %v", err)
		}
	}
}

// menuDates — первый и последний день блюд, для которых куплено.
func menuDates(items []*models.ShoppingListItem) (from, to string) {
	for _, it := range items {
		for _, d := range menu.DecodeSources(it.Sources) {
			if from == "" || d.Date < from {
				from = d.Date
			}
			if d.Date > to {
				to = d.Date
			}
		}
	}
	return from, to
}
