package plans

import (
	"testing"

	"podlevskikh/awesomeProject/internal/weekplan"
)

// Еду удалили (её слотов нет во входе): pruned убирает слоты и их части, не трогая блюда остальных (корнер-кейсы
// docs/релиз-20/корнер-кейсы-план.md, A1, A4–A6, A9). Без базы: план и вход собраны руками.
func TestPrunedGoneSlots(t *testing.T) {
	mon, tue := weekplan.DateOf(2026, 11, 16), weekplan.DateOf(2026, 11, 17)
	key := func(r uint, d weekplan.Date, h int) weekplan.SlotKey {
		return weekplan.SlotKey{RoutineID: r, Date: d, Time: weekplan.At(h, 0), Position: 1}
	}
	breakfast, kid := key(1, mon, 8), key(2, mon, 7)            // A1: малышу — часть завтрака до соли
	dinner, lunchTue := key(3, mon, 19), key(4, tue, 13)        // A4: ужин «на несколько раз» — обед вторника
	soloDinner, soloLunch := key(5, mon, 18), key(6, tue, 12)   // A4: готовка ради ушедшей еды и её часть
	prepEat, prepGone := key(7, tue, 18), key(8, tue, 19)       // A5: две части дня заготовки
	packSlot := key(9, tue, 9)                                  // A6: пакет запаса
	cookedKept, cookedGone := key(10, mon, 10), key(11, mon, 9) // A9: приготовленное
	h := func(n int) weekplan.Halves { return weekplan.Halves(n) }
	part := func(k weekplan.SlotKey, n int, place weekplan.Place) weekplan.Part {
		return weekplan.Part{Slot: k, Halves: h(n), Place: place}
	}
	src := func(id string, kind weekplan.SourceKind) weekplan.Source {
		return weekplan.Source{Kind: kind, CookID: id}
	}
	prev := weekplan.Plan{
		Slots: []weekplan.SlotPlan{
			{Key: breakfast, RecipeID: 10, Source: src("b", weekplan.SourceCook)},
			{Key: kid, RecipeID: 10, Source: src("b", weekplan.SourcePart)},
			{Key: dinner, RecipeID: 20, Source: src("d", weekplan.SourceCook)},
			{Key: lunchTue, RecipeID: 20, Source: src("d", weekplan.SourcePart)},
			{Key: soloDinner, RecipeID: 30, Source: src("s", weekplan.SourceCook)},
			{Key: soloLunch, RecipeID: 30, Source: src("s", weekplan.SourcePart)},
			{Key: prepEat, RecipeID: 40, Source: src("p", weekplan.SourcePart)},
			{Key: prepGone, RecipeID: 40, Source: src("p", weekplan.SourcePart)},
			{Key: packSlot, RecipeID: 50, Source: weekplan.Source{Kind: weekplan.SourcePack, PackID: 7}},
			{Key: cookedKept, RecipeID: 60, Source: src("db:1", weekplan.SourceCook), Fixed: true},
			{Key: cookedGone, RecipeID: 60, Source: src("db:1", weekplan.SourcePart), Fixed: true},
		},
		Cooks: []weekplan.Cook{
			{ID: "b", RecipeID: 10, Slot: &breakfast, Total: h(5), Parts: []weekplan.Part{part(breakfast, 4, weekplan.Now),
				{Slot: kid, Halves: h(1), Place: weekplan.Now, BeforeSalt: true}}},
			{ID: "d", RecipeID: 20, Slot: &dinner, Total: h(8), Parts: []weekplan.Part{part(dinner, 4, weekplan.Now),
				part(lunchTue, 4, weekplan.Fridge)}},
			{ID: "s", RecipeID: 30, Slot: &soloDinner, Total: h(8), Parts: []weekplan.Part{part(soloDinner, 4, weekplan.Now),
				part(soloLunch, 4, weekplan.Fridge)}},
			{ID: "p", RecipeID: 40, Date: mon, Total: h(6), Parts: []weekplan.Part{part(prepEat, 2, weekplan.Fridge),
				part(prepGone, 2, weekplan.Fridge)}, Packs: []weekplan.NewPack{{Halves: h(2), Place: weekplan.Freezer}}},
			{ID: "db:1", RecipeID: 60, Slot: &cookedKept, Total: h(6), Fixed: true,
				Parts: []weekplan.Part{part(cookedKept, 4, weekplan.Now), part(cookedGone, 2, weekplan.Now)}},
		},
	}
	// Ушли: малыш (A1), обед вторника (A4, часть), ужин-одиночка (A4, своя еда готовки), часть дня заготовки (A5),
	// еда с пакетом (A6), еда, что ела приготовленное (A9).
	in := weekplan.Input{Slots: []weekplan.Slot{{Key: breakfast}, {Key: dinner}, {Key: soloLunch}, {Key: prepEat},
		{Key: cookedKept}}, Cooks: []weekplan.Cook{prev.Cooks[4]}}
	out, orphans := pruned(prev, in)

	slots := map[weekplan.SlotKey]bool{}
	for _, sp := range out.Slots {
		slots[sp.Key] = true
	}
	for _, k := range []weekplan.SlotKey{kid, lunchTue, soloDinner, prepGone, packSlot, cookedGone} {
		if slots[k] {
			t.Errorf("ушедший слот %s остался", k)
		}
	}
	for _, k := range []weekplan.SlotKey{breakfast, dinner, soloLunch, prepEat, cookedKept} {
		if !slots[k] {
			t.Errorf("слот %s пропал", k)
		}
	}
	cooks := map[string]weekplan.Cook{}
	for _, c := range out.Cooks {
		cooks[c.ID] = c
	}
	if c := cooks["b"]; c.Total != h(4) || len(c.Parts) != 1 || c.RecipeID != 10 {
		t.Errorf("A1: завтрак %+v, ждали 2 порции без детской части", c)
	}
	if c := cooks["d"]; c.Total != h(4) || len(c.Parts) != 1 {
		t.Errorf("A4: ужин «на несколько раз» %+v, ждали без части обеда", c)
	}
	if _, ok := cooks["s"]; ok {
		t.Error("A4: готовка ушедшей еды осталась")
	}
	if len(orphans) != 1 || orphans[0] != soloLunch {
		t.Errorf("A4: часть без готовки ищет источник: %v", orphans)
	}
	if c := cooks["p"]; c.Total != h(4) || len(c.Parts) != 1 || len(c.Packs) != 1 {
		t.Errorf("A5: день заготовки %+v, ждали часть и пакет в запас", c)
	}
	if c := cooks["db:1"]; c.Total != h(6) || len(c.Parts) != 2 {
		t.Errorf("A9: приготовленное поменялось: %+v", c)
	}
	// Ничего не ушло — план тот же.
	if same, o := pruned(prev, weekplan.Input{Slots: func() []weekplan.Slot {
		var all []weekplan.Slot
		for _, sp := range prev.Slots {
			all = append(all, weekplan.Slot{Key: sp.Key})
		}
		return all
	}()}); len(same.Slots) != len(prev.Slots) || len(same.Cooks) != len(prev.Cooks) || o != nil {
		t.Error("без ушедших слотов план поменялся")
	}
	// Prev не тронут (по нему ставят пометки и считают изменения).
	if len(prev.Cooks[0].Parts) != 2 || prev.Cooks[0].Total != h(5) {
		t.Errorf("prev изменился: %+v", prev.Cooks[0])
	}
}
