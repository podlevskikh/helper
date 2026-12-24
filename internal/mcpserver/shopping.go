package mcpserver

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/oauth"
	"podlevskikh/awesomeProject/internal/plans"
	"podlevskikh/awesomeProject/internal/quantity"
	"podlevskikh/awesomeProject/internal/shopping"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Покупки: живой список дома. Все изменения — через shopping.Do, как у приложения. Имён людей здесь нет: на них право
// «Покупки» не даёт. «Купил» и «закончил поход» отмечает тот, кто в магазине, — таких инструментов нет.

var shoppingRights = []string{oauth.RightShopping}

const (
	maxAddItems  = 30
	maxLiveItems = 300 // больше список человеку не нужен: похоже на ошибку приложения
	askAboveDel  = 5   // убрать больше — сначала показать, что
)

const instructionsShopping = `Shopping: one shared list of the home. Read it with get_shopping_list before changing: edit and remove need the item's id and version. Items already in someone's cart can't be changed. Every item has a store department (produce, bakery, meat, dairy, grocery, frozen, household; other — not recognized); fix a wrong one with edit_shopping_item. Only people in the shop mark items as bought.
Products of the menu get into the list only when the user wants them: add_menu_to_shopping first shows what it will add and needs the user's yes. Products for days that have passed stop counting by themselves; an item whose dishes all passed moves to dishes_passed and leaves the list two days later. A quantity written by hand covers the menu: the list takes the bigger of the two, not the sum.`

type shopItem struct {
	ID       uint     `json:"id"`
	Item     string   `json:"item"`
	Quantity string   `json:"quantity,omitempty"`
	Category string   `json:"department"` // отдел магазина
	FromMenu bool     `json:"from_menu"`
	For      []string `json:"for,omitempty"` // блюда — только вместе с правом на меню
	InCart   bool     `json:"in_cart"`
	Version  string   `json:"version"`
	// LeavesAt — пункт блока «Блюда уже прошли» уйдёт сам (dishes_passed).
	LeavesAt string `json:"leaves_at,omitempty"`
	// Equipment — посуда, которую предложила купить готовка впрок (update_prep buy_pot).
	Equipment *shopping.EquipmentView `json:"equipment,omitempty"`
}

// itemVersion — правили пункт после чтения или нет.
func itemVersion(it models.ShoppingListItem) string {
	return hashOf(it.ID, it.Item, it.Quantity, it.Purchased)[:12]
}

func shopItemView(v shopping.ItemView, it models.ShoppingListItem, dishes bool) shopItem {
	out := shopItem{ID: it.ID, Item: it.Item, Quantity: it.Quantity, Category: v.Category, FromMenu: it.FromMenu, InCart: it.Purchased, Version: itemVersion(it), Equipment: v.Equipment}
	if dishes {
		for _, d := range v.Dishes {
			out.For = append(out.For, d.Recipe+" · "+d.Date)
		}
	}
	if v.PastUntil != nil {
		out.LeavesAt = v.PastUntil.UTC().Format(time.RFC3339)
	}
	return out
}

func (w *who) seesMenu() bool { return hasAny(w.rights, []string{oauth.RightKitchen}) }

func (s *srv) shopItemView(w *who, it models.ShoppingListItem) shopItem {
	return shopItemView(shopping.PlainView(it), it, w.seesMenu())
}

// shopErr — отказы живого списка словами для ИИ. Имени того, у кого пункт в корзине, не называем.
func shopErr(err error) *mcp.CallToolResult {
	var te *toolErr
	var taken *shopping.TakenError
	switch {
	case errors.As(err, &te):
		return errResult(te.toolError)
	case errors.As(err, &taken):
		return errResult(toolError{Code: "taken", Message: "The item is already in someone's cart."})
	case errors.Is(err, shopping.ErrNotFound):
		return errResult(toolError{Code: "not_found", Message: "There is no such item in the list."})
	case errors.Is(err, shopping.ErrNotHere):
		return errResult(toolError{Code: "no_permission", Message: "The user is no longer in this home."})
	case errors.Is(err, shopping.ErrTooLong):
		return errResult(toolError{Code: "too_long", Message: "The quantity is too long. Nothing was changed."})
	case errors.Is(err, shopping.ErrEmpty):
		return errResult(toolError{Code: "bad_input", Message: "The item name is empty."})
	case errors.Is(err, shopping.ErrBadCategory):
		return errResult(toolError{Code: "bad_input", Message: "Unknown department: use produce, bakery, meat, dairy, grocery, frozen or household."})
	case errors.Is(err, shopping.ErrOpReused):
		return errResult(toolError{Code: "bad_input", Message: "This request_id was used for something else, use a new one."})
	}
	return dbError()
}

// toolErr — готовый отказ, который откатывает транзакцию.
type toolErr struct{ toolError }

func (e *toolErr) Error() string { return e.Code }

func refuse(code, format string, a ...any) error {
	return &toolErr{toolError{Code: code, Message: fmt.Sprintf(format, a...)}}
}

// opID — номер операции из request_id: повтор того же запроса ничего не делает второй раз; другой запрос с тем же номером — другой.
func opID(w *who, requestID string, parts ...any) string {
	return "mcp:" + hashOf(append([]any{w.grantID, requestID}, parts...)...)[:48]
}

func badRequestID(id string) *mcp.CallToolResult {
	if id = strings.TrimSpace(id); id == "" || len(id) > 100 {
		return errResult(toolError{Code: "bad_input", Message: "request_id is required: a new random id for every new request, the same one when you repeat a request."})
	}
	return nil
}

type menuDaysInput struct {
	Days int `json:"days" jsonschema:"how many days from today, 1 to 7"`
}

type addItem struct {
	Item     string `json:"item" jsonschema:"product name, one product"`
	Quantity string `json:"quantity,omitempty" jsonschema:"how much: 1 l, 500 g, 2"`
	Merge    bool   `json:"merge,omitempty" jsonschema:"the product is already in the list: add this quantity to it (only if the user agreed)"`
}

type addItemsInput struct {
	Items     []addItem `json:"items" jsonschema:"1 to 30 products"`
	RequestID string    `json:"request_id" jsonschema:"a new random id for every new request; repeat the same id only when repeating the same request"`
}

type editItemInput struct {
	ID       uint    `json:"id"`
	Version  string  `json:"version" jsonschema:"from get_shopping_list"`
	Item     *string `json:"item,omitempty" jsonschema:"new name"`
	Quantity *string `json:"quantity,omitempty" jsonschema:"new quantity; empty — no quantity"`
	Category *string `json:"department,omitempty" jsonschema:"store department: produce, bakery, meat, dairy, grocery, frozen or household; the home remembers it for this product"`
}

type itemRef struct {
	ID      uint   `json:"id"`
	Version string `json:"version" jsonschema:"from get_shopping_list"`
}

type removeItemsInput struct {
	Items        []itemRef `json:"items" jsonschema:"1 to 30 items"`
	ConfirmToken string    `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
}

type addMenuInput struct {
	Days         int    `json:"days" jsonschema:"how many days from today, 1 to 7"`
	RequestID    string `json:"request_id" jsonschema:"a new random id for every new request; repeat the same id only when repeating the same request"`
	ConfirmToken string `json:"confirm_token,omitempty" jsonschema:"from needs_confirmation, after the user agreed"`
}

func badDays(n int) *mcp.CallToolResult {
	if n < 1 || n > shopping.MaxDays {
		return errResult(toolError{Code: "bad_input", Message: "days must be 1 to 7"})
	}
	return nil
}

// freshShopping — как экран покупок перед показом: заканчивает забытые походы, подстраивает список под меню.
// Тем же обработчиком, чтобы ничего из того, что он делает, не потерять.
func (s *srv) freshShopping(w *who) { _ = s.call(w, "GET", "/helper/api/shopping", nil, nil) }

// needsConfirmation — первый шаг: что будет и код на второй.
func (s *srv) needsConfirmation(w *who, tool string, args any, summary map[string]any, message string) *mcp.CallToolResult {
	summary["status"] = "needs_confirmation"
	summary["message"] = message + " Nothing has changed yet. Tell the user and, only after they agree, call again with the same parameters and confirm_token."
	summary["confirm_token"] = s.confirms.issue(w.grantID, tool, args, time.Now())
	summary["expires_in_minutes"] = int(confirmTTL / time.Minute)
	return jsonResult(summary)
}

var confirmationExpired = toolError{Code: "confirmation_expired", Message: "The confirmation is no longer valid or the parameters differ. Call without confirm_token to see the changes again."}

func (s *srv) addShoppingTools(reg *registry) {
	tool(reg, shoppingRights, &mcp.Tool{Name: "get_shopping_list", Annotations: readOnly("Shopping list"),
		Description: "The home's shopping list: what to buy and how much, what is already in a cart, and what is usually at home (not in the list). dishes_passed — items not bought whose dishes have all passed: they are not to buy, and leave by themselves at leaves_at (remove_shopping_items removes them now; to keep one, add it again with add_shopping_items). equipment (code, size in litres) — cookware for a cooking-ahead batch, not a product: once it is bought, the app asks whether to add it to the kitchen. Use ids and versions from here to edit or remove."},
		func(w *who, _ noInput) *mcp.CallToolResult {
			s.freshShopping(w)
			items, past, err := shopping.LiveAndPast(s.db, w.orgID, w.userID)
			if err != nil {
				return shopErr(err)
			}
			pantry, err := shopping.Pantry(s.db, w.orgID, items)
			if err != nil {
				return shopErr(err)
			}
			out := make([]shopItem, 0, len(items))
			for _, it := range items {
				out = append(out, s.shopItemView(w, it))
			}
			passed := make([]shopItem, 0, len(past))
			for _, it := range past {
				passed = append(passed, s.shopItemView(w, it))
			}
			return jsonResult(map[string]any{"items": out, "dishes_passed": passed, "usually_at_home": pantry})
		})

	tool(reg, shoppingRights, &mcp.Tool{Name: "get_menu_products", Annotations: readOnly("Products for the menu"),
		Description: "What add_menu_to_shopping would add for the menu of the next days, WITHOUT changing anything: new products, bigger quantities, what was bought today and what is usually at home. Days already in the list are counted again only for what changed there (changed_days: new or returned dishes, more servings) — add_menu_to_shopping adds that too. covered — products written into the list by hand that already cover the menu: the list keeps the bigger quantity, not the sum. Products are counted on the day they are cooked (a prep day included; parts and packs from the stock add nothing). A day with waiting_plan has no dishes yet: it waits for the week plan."},
		func(w *who, in menuDaysInput) *mcp.CallToolResult {
			if bad := badDays(in.Days); bad != nil {
				return bad
			}
			s.freshShopping(w)
			p, err := shopping.Preview(s.db, w.orgID, &w.userID, in.Days)
			if err != nil {
				return shopErr(err)
			}
			return jsonResult(s.menuProducts(w, p))
		})

	tool(reg, shoppingRights, &mcp.Tool{Name: "add_shopping_items", Annotations: writes("Add to the shopping list", false),
		Description: "Add products to the shopping list (up to 30). A product that is already there is not added twice: the answer says exists with its current quantity; ask the user and repeat it with merge."},
		func(w *who, in addItemsInput) *mcp.CallToolResult {
			if bad := badRequestID(in.RequestID); bad != nil {
				return bad
			}
			if len(in.Items) < 1 || len(in.Items) > maxAddItems {
				return errResult(toolError{Code: "bad_input", Message: "items: 1 to 30 products"})
			}
			out := []map[string]any{}
			err := shopping.Do(s.db, w.orgID, &w.userID, func(sh *shopping.Session) error {
				if len(sh.Items())+len(in.Items) > maxLiveItems {
					return refuse("list_full", "The list is too long (%d items at most). Nothing was added.", maxLiveItems)
				}
				for i, x := range in.Items {
					it, created, err := sh.Add(opID(w, in.RequestID, i, x), x.Item, x.Quantity, x.Merge)
					var exists *shopping.ExistsError
					switch {
					case errors.As(err, &exists):
						out = append(out, map[string]any{"status": "exists", "now": s.shopItemView(w, exists.Item)})
					case errors.Is(err, shopping.ErrEmpty):
						out = append(out, map[string]any{"status": "bad_input", "item": x.Item, "message": "the product name is empty"})
					case errors.Is(err, shopping.ErrNotFound):
						out = append(out, map[string]any{"status": "repeated", "item": x.Item})
					case err != nil:
						return err // сюда и too_long: сложенное количество не записано, всё откатываем
					case created:
						out = append(out, map[string]any{"status": "added", "now": s.shopItemView(w, it)})
					case x.Merge:
						out = append(out, map[string]any{"status": "merged", "now": s.shopItemView(w, it)})
					default:
						out = append(out, map[string]any{"status": "repeated", "now": s.shopItemView(w, it)})
					}
				}
				return nil
			})
			if err != nil {
				return shopErr(err)
			}
			return jsonResult(map[string]any{"items": out})
		})

	tool(reg, shoppingRights, &mcp.Tool{Name: "edit_shopping_item", Annotations: writes("Edit a shopping item", true),
		Description: "Change the name, the quantity or the store department of one item of the shopping list. Only the fields you pass change. A department the user picks is remembered by the home for this product."},
		func(w *who, in editItemInput) *mcp.CallToolResult {
			if in.Item == nil && in.Quantity == nil && in.Category == nil {
				return errResult(toolError{Code: "bad_input", Message: "Pass item, quantity or department."})
			}
			var out models.ShoppingListItem
			err := shopping.Do(s.db, w.orgID, &w.userID, func(sh *shopping.Session) error {
				if _, err := checkItem(sh, itemRef{in.ID, in.Version}); err != nil {
					return err
				}
				var err error
				if out, err = sh.Edit(in.ID, in.Item, in.Quantity); err != nil || in.Category == nil {
					return err
				}
				out, err = sh.SetCategory(in.ID, *in.Category)
				return err
			})
			if err != nil {
				return shopErr(err)
			}
			return jsonResult(s.shopItemView(w, out))
		})

	tool(reg, shoppingRights, &mcp.Tool{Name: "remove_shopping_items", Annotations: writes("Remove from the shopping list", true),
		Description: "Remove items from the shopping list (up to 30), all or nothing. More than 5 items: the first call only lists them and asks for confirmation. Removed items can't be restored."},
		func(w *who, in removeItemsInput) *mcp.CallToolResult {
			if len(in.Items) < 1 || len(in.Items) > maxAddItems {
				return errResult(toolError{Code: "bad_input", Message: "items: 1 to 30"})
			}
			seen := map[uint]bool{}
			for _, x := range in.Items {
				if seen[x.ID] {
					return errResult(toolError{Code: "bad_input", Message: "The same item is listed twice."})
				}
				seen[x.ID] = true
			}
			ask := len(in.Items) > askAboveDel
			if ask && in.ConfirmToken != "" && !s.confirms.take(in.ConfirmToken, w.grantID, "remove_shopping_items", in.Items, time.Now()) {
				return errResult(confirmationExpired)
			}
			names := []string{}
			err := shopping.Do(s.db, w.orgID, &w.userID, func(sh *shopping.Session) error {
				for _, x := range in.Items {
					it, err := checkItem(sh, x)
					if err != nil {
						return err
					}
					names = append(names, it.Item)
				}
				if ask && in.ConfirmToken == "" {
					return nil
				}
				for _, x := range in.Items {
					if err := sh.Delete(x.ID); err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				return shopErr(err)
			}
			if ask && in.ConfirmToken == "" {
				return s.needsConfirmation(w, "remove_shopping_items", in.Items, map[string]any{"will_remove": names},
					fmt.Sprintf("%d items will be removed from the shopping list; they can't be restored.", len(names)))
			}
			return jsonResult(map[string]any{"removed": names})
		})

	tool(reg, shoppingRights, &mcp.Tool{Name: "add_menu_to_shopping", Annotations: writes("Add the menu to the shopping list", false),
		Description: "Add products for the menu of the next days to the shopping list: days not in the list yet, and what changed in days already there (new or returned dishes, more servings). Never on your own: the first call changes nothing and returns needs_confirmation with what will be added (as get_menu_products); show it to the user and, only after they agree, call again with the same days and confirm_token."},
		func(w *who, in addMenuInput) *mcp.CallToolResult {
			if bad := badRequestID(in.RequestID); bad != nil {
				return bad
			}
			if bad := badDays(in.Days); bad != nil {
				return bad
			}
			op := opID(w, in.RequestID, "menu", in.Days)
			if days, ok, err := shopping.Collected(s.db, w.orgID, w.userID, op); err != nil {
				return shopErr(err)
			} else if ok { // повтор того же запроса
				return s.menuAdded(w, in.Days, days)
			}
			s.freshShopping(w)
			// Решение владелицы 21.12.2026: продукты меню — только после «да» человека.
			if in.ConfirmToken == "" {
				p, err := shopping.Preview(s.db, w.orgID, &w.userID, in.Days)
				if err != nil {
					return shopErr(err)
				}
				res := s.menuProducts(w, p)
				if len(p.NewDays) == 0 && len(p.Add) == 0 && len(p.More) == 0 {
					res["added_days"] = []string{}
					res["message"] = "Nothing to add: these days are already in the shopping list and nothing changed there."
					s.waitingNote(w, in.Days, res)
					return jsonResult(res)
				}
				return s.needsConfirmation(w, "add_menu_to_shopping", scoped{in.Days, previewHash(res)}, res,
					fmt.Sprintf("%d products will be added and %d will grow in the shopping list.", len(p.Add), len(p.More)))
			}
			if !s.confirms.valid(in.ConfirmToken, w.grantID, "add_menu_to_shopping", in.Days, time.Now()) {
				return errResult(confirmationExpired)
			}
			// Код привязан к тому, что человек увидел: перед добавлением план считается заново (в той же блокировке),
			// и если меню успело поменяться, ничего не добавляем и показываем новый список (проверка безопасности 21.12).
			var days []string
			var now *shopping.Plan
			err := shopping.Do(s.db, w.orgID, &w.userID, func(sh *shopping.Session) (err error) {
				days, now, err = sh.CollectSeen(op, time.Time{}, in.Days, func(p *shopping.Plan) bool {
					return s.confirms.take(in.ConfirmToken, w.grantID, "add_menu_to_shopping",
						scoped{in.Days, previewHash(s.menuProducts(w, p))}, time.Now())
				})
				return err
			})
			if errors.Is(err, shopping.ErrPlanChanged) {
				res := s.menuProducts(w, now)
				if len(now.NewDays) == 0 && len(now.Add) == 0 && len(now.More) == 0 {
					res["added_days"] = []string{}
					res["message"] = "The menu changed since the preview: now there is nothing to add. Nothing has changed in the list; tell the user."
					s.waitingNote(w, in.Days, res)
					return jsonResult(res)
				}
				return s.needsConfirmation(w, "add_menu_to_shopping", scoped{in.Days, previewHash(res)}, res,
					fmt.Sprintf("The menu changed since the preview: now %d products will be added and %d will grow in the shopping list.",
						len(now.Add), len(now.More)))
			}
			if err != nil {
				return shopErr(err)
			}
			return s.menuAdded(w, in.Days, days)
		})
}

// previewHash — отпечаток того, что человек увидел перед «да»: дни, новые и изменённые дни, что добавится,
// что вырастет и что покрыто ручным. Токен add_menu_to_shopping годится только для того же отпечатка.
func previewHash(res map[string]any) string {
	return hashOf(res["days"], res["new_days"], res["changed_days"], res["add"], res["more"], res["covered"])
}

// menuAdded — ответ add_menu_to_shopping после сбора (и на его повтор).
func (s *srv) menuAdded(w *who, n int, days []string) *mcp.CallToolResult {
	res := map[string]any{"added_days": orEmpty(days)}
	s.waitingNote(w, n, res)
	return jsonResult(res)
}

// waitingNote — дни, которые ждут план недели: блюд нет, добавлять нечего — добавят после утверждения плана.
func (s *srv) waitingNote(w *who, n int, res map[string]any) {
	waiting := []string{}
	for i, today := 0, s.today(w); i < n; i++ {
		if d := today.AddDate(0, 0, i); plans.Waiting(s.db, w.orgID, d) {
			waiting = append(waiting, d.Format(dateFmt))
		}
	}
	if len(waiting) > 0 {
		res["waiting_plan"] = waiting
		res["message"] = "Some days wait for the week plan and have no dishes yet: add their products after the plan is approved."
	}
}

// menuProducts — что меню добавит в список, словами для ИИ (get_menu_products и первый шаг add_menu_to_shopping).
func (s *srv) menuProducts(w *who, p *shopping.Plan) map[string]any {
	days := []map[string]any{}
	for _, d := range p.Days {
		v := map[string]any{"date": d.Date, "already_in_list": d.Added}
		if w.seesMenu() {
			v["dishes"] = d.Dishes
			v["meals"] = d.Meals // по еде и дню заготовки: продукты считаются в день, когда готовят
		}
		if d.Waiting {
			v["waiting_plan"] = true // блюд нет: день ждёт план недели
		}
		days = append(days, v)
	}
	add, more, covered := []map[string]any{}, []map[string]any{}, []map[string]any{}
	for _, x := range p.Add {
		add = append(add, map[string]any{"item": x.Item, "quantity": x.Quantity})
	}
	for _, x := range p.More {
		more = append(more, map[string]any{"item": x.Item, "from": quantity.Format(x.PrevParts), "to": quantity.Format(x.Parts)})
	}
	for _, x := range p.Covered {
		covered = append(covered, map[string]any{"item": x.Item, "by_hand": x.Manual, "menu_needs": x.Menu})
	}
	res := map[string]any{"days": days, "new_days": orEmpty(p.NewDays), "changed_days": orEmpty(p.ChangedDays), "add": add, "more": more,
		"covered": covered, "bought_today": orEmpty(p.Bought), "usually_at_home": orEmpty(p.Pantry)}
	if p.Empty != "" {
		res["empty"] = p.Empty // почему нечего добавить: no_meals, no_recipes, no_products, waiting_plan
	}
	return res
}

func orEmpty(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// checkItem — пункт есть, его не правили после чтения и он ни у кого не в корзине.
func checkItem(sh *shopping.Session, ref itemRef) (models.ShoppingListItem, error) {
	for _, it := range sh.Items() {
		if it.ID != ref.ID {
			continue
		}
		if it.Purchased {
			return it, refuse("taken", "“%s” is already in someone's cart. Nothing was changed.", it.Item)
		}
		if itemVersion(it) != ref.Version {
			return it, refuse("stale", "“%s” has changed since you read it (now: %s). Read the list again. Nothing was changed.", it.Item, strings.TrimSpace(it.Item+" "+it.Quantity))
		}
		return it, nil
	}
	return models.ShoppingListItem{}, refuse("not_found", "There is no item %d in the list. Nothing was changed.", ref.ID)
}
