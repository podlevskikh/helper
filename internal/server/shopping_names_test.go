package server

import "testing"

// SHOP-53: строки рецептов с подзаголовками, нарезкой, вариантами и «;» — в покупках чистые названия без дублей:
// одна строка «Scallions», «Aged Swiss» вместо «aged Swiss or Gruyere», заголовков «Marinade:» нет.
func TestShoppingCleanNames(t *testing.T) {
	s := newShop(t, "names")
	salad := s.recipe("Salad", "Marinade:\n- 2 scallions, thinly sliced\n- 150 g aged Swiss or Gruyere\n\nTo serve:\n(optional)")
	soup := s.recipe("Soup", "Scallions (green part) — 1 шт\nScallion, chopped — 1 шт")
	eggs := s.recipe("Eggs", "1 scallion, chopped; 2 large eggs")
	s.meal(1, "Обед", salad, 1)
	s.meal(1, "Ужин", soup, 1)
	s.meal(2, "Завтрак", eggs, 1)
	s.collect(s.h, 3)
	s.want("чистые названия", "Aged Swiss 150 г; Eggs 2 шт; Scallions 5 шт")
}
