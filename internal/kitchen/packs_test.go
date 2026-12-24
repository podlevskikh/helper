package kitchen

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// С6: таблица 4.1 в 03-тесты.md (порции — в половинках).
func TestPickPacks(t *testing.T) {
	for _, c := range []struct {
		packs []Halves
		need  Halves
		want  []int
	}{
		{[]Halves{4, 4, 4, 4, 4, 4}, 8, []int{0, 1}},
		{[]Halves{4, 4, 4, 4, 4, 4}, 6, []int{0, 1}},
		{[]Halves{4}, 8, nil},
		{[]Halves{2, 4}, 4, []int{1}},
		{[]Halves{4, 2, 2}, 6, []int{0, 1}},
		{[]Halves{6, 4}, 4, []int{0}},
		{[]Halves{2, 2, 8}, 8, []int{2}},
		{[]Halves{4, 4, 4}, 10, []int{0, 1, 2}},
		{[]Halves{4, 4}, 9, nil},
		{nil, 2, nil}, {[]Halves{4}, 0, nil}, {[]Halves{0, 4}, 4, []int{1}},
	} {
		if got := PickPacks(c.packs, c.need); !slices.Equal(got, c.want) {
			t.Errorf("%v for %d: %v, want %v", c.packs, c.need, got, c.want)
		}
	}
}

// 100 000 случайных наборов: берём тогда и только тогда, когда хватает; излишек меньше самой маленькой взятой; позже
// необходимого по сроку не заглядываем; вход не меняем.
func TestPickPacksRandom(t *testing.T) {
	const seed = 20261224
	rnd := rand.New(rand.NewPCG(seed, 1))
	for i := range 100_000 {
		packs := make([]Halves, rnd.IntN(9))
		var all Halves
		for j := range packs {
			packs[j] = Halves(1 + rnd.IntN(10))
			all += packs[j]
		}
		need := Halves(1 + rnd.IntN(40))
		was := slices.Clone(packs)
		got := PickPacks(packs, need)
		if !slices.Equal(was, packs) {
			t.Fatalf("seed %d, %d: input changed", seed, i)
		}
		if (got != nil) != (all >= need) {
			t.Fatalf("seed %d, %d: %v for %d: %v", seed, i, packs, need, got)
		}
		if got == nil {
			continue
		}
		var sum Halves
		smallest := packs[got[0]]
		for _, j := range got {
			sum += packs[j]
			smallest = min(smallest, packs[j])
		}
		var enough Halves
		last := 0
		for enough < need {
			enough += packs[last]
			last++
		}
		if !slices.IsSorted(got) || len(slices.Compact(slices.Clone(got))) != len(got) || sum < need || sum-need >= smallest ||
			got[len(got)-1] >= last {
			t.Fatalf("seed %d, %d: %v for %d: %v", seed, i, packs, need, got)
		}
	}
}
