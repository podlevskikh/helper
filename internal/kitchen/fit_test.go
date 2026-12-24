package kitchen

import (
	"fmt"
	"slices"
	"testing"
)

func pot(l Litres) Vessel    { return Vessel{Code: Pot, LPerServing: &l} }
func pan(g int) Vessel       { return Vessel{Code: Pan, GPerServing: &g} }
func tray(g int) Vessel      { return Vessel{Code: Tray, GPerServing: &g} }
func deep(per Halves) Vessel { return Vessel{Code: DeepDish, ServingsPerForm: &per} }
func muffins(p Halves) Vessel {
	return Vessel{Code: MuffinPan, PiecesPerServing: &p}
}

// sauce — «Соус» из 03-тесты.md: 12 порций, заготовка 2, активно 70.
func sauce(v ...Vessel) *Batch {
	return &Batch{V: 1, Kind: KindBase, Default: 24, PackServings: ptr(Halves(4)), ActiveMin: ptr(70), Vessels: v}
}

func optionCodes(f *Fit) []string {
	out := []string{}
	for _, o := range f.Options {
		out = append(out, o.Code)
	}
	return out
}

// 5.1: сколько входит в кастрюлю.
func TestPotHolds(t *testing.T) {
	sizes := []Litres{2000, 3000, 4000, 5000, 5500, 6000, 7000, 8000, 10000, 12000, 15000, 20000}
	for per, want := range map[Litres][]int{
		400: {3, 5, 7, 9, 10, 11, 13, 15, 18, 22, 28, 37},
		450: {3, 5, 6, 8, 9, 10, 11, 13, 16, 20, 25, 33},
		500: {3, 4, 6, 7, 8, 9, 10, 12, 15, 18, 22, 30},
	} {
		for i, size := range sizes {
			if got := PotHolds(size, per); got != want[i] {
				t.Errorf("%d ml at %d: %d, want %d", size, per, got, want[i])
			}
		}
	}
}

// 5.2: что купить и две кастрюли.
func TestKitchenFitPotOptions(t *testing.T) {
	two := with(t, `{"pots":2}`)
	for _, c := range []struct {
		k     Kitchen
		per   Litres
		total Halves
		buy   int
		each  string
	}{
		{two, 450, 18, 6, "[5,4]"}, {two, 450, 20, 6, "[5,5]"}, {two, 450, 22, 7, "[6,5]"}, {two, 450, 24, 8, "[6,6]"},
		{two, 450, 26, 8, "[7,6]"}, {two, 450, 28, 10, "[7,7]"}, {two, 450, 32, 10, "[8,8]"}, {two, 450, 34, 12, ""},
		{two, 450, 40, 12, ""}, {two, 450, 42, 0, ""}, {two, 450, 25, 8, "[7,5.5]"}, {two, 400, 24, 7, "[6,6]"},
		{with(t, `{"max_pot_l":10}`), 450, 40, 12, ""}, {saved(t, k5), 450, 24, 8, ""},
	} {
		f := c.k.Fit(Portion{Batch: sauce(pot(c.per)), Total: c.total})
		if f == nil || f.Code != FitPotSmall {
			t.Fatalf("%d halves: %s", c.total, js(f))
		}
		buy, each := 0, ""
		if o := f.Option(ChoiceBuyPot); o != nil {
			buy = o.Size
		}
		if o := f.Option(ChoiceTwoPots); o != nil {
			each = js(o.Each)
		}
		if buy != c.buy || each != c.each {
			t.Errorf("%d halves at %d ml: buy %d, two %s; want %d, %s", c.total, c.per, buy, each, c.buy, c.each)
		}
	}
	if f := two.Fit(Portion{Batch: sauce(pot(450)), Total: 16}); f.Code != FitOK || len(f.Options) != 0 {
		t.Errorf("8 servings fit: %s", js(f))
	}
}

// 5.3: заходы по весу, штукам и формам.
func TestKitchenFitRounds(t *testing.T) {
	type row struct {
		kitchen string
		v       Vessel
		total   Halves
		rounds  int
		warn    bool
	}
	var rows []row
	// Границы по граммам: одна порция весит столько, сколько нужно.
	for _, c := range []struct {
		kitchen string
		vessel  func(int) Vessel
		one     int
	}{
		{`{"pans":{"24":1,"28":0}}`, pan, 350}, {`{}`, pan, 550}, {`{"pans":{"24":2,"32":1}}`, pan, 750},
		{`{}`, tray, 800}, {`{"trays":2}`, tray, 1600}, {`{"trays":3}`, tray, 2400},
	} {
		for _, g := range []struct {
			grams, rounds int
		}{{c.one, 1}, {c.one + 1, 2}, {2 * c.one, 2}, {2*c.one + 1, 3}} {
			rows = append(rows, row{c.kitchen, c.vessel(g.grams), 2, g.rounds, g.rounds > 2})
		}
	}
	one, two, three := `{"trays":1}`, `{"trays":2}`, `{"muffin_cups":12}`
	rows = append(rows,
		row{one, pan(150), 14, 2, false}, row{one, pan(150), 16, 3, true}, row{one, pan(150), 24, 4, true},
		row{one, tray(150), 20, 2, false}, row{one, tray(150), 22, 3, true}, row{one, tray(150), 24, 3, true},
		row{two, tray(150), 24, 2, false}, row{two, tray(150), 42, 2, false}, row{two, tray(150), 44, 3, true},
		row{three, muffins(4), 12, 1, false}, row{three, muffins(4), 14, 2, false}, row{three, muffins(4), 24, 2, false},
		row{three, muffins(4), 26, 3, true}, row{three, muffins(2), 24, 1, false}, row{three, muffins(2), 48, 2, false},
		row{three, muffins(2), 50, 3, true},
	)
	for _, r := range rows {
		f := with(t, r.kitchen).Fit(Portion{Batch: sauce(r.v), Total: r.total})
		name := fmt.Sprintf("%s %s ×%d", r.kitchen, js(r.v), r.total)
		if f == nil || f.Rounds == nil || *f.Rounds != r.rounds || (f.Code == FitRounds) != r.warn || (r.total > f.Holds) != r.warn {
			t.Errorf("%s: %s, want %d rounds, warning %v", name, js(f), r.rounds, r.warn)
		}
		if r.warn && (f.Option(ChoiceBuyPot) != nil || f.Option(ChoiceTwoPots) != nil || f.Option(ChoiceKeep) == nil) {
			t.Errorf("%s: options %v", name, optionCodes(f))
		}
	}
	for _, c := range []struct {
		forms       int
		total       Halves
		need, holds int
		warn        bool
	}{{1, 12, 1, 6, false}, {1, 14, 2, 6, true}, {2, 14, 2, 12, false}, {2, 24, 2, 12, false}, {2, 26, 3, 12, true}} {
		f := with(t, fmt.Sprintf(`{"deep_dishes":%d}`, c.forms)).Fit(Portion{Batch: sauce(deep(12)), Total: c.total})
		if f == nil || f.Forms == nil || *f.Forms != c.need || f.Holds != Halves(2*c.holds) || f.Rounds != nil ||
			f.Count != c.forms || (f.Code == FitRounds) != c.warn {
			t.Errorf("%d forms, %d halves: %s", c.forms, c.total, js(f))
		}
	}
}

// 5.4: одна строка из нескольких.
func TestKitchenFitOne(t *testing.T) {
	grinder := Needs{{MeatGrinder, FoodProcessor}}
	k8 := with(t, `{"max_pot_l":8}`)
	for _, c := range []struct {
		name   string
		k      Kitchen
		p      Portion
		code   string // "" — nil
		vessel string
		opts   []string
	}{
		{"Соус-П, 5 л", saved(t, k5), Portion{Batch: sauce(tray(150), pot(450)), Needs: grinder, Total: 24}, FitPotSmall, Pot,
			[]string{ChoiceReduce, ChoiceBuyPot, ChoiceKeep}},
		{"Соус-П, 8 л", k8, Portion{Batch: sauce(pot(450), tray(150)), Total: 24}, FitRounds, Tray, []string{ChoiceReduce, ChoiceKeep}},
		{"Соус-П, 8 л, 2 противня", with(t, `{"max_pot_l":8,"trays":2}`), Portion{Batch: sauce(tray(150), pot(450)), Total: 24}, FitOK, Pot, []string{}},
		{"самая узкая — сковорода", saved(t, k5), Portion{Batch: sauce(pot(450), pan(200)), Total: 24}, FitRounds, Pan,
			[]string{ChoiceReduce, ChoiceKeep}},
		{"поровну — кастрюля", saved(t, k5), Portion{Batch: sauce(deep(16), pot(450)), Total: 24}, FitMissing, "", []string{}},
		{"поровну — кастрюля 2", with(t, `{"deep_dishes":1}`), Portion{Batch: sauce(deep(16), pot(450)), Total: 24}, FitPotSmall, Pot,
			[]string{ChoiceReduce, ChoiceBuyPot, ChoiceKeep}},
		{"вафельница важнее кастрюли", saved(t, k5), Portion{Batch: sauce(pot(450)), Needs: Needs{{WaffleMaker}}, Total: 24}, FitMissing, "", []string{}},
		{"кастрюль 0", with(t, `{"pots":0,"max_pot_l":10}`), Portion{Batch: sauce(pot(450)), Total: 24}, FitMissing, Pot,
			[]string{ChoiceBuyPot, ChoiceKeep}},
		{"нет vessels", saved(t, k5), Portion{Batch: sauce(), Needs: grinder, Total: 24}, "", "", nil},
		{"нет партии", saved(t, k5), Portion{Needs: grinder, Total: 24}, "", "", nil},
		{"нет партии и вещи", saved(t, k5), Portion{Needs: Needs{{WaffleMaker}}, Total: 24}, FitMissing, "", []string{}},
		{"сковорода без числа", saved(t, k5), Portion{Batch: sauce(Vessel{Code: Pan}), Total: 24}, "", "", nil},
		{"сотейник есть", with(t, `{"saute_pans":1}`), Portion{Batch: sauce(Vessel{Code: SautePan}), Total: 24}, "", "", nil},
		{"сотейника нет", saved(t, k5), Portion{Batch: sauce(Vessel{Code: SautePan}), Total: 24}, FitMissing, "", []string{}},
		{"литры не назвали", with(t, `{"max_pot_l":null}`), Portion{Batch: sauce(pot(450)), Total: 24}, "", "", nil},
		{"К0, форма", Kitchen{}, Portion{Batch: sauce(deep(2)), Total: 24}, "", "", nil},
		{"К0, Соус", Kitchen{}, Portion{Batch: sauce(pot(450)), Needs: grinder, Total: 24}, FitPotSmall, Pot,
			[]string{ChoiceReduce, ChoiceBuyPot, ChoiceKeep}},
		{"кастрюля без литров — 0,45", saved(t, k5), Portion{Batch: sauce(Vessel{Code: Pot}), Total: 16}, FitOK, Pot, []string{}},
	} {
		f := c.k.Fit(c.p)
		if c.code == "" {
			if f != nil {
				t.Errorf("%s: %s, want nothing", c.name, js(f))
			}
			continue
		}
		if f == nil || f.Code != c.code || f.Vessel != c.vessel || !slices.Equal(optionCodes(f), c.opts) {
			t.Errorf("%s: %s", c.name, js(f))
		}
	}

	// Числа доски: 5 л, 12 порций → 8 порций, 4 заготовки, 55 минут, купить 8 л.
	f := saved(t, k5).Fit(Portion{Batch: sauce(pot(450)), Total: 24})
	want := `{"code":"pot_small","vessel":"pot","size":5,"count":1,"holds":8,"rounds":null,"total":12,"assumed":false,"choice":"",` +
		`"options":[{"code":"reduce","total":8,"packs":4,"pack_servings":2,"active_min":55},{"code":"buy_pot","size":8},{"code":"keep"}]}`
	if js(f) != want {
		t.Errorf("board numbers:\n%s\n%s", js(f), want)
	}
	// Сковорода 28 см, 200 г: входит 5½, пять заходов, «Приготовить 4 порции».
	f = saved(t, k5).Fit(Portion{Batch: sauce(pan(200)), Total: 24})
	if f.Holds != 11 || *f.Rounds != 5 || f.Options[0].Total != 8 {
		t.Errorf("pan: %s", js(f))
	}
	// Части на еду остаются: 4 порции на обед и одна заготовка по 3 влезают в 8, а при 7 порциях на еду — ничего.
	f = saved(t, k5).Fit(Portion{Batch: sauce(pot(450)), Total: 24, Meals: 8, PackServings: 6})
	if o := f.Option(ChoiceReduce); o == nil || o.Packs != 1 || o.Total != 14 || o.PackServings != 6 {
		t.Errorf("with meals: %s", js(f))
	}
	if f = saved(t, k5).Fit(Portion{Batch: sauce(pot(450)), Total: 24, Meals: 14}); f.Option(ChoiceReduce) != nil {
		t.Errorf("no whole pack left: %s", js(f))
	}
	if f = with(t, `{"pots":0}`).Fit(Portion{Batch: sauce(pot(450)), Total: 24}); f.Option(ChoiceBuyPot).Size != 8 {
		t.Errorf("no pots: %s", js(f))
	}
	// Лист не сохраняли, но кастрюлю на 8 л купили: считаем на неё.
	f = Kitchen{Equipment: saved(t, `{"pots":2,"max_pot_l":8}`).Equipment}.Fit(Portion{Batch: sauce(pot(450)), Total: 24})
	if f.Code != FitOK || !f.Assumed || f.Size != 8 || f.Count != 2 || f.Holds != 26 {
		t.Errorf("bought before the sheet: %s", js(f))
	}
}

func TestFitChoose(t *testing.T) {
	p := Portion{Batch: sauce(pot(450)), Total: 24}
	two := with(t, `{"pots":2}`)
	key := two.Fit(p).Key()
	if key != "12|pot|5|2" {
		t.Fatalf("key %q", key)
	}
	choose := func(k Kitchen, p Portion, choice string) string {
		f := k.Fit(p)
		f.Choose(choice, key)
		return f.Choice
	}
	if choose(two, p, ChoiceTwoPots) != ChoiceTwoPots || choose(two, p, ChoiceKeep) != ChoiceKeep {
		t.Error("the choice must hold")
	}
	if choose(with(t, `{"pots":2,"trays":4,"items":["whisk"]}`), p, ChoiceKeep) != ChoiceKeep {
		t.Error("another item changed: the choice must hold")
	}
	if choose(with(t, `{"pots":2,"max_pot_l":5.5}`), p, ChoiceKeep) != "" {
		t.Error("the pot changed: the choice must go")
	}
	more := p
	more.Total = 26
	if choose(two, more, ChoiceKeep) != "" || choose(two, p, ChoiceBuyPot) != "" || choose(two, p, "") != "" {
		t.Error("another quantity, buying and nothing are not a choice")
	}
	if long := (&Fit{Total: 95, Vessel: MuffinPan, Count: 96}).Key(); len(long) > 48 {
		t.Errorf("key %q does not fit the column", long)
	}
}

// С15: «Сохранить» без правок — посуда не изменилась.
func TestFitChanged(t *testing.T) {
	first := saved(t, k5)
	if FitChanged(Kitchen{}, first) {
		t.Error("the first save as is must not count as a change")
	}
	for raw, want := range map[string]bool{
		`{"max_pot_l":8}`: true, `{"pots":2}`: true, `{"pots":0}`: true, `{"pans":{"32":1}}`: true, `{"trays":2}`: true,
		`{"deep_dishes":1}`: true, `{"muffin_cups":12}`: true, `{"trays":0}`: true, `{"round_dishes":null}`: true,
		`{"items":["whisk"],"vacuum_sealer":true,"burners":4,"freezer_capacity":40,"oven":false}`: false,
	} {
		if FitChanged(first, with(t, raw)) != want {
			t.Errorf("%s: want %v", raw, want)
		}
	}
	if !FitChanged(Kitchen{}, with(t, `{"max_pot_l":8}`)) {
		t.Error("8 l instead of the assumed 5 is a change")
	}
}
