package server

import "testing"

// DAY-07: прошедший день — показываем то, что было; регулярные задачи задним числом не собираем.
func TestPastDayNotMaterialized(t *testing.T) {
	e := newEnv(t, 1000)
	hm := rtSetup(e, "pastday")
	withNow(t, "2026-11-10T10:00:00Z")
	e.routine(hm.o, map[string]any{"kind": "other", "title": "Цветы", "repeat_kind": "weekdays", "weekdays": []int{1, 2, 3, 4, 5, 6, 7},
		"time_mode": "any", "assigned_to_user_id": hm.h.UserID})
	e.customTask(hm.o, "2026-11-20", "Шторы", hm.h.UserID)
	// 18-го никто не открывал и разовых задач нет; 12-е открыли вовремя.
	if findTask(e.dayTasks(hm.h, "2026-11-12"), "Цветы") == nil {
		t.Fatal("12.11 вовремя: регулярной задачи нет")
	}

	withNow(t, "2026-11-30T10:00:00Z")
	if got := e.dayTasks(hm.o, "2026-11-18"); len(got) != 0 {
		t.Errorf("18.11 задним числом: %v", got)
	}
	day := e.dayTasks(hm.o, "2026-11-20")
	if findTask(day, "Шторы") == nil || findTask(day, "Цветы") != nil {
		t.Errorf("20.11: ждали только «Шторы»: %v", day)
	}
	if findTask(e.dayTasks(hm.h, "2026-11-12"), "Цветы") == nil {
		t.Error("12.11: собранная вовремя задача пропала")
	}
	// Вчера по дому у телефона западнее ещё сегодня; сегодня и вперёд — как раньше.
	for _, d := range []string{"2026-11-29", "2026-11-30", "2026-12-01"} {
		e.dayTasks(hm.o, d)
	}
	if findTask(e.dayTasks(hm.o, "2026-11-30"), "Цветы") == nil || findTask(e.dayTasks(hm.o, "2026-12-01"), "Цветы") == nil {
		t.Error("сегодня и завтра регулярной задачи нет")
	}
}
