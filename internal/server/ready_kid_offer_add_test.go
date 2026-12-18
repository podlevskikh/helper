package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// CR-03, макет A4 (симулятор 18.12): детскую порцию до соли не съели к 18:00 второго дня — во взрослую еду она ДОБАВЛЯЕТСЯ
// («Ужин: Курица, пюре малыша»), а не встаёт вместо взрослого блюда того же типа: в предложении нет «вместо», после
// «В еду» (без replace_recipe_id) в еде оба блюда, порции взрослых те же.
func TestReadyKidOfferAddsToAdultMeal(t *testing.T) {
	s := newTwice(t, "rkid-add")
	s.prepLink()
	puree := s.keeps(s.recipe("Пюре из тыквы", "Тыква — 100 г"), 3, 3, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	main := models.DishType{OrganizationID: s.o.Org, Name: "Основное"}
	s.db.Create(&main)
	s.db.Model(&models.Recipe{}).Where("id IN ?", []uint{puree, chicken}).Update("dish_type_id", main.ID)
	kid := s.addPack(puree, "fridge", map[string]any{"before_salt": true})
	wed := s.meal(2, "Ужин", chicken, 2)
	withNow(t, "2026-11-17T16:30:00Z") // вт 18:30 в Никосии
	p := s.packByID(kid)
	m, _ := p["offer_meal"].(map[string]any)
	if p["offer"] != "to_adult" || m == nil || m["task_id"] != float64(wed.ID) {
		t.Fatalf("пюре малыша → ужин ср: %v", p)
	}
	if m["replaces"] != nil {
		t.Errorf("предложение «вместо %v»: детская порция добавляется", m["replaces"])
	}
	if r := s.api(s.o, "PUT", fmt.Sprintf("/stock/%d/meal", kid), map[string]any{"task_id": wed.ID, "source": "stock"}); r["_code"] != 200 {
		t.Fatalf("во взрослую еду: %v", r)
	}
	s.wantDishes("ужин ср: курица и пюре", wed.ID, "Курица, Пюре из тыквы")
	var after models.ScheduleTask
	s.db.First(&after, wed.ID)
	if after.Servings != wed.Servings {
		t.Errorf("порции ужина: %v, были %v", after.Servings, wed.Servings)
	}
}

// Ревью A4: во взрослой еде блюдо того же типа кормит часть готовки на два раза (котлеты со вт) — детская порция
// всё равно добавляется своим блюдом: предложение есть, «В еду» не отвечает is_ready, часть котлет на месте.
func TestReadyKidOfferAddsNextToPart(t *testing.T) {
	s := newTwice(t, "rkid-part")
	s.prepLink()
	puree := s.keeps(s.recipe("Пюре из тыквы", "Тыква — 100 г"), 3, 3, true)
	cutlets := s.keeps(s.recipe("Котлеты", "Говядина — 300 г"), 3, 3, true)
	main := models.DishType{OrganizationID: s.o.Org, Name: "Основное"}
	s.db.Create(&main)
	s.db.Model(&models.Recipe{}).Where("id IN ?", []uint{puree, cutlets}).Update("dish_type_id", main.ID)
	kid := s.addPack(puree, "fridge", map[string]any{"before_salt": true})
	tue := s.meal(1, "Ужин", cutlets, 2)
	wed := s.meal(2, "Ужин", cutlets, 2)
	s.setParts(tue.ID, cutlets, wed.ID)
	withNow(t, "2026-11-17T16:30:00Z") // вт 18:30 в Никосии: ужин вт (13:00) прошёл
	p := s.packByID(kid)
	if m, _ := p["offer_meal"].(map[string]any); p["offer"] != "to_adult" || m == nil || m["task_id"] != float64(wed.ID) || m["replaces"] != nil {
		t.Fatalf("пюре малыша → ужин ср рядом с котлетами: %v", p)
	}
	if r := s.api(s.o, "PUT", fmt.Sprintf("/stock/%d/meal", kid), map[string]any{"task_id": wed.ID, "source": "stock"}); r["_code"] != 200 {
		t.Fatalf("во взрослую еду с частью: %v", r)
	}
	s.wantDishes("ужин ср: котлеты и пюре", wed.ID, "Котлеты, Пюре из тыквы")
	var n int64
	s.db.Model(&models.Batch{}).Where("eat_task_id = ? AND recipe_id = ? AND state <> ?", wed.ID, cutlets, models.BatchCancelled).Count(&n)
	if n != 1 {
		t.Errorf("часть котлет в ср: %d", n)
	}
}

// Ревью A4: во взрослой еде уже стоит тот же рецепт (взрослые едят его с солью) — детская порция не занимает
// взрослое блюдо: эту еду не предлагаем, «В еду» туда — bad_day, блюдо взрослых не тронуто.
func TestReadyKidOfferSkipsSameRecipe(t *testing.T) {
	s := newTwice(t, "rkid-same")
	s.prepLink()
	puree := s.keeps(s.recipe("Пюре из тыквы", "Тыква — 100 г"), 3, 3, true)
	kid := s.addPack(puree, "fridge", map[string]any{"before_salt": true})
	wed := s.meal(2, "Ужин", puree, 2)
	withNow(t, "2026-11-17T16:30:00Z")
	if m, _ := s.packByID(kid)["offer_meal"].(map[string]any); m != nil && m["task_id"] == float64(wed.ID) {
		t.Errorf("предложили еду, где взрослые едят это же блюдо: %v", m)
	}
	if r := s.api(s.o, "PUT", fmt.Sprintf("/stock/%d/meal", kid), map[string]any{"task_id": wed.ID, "source": "stock"}); r["_code"] != 400 || r["code"] != "bad_day" {
		t.Errorf("в еду с тем же блюдом: %v", r)
	}
	s.wantDishes("ужин ср не тронут", wed.ID, "Пюре из тыквы")
	var n int64
	s.db.Model(&models.Batch{}).Where("eat_task_id = ? AND state <> ?", wed.ID, models.BatchCancelled).Count(&n)
	if n != 0 {
		t.Errorf("детская порция заняла блюдо взрослых: %d", n)
	}
}
