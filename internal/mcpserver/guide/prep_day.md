# A cooking-ahead day

Find the day in `get_day` (`prep`) or in `preps` of `get_week_plan`, and read it with `get_prep` by `task_id`.

What to look at in each cooking

- `packs`, `pack_servings`, `place`: how much goes into the freezer or the fridge. Parts for meals are in `parts`.
- `missing`: equipment the kitchen has nothing for.
- `fit`: `ok`; `pot_small`: it doesn't fit the largest pot; `rounds`: too many rounds in the pan, trays or forms; `missing`. `holds` is how many servings fit. null means the recipe has no batch data, so we don't know. `assumed` true means the kitchen isn't filled in and ordinary cookware was taken: ask the user what they have.

If it doesn't fit

Tell the user what doesn't fit and offer the `options`, all of them. Don't choose for the user and don't shrink the batch silently. Then call `update_prep` with action `fit_choice`, `cook_id` and `choice`:

- `reduce`: as many servings as fit; the quantity changes;
- `two_pots`: the same quantity in two pots;
- `buy_pot`: a pot of `size` litres goes to the shopping list (`item`, `quantity`, `request_id`). The batch stays as it is; the shopping list must be allowed for this connection;
- `keep`: leave it as it is.

Other changes, all with `update_prep`

- `set_quantity`: `cook_id` with `packs`, `pack_servings` or `place`;
- `add_cook`, `remove_cook`, `done`, `undo_done`;
- `recalculate`: `cook_ids`, after the kitchen equipment has changed;
- `move`: `task_id`, `date` and, if the user wants, `time`. Open days are in `get_prep` with `days` true. A closed day has a `reason`: `passed`, `day_off`, `after_meal`, `has_prep`;
- `cancel_day`: `task_id`. It always asks for confirmation. The meals that waited for the food get other dishes, and their products are not added to the shopping list by themselves: offer `add_menu_to_shopping`.

In an approved week the changes of quantity and day come back with `needs_confirmation` first.

Example from start to finish

1. The user wants to cook a sauce for the freezer. `get_kitchen_equipment`: the largest pot is not filled in. Ask. The user says 5 litres; confirm and call `set_kitchen_equipment` with `max_pot_l` 5 and `pots` 1.
2. `find_recipes` with `make_ahead` true; the user chooses the sauce. `get_recipe` shows `batch`: 12 servings.
3. `get_prep` for the day, then `update_prep` `add_cook` with 6 packs of 2 servings.
4. The answer has `fit` `pot_small`, `holds` 8. Say: "12 servings don't fit a 5-litre pot, 8 do. Cook 8, cook in two pots, buy a bigger pot or leave it?"
5. The user chooses 8: `fit_choice` with `reduce`. In an approved week confirm once more.
6. Plans change: `get_prep` with `days` true, offer the open days, then `move`.
7. The user decides not to cook at all: `cancel_day`, show what will change, and repeat with `confirm_token` after the yes.
