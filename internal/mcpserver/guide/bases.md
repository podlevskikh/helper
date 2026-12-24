# Dishes made from a base

A base is a batch recipe with `kind` `base`, for example a sauce. Another recipe of the home can say how it is put together from that base: `made_from`. The recipe keeps its full version too, for days when there is no base.

Before you link

1. The base is a recipe of this home and has `batch` with kind `base`. A base is not made from another base.
2. Read both recipes with `get_recipe`. In `replaces` write the products of the dish that the base gives, exactly as they are named in its ingredients.
3. Show the user the short steps and the minutes, then save with `update_recipe`.

The numbers show the format; `base_recipe_id` is the id of a recipe of the home.

```json made_from
{
  "base_recipe_id": 1,
  "servings": 1,
  "replaces": ["Beef shoulder", "Canned tomatoes"],
  "active_min": 10,
  "total_min": 25,
  "steps": "1. Boil the pasta.\n2. Heat the sauce until it boils through.\n3. Mix.",
  "reheat": "Heat over low heat until it boils through.",
  "needs": []
}
```

- `servings`: how many servings of the base go into one serving of the dish, 0.5 to 4.
- `needs` here are only for putting the dish together; the recipe's own `needs` are for cooking it from scratch.

In `get_recipe`, `base_recipe` is the base of the dish, null if the link doesn't work now (the base was removed or is no longer a base). `used_in` lists the dishes made from a base.

How it works in the menu

- The dish stays in the meal under its own name. If there are enough packs of the base, the app sets them aside by itself: earlier meals first, packs with the nearest date first. All or nothing: when the packs are not enough, the dish is cooked in full.
- In `get_menu` and `get_day` the meal then has `bases`: `for_recipe_id` is the dish, `packs` and `servings` say how much is set aside, `place` where it is, `steps` how to put the dish together and `active_min` how long it takes. The products in `replaces` are not needed. With `planned` true the base is still to be cooked on `prep_date`.
- In `get_stock` such a pack has the meal and `for_recipe_id`. If the user eats it, throws it out or gives it to another meal, the app looks for other packs for the dish.
- If the base is lost after its dish went to the shopping list, the products of the full dish are not added by themselves: offer `add_menu_to_shopping`.
- The app never puts a base into the menu as a dish by itself. The user can.
