# Kitchen equipment

`get_kitchen_equipment` shows what the home has. It decides which recipes the app picks by itself and whether a cooking-ahead batch fits the pots.

Three different answers

- a number or true: the home has it;
- 0 or false: the home doesn't have it;
- null: nobody has answered. This is not a no. Ask the user.

`items` lists appliances and small tools. Once at least one of its group is marked, the unmarked ones of that group count as absent.

Asking and changing

1. If `filled` is false or the answer you need is null, ask the user in plain words: which pots and pans, how many litres the largest pot holds, whether there is an oven, a blender, a vacuum sealer. Never guess from the recipes the family cooks.
2. Repeat what you understood and wait for a yes.
3. Call `set_kitchen_equipment` with only the fields the user spoke about. The rest stays. `items` is replaced as a whole: read the old list first and pass it with the change. To set a field back to unknown, name it in `clear`.
4. The answer shows `hidden`: how many recipes the app leaves out of its own choice, before and after. `recheck` lists the planned cooking-ahead batches the change concerns; `to` is the quantity that would fit now, null means it stays the same.
5. Quantities don't change by themselves. Show the user the `recheck` lines that have `to` and, if they agree, call `update_prep` with action `recalculate` and `cook_ids`.

Codes for `needs` and vessels

- stove: `pan`, `saute_pan`, `pot`
- oven: `oven`, `tray`, `deep_dish`, `round_dish`, `loaf_dish`, `muffin_pan`
- appliances: `slow_cooker`, `meat_grinder`, `hand_blender`, `blender`, `food_processor`, `mixer`, `air_fryer`, `waffle_maker`, `microwave`, `dishwasher`, `scale`, `food_thermometer`, `vacuum_sealer`
- small tools: `whisk`, `steamer`, `colander`, `grater`, `freezer_trays`

`hand_blender` is the immersion one, `blender` has a jug: one doesn't replace the other unless the recipe's step allows both. Raw meat is minced with a meat grinder or a food processor, not a blender.
