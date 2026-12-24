package kitchen

import (
	"slices"
	"strconv"
)

// Итог расчёта посуды (Fit.Code).
const (
	FitOK       = "ok"
	FitMissing  = "missing"   // нужной вещи точно нет
	FitPotSmall = "pot_small" // не входит в самую большую кастрюлю
	FitRounds   = "rounds"    // сковорода, противни, маффины — больше двух заходов; формы — больше одной закладки
)

// Что можно сделать (Option.Code) — они же cooks.fit_choice; хранятся только two_pots и keep.
const (
	ChoiceReduce  = "reduce"
	ChoiceTwoPots = "two_pots"
	ChoiceBuyPot  = "buy_pot"
	ChoiceKeep    = "keep"
)

// Запасная посуда, пока лист не сохранили: сковорода 28 см, кастрюля 5 л, один противень. О формах молчим.
const (
	assumedPan           = 28
	assumedPot    Litres = 5000
	defaultPotUse Litres = 450 // литров на порцию, если рецепт не говорит
	trayGrams            = 800 // на один противень за заход
)

// potSizes — какие кастрюли предлагаем купить, л.
var potSizes = []int{5, 6, 7, 8, 10, 12}

// Portion — что проверяем: партия рецепта, его метки и количество.
type Portion struct {
	Batch *Batch
	Needs Needs
	Total Halves // всего порций в готовке
	Meals Halves // из них частями на еду: их «меньше порций» не трогает
	// PackServings — порций в заготовке у этой готовки; 0 — как в рецепте.
	PackServings Halves
}

// Fit — войдёт ли партия в посуду дома: одна строка на блюдо, о самой узкой посуде.
type Fit struct {
	Code    string `json:"code"`
	Missing Needs  `json:"missing,omitempty"` // у FitMissing: чего нет
	// Самая узкая посуда: код, размер (см или литры; у остальных нет) и сколько её дома (маффины — ячеек).
	Vessel string  `json:"vessel,omitempty"`
	Size   float64 `json:"size,omitempty"`
	Count  int     `json:"count"`
	// Holds — сколько порций входит без предупреждения: в кастрюлю — целых, за два захода или в формы — с точностью до ½.
	Holds  Halves `json:"holds"`
	Rounds *int   `json:"rounds"`          // заходов: сковорода, противни, маффины
	Forms  *int   `json:"forms,omitempty"` // сколько форм нужно: глубокие, круглые, длинные
	Total  Halves `json:"total"`
	// Assumed — лист не сохраняли, считали на запасную посуду.
	Assumed bool     `json:"assumed"`
	Choice  string   `json:"choice"` // что выбрали раньше, см. Choose
	Options []Option `json:"options"`
}

// Option — что можно сделать с партией, которая не входит.
type Option struct {
	Code string `json:"code"`
	// reduce: сколько станет и минуты у плиты на это количество (нет — рецепт их не знает).
	Total        Halves `json:"total,omitempty"`
	Packs        int    `json:"packs,omitempty"`
	PackServings Halves `json:"pack_servings,omitempty"`
	ActiveMin    *int   `json:"active_min,omitempty"`
	// two_pots: по сколько порций, большая половина первой.
	Each []Halves `json:"each,omitempty"`
	// buy_pot: литры; InShopping ставит вызывающий, если такая кастрюля уже в покупках.
	Size       int  `json:"size,omitempty"`
	InShopping bool `json:"in_shopping,omitempty"`
}

// ware — посуда дома числами для расчёта; 0 — нет или не знаем (что точно нет, решает Has).
type ware struct {
	pan                 int // самая большая сковорода, см
	pots                int
	pot                 Litres // самая большая кастрюля
	saute               bool
	trays               int
	deep, round, loaves int
	cups                int
}

func (k Kitchen) ware() ware {
	w := ware{pots: val(k.Pots), pot: val(k.MaxPotL), saute: val(k.SautePans) > 0, trays: val(k.Trays),
		deep: val(k.DeepDishes), round: val(k.RoundDishes), loaves: val(k.LoafDishes), cups: val(k.MuffinCups)}
	switch {
	case val(k.Pans.S32) > 0:
		w.pan = 32
	case val(k.Pans.S28) > 0:
		w.pan = 28
	case val(k.Pans.S24) > 0:
		w.pan = 24
	}
	if !k.Filled {
		// Числа из строки (купили кастрюлю до листа) главнее запасных.
		if w.pan == 0 {
			w.pan = assumedPan
		}
		if w.pot == 0 {
			w.pot = assumedPot
		}
		w.pots, w.trays = max(w.pots, 1), max(w.trays, 1)
		w.deep, w.round, w.loaves, w.cups = 0, 0, 0, 0
		return w
	}
	switch {
	case k.Pots != nil && *k.Pots == 0:
		w.pot = 0 // литры помним для листа, но кастрюли нет
	case k.Pots == nil && w.pot > 0:
		w.pots = 1 // размер назвали, число — нет: одна точно есть
	}
	return w
}

// FitChanged — посуда изменилась так, что Fit может ответить иначе. До первого сохранения сравниваем с запасной
// посудой: «Сохранить» без правок — не изменение.
func FitChanged(before, after Kitchen) bool {
	if before.ware() != after.ware() {
		return true
	}
	// «Не знаем» и «нет» дают разный ответ при одинаковых числах.
	return before.Filled && after.Filled &&
		slices.ContainsFunc(cookware, func(code string) bool { return before.Has(code) != after.Has(code) })
}

// PotHolds — сколько целых порций входит в кастрюлю: ¾ объёма.
func PotHolds(pot, perServing Litres) int {
	if perServing <= 0 {
		perServing = defaultPotUse
	}
	return int(pot) * 3 / (4 * int(perServing))
}

// Fit — войдёт ли партия. nil — сказать нечего: о посуде рецепт не знает и вся техника на месте.
// Порядок: чего точно нет; потом самая узкая посуда (меньше всего порций входит; поровну — кастрюля).
func (k Kitchen) Fit(p Portion) *Fit {
	if p.Total <= 0 {
		return nil
	}
	var vessels []Vessel
	if p.Batch != nil {
		vessels = p.Batch.Vessels
	}
	missing := k.Missing(p.Needs)
	for _, v := range vessels {
		one := []string{v.Code}
		if k.Has(v.Code) == No && !slices.ContainsFunc(missing, func(g []string) bool { return slices.Equal(g, one) }) {
			missing = append(missing, one)
		}
	}
	w := k.ware()
	if len(missing) > 0 {
		f := &Fit{Code: FitMissing, Missing: missing, Total: p.Total, Options: []Option{}}
		// Купить предлагаем только кастрюлю — и только если дело в ней одной.
		if len(missing) == 1 && slices.Equal(missing[0], []string{Pot}) {
			f.Vessel = Pot
			f.Options = append(buyPot(vessels, w, p.Total), Option{Code: ChoiceKeep})
		}
		return f
	}

	var f *Fit
	for _, v := range vessels {
		one := w.fit(v, p.Total)
		if one == nil {
			continue
		}
		if f == nil || one.Holds < f.Holds || one.Holds == f.Holds && one.Vessel == Pot && f.Vessel != Pot {
			f = one
		}
	}
	if f == nil {
		return nil
	}
	f.Code, f.Total, f.Assumed, f.Options = FitOK, p.Total, !k.Filled, []Option{}
	if p.Total <= f.Holds {
		return f
	}
	f.Code = FitRounds
	if f.Vessel == Pot {
		f.Code = FitPotSmall
	}
	f.Options = append(f.Options, reduce(p, f.Holds)...)
	if f.Vessel == Pot {
		f.Options = append(f.Options, twoPots(w, p.Total, f.Holds)...)
		f.Options = append(f.Options, buyPot(vessels, w, p.Total)...)
	}
	f.Options = append(f.Options, Option{Code: ChoiceKeep})
	return f
}

// fit — одна посуда: сколько входит и сколько заходов. nil — нужного числа нет в рецепте или на кухне.
func (w ware) fit(v Vessel, total Halves) *Fit {
	f := &Fit{Vessel: v.Code}
	rounds := func(amount, perRound int) { // оба в одних единицах; до двух заходов — без предупреждения
		n := ceilDiv(amount, perRound)
		f.Rounds = &n
	}
	switch v.Code {
	case Pot:
		if w.pot == 0 {
			return nil
		}
		f.Size, f.Count = float64(w.pot)/1000, w.pots
		f.Holds = Halves(2 * PotHolds(w.pot, val(v.LPerServing)))
	case Pan, Tray:
		g, perRound := val(v.GPerServing), w.trays*trayGrams
		f.Count = w.trays
		if v.Code == Pan {
			perRound = map[int]int{24: 350, 28: 550, 32: 750}[w.pan]
			f.Size, f.Count = float64(w.pan), 1
		}
		if g == 0 || perRound == 0 {
			return nil
		}
		f.Holds = Halves(4 * perRound / g)
		rounds(int(total)*g, 2*perRound)
	case MuffinPan:
		per := int(val(v.PiecesPerServing)) // половинки штук на порцию
		if per == 0 || w.cups == 0 {
			return nil
		}
		f.Count = w.cups
		f.Holds = Halves(8 * w.cups / per)
		rounds(int(total)*per, 4*w.cups)
	case DeepDish, RoundDish, LoafDish:
		per, forms := val(v.ServingsPerForm), map[string]int{DeepDish: w.deep, RoundDish: w.round, LoafDish: w.loaves}[v.Code]
		if per == 0 || forms == 0 {
			return nil
		}
		f.Count = forms
		f.Holds = per * Halves(forms)
		need := ceilDiv(int(total), int(per))
		f.Forms = &need
	default: // сотейник: размер не спрашиваем, важно только, что он есть
		return nil
	}
	return f
}

func ceilDiv(a, b int) int { return (a + b - 1) / b }

// reduce — меньше порций: сколько целых заготовок войдёт сверх частей на еду. Ни одной — варианта нет.
func reduce(p Portion, holds Halves) []Option {
	pack := p.PackServings
	if pack <= 0 {
		pack = p.Batch.Pack()
	}
	packs := min(MaxPacks, int((holds-p.Meals)/pack))
	if packs < 1 {
		return nil
	}
	total := p.Meals + Halves(packs)*pack
	return []Option{{Code: ChoiceReduce, Total: total, Packs: packs, PackServings: pack, ActiveMin: p.Batch.ActiveFor(total)}}
}

// twoPots — в двух кастрюлях: большая половина, целыми порциями, входит в самую большую.
func twoPots(w ware, total, holds Halves) []Option {
	big := Halves(2 * ceilDiv(int(total), 4))
	if w.pots < 2 || big > holds || big >= total {
		return nil
	}
	return []Option{{Code: ChoiceTwoPots, Each: []Halves{big, total - big}}}
}

// buyPot — самая маленькая кастрюля из продажи, куда войдёт всё; строго больше той, что есть.
func buyPot(vessels []Vessel, w ware, total Halves) []Option {
	per := Litres(0)
	for _, v := range vessels {
		if v.Code == Pot {
			per = max(per, val(v.LPerServing))
			if v.LPerServing == nil {
				per = max(per, defaultPotUse)
			}
		}
	}
	for _, size := range potSizes {
		if l := Litres(size * 1000); l > w.pot && Halves(2*PotHolds(l, per)) >= total {
			return []Option{{Code: ChoiceBuyPot, Size: size}}
		}
	}
	return nil
}

// Key — на чём сделан выбор (cooks.fit_key): количество и узкая посуда. Изменилось — выбор больше не действует.
func (f *Fit) Key() string {
	num := func(x float64) string { return strconv.FormatFloat(x, 'f', -1, 64) }
	return num(float64(f.Total)/2) + "|" + f.Vessel + "|" + num(f.Size) + "|" + strconv.Itoa(f.Count)
}

// Choose ставит сохранённый выбор (cooks.fit_choice и fit_key), если он ещё про то же; иначе выбора нет.
// «Купить» выбором не бывает: предупреждение остаётся, пока кастрюли нет на кухне.
func (f *Fit) Choose(choice, key string) {
	f.Choice = ""
	if (choice == ChoiceTwoPots || choice == ChoiceKeep) && key == f.Key() && f.Option(choice) != nil {
		f.Choice = choice
	}
}

// Option — вариант с этим кодом; nil — сейчас его нет.
func (f *Fit) Option(code string) *Option {
	for i := range f.Options {
		if f.Options[i].Code == code {
			return &f.Options[i]
		}
	}
	return nil
}
