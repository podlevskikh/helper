package ingredientai

import "testing"

func TestParseFixes(t *testing.T) {
	got, err := parseFixes("Here:\n```json\n[\"Chicken\", \"Rice\"]\n```", 2)
	if err != nil || got[0] != "Chicken" || got[1] != "Rice" {
		t.Errorf("массив в обёртке: %v %v", got, err)
	}
	for _, bad := range []string{"no json", "[\"one\"]", "[1, 2]"} {
		if _, err := parseFixes(bad, 2); err == nil {
			t.Errorf("%q — ошибка, а её нет", bad)
		}
	}
	if clean("  Chicken \n breast ", "x") != "Chicken breast" || clean("", "Line") != "Line" {
		t.Error("clean: одна строка, пусто — без подсказки")
	}
}
