package recipeimport

import (
	"cmp"
	"slices"
)

// Common — до n самых частых продуктов рецептов дома, каждый — самым частым написанием. Чтобы новый рецепт называл
// продукты так же и список покупок не двоился.
func (h *HomeProducts) Common(n int) []string {
	type item struct {
		key, name string
		recipes   int
	}
	var list []item
	for k, p := range h.keys {
		best, times := "", 0
		for name, c := range p.names {
			if c > times || c == times && name < best {
				best, times = name, c
			}
		}
		if best != "" {
			list = append(list, item{k, best, p.recipes})
		}
	}
	slices.SortFunc(list, func(a, b item) int { return cmp.Or(cmp.Compare(b.recipes, a.recipes), cmp.Compare(a.key, b.key)) })
	out := make([]string, 0, min(n, len(list)))
	for _, i := range list[:min(n, len(list))] {
		out = append(out, i.name)
	}
	return out
}
