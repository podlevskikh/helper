package server

import (
	"fmt"
	"strings"
	"testing"

	"podlevskikh/awesomeProject/internal/kitchen"
	"podlevskikh/awesomeProject/internal/models"
)

// Количество готовки впрок, выбор посуды, пересчёт, отмена «Вышло меньше» и вакууматор
// (docs/заготовки/разработка-24-12/03-тесты.md: PB-03, PB-07, PB-14, PB-26, KIT-05, KIT-12).

// Партия «Соуса болоньезе» и кухня К5 — из фикстур.
const prepSauceBatch = `{"kind":"base","default":12,"min":8,"max":12,"pack_servings":2,"active_min":70,"vessels":[{"code":"pot","l_per_serving":0.45}]}`

func k5() map[string]any {
	return map[string]any{"pans": map[string]any{"28": 1}, "pots": 1, "max_pot_l": 5, "trays": 1, "oven": true,
		"items": []string{"meat_grinder", "scale"}}
}

func (s *twice) sauce() uint {
	s.t.Helper()
	id := s.recipe("Соус", "Лопатка — 150 г\nЛук — 50 г\nТоматы — 200 г")
	b, err := kitchen.ParseBatch([]byte(prepSauceBatch))
	if err != nil {
		s.t.Fatal(err)
	}
	three, six := 3, 6
	if err := s.db.Model(&models.Recipe{ID: id}).Select("Batch", "FreezerOK", "FreezerMonths", "FreezerMonthsVacuum").
		Updates(models.Recipe{Batch: b, FreezerOK: true, FreezerMonths: &three, FreezerMonthsVacuum: &six}).Error; err != nil {
		s.t.Fatal(err)
	}
	return id
}

// sauceDay — кухня К5 и в понедельник «Соус» 6 заготовок по 2 (eats — ещё и части на эти еды).
func sauceDay(t *testing.T, tag string, packs int, eats ...uint) (s *twice, prep, cook uint) {
	s = newTwice(t, tag)
	s.prepRoutine(1)
	s.putKitchen(k5())
	prep = s.prepID("2026-11-16")
	if r := s.addCook(s.o, prep, map[string]any{"recipe_id": s.sauce(), "packs": packs, "pack_servings": 2, "eat_task_ids": eats}); r["_code"] != 200 {
		t.Fatalf("соус: %v", r)
	}
	return s, prep, s.cookID(prep, "Соус")
}

func (s *twice) change(a acct, cook uint, body any) map[string]any {
	s.t.Helper()
	return s.api(a, "PUT", fmt.Sprintf("/prep-cooks/%d", cook), body)
}

func (s *twice) choose(a acct, cook uint, choice string) map[string]any {
	s.t.Helper()
	return s.api(a, "PUT", fmt.Sprintf("/prep-cooks/%d/fit", cook), map[string]any{"choice": choice})
}

func (s *twice) recalc(ids ...uint) string {
	s.t.Helper()
	out := []string{}
	for _, c := range objs(s.must("POST", kitchenPath+"/recalculate", map[string]any{"cook_ids": ids})["changed"]) {
		out = append(out, fmt.Sprint(c["total"]))
	}
	return strings.Join(out, " ")
}

// fitLine — «всего = заготовок×порций, минуты, итог, выбор: варианты».
func (s *twice) fitLine(prep uint) string {
	s.t.Helper()
	c := cookByName(s, prep, "Соус")
	out := fmt.Sprintf("%v = %v×%v, %v мин", c["total"], c["packs"], c["pack_servings"], c["active_min"])
	f, _ := c["fit"].(map[string]any)
	if f == nil {
		return out
	}
	out += fmt.Sprint(", ", f["code"], " ", f["holds"])
	if f["choice"] != "" {
		out += fmt.Sprint(" [", f["choice"], "]")
	}
	for _, o := range objs(f["options"]) {
		out += fmt.Sprint(" ", o["code"])
	}
	return out
}

func (s *twice) wantFit(name string, prep uint, want string) {
	s.t.Helper()
	if got := s.fitLine(prep); got != want {
		s.t.Errorf("%s:\n got %s\nwant %s", name, got, want)
	}
}

func (s *twice) wantCode(name string, r map[string]any, status int, code string) {
	s.t.Helper()
	if r["_code"] != status || (code != "" && r["code"] != code) {
		s.t.Errorf("%s: %v, ждали %d %s", name, r, status, code)
	}
}

const (
	twelve = "12 = 6×2, 70 мин, pot_small 8"
	three  = " reduce buy_pot keep" // три выхода при одной кастрюле
	eight  = "8 = 4×2, 55 мин, ok 8"
)

func TestPrepQuantity(t *testing.T) {
	s, prep, cook := sauceDay(t, "prepqty", 6)
	s.takeMenu(7)
	if l := s.shopLines(); !strings.Contains(l, "Лопатка 1,8 кг") || !strings.Contains(l, "Лук 600 г") {
		t.Fatalf("покупки на 12: %s", l)
	}
	s.wantFit("12 порций", prep, twelve+three)
	c := cookByName(s, prep, "Соус")
	if c["place"] != "freezer" || c["batch"].(map[string]any)["kind"] != "base" || asJSON(c["missing"]) != "[]" {
		t.Errorf("поля готовки: %v", c)
	}
	if _, ok := c["can_undo"]; ok {
		t.Errorf("can_undo у задуманной: %v", c)
	}

	// Границы и мусор: ничего не меняется.
	for _, tc := range []struct {
		body any
		code string
	}{
		{map[string]any{"packs": 0}, "bad_parts"}, {map[string]any{"packs": -1}, "bad_parts"}, {map[string]any{"packs": 13}, "bad_parts"},
		{map[string]any{"pack_servings": 0}, "bad_parts"}, {map[string]any{"pack_servings": 20.5}, "bad_parts"},
		{map[string]any{"packs": "4"}, "bad_parts"}, {map[string]any{"packs": 1.5}, "bad_parts"},
		{map[string]any{"place": "shelf"}, "bad_place"}, {map[string]any{"place": ""}, "bad_place"},
	} {
		s.wantCode(fmt.Sprint(tc.body), s.change(s.o, cook, tc.body), 400, tc.code)
	}
	s.wantFit("после отказов", prep, twelve+three)

	r := s.change(s.o, cook, map[string]any{"packs": 4, "pack_servings": 2, "place": "freezer"})
	if r["_code"] != 200 || len(objs(r["cooks"])) != 1 || r["minutes"] != 55.0 {
		t.Errorf("ответ — не день целиком: %v", r)
	}
	s.wantFit("8 порций", prep, eight)
	if l := s.shopLines(); !strings.Contains(l, "Лопатка 1,2 кг") || !strings.Contains(l, "Лук 400 г") || !strings.Contains(l, "Томаты 1,6 кг") {
		t.Errorf("покупки на 8: %s", l)
	}
	// Больше: список ждёт «Взять из меню»; предупреждение не мешает.
	s.wantCode("12 заготовок", s.change(s.o, cook, map[string]any{"packs": 12, "pack_servings": 1}), 200, "")
	s.wantFit("12 по 1", prep, "12 = 12×1, 70 мин, pot_small 8"+three)
	if l := s.shopLines(); !strings.Contains(l, "Лопатка 1,2 кг") {
		t.Errorf("список вырос сам: %s", l)
	}
	s.takeMenu(7)
	if l := s.shopLines(); !strings.Contains(l, "Лопатка 1,8 кг") {
		t.Errorf("взяли из меню: %s", l)
	}
	s.wantCode("по 20", s.change(s.o, cook, map[string]any{"packs": 1, "pack_servings": 20, "place": "fridge"}), 200, "")
	if got := s.cooksOf(s.o, prep); got != "Соус 20 planned: pack fridge 20" {
		t.Errorf("по 20: %s", got)
	}

	s.must("POST", fmt.Sprintf("/prep-cooks/%d/done", cook), map[string]any{})
	s.wantCode("приготовленное", s.change(s.o, cook, map[string]any{"packs": 2}), 409, "answered")
	s.wantCode("выбор у приготовленного", s.choose(s.o, cook, "keep"), 409, "answered")
	c = cookByName(s, prep, "Соус")
	if c["can_undo"] != true || c["fit"] != nil || c["missing"] != nil {
		t.Errorf("приготовленное: %v", c)
	}
}

// Части на еду правка не трогает; без заготовок готовка живёт, пока есть еда.
func TestPrepQuantityMeals(t *testing.T) {
	s := newTwice(t, "prepqtymeal")
	s.prepRoutine(1)
	prep, sauce, soup := s.prepID("2026-11-16"), s.sauce(), s.recipe("Суп", "Вода — 1 л")
	wed := s.mealAt(2, "Обед", "13:00", soup, 4)
	s.addCook(s.o, prep, map[string]any{"recipe_id": sauce, "packs": 4, "pack_servings": 2, "eat_task_ids": []uint{wed.ID}})
	cook := s.cookID(prep, "Соус")
	const meal = "Обед 2026-11-18 4"
	for _, tc := range []struct {
		packs int
		want  string
	}{{2, "Соус 8 planned: pack freezer 2; pack freezer 2; " + meal}, {0, "Соус 4 planned: " + meal},
		{1, "Соус 6 planned: pack freezer 2; " + meal}} {
		s.wantCode("части", s.change(s.o, cook, map[string]any{"packs": tc.packs}), 200, "")
		if got := s.cooksOf(s.o, prep); got != tc.want {
			t.Errorf("%d заготовок:\n got %s\nwant %s", tc.packs, got, tc.want)
		}
	}
	s.wantDishes("обед из заготовки", wed.ID, "Соус")
	s.wantCode("12 и еда — 13 частей", s.change(s.o, cook, map[string]any{"packs": 12}), 400, "bad_parts")
	s.wantCode("11 и еда", s.change(s.o, cook, map[string]any{"packs": 11, "pack_servings": 0.5}), 200, "")
	if c := cookByName(s, prep, "Соус"); c["total"] != 9.5 {
		t.Errorf("11 по ½ и еда: %v", c["total"])
	}
}

// Отмеченный или прошедший день — 409; помощнику — 403; чужому дому — 404, даже с негодным телом.
func TestPrepChangeRights(t *testing.T) {
	s, prep, cook := sauceDay(t, "preprights", 6)
	other := s.owner("preprights2")
	for path, body := range map[string]any{"": map[string]any{"packs": 1}, "/fit": map[string]any{"choice": "reduce"}} {
		p := fmt.Sprintf("/prep-cooks/%d%s", cook, path)
		s.wantCode("помощник "+path, s.api(s.h, "PUT", p, body), 403, "")
		s.wantCode("чужой дом "+path, s.api(other, "PUT", p, body), 404, "")
		s.wantCode("чужой дом, мусор "+path, s.api(other, "PUT", p, map[string]any{"packs": "x", "choice": 5}), 404, "")
	}
	s.wantCode("чужой пересчёт", s.api(other, "POST", kitchenPath+"/recalculate", map[string]any{"cook_ids": []uint{cook}}), 404, "")
	s.wantCode("пересчёт огромного номера", s.api(s.o, "POST", kitchenPath+"/recalculate", map[string]any{"cook_ids": []uint{cook, 1 << 63}}), 404, "")
	s.wantFit("после чужих", prep, twelve+three)

	s.complete(prep, true)
	s.wantCode("день отмечен", s.change(s.o, cook, map[string]any{"packs": 1}), 409, "answered")
	if c := cookByName(s, prep, "Соус"); c["fit"] != nil {
		t.Errorf("отмеченный день: %v", c["fit"])
	}
}

func TestPrepChangePastDay(t *testing.T) {
	s, prep, cook := sauceDay(t, "preppast", 6)
	withNow(t, "2026-11-17T07:00:00Z")
	s.wantCode("вчерашняя", s.change(s.o, cook, map[string]any{"packs": 1}), 409, "answered")
	s.wantCode("вчерашняя, выбор", s.choose(s.o, cook, "reduce"), 409, "answered")
	if r := s.putKitchen(map[string]any{"max_pot_l": 8}); asJSON(r["recheck"]) != "[]" {
		t.Errorf("спросили о вчерашней: %v", r["recheck"])
	}
	if got := s.recalc(cook); got != "" {
		t.Errorf("пересчитали вчерашнюю: %s", got)
	}
	s.wantFit("вчера", prep, "12 = 6×2, 70 мин")
}

func TestPrepFitChoice(t *testing.T) {
	s, prep, cook := sauceDay(t, "prepfit", 6)
	s.takeMenu(7)
	s.wantCode("не выбор", s.choose(s.o, cook, "bake"), 400, "bad_choice")
	s.wantCode("пусто", s.choose(s.o, cook, ""), 400, "bad_choice")
	s.wantCode("вторая кастрюля", s.choose(s.o, cook, "two_pots"), 409, "fit_changed")

	s.wantCode("оставить", s.choose(s.o, cook, "keep"), 200, "")
	s.wantFit("оставили", prep, "12 = 6×2, 70 мин, pot_small 8 [keep]"+three)
	// Другая посуда выбора не сбрасывает, эта — сбрасывает.
	s.putKitchen(map[string]any{"pans": map[string]any{"24": 1}, "trays": 2})
	s.wantFit("сковорода ни при чём", prep, "12 = 6×2, 70 мин, pot_small 8 [keep]"+three)
	s.putKitchen(map[string]any{"pots": 2})
	s.wantFit("две кастрюли", prep, twelve+" reduce two_pots buy_pot keep")
	s.wantCode("в двух", s.choose(s.o, cook, "two_pots"), 200, "")
	s.wantFit("в двух", prep, "12 = 6×2, 70 мин, pot_small 8 [two_pots] reduce two_pots buy_pot keep")
	// Место ничего не меняет, количество — сбрасывает; вернули 12 — выбор не воскресает.
	s.wantCode("место", s.change(s.o, cook, map[string]any{"packs": 6, "pack_servings": 2, "place": "fridge"}), 200, "")
	s.wantFit("место", prep, "12 = 6×2, 70 мин, pot_small 8 [two_pots] reduce two_pots buy_pot keep")
	for _, n := range []int{5, 6} {
		s.wantCode("количество", s.change(s.o, cook, map[string]any{"packs": n}), 200, "")
	}
	s.wantFit("снова 12", prep, twelve+" reduce two_pots buy_pot keep")

	s.wantCode("8 порций", s.choose(s.o, cook, "reduce"), 200, "")
	s.wantFit("8 порций", prep, eight)
	if l := s.shopLines(); !strings.Contains(l, "Лопатка 1,2 кг") {
		t.Errorf("покупки: %s", l)
	}
	s.wantCode("повтор", s.choose(s.o, cook, "reduce"), 200, "")
	s.wantFit("повтор", prep, eight)
	s.wantCode("оставить, когда входит", s.choose(s.o, cook, "keep"), 409, "fit_changed")
}

// PB-26: ответ потерялся, запрос повторили — одно изменение.
func TestPrepRetry(t *testing.T) {
	s, prep, cook := sauceDay(t, "prepretry", 6)
	for range 2 {
		s.wantCode("количество", s.change(s.o, cook, map[string]any{"packs": 7, "pack_servings": 1.5, "place": "fridge"}), 200, "")
		s.wantFit("количество", prep, "10.5 = 7×1.5, 65 мин, pot_small 8"+three)
	}
	for range 2 {
		s.wantCode("выбор", s.choose(s.o, cook, "keep"), 200, "")
		s.wantFit("выбор", prep, "10.5 = 7×1.5, 65 мин, pot_small 8 [keep]"+three)
	}
	s.putKitchen(map[string]any{"max_pot_l": 3})
	if got := s.recalc(cook, cook); got != "4.5" {
		t.Errorf("пересчёт: %q", got)
	}
	if got := s.recalc(cook); got != "" {
		t.Errorf("повтор пересчёта: %q", got)
	}
}

func TestKitchenRecheck(t *testing.T) {
	s, prep, cook := sauceDay(t, "recheck", 6)
	// recheck — «всего → станет».
	ask := func(eq map[string]any) string {
		t.Helper()
		out := []string{}
		for _, r := range objs(s.putKitchen(eq)["recheck"]) {
			if r["cook_id"] != float64(cook) || r["task_id"] != float64(prep) || r["date"] != "2026-11-16" || r["recipe_name"] != "Соус" {
				t.Errorf("готовка в вопросе: %v", r)
			}
			line := fmt.Sprint(r["total"], " → ")
			if to, _ := r["to"].(map[string]any); to != nil {
				line += fmt.Sprint(to["packs"], "×", to["pack_servings"], " = ", to["total"])
			} else {
				line += "то же"
			}
			out = append(out, line)
		}
		return strings.Join(out, "; ")
	}
	pot := func(litres float64) map[string]any { return map[string]any{"max_pot_l": litres} }
	want := func(name, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s: %q, ждали %q", name, got, want)
		}
	}
	want("5 → 8", ask(pot(8)), "12 → то же")
	want("пересчёт при 8", s.recalc(cook), "")
	want("те же значения", ask(pot(8)), "")
	want("вещи и морозилка", ask(map[string]any{"items": []string{"whisk"}, "vacuum_sealer": true, "burners": 2, "freezer_capacity": 9}), "")
	want("8 → 5", ask(pot(5)), "12 → 4×2 = 8")
	s.wantFit("до «Пересчитать»", prep, twelve+three)
	want("пересчёт при 5", s.recalc(cook), "8")
	s.wantFit("пересчитали", prep, eight)
	var row models.Cook
	s.db.First(&row, cook)
	if row.IntendedPacks == nil || *row.IntendedPacks != 6 {
		t.Errorf("задумано: %v", row.IntendedPacks)
	}
	want("5 → 8, задумано 12", ask(pot(8)), "8 → 6×2 = 12")
	want("снова 12", s.recalc(cook), "12")
	want("12 л — не выше задуманного", ask(pot(12)), "12 → то же")

	// Меньше порций через «Что можно сделать», потом кастрюля побольше.
	ask(pot(5))
	s.wantCode("8 порций", s.choose(s.o, cook, "reduce"), 200, "")
	ask(pot(8))
	want("после выбора", s.recalc(cook), "12")
	// Правка руками сбрасывает задуманное.
	ask(pot(5))
	s.recalc(cook)
	s.wantCode("руками 5", s.change(s.o, cook, map[string]any{"packs": 5}), 200, "")
	want("10 при 8 л", ask(pot(8)), "10 → то же")
	want("не выше 10", s.recalc(cook), "")
	s.wantCode("руками 2", s.change(s.o, cook, map[string]any{"packs": 2}), 200, "")
	want("4 порции", s.recalc(cook), "")
	want("ни одной заготовки", ask(pot(1)), "4 → то же") // литр вмещает одну порцию
	want("оставили как есть", s.recalc(cook), "")
	s.wantFit("не вошла ни одна", prep, "4 = 2×2, 40 мин, pot_small 1 buy_pot keep")

	// Чужие и незнакомые номера — 404, и своё в том же запросе не меняется.
	ask(pot(5))
	s.wantCode("снова 6", s.change(s.o, cook, map[string]any{"packs": 6}), 200, "") // своя под пересчёт подходит
	other := s.owner("recheck2")
	s.api(other, "PUT", kitchenPath, map[string]any{"equipment": pot(1)})
	for _, ids := range [][]uint{{cook, 999999}, {999999}} {
		r := s.api(s.o, "POST", kitchenPath+"/recalculate", map[string]any{"cook_ids": ids})
		s.wantCode("незнакомый номер", r, 404, "")
	}
	s.wantCode("чужая готовка", s.api(other, "POST", kitchenPath+"/recalculate", map[string]any{"cook_ids": []uint{cook}}), 404, "")
	s.wantFit("своё цело", prep, twelve+three)
	for _, body := range []any{map[string]any{}, map[string]any{"cook_ids": []uint{}}, map[string]any{"cook_ids": "7"}, map[string]any{"cook_ids": make([]uint, 101)}} {
		s.wantCode("пустой пересчёт", s.api(s.o, "POST", kitchenPath+"/recalculate", body), 400, "bad_input")
	}

	s.must("POST", fmt.Sprintf("/prep-cooks/%d/done", cook), map[string]any{})
	want("приготовленная", ask(pot(8)), "")
	want("пересчёт приготовленной", s.recalc(cook), "")
}

// Часть на еду «Пересчитать» не трогает; не входит ни одной заготовки — всё как было. Без данных о партии не спрашиваем.
func TestKitchenRecheckMeals(t *testing.T) {
	s := newTwice(t, "recheckmeal")
	s.prepRoutine(1)
	prep, sauce, soup := s.prepID("2026-11-16"), s.sauce(), s.recipe("Суп", "Вода — 1 л")
	wed := s.mealAt(2, "Обед", "13:00", soup, 4)
	s.addCook(s.o, prep, map[string]any{"recipe_id": sauce, "packs": 4, "pack_servings": 2, "eat_task_ids": []uint{wed.ID}})
	s.addCook(s.o, prep, map[string]any{"recipe_id": soup, "packs": 6, "pack_servings": 2})
	cook := s.cookID(prep, "Соус")
	if c := cookByName(s, prep, "Суп"); c["fit"] != nil || c["batch"] != nil || c["needs"] != nil || c["pack_servings"] != 2.0 {
		t.Errorf("рецепт без данных: %v", c)
	}
	if n := len(objs(s.putKitchen(map[string]any{"pots": 1, "max_pot_l": 2})["recheck"])); n != 1 {
		t.Errorf("спросили о %d готовках", n)
	}
	if got := s.recalc(cook); got != "" { // 2 л — 3 порции, а на обед уже 4
		t.Errorf("при 2 л: %s", got)
	}
	s.wantFit("при 2 л", prep, "12 = 4×2, 70 мин, pot_small 3 buy_pot keep")
	s.putKitchen(map[string]any{"max_pot_l": 5})
	if got := s.recalc(cook); got != "8" {
		t.Errorf("при 5 л: %s", got)
	}
	if got := cookLine(cookByName(s, prep, "Соус")); got != "Соус 8 planned: pack freezer 2; pack freezer 2; Обед 2026-11-18 4" {
		t.Errorf("еда прежняя: %s", got)
	}
}

// KIT-05: срок в вакууме — только новым заготовкам.
func TestKitchenVacuum(t *testing.T) {
	s, prep, cook := sauceDay(t, "prepvac", 1)
	done := func(id uint) string {
		s.must("POST", fmt.Sprintf("/prep-cooks/%d/done", id), map[string]any{})
		return cookLine(cookByName(s, prep, "Соус"))
	}
	best := func() any { return objs(cookByName(s, prep, "Соус")["parts"])[0]["best_before"] }
	done(cook)
	if best() != "2027-02-16" {
		t.Errorf("без вакууматора: %v", best())
	}
	s.putKitchen(map[string]any{"vacuum_sealer": true})
	if best() != "2027-02-16" {
		t.Errorf("прежняя заготовка сменила срок: %v", best())
	}
	s.must("DELETE", fmt.Sprintf("/prep-cooks/%d/done", cook), nil)
	if best() != "2027-05-16" {
		t.Errorf("задуманная при вакууматоре: %v", best())
	}
	done(cook)
	if best() != "2027-05-16" {
		t.Errorf("новая заготовка: %v", best())
	}
	var rec models.Cook
	s.db.First(&rec, cook)
	id := s.addPack(rec.RecipeID, "freezer", nil)
	if p := s.packByID(id); p["best_before"] != "2027-05-16" {
		t.Errorf("«+ Заготовка» руками: %v", p["best_before"])
	}
	id = s.addPack(rec.RecipeID, "freezer", map[string]any{"best_before": "2027-05-10"})
	if p := s.packByID(id); p["best_before"] != "2027-05-10" {
		t.Errorf("свой срок в пределах вакуума: %v", p["best_before"])
	}
	// Без вакууматора такой срок — перебор.
	s.putKitchen(map[string]any{"vacuum_sealer": false})
	if r := s.pack(s.o, map[string]any{"recipe_id": rec.RecipeID, "servings_half": 2, "place": "freezer", "best_before": "2027-05-10"}); r["_code"] != 400 {
		t.Errorf("срок дольше правил: %v", r)
	}
}

func TestPrepUndoLess(t *testing.T) {
	s, prep, cook := sauceDay(t, "undoless", 6)
	path := fmt.Sprintf("/prep-cooks/%d/done", cook)
	less := func(yield float64) map[string]any {
		t.Helper()
		if r := s.api(s.h, "POST", path, map[string]any{"yield": yield}); r["_code"] != 200 {
			t.Fatalf("вышло %v: %v", yield, r)
		}
		return cookByName(s, prep, "Соус")
	}
	undo := func(name string) {
		t.Helper()
		s.wantCode(name, s.api(s.h, "DELETE", path, nil), 200, "")
		s.wantFit(name, prep, twelve+three)
		if n := len(s.stock()); n != 0 {
			t.Errorf("%s: в запасе %d", name, n)
		}
		var b models.Batch
		s.db.Where("cook_id = ?", cook).First(&b)
		if b.BestBefore != nil || b.State != models.BatchPlanned {
			t.Errorf("%s: заготовка %+v", name, b)
		}
		var c models.Cook
		s.db.First(&c, cook)
		if c.Yield != nil || c.YieldUndo != "" || c.CookedAt != nil {
			t.Errorf("%s: готовка %+v", name, c)
		}
	}
	c := less(10)
	if c["can_undo"] != true || c["packs"] != 5.0 || c["yield"] != 10.0 || len(s.stock()) != 5 {
		t.Errorf("вышло 10: %v", c)
	}
	undo("после 10")
	if got := cookLine(less(11)); !strings.HasSuffix(got, "pack freezer 1 in_stock") || strings.Count(got, "freezer 2 in_stock") != 5 {
		t.Errorf("вышло 11: %s", got)
	}
	undo("после 11")
	// Уменьшили до 5 и вышло 8: убранной раньше заготовки в итоге нет.
	s.change(s.o, cook, map[string]any{"packs": 5})
	if got := cookLine(less(8)); strings.Count(got, "pack") != 5 || strings.Count(got, "cancelled") != 1 {
		t.Errorf("вышло 8 из 10: %s", got)
	}
	s.wantCode("снять 8", s.api(s.h, "DELETE", path, nil), 200, "")
	s.change(s.o, cook, map[string]any{"packs": 6})

	less(10)
	pack := uint(s.stock()[0]["id"].(float64))
	s.db.Model(&models.Batch{}).Where("id = ?", pack).Update("state", models.BatchEaten)
	if c := cookByName(s, prep, "Соус"); c["can_undo"] != false {
		t.Errorf("одну съели: %v", c)
	}
	s.wantCode("одну съели", s.api(s.h, "DELETE", path, nil), 400, "pack_used")
}

// Г2: 4 заготовки и обед на 4. Сначала убывают заготовки; обед потерял часть — снять нельзя.
func TestPrepUndoLessMeal(t *testing.T) {
	s := newTwice(t, "undolessmeal")
	s.prepRoutine(1)
	prep, sauce, soup := s.prepID("2026-11-16"), s.sauce(), s.recipe("Суп", "Вода — 1 л")
	wed := s.mealAt(2, "Обед", "13:00", soup, 4)
	s.addCook(s.o, prep, map[string]any{"recipe_id": sauce, "packs": 4, "pack_servings": 2, "eat_task_ids": []uint{wed.ID}})
	path := fmt.Sprintf("/prep-cooks/%d/done", s.cookID(prep, "Соус"))
	s.must("POST", path, map[string]any{"yield": 6})
	if c := cookByName(s, prep, "Соус"); c["can_undo"] != true || c["packs"] != 1.0 {
		t.Errorf("вышло 6: %s, %v", cookLine(c), c["can_undo"])
	}
	s.wantCode("снять 6", s.api(s.h, "DELETE", path, nil), 200, "")
	if got := s.cooksOf(s.o, prep); got != "Соус 12 planned: "+strings.Repeat("pack freezer 2; ", 4)+"Обед 2026-11-18 4" {
		t.Errorf("сняли: %s", got)
	}
	s.must("POST", path, map[string]any{"yield": 2})
	if c := cookByName(s, prep, "Соус"); c["can_undo"] != false {
		t.Errorf("обед потерял часть: %v", c)
	}
	s.wantCode("обед потерял часть", s.api(s.h, "DELETE", path, nil), 400, "partial")
	s.wantDishes("обед снова свой", wed.ID, "Суп")
}

// Дом пачки, время готовки прошло, отметки не было: лишние заготовки отменяются, а не остаются «порцией без еды».
func TestPrepChangeLateLink(t *testing.T) {
	s, prep, cook := sauceDay(t, "preplate", 6)
	s.prepLink()
	withNow(t, "2026-11-16T18:00:00Z")
	s.wantCode("вечером 4", s.change(s.o, cook, map[string]any{"packs": 4}), 200, "")
	s.wantFit("вечером 4", prep, eight)
	s.must("POST", fmt.Sprintf("/prep-cooks/%d/done", cook), map[string]any{"yield": 6})
	if n := len(s.stock()); n != 3 {
		t.Errorf("в запасе %d, ждали 3", n)
	}
	s.wantCode("снять", s.api(s.h, "DELETE", fmt.Sprintf("/prep-cooks/%d/done", cook), nil), 200, "")
	s.wantFit("сняли", prep, eight)
}
