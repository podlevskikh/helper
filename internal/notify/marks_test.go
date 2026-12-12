package notify

import (
	"strings"
	"testing"
)

// Тексты В и Д: варианты с именем и без, одна задача и несколько — на всех языках без пропусков и длинного тире.
func TestMarkTexts(t *testing.T) {
	cases := []struct {
		kind Kind
		p    Params
	}{
		{KindMarkLeft, Params{Name: "Maria", Items: []string{"Dinner"}}},
		{KindMarkLeft, Params{Items: []string{"Breakfast", "Lunch", "Snack", "Dinner"}}},
		{KindTaskCheck, Params{Name: "Maria", Title: "Lunch", Actor: "Anna", Important: true}},
		{KindTaskCheck, Params{Title: "Lunch"}},
		{KindTaskCheck, Params{Name: "Maria", Items: []string{"Breakfast", "Snack"}}},
	}
	for lang := range catalogs {
		for _, k := range []string{"action.done", "action.already"} {
			if catalogs[lang][k] == "" {
				t.Errorf("%s: нет %s", lang, k)
			}
		}
		for _, c := range cases {
			title, body := Render(c.kind, lang, c.p)
			for _, s := range []string{title, body} {
				if s == "" || strings.ContainsAny(s, "{}—") {
					t.Errorf("%s %s %+v: %q / %q", lang, c.kind, c.p, title, body)
				}
			}
		}
	}
	title, body := Render(KindMarkLeft, "ru", Params{Name: "Мария", Items: []string{"Ужин"}})
	if title != "Мария, спасибо за день!" || body != "Отметьте, если успели: Ужин." {
		t.Errorf("В3: %q / %q", title, body)
	}
	title, body = Render(KindMarkLeft, "en", Params{Items: []string{"Breakfast", "Lunch", "Snack", "Tea", "Dinner", "Walk", "Bath", "Bed"}})
	if title != "Thanks for today!" || body != "Tick off what you got done: Breakfast, Lunch and 6 more." {
		t.Errorf("В2 без имени: %q / %q", title, body)
	}
	title, body = Render(KindTaskCheck, "en", Params{Name: "Maria", Title: "Lunch", Actor: "Anna", Important: true})
	if title != "Maria, is “Lunch” done?" || body != "It's an important one. Tap “Yes, it's done” and Anna will know." {
		t.Errorf("Д2: %q / %q", title, body)
	}
}
