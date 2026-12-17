package weekplan_test

import (
	"testing"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

// CR-02 (PL-W10, W11): в неутверждённой неделе с флагом блюдо «уже в дне» — кандидат (Prefer): держится с причиной
// in_day, но бюджет может его сменить (dish_changed); закреплённое человеком — никогда. Без флага SoftenShown — ничего.
func TestCR02_ShownIsACandidate(t *testing.T) {
	long := func(id uint) wp.Recipe {
		r := wp.Recipe{ID: id, DishTypeID: tMain, Active: true, ActiveMin: intp(30), FridgeDays: 3, KeepsDays: 3, FreezerOK: true}
		if id == 4 {
			r.ActiveMin = intp(90) // блюдо дня в пн — дольше всего бюджета
		}
		return r
	}
	in := budgetWeek(true, long)
	in.Rules.BudgetMin = 60
	in.PrepDays = nil
	for i := range in.Slots {
		s := &in.Slots[i]
		switch {
		case s.Key.Date == mon && s.Meal == wp.Dinner:
			s.Pin, s.Shown = 4, true // уже в дне, 90 мин
		case s.Key.Date == mon+1 && s.Meal == wp.Dinner:
			s.Pin, s.Shown = 1, true // уже в дне, укладывается
		case s.Key.Date == mon+1 && s.Meal != wp.Dinner:
			s.Pin = 4 // закрепила человек: 90 мин, не трогаем
		}
	}
	off := in
	off.PrepLink = false
	off.Slots = append([]wp.Slot(nil), in.Slots...)
	wp.SoftenShown(&off)
	for _, s := range off.Slots {
		if s.Prefer != 0 {
			t.Fatal("without the flag SoftenShown changed the input")
		}
	}
	wp.SoftenShown(&in)
	p := wp.Build(in)
	mustValid(t, in, p)
	mon18 := slotOf(t, p, key(rDinner, mon, 18, 30))
	if mon18.RecipeID == 4 || !hasReason(mon18.Reasons, wp.ReasonDishChanged) {
		t.Errorf("over budget dish in the day was not replaced: %+v", mon18)
	}
	tue := slotOf(t, p, key(rDinner, mon+1, 18, 30))
	if tue.RecipeID != 1 || !hasReason(tue.Reasons, wp.ReasonInDay) || hasReason(tue.Reasons, wp.ReasonDishChanged) {
		t.Errorf("fitting dish in the day moved: %+v", tue)
	}
	if pinned := slotOf(t, p, key(rLunch, mon+1, 13, 0)); pinned.RecipeID != 4 || !hasReason(pinned.Reasons, wp.ReasonPinned) {
		t.Errorf("pinned by a person changed: %+v", pinned)
	}
}
