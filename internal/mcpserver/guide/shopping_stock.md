# Shopping and stock

Shopping

- `get_shopping_list` shows what to buy. The list only gets shorter by itself, when a dish leaves the menu. New products are added only after the user's yes: `add_menu_to_shopping` for the menu, `add_shopping_items` for anything else.
- A line with `equipment` is cookware for a cooking-ahead batch, not a product. After it is bought, the app asks the user whether to add it to the kitchen.
- What is usually at home is in `get_pantry`. If the user asks what to cook from what they have, use `uses` in `find_recipes`.

Stock: packs in the freezer and the fridge

- `get_stock` shows packs with the date to eat them by. Offer first what must be eaten first.
- A pack with `for_recipe_id` is a base set aside for a dish of that meal; see the topic `bases`.
- `update_stock_item` with `to_meal` puts a pack into a meal; `eaten`, `left` and `discarded` tell what happened to it.
- `add_to_stock` puts in what is already cooked or bought. Don't add food that was only planned: the app adds it itself when the cooking is marked done.
- Food that was thawed in the fridge or stood out for more than 2 hours is not offered again.
