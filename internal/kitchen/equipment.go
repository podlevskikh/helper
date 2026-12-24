package kitchen

import (
	"database/sql/driver"
	"encoding/json"
	"slices"
)

// Equipment — ответы листа «Посуда и техника» (kitchen_equipment.data). nil в любом поле — «не отметили», это не 0 и
// не «нет». У Items nil и пустой список — одно и то же «не знаем» (см. Kitchen.Has), но хранятся как пришли.
type Equipment struct {
	Burners         *int     `json:"burners"` // большие конфорки: храним, в расчёт не берём
	Pans            Pans     `json:"pans"`
	SautePans       *int     `json:"saute_pans"`
	Pots            *int     `json:"pots"`
	MaxPotL         *Litres  `json:"max_pot_l"` // самая большая кастрюля; при Pots = 0 — прежнее число, в расчёт не идёт
	Oven            *bool    `json:"oven"`
	Trays           *int     `json:"trays"`
	DeepDishes      *int     `json:"deep_dishes"`
	RoundDishes     *int     `json:"round_dishes"`
	LoafDishes      *int     `json:"loaf_dishes"`
	MuffinCups      *int     `json:"muffin_cups"`      // ячеек во всех формах
	FreezerCapacity *int     `json:"freezer_capacity"` // заготовок, не больше
	VacuumSealer    *bool    `json:"vacuum_sealer"`
	Items           []string `json:"items"` // отмеченные чипы «Техники» и «Дополнительно»
}

// Pans — сковороды по размеру, см.
type Pans struct {
	S24 *int `json:"24"`
	S28 *int `json:"28"`
	S32 *int `json:"32"`
}

func (e *Equipment) Scan(v any) error {
	*e = Equipment{}
	_, err := scanJSON("kitchen_equipment", v, e)
	return err
}

func (e Equipment) Value() (driver.Value, error) { return jsonValue(e) }

// Apply — частичная правка из JSON: поля нет — не трогаем, null — снять ответ, значение — записать (pans — так же по
// каждому размеру). Проверяет пределы и коды; ошибка — *FieldError с bad_equipment, исходное e не меняется.
func (e Equipment) Apply(raw []byte) (Equipment, error) {
	// Копия без общих указателей: разбор пишет по указателю, а e остаётся прежней.
	var n Equipment
	b, err := json.Marshal(e)
	if err != nil {
		return e, err
	}
	if err := json.Unmarshal(b, &n); err != nil {
		return e, err
	}
	var pans json.RawMessage
	if _, err := decodeObject(BadEquipment, "", raw, map[string]any{
		"burners": &n.Burners, "pans": &pans, "saute_pans": &n.SautePans, "pots": &n.Pots, "max_pot_l": &n.MaxPotL,
		"oven": &n.Oven, "trays": &n.Trays, "deep_dishes": &n.DeepDishes, "round_dishes": &n.RoundDishes,
		"loaf_dishes": &n.LoafDishes, "muffin_cups": &n.MuffinCups, "freezer_capacity": &n.FreezerCapacity,
		"vacuum_sealer": &n.VacuumSealer, "items": &n.Items,
	}); err != nil {
		return e, err
	}
	switch {
	case pans == nil:
	case isNull(pans):
		n.Pans = Pans{}
	default:
		if _, err := decodeObject(BadEquipment, "pans", pans,
			map[string]any{"24": &n.Pans.S24, "28": &n.Pans.S28, "32": &n.Pans.S32}); err != nil {
			return e, err
		}
	}
	if err := n.validate(); err != nil {
		return e, err
	}
	n.Items = dedupe(n.Items)
	return n, nil
}

// maxPots — кастрюль в листе, не больше.
const maxPots = 9

func (e Equipment) validate() error {
	for _, f := range []struct {
		name string
		v    *int
		max  int
	}{
		{"burners", e.Burners, 8}, {"pans.24", e.Pans.S24, 9}, {"pans.28", e.Pans.S28, 9}, {"pans.32", e.Pans.S32, 9},
		{"saute_pans", e.SautePans, 9}, {"pots", e.Pots, maxPots}, {"trays", e.Trays, 9}, {"deep_dishes", e.DeepDishes, 9},
		{"round_dishes", e.RoundDishes, 9}, {"loaf_dishes", e.LoafDishes, 9}, {"muffin_cups", e.MuffinCups, 96},
		{"freezer_capacity", e.FreezerCapacity, 200},
	} {
		if f.v != nil && (*f.v < 0 || *f.v > f.max) {
			return bad(BadEquipment, f.name, "must be 0–%d", f.max)
		}
	}
	if l := e.MaxPotL; l != nil && (*l < 1000 || *l > 50000 || *l%500 != 0) {
		return bad(BadEquipment, "max_pot_l", "must be 1–50 in steps of 0.5")
	}
	for _, code := range e.Items {
		if itemGroup(code) == nil {
			return bad(BadEquipment, "items", "unknown item %q", code)
		}
	}
	return nil
}

// WithPot — кухня, куда купили ещё одну кастрюлю на litres. Лист не сохраняли и о кастрюлях ничего не записано — одна
// уже была (её и считает Fit); «кастрюль 0» — прежние литры не в счёт. Исходная k не меняется.
func (k Kitchen) WithPot(litres Litres) Equipment {
	e := k.Equipment
	pots, largest := val(e.Pots), val(e.MaxPotL)
	switch {
	case e.Pots == nil && (!k.Filled || largest > 0):
		pots = 1
	case pots == 0:
		largest = 0
	}
	pots, largest = min(pots+1, maxPots), max(largest, litres)
	e.Pots, e.MaxPotL = &pots, &largest
	return e
}

// Tri — есть ли вещь: да, нет или не знаем.
type Tri int8

const (
	Unknown Tri = iota
	Yes
	No
)

// Kitchen — кухня дома для расчётов. Нулевое значение — «ничего не знаем»: ничего не прячет.
type Kitchen struct {
	// Filled — лист хоть раз сохранили. До этого Has всегда Unknown, а Fit считает на запасную посуду.
	Filled bool
	Equipment
}

// Has — есть ли вещь с этим кодом. Чип не отмечен — «нет», только если в его группе отмечен хоть один другой.
func (k Kitchen) Has(code string) Tri {
	if !k.Filled {
		return Unknown
	}
	switch code {
	case Pan:
		return anyOf(count(k.Pans.S24), count(k.Pans.S28), count(k.Pans.S32))
	case SautePan:
		return count(k.SautePans)
	case Pot:
		return count(k.Pots)
	case Oven:
		return flag(k.Oven)
	case Tray:
		return count(k.Trays)
	case DeepDish:
		return count(k.DeepDishes)
	case RoundDish:
		return count(k.RoundDishes)
	case LoafDish:
		return count(k.LoafDishes)
	case MuffinPan:
		return count(k.MuffinCups)
	case VacuumSealer:
		return flag(k.Equipment.VacuumSealer)
	}
	if slices.Contains(k.Items, code) {
		return Yes
	}
	group := itemGroup(code)
	if slices.ContainsFunc(k.Items, func(c string) bool { return slices.Contains(group, c) }) {
		return No
	}
	return Unknown
}

// HasVacuum — вакууматор точно есть. От Filled не зависит: его отмечали и до листа, в правилах кухни.
func (k Kitchen) HasVacuum() bool { return flag(k.Equipment.VacuumSealer) == Yes }

// Missing — группы меток, где каждой вещи точно нет, в порядке рецепта. Никогда не nil: в JSON — [].
func (k Kitchen) Missing(needs Needs) Needs {
	out := Needs{}
	for _, group := range needs {
		if len(group) > 0 && !slices.ContainsFunc(group, func(code string) bool { return k.Has(code) != No }) {
			out = append(out, group)
		}
	}
	return out
}

// Cookable — рецепт с такими метками можно ставить самим: ни одной группы не «точно нет». Непроверенный (nil) — можно.
func (k Kitchen) Cookable(needs Needs) bool { return len(k.Missing(needs)) == 0 }

func count(n *int) Tri {
	switch {
	case n == nil:
		return Unknown
	case *n > 0:
		return Yes
	}
	return No
}

func flag(b *bool) Tri {
	switch {
	case b == nil:
		return Unknown
	case *b:
		return Yes
	}
	return No
}

// anyOf — есть хоть одно; «нет» — только когда нет всех.
func anyOf(list ...Tri) Tri {
	switch {
	case slices.Contains(list, Yes):
		return Yes
	case slices.Contains(list, Unknown):
		return Unknown
	}
	return No
}

func val[T any](p *T) (v T) {
	if p != nil {
		v = *p
	}
	return v
}

// dedupe — без повторов, порядок прежний; nil остаётся nil.
func dedupe(list []string) []string {
	if list == nil {
		return nil
	}
	out := make([]string, 0, len(list))
	for _, s := range list {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
