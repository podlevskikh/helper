// Package kitchen — посуда и техника дома, что нужно рецепту и данные о партии: типы, проверки и расчёт «войдёт ли».
//
// Пакет не знает ни базы, ни models (models зовёт его сам): чтение из базы — models.LoadKitchen. Здесь единственное
// место формул: Fit (посуда), BatchMin (минуты партии), PickPacks (какие заготовки основы взять). Всё в целых числах:
// порции — половинки (Halves), литры — миллилитры (Litres), вес — граммы.
//
// Главное правило: «не знаем» — не «нет». Пока «Посуду и технику» не сохранили, ничего не прячем и ничего не требуем.
// Контракт — docs/заготовки/разработка-24-12/02-контракт.md (§1–§4, §14, §15).
package kitchen

import "slices"

// Коды вещей: одни на «Кухню», метки рецепта (Needs) и посуду партии (Vessel).
const (
	Pan      = "pan"
	SautePan = "saute_pan"
	Pot      = "pot"

	Oven      = "oven"
	Tray      = "tray"
	DeepDish  = "deep_dish"
	RoundDish = "round_dish"
	LoafDish  = "loaf_dish"
	MuffinPan = "muffin_pan"

	VacuumSealer = "vacuum_sealer"

	SlowCooker      = "slow_cooker"
	MeatGrinder     = "meat_grinder"
	HandBlender     = "hand_blender" // погружной; Blender — обычный, с чашей: друг друга не заменяют
	Blender         = "blender"
	FoodProcessor   = "food_processor"
	Mixer           = "mixer"
	AirFryer        = "air_fryer"
	WaffleMaker     = "waffle_maker"
	Microwave       = "microwave"
	Dishwasher      = "dishwasher"
	Scale           = "scale"
	FoodThermometer = "food_thermometer"

	Whisk        = "whisk"
	Steamer      = "steamer"
	Colander     = "colander"
	Grater       = "grater"
	FreezerTrays = "freezer_trays"
)

// Группы листа «Посуда и техника», в порядке листа.
var (
	cookware = []string{Pan, SautePan, Pot, Tray, DeepDish, RoundDish, LoafDish, MuffinPan}
	tech     = []string{SlowCooker, MeatGrinder, HandBlender, Blender, FoodProcessor, Mixer, AirFryer, WaffleMaker,
		Microwave, Dishwasher, Scale, FoodThermometer}
	extra = []string{Whisk, Steamer, Colander, Grater, FreezerTrays}

	codes = slices.Concat([]string{Pan, SautePan, Pot, Oven, Tray, DeepDish, RoundDish, LoafDish, MuffinPan, VacuumSealer},
		tech, extra)
)

// Codes — все коды вещей в порядке листа (копия).
func Codes() []string { return slices.Clone(codes) }

// Known — такой код есть.
func Known(code string) bool { return slices.Contains(codes, code) }

// itemGroup — группа чипов вещи («Техника» или «Дополнительно»); nil — вещь не чип, у неё своё поле.
func itemGroup(code string) []string {
	for _, g := range [][]string{tech, extra} {
		if slices.Contains(g, code) {
			return g
		}
	}
	return nil
}
