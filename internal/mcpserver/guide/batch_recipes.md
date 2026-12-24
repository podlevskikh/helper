# Cooking-ahead (batch) recipes

A batch recipe is a recipe of its own, with steps for the whole batch. An ordinary recipe multiplied by twelve is not enough: a bigger pot heats, browns and cools differently.

Rules

1. Read `get_kitchen_equipment` first. A pot is full at three quarters. If the batch doesn't fit, tell the user and offer the options; never make the batch smaller yourself.
2. Use only a published recipe with a link or one the family has already cooked and rated. Don't change proportions, temperatures or times silently: list what you changed.
3. Every number has a source: write it into `sources`. If you don't know a number, leave the field out. Don't put an average instead.
4. Litres and cooked weight are counted from the products minus what boils away, as a range. After the first cooking replace them with what the user weighed.
5. `active_min` is work with hands for the whole batch: trimming meat, washing the grinder, packing and the dishes are included.
6. Cooling: spread thick food in a layer of about 2 cm. It goes to the fridge within 2 hours (1 hour when the room is above 32 °C) and then to the freezer.
7. Vacuum sealing: freeze liquid and soft food first. Vacuum makes only the freezer term longer, not the fridge one.
8. Salt for adults is exact and moderate, 0.7–0.9 % of the weight of the whole dish, counting the salt in cheese and stock cubes. Never write "to taste". A toddler's portion is set aside before salt.
9. A pack is 2 servings unless the user says otherwise.
10. A new recipe starts with a small batch: eat a part, freeze a part and note how it is after thawing.
11. Show the user the recipe and the batch data before you save them, and check the numbers once more separately.

Where it goes

First save the recipe itself (`import_recipes`), then add `batch` with `update_recipe`. Ingredients stay for 1 serving. Storage terms are in the ordinary fields: `fridge_days`, `freezer_months`, `freezer_months_vacuum`.

The numbers below show the format; they are not data of a real dish.

```json batch
{
  "kind": "base",
  "default": 12,
  "min": 8,
  "max": 12,
  "pack_servings": 2,
  "vessels": [{"code": "pot", "count": 1, "l_per_serving": 0.45, "swap": "two smaller pots"}],
  "prep_min": 40,
  "cook_min": 120,
  "total_min": 180,
  "active_min": 60,
  "cooling_min": 90,
  "weight_g": [2800, 3200],
  "pack_g": [460, 530],
  "packing": {"weigh": "Weigh the pot with the sauce", "cool": "Cool in a 2 cm layer", "pack": "2 servings in a bag", "store": "Freeze flat", "vacuum": "Freeze first, then seal"},
  "label_note": "no salt",
  "reheat": "Heat over low heat until it boils through.",
  "sources": {"active_min": "timed at home", "cook_min": "the recipe by the link"}
}
```

- `kind`: `base` (other dishes are made from it), `ready` (a finished dish), `semi` (half-made, cooked on the day).
- `default` is the number of servings in the batch and all the numbers belong to it. It must fit into 12 packs.
- `vessels` accept stove and oven cookware except the oven itself: `l_per_serving` for pot and saute_pan, `g_per_serving` for pan and tray, `servings_per_form` for deep_dish, round_dish and loaf_dish, `pieces_per_serving` for muffin_pan.
- `label_note` has up to 60 characters.
