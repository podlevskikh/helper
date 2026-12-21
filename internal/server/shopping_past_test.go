package server

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
)

// Покупки: прошедшие дни, добор изменений меню, ручное покрывает меню (решение 21.12.2026,
// docs/покупки-доработки/решение-21-12.md, T1).

// daysLater — часы сервера на days дней вперёд (до конца теста).
func daysLater(t *testing.T, days int) {
	t.Helper()
	was := clock.Now
	clock.Now = func() time.Time { return was().AddDate(0, 0, days) }
	t.Cleanup(func() { clock.Now = was })
}

// past — блок «Блюда уже прошли»: «название количество (блюдо дата)».
func (s *shop) past(a acct) string {
	s.t.Helper()
	out := []string{}
	for _, it := range objs(s.ok(a, "GET", "", nil, 200)["past"]) {
		var dishes []string
		for _, d := range objs(it["dishes"]) {
			dishes = append(dishes, fmt.Sprint(d["recipe"], " ", d["date"]))
		}
		out = append(out, strings.TrimSpace(fmt.Sprint(it["item"], " ", it["quantity"]))+" ("+strings.Join(dishes, ", ")+")")
	}
	return strings.Join(out, "; ")
}

func (s *shop) pastItem(name string) map[string]any {
	s.t.Helper()
	for _, it := range objs(s.ok(s.o, "GET", "", nil, 200)["past"]) {
		if it["item"] == name {
			return it
		}
	}
	return nil
}

// SHOP-55: доли прошедших дней перестают считаться сами; смешанный пункт уменьшается, целиком прошедший — в блоке
// «Блюда уже прошли», вне «Купить» и похода. Купленное, в корзине и правленое руками не трогаем; ручная часть остаётся.
func TestShoppingPastShares(t *testing.T) {
	s := newShop(t, "past")
	salad := s.recipe("Greek salad", "Cucumber — 1 шт\nFeta — 100 г\nTomato — 1 шт")
	pasta := s.recipe("Pesto Shrimp Pasta", "Cucumber — 1 шт\nShrimp — 200 г\nBasil — 10 г")
	s.meal(1, "Обед", salad, 2)
	s.meal(2, "Обед", pasta, 3)
	s.add(s.o, "Tomato", "1 шт") // вписано руками, меню добавит своё
	s.collect(s.o, 3)
	s.want("сбор", "Basil 30 г; Cucumber 5 шт; Shrimp 600 г; Feta 200 г; Tomato 2 шт")
	// В корзине и правленое руками — не трогаем.
	s.ok(s.o, "PATCH", fmt.Sprintf("/items/%.0f", s.item("Basil")["id"]), map[string]any{"quantity": "1 пучок"}, 200)

	// Сегодняшние блюда считаются до конца дня (даже когда обед по времени уже прошёл).
	daysLater(t, 1)
	s.want("сегодня ещё считается", "Basil 1 пучок; Cucumber 5 шт; Shrimp 600 г; Feta 200 г; Tomato 2 шт")

	daysLater(t, 1)
	s.want("вчерашний салат прошёл", "Basil 1 пучок; Cucumber 3 шт; Shrimp 600 г; Tomato 1 шт")
	yesterday := s.date(-1)
	if got := s.past(s.o); got != "Feta 200 г (Greek salad "+yesterday+")" {
		t.Errorf("блок «Блюда уже прошли»: %q", got)
	}
	if it := s.item("Cucumber"); len(objs(it["dishes"])) != 1 || objs(it["dishes"])[0]["recipe"] != "Pesto Shrimp Pasta" {
		t.Errorf("огурцы — только для будущего блюда: %v", it["dishes"])
	}
	if p := s.pastItem("Feta"); p == nil || p["past_at"] == nil {
		t.Errorf("past_at: %v", p)
	}
	// Повторное чтение ничего не меняет.
	s.want("второе чтение", "Basil 1 пучок; Cucumber 3 шт; Shrimp 600 г; Tomato 1 шт")
	// Поход: пункты блока не входят ни в «осталось», ни в запись похода.
	s.expect("куплено", s.tick(s.h, s.item("Shrimp")["id"].(float64), true), 200)
	f := s.finish(s.h)
	if f["bought"] != 1.0 || f["total"] != 4.0 {
		t.Errorf("поход без блока: %v", f)
	}
	d := s.ok(s.o, "GET", fmt.Sprintf("/history/%.0f", f["trip_id"]), nil, 200)
	for _, it := range objs(d["left"]) {
		if it["item"] == "Feta" {
			t.Errorf("блок в «не куплено»: %v", d["left"])
		}
	}

	// В корзине — не трогаем, даже когда блюдо прошло.
	s.expect("огурцы в корзине", s.tick(s.h, s.item("Cucumber")["id"].(float64), true), 200)
	daysLater(t, 1)
	s.db.Exec("UPDATE shopping_trips SET last_seen_at = ? WHERE organization_id = ?", clock.Now(), s.o.Org) // поход ещё идёт
	s.want("через день: в корзине и правленое на месте", "Basil 1 пучок; Tomato 1 шт; Cucumber 3 шт ✓")
	if got := s.past(s.o); got != "Feta 200 г (Greek salad "+s.date(-2)+")" {
		t.Errorf("блок: %q", got)
	}
}

// SHOP-56: блок держит пункт двое суток, потом пункт уходит сам (причина past); «Обычно есть дома» это не учит.
// Блюдо вернули в меню — возвращается тот же пункт.
func TestShoppingPastExpires(t *testing.T) {
	s := newShop(t, "pastexp")
	salad := s.recipe("Salad", "Feta — 100 г\nOlives — 50 г")
	for day := 1; day <= 2; day++ { // два сбора подряд: удаление руками дважды выучило бы «дома есть»
		s.meal(day, "Обед", salad, 1)
		s.collect(s.o, day+1)
	}
	s.want("сбор", "Feta 200 г; Olives 100 г")
	daysLater(t, 3)
	if s.list(s.o) != "" || s.past(s.o) == "" {
		t.Fatalf("всё в блоке: %q / %q", s.list(s.o), s.past(s.o))
	}
	daysLater(t, 1)
	if s.past(s.o) == "" {
		t.Error("сутки в блоке — ещё на месте")
	}
	daysLater(t, 1)
	if got := s.past(s.o); got != "" {
		t.Errorf("двое суток — ушло само: %q", got)
	}
	var gone []models.ShoppingListItem
	s.db.Where("organization_id = ? AND removed_at IS NOT NULL", s.o.Org).Find(&gone)
	if len(gone) != 2 || !gone[0].RemovedAuto || gone[0].RemovedReason != "past" || gone[0].RemovedByUserID != nil {
		t.Errorf("убрано само с причиной past: %+v", gone)
	}
	var n int64
	s.db.Model(&models.ShoppingMemory{}).Where("organization_id = ? AND (streak > 0 OR mode = ?)", s.o.Org, models.ShoppingHave).Count(&n)
	if n != 0 {
		t.Errorf("автоуборка выучила «дома есть»: %d", n)
	}
	// Снова в меню — тот же пункт (не новый).
	s.meal(1, "Ужин", salad, 1)
	s.collect(s.o, 2)
	if it := s.item("Feta"); it == nil || uint(it["id"].(float64)) != gone[0].ID && uint(it["id"].(float64)) != gone[1].ID {
		t.Errorf("вернулся другой пункт: %v", it)
	}
	if s.past(s.o) != "" {
		t.Errorf("вернувшийся не в блоке: %q", s.past(s.o))
	}
}

// SHOP-57: «Ещё нужно» возвращает пункт в список ручным; «Убрать все» убирает блок (не учит память, повтор op_id —
// тот же ответ). Пункт блока, снова нужный меню или вписанный руками, выходит из блока.
func TestShoppingPastActions(t *testing.T) {
	s := newShop(t, "pastact")
	salad := s.recipe("Salad", "Feta — 100 г\nOlives — 50 г\nMint — 5 г\nLemon — 1 шт")
	s.meal(1, "Обед", salad, 2)
	s.collect(s.o, 2)
	daysLater(t, 2)
	if got := s.list(s.o); got != "" {
		t.Fatalf("всё прошло: %q", got)
	}
	feta := s.pastItem("Feta")
	keep := fmt.Sprintf("/items/%.0f/keep", feta["id"])
	for i := 0; i < 2; i++ { // повтор — не ошибка
		it := s.ok(s.h, "POST", keep, nil, 200)
		if it["item"] != "Feta" || it["quantity"] != "200 г" || it["from_menu"] != false || len(objs(it["dishes"])) != 0 {
			t.Errorf("«Ещё нужно»: %v", it)
		}
	}
	s.want("«Ещё нужно» — в списке", "Feta 200 г")
	// Ручной теперь: прошедшие дни его больше не трогают.
	daysLater(t, 3)
	s.want("ручной остаётся", "Feta 200 г")
	if s.pastItem("Olives") != nil {
		t.Fatal("блок ушёл сам раньше времени")
	}
	s.expect("«Ещё нужно» у чужого дома", s.call(s.env.owner("pastother"), "POST", keep, nil), 404)
	s.expect("«Ещё нужно» у ушедшего", s.call(s.o, "POST", "/items/999999999/keep", nil), 404)
}

// SHOP-57 (продолжение): «Убрать все»; пункт блока, снова нужный меню или вписанный руками, выходит из блока.
func TestShoppingPastClear(t *testing.T) {
	s := newShop(t, "pastclr")
	salad := s.recipe("Salad", "Feta — 100 г\nOlives — 50 г\nMint — 5 г")
	for day := 1; day <= 2; day++ {
		s.meal(day, "Обед", salad, 1)
		s.collect(s.o, day+1)
	}
	daysLater(t, 3)
	// Снова нужен меню — выходит из блока; вписали руками — тоже.
	s.meal(1, "Ужин", salad, 1)
	s.list(s.o) // открыли список
	s.add(s.o, "Mint", "1 пучок")
	if got := s.past(s.o); got != "Feta 200 г (Salad "+s.date(-2)+", Salad "+s.date(-1)+"); Olives 100 г (Salad "+s.date(-2)+", Salad "+s.date(-1)+")" {
		t.Errorf("блок без вписанного руками: %q", got)
	}
	s.want("вписанное руками — в списке", "Mint 1 пучок")
	s.collect(s.o, 2)
	s.want("снова в меню — в списке", "Feta 100 г; Olives 50 г; Mint 1 пучок + 10 г")
	if s.past(s.o) != "" {
		t.Errorf("блок после сбора: %q", s.past(s.o))
	}
	daysLater(t, 2)
	if s.past(s.o) == "" {
		t.Fatal("ужин прошёл — снова в блоке")
	}
	s.expect("без op_id", s.call(s.h, "POST", "/past/clear", map[string]any{}), 400)
	op := uniq()
	for i := 0; i < 2; i++ {
		if r := s.ok(s.h, "POST", "/past/clear", map[string]any{"op_id": op}, 200); r["removed"] != 2.0 {
			t.Errorf("«Убрать все» (%d): %v", i, r)
		}
	}
	if s.past(s.o) != "" || s.list(s.o) != "Mint 1 пучок" {
		t.Errorf("после «Убрать все»: %q / %q", s.past(s.o), s.list(s.o))
	}
	var gone []models.ShoppingListItem
	s.db.Where("organization_id = ? AND removed_at IS NOT NULL", s.o.Org).Find(&gone)
	for _, it := range gone {
		if it.RemovedReason != "past" || it.RemovedAuto || it.RemovedByUserID == nil || *it.RemovedByUserID != s.h.UserID {
			t.Errorf("«Убрать все»: %+v", it)
		}
	}
	var n int64
	s.db.Model(&models.ShoppingMemory{}).Where("organization_id = ? AND (streak > 0 OR mode = ?)", s.o.Org, models.ShoppingHave).Count(&n)
	if n != 0 {
		t.Errorf("«Убрать все» выучило «дома есть»: %d", n)
	}
	if r := s.ok(s.h, "POST", "/past/clear", map[string]any{"op_id": uniq()}, 200); r["removed"] != 0.0 {
		t.Errorf("пустой блок: %v", r)
	}
	// Смахнуть пункт блока — тоже не «дома есть».
	s.meal(1, "Завтрак", salad, 1)
	s.collect(s.o, 2)
	daysLater(t, 2)
	for _, name := range []string{"Feta", "Olives"} {
		s.ok(s.o, "DELETE", fmt.Sprintf("/items/%.0f", s.pastItem(name)["id"]), nil, 204)
	}
	s.db.Model(&models.ShoppingMemory{}).Where("organization_id = ? AND (streak > 0 OR mode = ?)", s.o.Org, models.ShoppingHave).Count(&n)
	if n != 0 {
		t.Errorf("смахнули из блока — выучило: %d", n)
	}
}

// SHOP-58: «Взять из меню» говорит, в каких уже добавленных днях меню изменилось (changed_days) — новое блюдо,
// вернувшееся, больше порций. Сам список при этом не растёт (SHOP-48).
func TestShoppingChangedDays(t *testing.T) {
	s := newShop(t, "changed")
	soup := s.recipe("Soup", "Carrot — 100 г")
	toast := s.recipe("Guacamole toast", "Avocado — 1 шт\nGreen onion — 10 г")
	lunch := s.meal(1, "Обед", soup, 2)
	s.meal(2, "Обед", soup, 2)
	s.collect(s.o, 2)
	p := s.ok(s.o, "GET", "/menu?days=3", nil, 200)
	if fmt.Sprint(p["changed_days"]) != "[]" || fmt.Sprint(p["new_days"]) != fmt.Sprintf("[%s]", s.date(2)) {
		t.Fatalf("без изменений: %v %v", p["changed_days"], p["new_days"])
	}
	s.meal(1, "Ужин", toast, 2)
	s.admin("PUT", fmt.Sprintf("/tasks/%d/servings", lunch.ID), map[string]any{"servings": 3}, 200)
	p = s.ok(s.o, "GET", "/menu?days=3", nil, 200)
	if fmt.Sprint(p["changed_days"]) != fmt.Sprintf("[%s]", s.date(1)) || fmt.Sprint(p["new_days"]) != fmt.Sprintf("[%s %s]", s.date(1), s.date(2)) {
		t.Errorf("изменился добавленный день: changed %v, new %v", p["changed_days"], p["new_days"])
	}
	s.want("сам список не вырос", "Carrot 200 г")
	s.collect(s.o, 2)
	s.want("добрали по кнопке", "Avocado 2 шт; Green onion 20 г; Carrot 300 г")
	if p = s.ok(s.o, "GET", "/menu?days=3", nil, 200); fmt.Sprint(p["changed_days"]) != "[]" {
		t.Errorf("после добора: %v", p["changed_days"])
	}
}

// SHOP-59: ручное количество покрывает меню — берём большее, а не сумму (г и кг, мл и л, штуки и число без
// единицы); несравнимое складывается; правленое руками — по-старому. covered — что покрыто вручную целиком:
// Mustard 5 г при меню 10 г туда не попадает, он только в «Нужно больше».
func TestShoppingManualCovers(t *testing.T) {
	s := newShop(t, "cover")
	snack := s.recipe("Kid snack", "Kiwi — 1 шт\nDried plums — 3 шт\nMustard — 5 г\nMilk — 300 мл\nRice — 100 г")
	lunch := s.recipe("Lunch", "Rice — 100 г")
	s.meal(1, "Обед", lunch, 1)
	s.collect(s.o, 2)
	s.ok(s.o, "PATCH", fmt.Sprintf("/items/%.0f", s.item("Rice")["id"]), map[string]any{"quantity": "150 г"}, 200)
	s.meal(2, "Перекус", snack, 2)
	s.add(s.o, "Kiwi", "8")
	s.add(s.o, "Dried plums", "500 г")
	s.add(s.o, "Mustard", "5 г")
	s.add(s.o, "Milk", "1 л")
	p := s.ok(s.o, "GET", "/menu?days=3", nil, 200)
	cov := []string{}
	for _, c := range objs(p["covered"]) {
		cov = append(cov, fmt.Sprint(c["item"], ": ", c["manual"], " / ", c["menu"]))
	}
	if got := strings.Join(cov, "; "); got != "Kiwi: 8 / 2 шт; Milk: 1 л / 600 мл" {
		t.Errorf("covered: %q", got)
	}
	s.collect(s.o, 3)
	// Правленое руками (Rice 150 г) — по-старому: прибавляем.
	s.want("большее, а не сумма", "Milk 1 л; Mustard 10 г; Dried plums 500 г + 6 шт; Kiwi 8; Rice 350 г")
	if more := objs(p["more"]); len(more) != 3 {
		t.Errorf("more: %v", more)
	}
}
