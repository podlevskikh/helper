package models

import (
	"encoding/json"
	"testing"
)

// WP-01: порции в половинках — в JSON число порций (2.5), в базе целое число половинок.
func TestHalvesJSON(t *testing.T) {
	for h, want := range map[Halves]string{0: "0", 1: "0.5", 4: "2", 5: "2.5", 40: "20"} {
		b, err := json.Marshal(h)
		if err != nil || string(b) != want {
			t.Errorf("Marshal(%d) = %s, %v; want %s", h, b, err, want)
		}
	}
	for in, want := range map[string]Halves{"0": 0, "0.5": 1, "2": 4, "2.5": 5, "3.0": 6, "20": 40, "null": 0} {
		var h Halves
		if err := json.Unmarshal([]byte(in), &h); err != nil || h != want {
			t.Errorf("Unmarshal(%s) = %d, %v; want %d", in, h, err, want)
		}
	}
	for _, in := range []string{`"2"`, "1e300", "true"} {
		var h Halves
		if err := json.Unmarshal([]byte(in), &h); err == nil {
			t.Errorf("Unmarshal(%s): want error, got %d", in, h)
		}
	}
}

func TestHalvesLegacyAndText(t *testing.T) {
	for h, want := range map[Halves]int{0: 0, 1: 1, 2: 1, 3: 2, 4: 2, 5: 3, 40: 20} {
		if got := h.Legacy(); got != want {
			t.Errorf("Legacy(%d) = %d, want %d", h, got, want)
		}
	}
	for h, want := range map[Halves]string{0: "0", 1: "½", 2: "1", 5: "2½", 7: "3½", 40: "20"} {
		if got := h.String(); got != want {
			t.Errorf("String(%d) = %q, want %q", h, got, want)
		}
	}
}

// WP-03: старое приложение не знает servings_half и шлёт servings. Целое, равное округлённому текущему
// (2.5 показали как 3), — это не правка: ½ остаётся. Новое приложение и MCP шлют servings_half.
func TestServingsInResolve(t *testing.T) {
	half := func(n int) *int { return &n }
	sv := func(h Halves) *Halves { return &h }
	cases := []struct {
		name    string
		in      ServingsIn
		current Halves
		want    Halves
		given   bool
	}{
		{"нет ничего", ServingsIn{}, 5, 0, false},
		{"servings_half", ServingsIn{Half: half(5)}, 4, 5, true},
		{"servings_half главнее servings", ServingsIn{Servings: sv(6), Half: half(3)}, 4, 3, true},
		{"новое приложение ставит 3 при 2½", ServingsIn{Half: half(6)}, 5, 6, true},
		{"старое: 2.5 как есть", ServingsIn{Servings: sv(5)}, 5, 5, true},
		{"старое: 3 вместо 2½ — ½ не затираем", ServingsIn{Servings: sv(6)}, 5, 5, true},
		{"старое: 1 вместо ½ — ½ не затираем", ServingsIn{Servings: sv(2)}, 1, 1, true},
		{"старое: 2 при 2½ — правка", ServingsIn{Servings: sv(4)}, 5, 4, true},
		{"старое: 3.5 при 2½ — правка", ServingsIn{Servings: sv(7)}, 5, 7, true},
		{"старое: 3 при 3", ServingsIn{Servings: sv(6)}, 6, 6, true},
	}
	for _, c := range cases {
		got, given := c.in.Resolve(c.current)
		if got != c.want || given != c.given {
			t.Errorf("%s: Resolve = %d, %v; want %d, %v", c.name, got, given, c.want, c.given)
		}
	}
	var in struct {
		DishTypeID uint `json:"dish_type_id"`
		ServingsIn
	}
	if err := json.Unmarshal([]byte(`{"dish_type_id":7,"servings":2.5,"servings_half":3}`), &in); err != nil ||
		in.DishTypeID != 7 || in.Servings == nil || *in.Servings != 5 || in.Half == nil || *in.Half != 3 {
		t.Fatalf("встроенный ServingsIn: %+v, %v", in, err)
	}
}

// «Другие дни» в базе: старый сервер читает целые servings, новый — servings_half; строку, записанную
// старым сервером (без servings_half), новый читает как servings × 2.
func TestDayGroupsStorage(t *testing.T) {
	var old DayGroups
	if err := old.Scan(`[{"weekdays":[6,7],"times":["10:00"],"servings":[3,1]}]`); err != nil {
		t.Fatal(err)
	}
	if len(old) != 1 || len(old[0].Servings) != 2 || old[0].Servings[0] != 6 || old[0].Servings[1] != 2 {
		t.Fatalf("старая строка: %+v", old)
	}
	g := DayGroups{{Weekdays: []int{6}, Times: []string{"10:00"}, Servings: []Halves{5, 1}}}
	v, err := g.Value()
	if err != nil {
		t.Fatal(err)
	}
	var stored []map[string]any
	if err := json.Unmarshal([]byte(v.(string)), &stored); err != nil {
		t.Fatal(err)
	}
	if s := stored[0]["servings"].([]any); s[0] != 3.0 || s[1] != 1.0 {
		t.Errorf("servings для старого сервера (вверх до целого): %v", s)
	}
	if s := stored[0]["servings_half"].([]any); s[0] != 5.0 || s[1] != 1.0 {
		t.Errorf("servings_half: %v", s)
	}
	var back DayGroups
	if err := back.Scan([]byte(v.(string))); err != nil || back[0].Servings[0] != 5 || back[0].Servings[1] != 1 {
		t.Fatalf("обратно: %+v, %v", back, err)
	}
	for _, empty := range []any{nil, "", "null", "[]"} {
		var e DayGroups
		if err := e.Scan(empty); err != nil || len(e) != 0 {
			t.Errorf("Scan(%v) = %+v, %v", empty, e, err)
		}
	}
	if v, _ := DayGroups(nil).Value(); v != "null" {
		t.Errorf("пустые «другие дни» в базе: %v", v)
	}
	// В API: servings — числа (2.5), вход принимает и servings_half.
	b, _ := json.Marshal(g[0])
	if string(b) != `{"weekdays":[6],"times":["10:00"],"servings":[2.5,0.5]}` {
		t.Errorf("API: %s", b)
	}
	var in DayGroup
	if err := json.Unmarshal([]byte(`{"weekdays":[1],"times":[],"servings":[2.5,3],"servings_half":[5,1]}`), &in); err != nil ||
		len(in.Servings) != 2 || in.Servings[0] != 5 || in.Servings[1] != 1 {
		t.Fatalf("вход с servings_half: %+v, %v", in, err)
	}
	if err := json.Unmarshal([]byte(`{"weekdays":[1],"times":[],"servings":[2.5,3]}`), &in); err != nil ||
		in.Servings[0] != 5 || in.Servings[1] != 6 {
		t.Fatalf("вход старого приложения: %+v, %v", in, err)
	}
}
