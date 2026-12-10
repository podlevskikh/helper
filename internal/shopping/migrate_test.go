package shopping_test

import (
	"fmt"
	"os"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/database"
	"podlevskikh/awesomeProject/internal/menu"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/shopping"

	"gorm.io/gorm"
)

func testDB(t *testing.T) *gorm.DB {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("REQUIRE_DB") == "1" {
			t.Fatal("TEST_DATABASE_URL не задан, а REQUIRE_DB=1")
		}
		t.Skip("TEST_DATABASE_URL не задан")
	}
	if err := database.Initialize(url); err != nil {
		t.Fatal(err)
	}
	db := database.DB
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return db
}

// MIG-08: несколько открытых списков, черновики разных людей и купленное в открытых → один живой список;
// история не меняется; дни, уже собранные из меню, считаются добавленными; второй запуск ничего не меняет.
func TestMigrateToOneList(t *testing.T) {
	db := testDB(t)
	if err := db.Exec("DROP INDEX idx_shopping_lists_live").Error; err != nil { // как до миграции
		t.Fatal(err)
	}
	create := func(v any) {
		t.Helper()
		if err := db.Create(v).Error; err != nil {
			t.Fatal(err)
		}
	}
	org := models.Organization{Name: "один список"}
	create(&org)
	empty := models.Organization{Name: "без списков"}
	create(&empty)
	today := clock.OrgToday(db, org.ID)
	date := func(n int) string { return today.AddDate(0, 0, n).Format("2006-01-02") }
	r := models.Recipe{OrganizationID: org.ID, Name: "Борщ", Ingredients: "Свёкла — 70 г\nЛук — 1 шт", Servings: 1}
	create(&r)
	sc, _ := models.EnsureDailySchedule(db, org.ID, today.AddDate(0, 0, 1), false)
	task := models.ScheduleTask{OrganizationID: org.ID, ScheduleID: sc.ID, TaskType: "meal", Title: "Обед - all", Time: "13:00", RecipeID: &r.ID, Servings: 4}
	create(&task)
	src := menu.EncodeSources([]menu.Source{{TaskID: task.ID, RecipeID: r.ID, Recipe: r.Name, Date: date(1), Meal: "Обед", Servings: 4, PerPortion: "70 г"}})

	list := func(status string, n int, from, to string) models.ShoppingList {
		l := models.ShoppingList{OrganizationID: org.ID, ListDate: date(0), Status: status, CreatedByUserID: uint(100 + n), MenuFrom: from, MenuTo: to}
		create(&l)
		return l
	}
	item := func(l models.ShoppingList, name, qty string, bought bool) *models.ShoppingListItem {
		it := &models.ShoppingListItem{OrganizationID: org.ID, ListID: &l.ID, Item: name, Quantity: qty, Purchased: bought}
		if bought {
			at := time.Now().Add(-time.Hour)
			it.PurchasedAt = &at
		}
		create(it)
		return it
	}
	draftA := list(models.ShoppingListDraft, 1, "", "")
	item(draftA, "молоко", "0,5 л", false)
	item(draftA, "Хлеб", "", false)
	open1 := list(models.ShoppingListOpen, 2, date(0), date(1))
	milk := item(open1, "Молоко", "1 л", false)
	beet := item(open1, "Свёкла", "150 г", false)
	db.Model(beet).Updates(map[string]any{"from_menu": true, "need_amount": 150, "buy_amount": 150, "unit": "г", "sources": src})
	onion := item(open1, "Лук", "2 шт", true)
	db.Model(onion).Updates(map[string]any{"from_menu": true, "need_amount": 2, "buy_amount": 2, "unit": "шт",
		"sources": menu.EncodeSources([]menu.Source{{RecipeID: r.ID, Recipe: r.Name, Date: date(1), Meal: "Обед", Servings: 4, PerPortion: "1 шт"}})})
	open2 := list(models.ShoppingListOpen, 3, "", "")
	item(open2, "Свёкла", "1 кг", false)
	item(open2, "Сыр", "", true)
	item(open2, "Мыло", "2 уп.", false)
	draftB := list(models.ShoppingListDraft, 4, "", "")
	item(draftB, "Мыло", "1 шт", false)
	closed := list(models.ShoppingListClosed, 5, "", "")
	item(closed, "Чай", "", true)
	item(closed, "Кофе", "", false)

	snapshot := func() string {
		var out string
		db.Raw(`SELECT string_agg(l.status || ':' || COALESCE(i.item, '-') || ':' || COALESCE(i.quantity, '') || ':' || COALESCE(i.purchased, false), '|' ORDER BY l.id, i.id)
			FROM shopping_lists l LEFT JOIN shopping_list_items i ON i.list_id = l.id WHERE l.organization_id = ?`, org.ID).Scan(&out)
		return out
	}
	var before int64
	db.Model(&models.ShoppingListItem{}).Where("organization_id = ?", org.ID).Count(&before)
	if err := db.Transaction(shopping.Migrate); err != nil {
		t.Fatal(err)
	}
	var after, open int64
	db.Model(&models.ShoppingListItem{}).Where("organization_id = ?", org.ID).Count(&after)
	db.Model(&models.ShoppingList{}).Where("organization_id = ? AND status = 'open'", org.ID).Count(&open)
	if before != after || open != 1 {
		t.Errorf("пунктов было %d, стало %d; живых %d", before, after, open)
	}
	var live []models.ShoppingListItem
	db.Where("list_id = ?", open1.ID).Order("id").Find(&live)
	got := map[string]string{}
	for _, it := range live {
		got[it.Item] = it.Quantity
	}
	want := map[string]string{"Молоко": "1,5 л", "Хлеб": "", "Свёкла": "1,15 кг", "Мыло": "2 уп. + 1 шт"}
	if fmt.Sprint(got) != fmt.Sprint(want) || len(live) != 4 {
		t.Errorf("живой список: %v, ждали %v", got, want)
	}
	if live[0].ID != milk.ID && live[1].ID != milk.ID {
		t.Error("пункт открытого списка сменил номер")
	}
	var lists []models.ShoppingList
	db.Where("organization_id = ?", org.ID).Order("id").Find(&lists)
	status := ""
	for _, l := range lists {
		status += l.Status + " "
	}
	if status != "merged open merged merged closed closed closed " {
		t.Errorf("списки: %s", status)
	}
	var bought []models.ShoppingListItem
	db.Where("organization_id = ? AND purchased AND list_id IN (SELECT id FROM shopping_lists WHERE status = 'closed')", org.ID).Find(&bought)
	if len(bought) != 3 {
		t.Errorf("купленное в закрытых записях: %d", len(bought))
	}
	// Метка «новый список» у сборок 3–5 гаснет: общий список новым не бывает.
	var lv models.ShoppingList
	if db.First(&lv, open1.ID); lv.ViewedAt == nil {
		t.Error("живой список без viewed_at")
	}
	// Меню: день добавлен, купленный лук привязан, повторного сбора нет, порции пересчитываются.
	var d models.ShoppingMenuDish
	if db.Where("organization_id = ? AND date = ?", org.ID, date(1)).First(&d).Error != nil || d.RecipeID != r.ID || d.Servings != 4 {
		t.Errorf("собранное блюдо: %+v", d)
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		return shopping.Do(tx, org.ID, nil, func(s *shopping.Session) error {
			p, err := s.Collect(2, "again")
			if err != nil || len(p.NewDays) != 0 || len(p.Add) != 0 {
				t.Errorf("повторный сбор: %+v %v", p, err)
			}
			return err
		})
	}); err != nil {
		t.Fatal(err)
	}
	db.Model(&task).Update("servings_half", 8)
	if err := shopping.SyncTx(db, org.ID, nil); err != nil {
		t.Fatal(err)
	}
	var b models.ShoppingListItem
	db.First(&b, beet.ID)
	// Сама подстройка не докупает (05.12.2026, владелица): порций стало больше — список прежний, лука не прибавилось.
	if b.Quantity != "1,15 кг" {
		t.Errorf("порции после миграции: %q", b.Quantity)
	}
	var lk int64
	if db.Model(&models.ShoppingListItem{}).Where("list_id = ? AND item = 'Лук' AND NOT purchased", open1.ID).Count(&lk); lk != 0 {
		t.Errorf("лук докупился сам: %d", lk)
	}
	// Повтор миграции и уникальность.
	s1 := snapshot()
	if err := db.Transaction(shopping.Migrate); err != nil {
		t.Fatal(err)
	}
	if s2 := snapshot(); s1 != s2 {
		t.Errorf("повтор изменил данные:\n%s\n%s", s1, s2)
	}
	if db.Create(&models.ShoppingList{OrganizationID: org.ID, ListDate: date(0), Status: models.ShoppingListOpen}).Error == nil {
		t.Error("второй живой список создался")
	}
	// Черновик, который успела создать прежняя версия во время выкатки.
	late := list(models.ShoppingListDraft, 9, "", "")
	item(late, "Хлеб", "2 шт", false)
	item(late, "Сахар", "", false)
	if err := shopping.Absorb(db, org.ID); err != nil {
		t.Fatal(err)
	}
	db.Where("list_id = ?", open1.ID).Order("id").Find(&live)
	if len(live) != 5 {
		t.Errorf("после черновика пунктов %d, ждали 5", len(live))
	}
	// Прежняя версия во время выкатки: вписала пункт в уже слитый список и сохранила отметку строкой целиком.
	item(open2, "Поздний", "1 шт", false)
	tea := item(open2, "Поздний чай", "", true)
	if err := db.Exec("UPDATE shopping_list_items SET list_id = ? WHERE organization_id = ? AND item = 'Мыло' AND removed_at IS NOT NULL", draftB.ID, org.ID).Error; err != nil {
		t.Fatal(err)
	}
	if _, drafts := shopping.Stale(db); len(drafts) == 0 {
		t.Error("фоновый проход не видит поздние пункты")
	}
	if err := shopping.Absorb(db, org.ID); err != nil {
		t.Fatal(err)
	}
	db.Where("list_id = ?", open1.ID).Order("id").Find(&live)
	db.First(tea, tea.ID)
	var teaList models.ShoppingList
	db.First(&teaList, *tea.ListID)
	if len(live) != 6 || teaList.Status != models.ShoppingListClosed {
		t.Errorf("поздние пункты: в живом %d, ждали 6; купленное — %s", len(live), teaList.Status)
	}
	// Пункт, вписанный прежней версией прямо в живой список: меню прибавляет к нему и не убирает его.
	var old models.ShoppingListItem
	db.Where("list_id = ? AND item = 'Поздний'", open1.ID).First(&old)
	db.Model(&old).Updates(map[string]any{"manual": false, "manual_qty": ""})
	if err := shopping.Do(db, org.ID, nil, func(s *shopping.Session) error {
		_, _, err := s.Add("", "Поздний", "2 шт", true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if db.First(&old, old.ID); !old.Manual || old.ManualQty != "3 шт" {
		t.Errorf("пункт прежней версии: %+v", old)
	}
	// Дом без списков: живой появляется при первом обращении.
	if err := shopping.Do(db, empty.ID, nil, func(s *shopping.Session) error { return nil }); err != nil {
		t.Error(err)
	}
	if err := shopping.Do(db, 1<<30, nil, func(s *shopping.Session) error { return nil }); err != shopping.ErrNotFound {
		t.Errorf("дома нет: %v", err)
	}
}

// SHOP-51: память «есть дома» под новый ключ — «Сметана» помнится как «сметан», «scallion» и «scallions» — одна
// запись (последняя тронутая), чужой дом не трогаем, второй запуск ничего не меняет.
func TestRekeyMemory(t *testing.T) {
	db := testDB(t)
	org := models.Organization{Name: "память"}
	other := models.Organization{Name: "соседи"}
	for _, o := range []*models.Organization{&org, &other} {
		if err := db.Create(o).Error; err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-time.Hour)
	for _, m := range []models.ShoppingMemory{
		{OrganizationID: org.ID, Key: "сметана", Mode: "have"},
		{OrganizationID: org.ID, Key: "scallions", Mode: "buy", UpdatedAt: old},
		{OrganizationID: org.ID, Key: "scallion", Mode: "have"},
		{OrganizationID: org.ID, Key: "сметан", Mode: "buy", UpdatedAt: old},
		{OrganizationID: org.ID, Key: "картофели", Mode: "have", UpdatedAt: old},
		{OrganizationID: org.ID, Key: "картофель", Streak: 1},
		{OrganizationID: other.ID, Key: "сметана", Mode: "buy"},
	} {
		m := m
		if err := db.Create(&m).Error; err != nil {
			t.Fatal(err)
		}
		if !m.UpdatedAt.IsZero() {
			db.Model(&m).UpdateColumn("updated_at", m.UpdatedAt)
		}
	}
	for run := 0; run < 2; run++ {
		if err := db.Transaction(shopping.RekeyMemory); err != nil {
			t.Fatal(err)
		}
	}
	got := map[string]string{}
	var rows []models.ShoppingMemory
	db.Where("organization_id = ?", org.ID).Find(&rows)
	for _, m := range rows {
		got[m.Key] = m.Mode
	}
	if len(got) != 3 || got[menu.Key("Сметана")] != "have" || got[menu.Key("Scallions")] != "have" || got[menu.Key("Картофель")] != "have" {
		t.Errorf("память дома: %v", got)
	}
	var o models.ShoppingMemory
	db.Where("organization_id = ?", other.ID).First(&o)
	if o.Key != menu.Key("Сметана") || o.Mode != "buy" {
		t.Errorf("соседний дом: %+v", o)
	}
}
