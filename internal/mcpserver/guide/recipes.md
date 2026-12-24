# Recipes

Adding recipes

1. Call `list_dish_types` and `find_recipes` to see what is there already.
2. Write the recipes in the format of `get_recipe_template`, for 1 serving.
3. Check them with `preview_recipe_import`. Fix the errors and tell the user briefly: new, duplicates, what the kitchen lacks (`missing`).
4. Call `import_recipes` after the user agrees. `undo_recipe_import` takes the import back within 24 hours.

Offer real recipes: published ones with a link (`source_url`) or those the family already has. Don't make up a recipe and don't quietly change its proportions, temperatures or times. List every substitution for the user.

What a recipe needs

- `needs` are groups of equipment codes. Every group is needed; inside a group any item will do. A waffle recipe with a blended batter: `[["waffle_maker"],["hand_blender","blender","food_processor"]]`.
- `null` means nobody has checked the recipe. `[]` means it was checked and needs nothing special.
- Take needs from the recipe's own steps. Don't list an ordinary pot, pan, knife or whisk. If the steps don't say, leave the recipe unchecked.
- `missing` lists the groups this kitchen has nothing for. The app doesn't pick such a recipe itself, but the user may still put it into the menu. The recipe is not removed.
- To find them: `find_recipes` with `missing_in_kitchen`, `needs_unchecked` or `needs` (a code). To mark many recipes: `update_recipes`, up to 100 at a time; the fields you don't pass stay as they are.
- `needs`, `batch` and `made_from` are replaced as a whole. To remove one, pass `clear_needs`, `clear_batch` or `clear_made_from`: null changes nothing.

Before you change a recipe, read it with `get_recipe`.
