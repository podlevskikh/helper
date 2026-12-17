package models

import "testing"

// SVC-06 (PL-05): стандартные названия задачи готовки впрок меняются на «Готовка впрок» на том же языке.
func TestRenamedPrepTitle(t *testing.T) {
	uk, en := "uk", "en"
	cases := []struct {
		title string
		lang  *string
		want  string
		ok    bool
	}{
		{"День заготовки", nil, "Готовка впрок", true},
		{" заготовка ", nil, "Готовка впрок", true},
		{"День заготовки", &uk, "Готування наперед", true},
		{"Prep day", nil, "Cooking ahead", true},
		{"Prep day", &en, "Cooking ahead", true},
		{"Día de preparación", nil, "Cocinar con antelación", true},
		{"Заготовки на неделю", nil, "", false},
		{"Готовка впрок", nil, "", false},
		{"", nil, "", false},
	}
	for _, c := range cases {
		got, ok := RenamedPrepTitle(c.title, c.lang)
		if got != c.want || ok != c.ok {
			t.Errorf("RenamedPrepTitle(%q) = %q %v, хотели %q %v", c.title, got, ok, c.want, c.ok)
		}
	}
	if PrepTitle("xx") != "Готовка впрок" || PrepTitle("es") != "Cocinar con antelación" {
		t.Fatal("PrepTitle")
	}
}
