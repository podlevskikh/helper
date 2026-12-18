package weekplan_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"testing"

	wp "podlevskikh/awesomeProject/internal/weekplan"
)

// reg00Inputs — недели для REG-00: эталонная и 80 случайных (с блюдами «уже в дне» и keeps_days), без флага пачки.
func reg00Inputs() []wp.Input {
	ins := []wp.Input{week()}
	rnd := rand.New(rand.NewPCG(2026, 1217))
	for i := 0; i < 80; i++ {
		in := randomWeek(rnd)
		for j := range in.Slots {
			if in.Slots[j].Pin == 0 && rnd.IntN(5) == 0 && len(in.Recipes) > 0 {
				in.Slots[j].Pin, in.Slots[j].Shown = in.Recipes[rnd.IntN(len(in.Recipes))].ID, true
			}
		}
		for j := range in.Recipes {
			in.Recipes[j].KeepsDays = []int{0, 1, 3}[rnd.IntN(3)]
		}
		ins = append(ins, in)
	}
	return ins
}

// REG-00: без флага пачки «еда без лишнего» план тот же, что до неё (хеши планов сняты кодом main 1cdab970,
// testdata/reg00_hashes.txt). Новое поле в плане — только с omitempty, иначе этот тест упадёт у всех домов.
func TestReg00_NoFlagBuildsAsBefore(t *testing.T) {
	raw, err := os.ReadFile("testdata/reg00_hashes.txt")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Fields(string(raw))
	ins := reg00Inputs()
	if len(want) != len(ins) {
		t.Fatalf("%d hashes for %d inputs", len(want), len(ins))
	}
	for i, in := range ins {
		b, _ := json.Marshal(in)
		var again wp.Input
		if err := json.Unmarshal(b, &again); err != nil {
			t.Fatal(err)
		}
		pb, _ := json.Marshal(wp.Build(again))
		if got := fmt.Sprintf("%x", sha256.Sum256(pb)); got != want[i] {
			t.Errorf("week %d: plan without the flag changed", i)
		}
	}
}
