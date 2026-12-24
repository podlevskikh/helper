# Errors

An error is `{"code", "message", "retry", "details"}`. Tell the user the reason in their words and what else is possible. Repeat the same call only if `retry` is true.

| Code | What to do |
|---|---|
| `no_access` | The connection has no right to this part. The user can allow it in the app, AI apps |
| `no_permission` | The user's role doesn't allow it. An admin of the home can do it |
| `read_only` | The home can only be read now. Say so, don't repeat |
| `not_found` | There is no such thing in this home. Read the list again and take the id from there |
| `stale` | It changed after you read it. Read it again, check that the request still makes sense |
| `version_conflict` | The plan changed. Read `get_week_plan` again |
| `confirmation_expired` | Call without `confirm_token`, show the changes again and ask again |
| `bad_input` | Fix the parameter named in the message |
| `bad_equipment` | `details.field` is the wrong field, `details.codes` are the known codes. Don't replace the user's item with a similar one: ask |
| `bad_needs` | An unknown code. Choose from `details.codes` or leave the recipe unchecked |
| `bad_batch` | `details.field` is wrong. If you don't know the number, leave the field out |
| `bad_made_from` | `details.field` is wrong. Check the base and the names in `replaces` with `get_recipe` |
| `bad_parts` | The quantity isn't possible: up to 12 packs and parts in one cooking |
| `fit_changed` | The cookware or the quantity changed. Read `get_prep` and offer the options again |
| `answered` | The cooking is already marked, its quantity stays |
| `already_done` | Something is already cooked or marked. The day can't be moved or cancelled |
| `day_closed` | `details.reason` says why. Offer the open days from `get_prep` with `days` true |
| `op_reused` | Use a new `request_id` |
| `prep_link_off` | Not available for this home yet |
| `autoplan_off` | The week plan is off. Offer to turn it on with `set_kitchen_rules` |
| `rate_limited`, `daily_limit` | Too many changes. Wait, don't split the request to get around the limit |
| `busy`, `in_progress` | Another change is going on. Check what is there before repeating |
| `server_error` | Something broke on our side. Try later; first check whether the change was made |
