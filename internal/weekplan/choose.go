package weekplan

import "time"

// Choose — рецепт для одной еды той же оценкой, что у автоплана (один подборщик, разбор 16.12.2026): дом без
// автоплана заводит дни и заменяет ушедший рецепт тем же правилом. in.Slots — одна еда; in.History — что стоит в днях
// рядом, до и после даты; запас и заготовка не нужны. exclude — рецепты, которые сюда нельзя. 0 — подходящих нет.
func Choose(in Input, exclude map[uint]bool) (uint, []Reason) {
	if len(in.Slots) != 1 {
		return 0, nil
	}
	in.Now, in.Cooks, in.Stock, in.PrepDays = time.Time{}, nil, nil, nil // без «сейчас» еда не «прошла»
	in.Slots = []Slot{in.Slots[0]}
	in.Slots[0].Pin = 0
	b := newBuilder(in, nil)
	s := b.slots[0]
	r, why := b.pick(s, b.candidates(s, func(r Recipe) bool { return !exclude[r.ID] }))
	if r == nil {
		return 0, nil
	}
	return r.ID, why
}
