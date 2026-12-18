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
