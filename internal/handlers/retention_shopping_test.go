package handlers

import (
	"strings"
	"testing"
	"time"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/shopping"
)

// DEL-07: аккаунт и дом удалила прежняя версия сервера, которая новых таблиц покупок не знает. Уборка стирает номера
// и остатки дома, чужое не трогает, а фоновый проход не спотыкается об удалённый дом.
func TestRetentionShoppingOrphans(t *testing.T) {
	db := deletionDB(t)
	u := uniqueSuffix()
	create := func(v any) { t.Helper(); must(t, db.Create(v).Error) }
	alive := models.User{Email: "alive-" + u + "@example.test", PasswordHash: "x"}
	create(&alive)
	home := models.Organization{Name: "живой дом"}
	create(&home)
	goneHome := models.Organization{Name: "удалённый дом"}
	create(&goneHome)
	gone := alive.ID + 1_000_000
	old := time.Now().Add(-5 * time.Hour)

	fill := func(org, user uint) (item models.ShoppingListItem, list models.ShoppingList) {
		list = models.ShoppingList{OrganizationID: org, ListDate: "2026-11-30", Status: models.ShoppingListClosed, CreatedByUserID: user, ClosedByUserID: &user}
		create(&list)
		item = models.ShoppingListItem{OrganizationID: org, ListID: &list.ID, Item: "Молоко", AddedByUserID: &user, PurchasedByUserID: &user, RemovedByUserID: &user}
		create(&item)
		create(&models.ShoppingTrip{OrganizationID: org, UserID: user, StartedAt: old, LastMarkAt: old, LastSeenAt: old})
		create(&models.ShoppingOp{OrganizationID: org, UserID: user, OpID: "op-" + u, Kind: "tick", ItemID: &item.ID})
		create(&models.ShoppingEvent{OrganizationID: org, ItemID: item.ID, UserID: &user, CreatedAt: old})
		d := models.ShoppingMenuDish{OrganizationID: org, Date: "2026-11-30", Meal: u, RecipeID: user, Recipe: "Борщ", Servings: 2, AddedByUserID: &user}
		create(&d)
		create(&models.ShoppingNeed{OrganizationID: org, DishID: d.ID, Name: "Молоко", ItemID: &item.ID})
		return item, list
	}
	lost, lostList := fill(home.ID, gone)
	kept, keptList := fill(home.ID, alive.ID)
	fill(goneHome.ID, alive.ID)
	create(&models.ShoppingMemory{OrganizationID: home.ID, Key: u, Mode: models.ShoppingBuy})
	create(&models.ShoppingMemory{OrganizationID: goneHome.ID, Key: u, Mode: models.ShoppingBuy})
	create(&models.ShoppingList{OrganizationID: goneHome.ID, ListDate: "2026-11-30", Status: models.ShoppingListDraft})
	must(t, db.Delete(&models.Organization{}, goneHome.ID).Error)

	expire, drafts := shopping.Stale(db)
	for _, id := range append(expire, drafts...) {
		if id == goneHome.ID {
			t.Error("фоновый проход берётся за удалённый дом")
		}
	}

	dropShoppingOrphans(db)

	for _, tbl := range []string{"shopping_trips", "shopping_ops", "shopping_events", "shopping_needs", "shopping_menu_dishes", "shopping_memories",
		"shopping_list_items", "shopping_lists"} {
		var inGone, inHome int64
		db.Table(tbl).Where("organization_id = ?", goneHome.ID).Count(&inGone)
		db.Table(tbl).Where("organization_id = ?", home.ID).Count(&inHome)
		if inGone != 0 || inHome == 0 {
			t.Errorf("%s: в удалённом доме %d строк, в живом %d", tbl, inGone, inHome)
		}
	}
	for _, c := range []string{"shopping_list_items.added_by_user_id", "shopping_list_items.purchased_by_user_id", "shopping_list_items.removed_by_user_id",
		"shopping_lists.closed_by_user_id", "shopping_lists.created_by_user_id", "shopping_events.user_id", "shopping_menu_dishes.added_by_user_id",
		"shopping_trips.user_id", "shopping_ops.user_id"} {
		var left, own int64
		tbl, col, _ := strings.Cut(c, ".")
		db.Table(tbl).Where(col+" = ?", gone).Count(&left)
		db.Table(tbl).Where(col+" = ? AND organization_id = ?", alive.ID, home.ID).Count(&own)
		if left != 0 || own != 1 {
			t.Errorf("%s: номер удалённого — %d строк, живого — %d (ждали 0 и 1)", c, left, own)
		}
	}
	if count(db, &models.ShoppingListItem{}, "id IN ?", []uint{lost.ID, kept.ID}) != 2 || count(db, &models.ShoppingList{}, "id IN ?", []uint{lostList.ID, keptList.ID}) != 2 {
		t.Error("пункты и походы остаются дому")
	}
	var after models.ShoppingListItem
	if db.First(&after, lost.ID); !after.UpdatedAt.Equal(lost.UpdatedAt) && after.UpdatedAt.Sub(lost.UpdatedAt) > time.Millisecond {
		t.Error("updated_at изменился")
	}
}
