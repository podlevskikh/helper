package kitchen

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// Виды партии (Batch.Kind).
const (
	KindBase  = "base"  // основа: из неё собирают другие блюда
	KindReady = "ready" // готовое блюдо
	KindSemi  = "semi"  // полуфабрикат
)

// MaxPacks — больше частей у одной готовки впрок не бывает (batches.MaxPrepParts).
const MaxPacks = 12

const (
	defaultPack    Halves = 4 // порций в заготовке, если рецепт не говорит: 2
	maxBatchBytes         = 8 << 10
	maxVessels            = 6
	maxSources            = 20
	maxStoredGrams        = 50000
)

// Batch — данные рецепта о партии (recipes.batch). Все числа — на партию Default. nil или пусто — «не знаем», не ноль.
type Batch struct {
	V            int      `json:"v"`
	Kind         string   `json:"kind"`
	Default      Halves   `json:"default"` // порций в партии
	Min          *Halves  `json:"min,omitempty"`
	Max          *Halves  `json:"max,omitempty"`
	PackServings *Halves  `json:"pack_servings,omitempty"` // нет — 2, см. Pack
	Vessels      []Vessel `json:"vessels,omitzero"`        // nil — не знаем, пустой список — посуда не важна
	PrepMin      *int     `json:"prep_min,omitempty"`
	CookMin      *int     `json:"cook_min,omitempty"`
	TotalMin     *int     `json:"total_min,omitempty"`
	ActiveMin    *int     `json:"active_min,omitempty"`
	CoolingMin   *int     `json:"cooling_min,omitempty"`
	WeightG      *Range   `json:"weight_g,omitempty"`
	PackG        *Range   `json:"pack_g,omitempty"`
	PiecesInPack *int     `json:"pieces_per_pack,omitempty"`
	Packing      *Packing `json:"packing,omitempty"`
	LabelNote    string   `json:"label_note,omitempty"` // пометка на этикетке: «без соли»
	Reheat       string   `json:"reheat,omitempty"`
	// Откуда числа: поле → источник или «не знаем».
	Sources map[string]string `json:"sources,omitempty"`
}

// Vessel — посуда партии. Мера у каждой вещи своя: кастрюля и сотейник — литры на порцию, сковорода и противень —
// граммы, формы — порций на форму, маффины — штук на порцию.
type Vessel struct {
	Code             string  `json:"code"`
	Count            *int    `json:"count,omitempty"` // сколько просит рецепт: только показать
	LPerServing      *Litres `json:"l_per_serving,omitempty"`
	GPerServing      *int    `json:"g_per_serving,omitempty"`
	ServingsPerForm  *Halves `json:"servings_per_form,omitempty"`
	PiecesPerServing *Halves `json:"pieces_per_serving,omitempty"`
	Swap             string  `json:"swap,omitempty"` // чем заменить: хранить и отдавать
}

// Packing — «Как упаковать»; пустого пункта на экране нет.
type Packing struct {
	Weigh  string `json:"weigh,omitempty"`
	Cool   string `json:"cool,omitempty"`
	Pack   string `json:"pack,omitempty"`
	Store  string `json:"store,omitempty"`
	Vacuum string `json:"vacuum,omitempty"`
}

func (b *Batch) Scan(v any) error {
	*b = Batch{}
	_, err := scanJSON("batch", v, b)
	return err
}

func (b Batch) Value() (driver.Value, error) { return jsonValue(b) }

// Pack — порций в одной заготовке: как в рецепте, иначе 2.
func (b *Batch) Pack() Halves {
	if b == nil || b.PackServings == nil {
		return defaultPack
	}
	return *b.PackServings
}

// DefaultPacks — сколько заготовок в партии по умолчанию: целиком входящие, от 1 до MaxPacks.
func (b *Batch) DefaultPacks() int { return min(MaxPacks, max(1, int(b.Default/b.Pack()))) }

// ActiveFor — минуты у плиты на total порций (BatchMin); nil — рецепт их не знает.
func (b *Batch) ActiveFor(total Halves) *int {
	if b == nil || b.ActiveMin == nil {
		return nil
	}
	m := BatchMin(*b.ActiveMin, total, b.Default)
	return &m
}

// BatchMin — минуты партии на другое количество: минуты × (0,36 + 0,64 × порций / партия), до ближайших 5 (посередине —
// вверх), но не меньше 5. Ровно партия — как записано, 0 остаётся 0. Остывание так не считаем: там не работа рук.
func BatchMin(minutes int, total, batch Halves) int {
	if minutes <= 0 || total <= 0 || batch <= 0 || total == batch {
		return max(minutes, 0)
	}
	// То же в целых: минуты × (9 × партия + 16 × порций) / (25 × партия), затем деление на 5 с округлением.
	n, d := minutes*(9*int(batch)+16*int(total)), 25*int(batch)
	return max(5, (2*n+5*d)/(10*d)*5)
}

// measure — мера посуды: поле, дана ли, в пределах ли, сами пределы (для ошибки) и у каких вещей она есть.
type measure struct {
	field     string
	given, ok bool
	limits    string
	codes     []string
}

func (v *Vessel) measures() []measure {
	l, g, f, p := val(v.LPerServing), val(v.GPerServing), val(v.ServingsPerForm), val(v.PiecesPerServing)
	return []measure{
		{"l_per_serving", v.LPerServing != nil, l >= 50 && l <= 3000, "0.05–3", []string{Pot, SautePan}},
		{"g_per_serving", v.GPerServing != nil, g >= 10 && g <= 1500, "10–1500", []string{Pan, Tray}},
		{"servings_per_form", v.ServingsPerForm != nil, f >= 1 && f <= 96, "0.5–48", []string{DeepDish, RoundDish, LoafDish}},
		{"pieces_per_serving", v.PiecesPerServing != nil, p >= 1 && p <= 24, "0.5–12", []string{MuffinPan}},
	}
}

// ParseBatch — партия из запроса с проверкой; null — nil. Ошибка — *FieldError с bad_batch и именем поля.
func ParseBatch(raw []byte) (*Batch, error) {
	if isNull(raw) {
		return nil, nil
	}
	b := Batch{V: 1}
	var vessels []json.RawMessage
	var packing json.RawMessage
	if _, err := decodeObject(BadBatch, "", raw, map[string]any{
		"v": &b.V, "kind": &b.Kind, "default": &b.Default, "min": &b.Min, "max": &b.Max, "pack_servings": &b.PackServings,
		"vessels": &vessels, "prep_min": &b.PrepMin, "cook_min": &b.CookMin, "total_min": &b.TotalMin,
		"active_min": &b.ActiveMin, "cooling_min": &b.CoolingMin, "weight_g": &b.WeightG, "pack_g": &b.PackG,
		"pieces_per_pack": &b.PiecesInPack, "packing": &packing, "label_note": &b.LabelNote, "reheat": &b.Reheat,
		"sources": &b.Sources,
	}); err != nil {
		return nil, err
	}
	if vessels != nil {
		b.Vessels = make([]Vessel, len(vessels))
	}
	for i, one := range vessels {
		v := &b.Vessels[i]
		if _, err := decodeObject(BadBatch, vesselAt(i), one, map[string]any{
			"code": &v.Code, "count": &v.Count, "l_per_serving": &v.LPerServing, "g_per_serving": &v.GPerServing,
			"servings_per_form": &v.ServingsPerForm, "pieces_per_serving": &v.PiecesPerServing, "swap": &v.Swap,
		}); err != nil {
			return nil, err
		}
	}
	if packing != nil && !isNull(packing) {
		b.Packing = &Packing{}
		if _, err := decodeObject(BadBatch, "packing", packing, map[string]any{
			"weigh": &b.Packing.Weigh, "cool": &b.Packing.Cool, "pack": &b.Packing.Pack, "store": &b.Packing.Store,
			"vacuum": &b.Packing.Vacuum,
		}); err != nil {
			return nil, err
		}
	}
	if err := b.validate(); err != nil {
		return nil, err
	}
	return &b, nil
}

func vesselAt(i int) string { return fmt.Sprintf("vessels[%d]", i) }

func (b *Batch) validate() error {
	fail := func(field, format string, args ...any) error { return bad(BadBatch, field, format, args...) }
	if b.V != 1 {
		return fail("v", "must be 1")
	}
	if !slices.Contains([]string{KindBase, KindReady, KindSemi}, b.Kind) {
		return fail("kind", "must be base, ready or semi")
	}
	for _, f := range []struct {
		name string
		v    *Halves
		max  Halves
	}{{"default", &b.Default, 96}, {"min", b.Min, 96}, {"max", b.Max, 96}, {"pack_servings", b.PackServings, 24}} {
		if f.v != nil && (*f.v < 1 || *f.v > f.max) {
			return fail(f.name, "must be 0.5–%d", f.max/2)
		}
	}
	if b.Min != nil && *b.Min > b.Default {
		return fail("min", "must not exceed default")
	}
	if b.Max != nil && *b.Max < b.Default {
		return fail("max", "must not be less than default")
	}
	if b.Default > MaxPacks*b.Pack() {
		return fail("pack_servings", "the batch must fit into %d packs", MaxPacks)
	}
	if err := b.validateVessels(); err != nil {
		return err
	}
	for _, f := range []struct {
		name string
		v    *int
		lo   int
		hi   int
	}{{"prep_min", b.PrepMin, 0, 1440}, {"cook_min", b.CookMin, 0, 1440}, {"total_min", b.TotalMin, 0, 1440},
		{"active_min", b.ActiveMin, 0, 1440}, {"cooling_min", b.CoolingMin, 0, 1440}, {"pieces_per_pack", b.PiecesInPack, 1, 200}} {
		if f.v != nil && (*f.v < f.lo || *f.v > f.hi) {
			return fail(f.name, "must be %d–%d", f.lo, f.hi)
		}
	}
	for _, f := range []struct {
		name string
		r    *Range
	}{{"weight_g", b.WeightG}, {"pack_g", b.PackG}} {
		if f.r != nil && (f.r[0] < 1 || f.r[1] > maxStoredGrams || f.r[0] > f.r[1]) {
			return fail(f.name, "must be [from, to], 1–%d", maxStoredGrams)
		}
	}
	p := val(b.Packing)
	for _, f := range []struct {
		name, s string
		max     int
	}{{"packing.weigh", p.Weigh, 300}, {"packing.cool", p.Cool, 300}, {"packing.pack", p.Pack, 300},
		{"packing.store", p.Store, 300}, {"packing.vacuum", p.Vacuum, 300}, {"label_note", b.LabelNote, 60}, {"reheat", b.Reheat, 500}} {
		if utf8.RuneCountInString(f.s) > f.max {
			return fail(f.name, "at most %d characters", f.max)
		}
	}
	if len(b.Sources) > maxSources {
		return fail("sources", "at most %d keys", maxSources)
	}
	for _, s := range b.Sources {
		if utf8.RuneCountInString(s) > 200 {
			return fail("sources", "at most 200 characters each")
		}
	}
	if raw, err := json.Marshal(b); err != nil || len(raw) > maxBatchBytes {
		return fail("", "at most %d bytes", maxBatchBytes)
	}
	return nil
}

func (b *Batch) validateVessels() error {
	if len(b.Vessels) > maxVessels {
		return bad(BadBatch, "vessels", "at most %d", maxVessels)
	}
	for i := range b.Vessels {
		v := &b.Vessels[i]
		at := vesselAt(i)
		if !slices.Contains(cookware, v.Code) {
			return bad(BadBatch, at+".code", "must be one of %s", strings.Join(cookware, ", "))
		}
		if v.Count != nil && (*v.Count < 1 || *v.Count > 9) {
			return bad(BadBatch, at+".count", "must be 1–9")
		}
		if utf8.RuneCountInString(v.Swap) > 200 {
			return bad(BadBatch, at+".swap", "at most 200 characters")
		}
		for _, m := range v.measures() {
			switch {
			case !m.given:
			case !slices.Contains(m.codes, v.Code):
				return bad(BadBatch, at+"."+m.field, "not used for %s", v.Code)
			case !m.ok:
				return bad(BadBatch, at+"."+m.field, "must be %s", m.limits)
			}
		}
	}
	return nil
}
