package weekplan_test

import (
	"strings"
	"testing"
	"time"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

// Validate ловит нарушения: иначе свойства WP-21 ничего не доказывают.
func TestValidate_CatchesBrokenPlans(t *testing.T) {
	in := week()
	findSlot := func(p *wp.Plan, k wp.SlotKey) *wp.SlotPlan {
		for i := range p.Slots {
			if p.Slots[i].Key == k {
				return &p.Slots[i]
			}
		}
		t.Fatalf("no slot %s", k)
		return nil
	}
	findCook := func(p *wp.Plan, id string) *wp.Cook {
		for i := range p.Cooks {
			if p.Cooks[i].ID == id {
				return &p.Cooks[i]
			}
		}
		t.Fatalf("no cook %s", id)
		return nil
	}
	tests := []struct {
		name   string
		rule   string
		mutate func(p *wp.Plan)
	}{
		// H3 (ответ специалиста 10.12.2026): детской части холодильник можно, но как у взрослых — только на другой день.
		{"kid fridge part on the same day", "H2", func(p *wp.Plan) {
			s := findSlot(p, key(rKidDinner, mon+1, 17, 30))
			s.Source.Place = wp.Fridge
			c := findCook(p, s.Source.CookID)
			for i := range c.Parts {
				if c.Parts[i].Slot == s.Key {
					c.Parts[i].Place = wp.Fridge
				}
			}
		}},
		{"kid part not before salt", "H4", func(p *wp.Plan) {
			s := findSlot(p, key(rKidDinner, mon+1, 17, 30))
			c := findCook(p, s.Source.CookID)
			for i := range c.Parts {
				if c.Parts[i].Slot == s.Key {
					c.Parts[i].BeforeSalt = false
				}
			}
		}},
		{"one pack feeds two meals", "H5", func(p *wp.Plan) {
			a := findSlot(p, key(rKidLunch, mon, 11, 30))
			b := findSlot(p, key(rKidLunch, mon+1, 11, 30))
			b.Source, b.RecipeID = a.Source, a.RecipeID
		}},
		{"prep day over capacity", "H6", func(p *wp.Plan) {
			for i := range p.Cooks {
				if p.Cooks[i].Slot == nil {
					p.Cooks[i].ActiveMin = 200
				}
			}
		}},
		{"cook feeds four meals", "H7", func(p *wp.Plan) {
			c := findCook(p, findSlot(p, key(rDinner, mon+2, 18, 30)).Source.CookID)
			for _, k := range []wp.SlotKey{key(rLunch, mon+2, 13, 0), key(rBreakfast, mon+2, 8, 0)} {
				c.Parts = append(c.Parts, wp.Part{Slot: k, Halves: 1, Place: wp.Now})
				c.Total++
			}
			c.Parts = append(c.Parts, wp.Part{Slot: key(rLunch, mon+3, 13, 0), Halves: 1, Place: wp.Fridge})
			c.Total++
		}},
		{"cook ready after its meal", "H1", func(p *wp.Plan) {
			c := findCook(p, findSlot(p, key(rDinner, mon+2, 18, 30)).Source.CookID)
			c.ReadyBy = wp.At(19, 0)
		}},
		{"pinned recipe changed", "H8", func(p *wp.Plan) {
			findSlot(p, key(rDinner, mon+4, 18, 30)).RecipeID = 1
		}},
		{"slot without source and warning", "slots", func(p *wp.Plan) {
			s := findSlot(p, key(rLunch, mon+4, 13, 0))
			s.Source = wp.Source{Kind: wp.SourceNone}
		}},
	}
	in = pin(in, key(rDinner, mon+4, 18, 30), 207)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := wp.Build(in)
			mustValid(t, in, p)
			tt.mutate(&p)
			err := wp.Validate(in, p)
			if err == nil || !strings.Contains(err.Error(), tt.rule+":") {
				t.Fatalf("want %s violation, got %v", tt.rule, err)
			}
		})
	}
}

// H3: размороженный пакет малышу — не позже 24 ч после «Достать».
func TestValidate_KidThawedPackOver24h(t *testing.T) {
	in := week()
	p := wp.Build(in)
	mustValid(t, in, p)
	if s := slotOfPlan(p, key(rKidLunch, mon, 11, 30)); s.Source.PackID != 2 {
		t.Fatalf("monday kid lunch: want pack 2, got %+v", s.Source)
	}
	// Тот же пакет 2 достали в четверг — к обеду понедельника он лежит в холодильнике дольше суток.
	for i := range in.Stock {
		if in.Stock[i].ID == 2 {
			in.Stock[i].Place, in.Stock[i].TakenOut = wp.Fridge, time.Date(2026, time.December, 10, 12, 0, 0, 0, time.UTC)
		}
	}
	if err := wp.Validate(in, p); err == nil || !strings.Contains(err.Error(), "H3:") {
		t.Fatalf("want H3 violation, got %v", err)
	}
}

// Детские пакеты выключены (выключатель): план с детским пакетом из запаса — нарушение H3.
func TestValidate_KidPackWithStockOff(t *testing.T) {
	in := week()
	p := wp.Build(in)
	if s := slotOfPlan(p, key(rKidLunch, mon, 11, 30)); s.Source.PackID != 2 {
		t.Fatalf("monday kid lunch: want pack 2, got %+v", s.Source)
	}
	in.Rules.KidStockEnabled = false
	if err := wp.Validate(in, p); err == nil || !strings.Contains(err.Error(), "H3:") {
		t.Fatalf("want H3 violation, got %v", err)
	}
}

func slotOfPlan(p wp.Plan, k wp.SlotKey) wp.SlotPlan {
	for _, s := range p.Slots {
		if s.Key == k {
			return s
		}
	}
	return wp.SlotPlan{}
}

// Ключи и id во входе уникальны: дубликаты — ошибка входа, иначе план зависел бы от порядка.
func TestValidate_DuplicateInput(t *testing.T) {
	in := week()
	in.Slots = append(in.Slots, in.Slots[0])
	in.PrepDays = append(in.PrepDays, in.PrepDays[0])
	err := wp.Validate(in, wp.Build(in))
	if err == nil || !strings.Contains(err.Error(), "input: slot") || !strings.Contains(err.Error(), "input: prep day") {
		t.Fatalf("want duplicate input errors, got %v", err)
	}
}
