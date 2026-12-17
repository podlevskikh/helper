package server

import (
	"fmt"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// PL-B61..B64 (CR-17): пустая готовка впрок скрыта; накануне — позиции и минуты; смена дней в «Ритме дома» —
// prep_changed; «успеть до» к еде этого дня.
func TestReadyPrepHideAndEve(t *testing.T) {
	s := &wp{twice: newTwice(t, "rprephide")}
	withNow(t, "2026-11-19T07:00:00Z")
	s.must("PUT", "/kitchen-rules", map[string]any{"autoplan": true})
	stew := s.recipe("Рагу", "Говядина — 200 г")
	rid := s.prepRoutine(6, 7)
	sun := s.prepID("2026-11-22")
	if r := s.addCook(s.o, sun, map[string]any{"recipe_id": stew, "packs": 2, "pack_servings": 1}); r["_code"] != 200 {
		t.Fatalf("рагу: %v", r)
	}
	if s.prepTask("2026-11-21") == nil {
		t.Fatal("без флага пустая готовка впрок видна, как раньше")
	}
	s.prepLink()
	// PL-B61: пустая (сб) скрыта, с готовкой (вс) видна.
	if tk := s.prepTask("2026-11-21"); tk != nil {
		t.Errorf("пустая готовка впрок видна: %v", tk)
	}
	if s.prepTask("2026-11-22") == nil {
		t.Fatal("готовка впрок с рагу пропала")
	}
	// PL-B64: «успеть до» — только если часть идёт в еду того же дня.
	if v := s.prepView(s.o, sun); v["ready_by"] != nil {
		t.Errorf("ready_by без еды этого дня: %v", v["ready_by"])
	}
	lunch := s.mealAt(3, "Ужин", "19:00", s.recipe("Курица", "Курица — 150 г"), 2)
	if r := s.addCook(s.o, sun, map[string]any{"recipe_id": s.recipe("Плов", "Рис — 80 г"), "eat_task_ids": []uint{lunch.ID}}); r["_code"] != 200 {
		t.Fatalf("плов к ужину вс: %v", r)
	}
	if v := s.prepView(s.o, sun); v["ready_by"] != "19:00" {
		t.Errorf("успеть до: %v", v["ready_by"])
	}

	// PL-B62: накануне — «Завтра готовка впрок», позиций и минут.
	s.approve(s.build("2026-11-16", 0))
	withNow(t, "2026-11-21T15:05:00Z")
	s.runPlans(1)
	var note models.Notification
	s.db.Where("organization_id = ? AND kind = ?", s.o.Org, "prep_eve").First(&note)
	if note.ID == 0 || !strings.Contains(note.Params, `"count":`) {
		t.Fatalf("накануне: %+v", note)
	}

	// PL-B63: в «Ритме дома» готовку впрок перенесли с сб/вс на пт — утверждённый план: prep_changed.
	withNow(t, "2026-11-19T07:00:00Z")
	r := s.do(req{method: "PUT", path: fmt.Sprintf("/admin/api/routines/%.0f", rid), token: s.o.Token, org: s.o.Org,
		body: map[string]any{"kind": "prep", "title": "Заготовка", "repeat_kind": "weekdays", "weekdays": []int{5, 7},
			"start_date": "2026-11-16", "time_mode": "exact", "times": []string{"12:30"}, "duration_min": 90,
			"assigned_to_user_id": s.h.UserID}})
	if r.Code != 200 {
		t.Fatalf("правка распорядка: %d %s", r.Code, r.Body.String())
	}
	rows := s.plansOf("2026-11-16")
	if len(rows) == 0 || !strings.Contains(rows[len(rows)-1].Rebuild, `"prep_changed"`) || !strings.Contains(rows[len(rows)-1].Rebuild, "2026-11-20") {
		t.Errorf("prep_changed: %+v", rows)
	}
}
