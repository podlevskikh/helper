package server

import (
	"fmt"
	"testing"

	"podlevskikh/awesomeProject/internal/models"
)

// Ревью NEW-08: рецепт блюда с плашкой «уже куплены» удалили — «Сварить в …» отвечает no_dependents (не 500 и не
// блюдо без рецепта), плашка уходит: варить больше нечего. Удаление рецепта через API убирает плашку сразу.
func TestReadyBoughtRecipeGone(t *testing.T) {
	s := newTwice(t, "rbought-gone")
	soup := s.keeps(s.recipe("Суп", "Сливки — 200 мл\nТыква — 500 г"), 3, 3, true)
	borsch := s.keeps(s.recipe("Борщ", "Свёкла — 300 г"), 3, 3, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	main := models.DishType{OrganizationID: s.o.Org, Name: "Основное"}
	s.db.Create(&main)
	s.db.Model(&models.Recipe{}).Where("id IN ?", []uint{soup, borsch, chicken}).Update("dish_type_id", main.ID)
	mon := s.meal(0, "Ужин", soup, 2)
	tue := s.meal(1, "Ужин", borsch, 2)
	wed := s.meal(2, "Обед", chicken, 2)
	thu := s.meal(3, "Обед", chicken, 2)
	s.setParts(mon.ID, soup, wed.ID)
	s.setParts(tue.ID, borsch, thu.ID)
	s.collect(s.o, 7)
	s.buy("Сливки")
	s.buy("Свёкла")
	s.prepLink()
	other := func(c uint) {
		s.must("POST", fmt.Sprintf("/cooks/%d/not-done", c), nil)
		s.must("POST", fmt.Sprintf("/cooks/%d/not-done/choice", c), map[string]any{"choice": "other"})
		if !s.hasBought(c) {
			t.Fatalf("нет плашки «уже куплены» у готовки %d", c)
		}
	}

	// Рецепта нет, а готовка и плашка остались (удалили мимо DropRecipe или до исправления).
	c1 := s.cookOfTask(mon.ID, soup)
	other(c1)
	s.db.Exec("DELETE FROM meal_recipes WHERE recipe_id = ?", soup)
	s.db.Exec("DELETE FROM recipes WHERE id = ?", soup)
	r := s.api(s.o, "POST", fmt.Sprintf("/cooks/%d/not-done/choice", c1), map[string]any{"choice": "redo"})
	if r["_code"] != 400 || r["code"] != "no_dependents" {
		t.Errorf("сварить удалённое: %v", r)
	}
	if s.hasBought(c1) {
		t.Error("плашка удалённого рецепта осталась")
	}
	s.wantDishes("ср — курица", wed.ID, "Курица")

	// Удалили рецепт в приложении — плашка уходит вместе с готовкой. Строка другого вида с параметрами не JSON (в любом
	// доме) удаление не ломает.
	c2 := s.cookOfTask(tue.ID, borsch)
	other(c2)
	s.db.Create(&models.ReadyNote{OrganizationID: s.o.Org, Code: models.NoteOrphan, Params: "not json {"})
	s.db.Create(&models.ReadyNote{OrganizationID: s.o.Org, Code: "ready_bought", Params: "not json {"})
	s.admin("DELETE", fmt.Sprintf("/recipes/%d", borsch), nil, 200)
	if s.hasBought(c2) {
		t.Error("плашка борща после удаления рецепта")
	}
	s.wantDishes("чт — курица", thu.ID, "Курица")
}

// hasBought — у готовки c есть строка «уже куплены».
func (s *twice) hasBought(c uint) bool {
	var n int64
	s.db.Model(&models.ReadyNote{}).Where("cook_id = ? AND code = ?", c, "ready_bought").Count(&n)
	return n > 0
}

// Ревью NEW-08: тот же суп стоит в другой, не отменённой еде того же дня (обед), и купили под неё — в плашке
// отменённого ужина этих покупок нет: они для обеда.
func TestReadyBoughtOtherMealSameDay(t *testing.T) {
	s := newTwice(t, "rbought-other-meal")
	soup := s.keeps(s.recipe("Суп", "Сливки — 200 мл"), 3, 3, true)
	chicken := s.recipe("Курица", "Курица — 150 г")
	main := models.DishType{OrganizationID: s.o.Org, Name: "Основное"}
	s.db.Create(&main)
	s.db.Model(&models.Recipe{}).Where("id IN ?", []uint{soup, chicken}).Update("dish_type_id", main.ID)
	s.meal(0, "Обед", soup, 2)
	s.collect(s.o, 7)
	s.buy("Сливки")
	mon := s.meal(0, "Ужин", soup, 2)
	wed := s.meal(2, "Обед", chicken, 2)
	s.setParts(mon.ID, soup, wed.ID)
	s.prepLink()
	c := s.cookOfTask(mon.ID, soup)
	s.must("POST", fmt.Sprintf("/cooks/%d/not-done", c), nil)
	if r := s.must("POST", fmt.Sprintf("/cooks/%d/not-done/choice", c), map[string]any{"choice": "other"}); r["bought"] != nil {
		t.Errorf("покупки обеда в плашке ужина: %v", r["bought"])
	}
}
