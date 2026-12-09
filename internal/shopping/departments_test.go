package shopping_test

import (
	"errors"
	"testing"

	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/shopping"
)

// SHOP-DEPT-02: отдел по словарю в ответе; выбор отдела переносит пункт, дом запоминает его для того же продукта
// (и после удаления, и с другим регистром), переименование выбор не сбивает; «Другое» и чепуху выбрать нельзя.
func TestDepartments(t *testing.T) {
	db := testDB(t)
	org := models.Organization{Name: "отделы"}
	if err := db.Create(&org).Error; err != nil {
		t.Fatal(err)
	}
	do := func(fn func(s *shopping.Session) error) {
		t.Helper()
		if err := shopping.Do(db, org.ID, nil, fn); err != nil {
			t.Fatal(err)
		}
	}
	add := func(op, name string) (it models.ShoppingListItem) {
		t.Helper()
		do(func(s *shopping.Session) (err error) { it, _, err = s.Add(op, name, "", true); return err })
		return it
	}

	turkey := add("op-1", "Turkey drumsticks")
	if v := shopping.PlainView(turkey); v.Category != menu.CatMeat {
		t.Fatalf("Turkey drumsticks → %q", v.Category)
	}
	whey := add("op-2", "Whey protein")
	if whey.Category != menu.CatGrocery {
		t.Fatalf("Whey protein → %q", whey.Category)
	}

	do(func(s *shopping.Session) error {
		if _, err := s.SetCategory(whey.ID, menu.CatOther); !errors.Is(err, shopping.ErrBadCategory) {
			t.Errorf("«Другое» выбрать нельзя: %v", err)
		}
		if _, err := s.SetCategory(whey.ID, "toys"); !errors.Is(err, shopping.ErrBadCategory) {
			t.Errorf("неизвестный отдел: %v", err)
		}
		it, err := s.SetCategory(whey.ID, menu.CatDairy)
		if err == nil && it.Category != menu.CatDairy {
			t.Errorf("после выбора: %q", it.Category)
		}
		return err
	})

	// Переименование не сбивает выбранный отдел.
	do(func(s *shopping.Session) error {
		n := "Whey protein vanilla"
		it, err := s.Edit(whey.ID, &n, nil)
		if err == nil && it.Category != menu.CatDairy {
			t.Errorf("после переименования: %q", it.Category)
		}
		return err
	})
	do(func(s *shopping.Session) error { return s.Delete(whey.ID) })

	// Дом помнит: тот же продукт снова — в выбранном отделе.
	again := add("op-3", "whey protein")
	if again.Category != menu.CatDairy {
		t.Errorf("память дома: %q", again.Category)
	}
	// Без выбора переименование пересчитывает отдел.
	do(func(s *shopping.Session) error {
		n := "Хлеб"
		it, err := s.Edit(turkey.ID, &n, nil)
		if err == nil && it.Category != menu.CatBakery {
			t.Errorf("переименовали в хлеб: %q", it.Category)
		}
		return err
	})

	// Другой дом выбора не видит.
	other := models.Organization{Name: "отделы 2"}
	db.Create(&other)
	var it models.ShoppingListItem
	if err := shopping.Do(db, other.ID, nil, func(s *shopping.Session) (err error) {
		it, _, err = s.Add("op-4", "Whey protein", "", true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if it.Category != menu.CatGrocery {
		t.Errorf("чужая память: %q", it.Category)
	}
}

// SHOP-DEPT-03: миграция раскладывает некупленное в живом списке по новому словарю, старые значения — в новые отделы;
// купленное и историю не трогает; повторный запуск ничего не меняет.
func TestRecategorize(t *testing.T) {
	db := testDB(t)
	org := models.Organization{Name: "пересчёт отделов"}
	db.Create(&org)
	var live models.ShoppingListItem
	if err := shopping.Do(db, org.ID, nil, func(s *shopping.Session) (err error) {
		live, _, err = s.Add("op-1", "Хлеб бородинский", "", true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	db.Model(&live).UpdateColumn("category", menu.CatGrocery) // как записал старый словарь
	bought := models.ShoppingListItem{OrganizationID: org.ID, ListID: live.ListID, Item: "Turkey fillet", Category: "other", Purchased: true}
	db.Create(&bought)

	for i := 0; i < 2; i++ {
		if err := db.Transaction(shopping.Recategorize); err != nil {
			t.Fatal(err)
		}
	}
	db.First(&live, live.ID)
	db.First(&bought, bought.ID)
	if live.Category != menu.CatBakery || bought.Category != "other" {
		t.Errorf("хлеб → %q, купленное → %q", live.Category, bought.Category)
	}
}
