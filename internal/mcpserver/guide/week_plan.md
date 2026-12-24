# Week plan

1. `get_kitchen_rules`: `autoplan` shows whether the app plans the weeks. `approve_auto` false means that only the user approves a plan; true means the app approves it itself at the set time if nobody did.
2. `get_week_plan` gives the draft and the approved plan of a week.
   - `slots`: meals with dishes and where the food comes from.
   - `preps`: cooking-ahead days with their dishes.
   - `reasons` and `warnings` are codes. `no_kitchen_match`: the place is empty because the kitchen has nothing to cook the fitting recipes with, `hidden` of them. Offer to check the kitchen equipment or to choose another dish.
3. `build_week_plan` builds a draft. It changes nothing in the days.
4. `edit_week_plan` replaces or pins one dish. If the answer has `missing`, the new dish needs equipment the kitchen doesn't have: it is set anyway, tell the user.
5. Show the user the menu and the cooking-ahead days. `approve_week_plan` only after they agree. The menu comes first, shopping after it.
6. Approving never adds products to the shopping list. Offer `get_menu_products` and add with `add_menu_to_shopping` after a yes.

For one day use `swap_dish` or `set_menu`: they also show `missing`. In `get_menu` a meal with `empty_reason` `no_kitchen_match` has no dish for the same reason.
