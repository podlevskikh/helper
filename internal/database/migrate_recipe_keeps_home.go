package database

import (
	"log"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/recipeterms"
)

// Разметка рецептов дома владелицы (SVC-05): сколько дней блюдо держит вкус (keeps_days, NEW-01) и штук в порции
// (pieces_per_serving, NEW-05). Разобрал повар по включённым рецептам 18.12.2026, спорные она проверяет по списку
// docs/заготовки/разметка-рецептов.md. Шаг 2026-12-recipe-keeps уже поставил всем оценку по классу блюда; здесь
// её дом получает ручную разметку поверх.
//
// Правки — только по id рецепта и только в её доме: рецепт другого дома с тем же id не трогаем. То, что человек
// уже поставил сам (keeps_source = manual, штуки не пустые), не перетираем. updated_at не меняем: «Изменено» в
// карточке — про людей.

// ownerHomeOrgID — дом владелицы на проде.
const ownerHomeOrgID = 7

// homeRecipeMark — разметка одного рецепта: days — keeps_days (0 — к столу, 1 — на завтра, 2 — до послезавтра,
// 3 — 2–3 дня), pieces — штук в порции (0 — блюдо не штучное, не ставим).
type homeRecipeMark struct {
	id     uint
	days   int
	pieces int
}

var ownerHomeMarks = []homeRecipeMark{
	{605, 0, 0},  // Shakshuka (eggs poached in spiced tomato sauce)
	{614, 1, 5},  // Spinach Pancakes with Guacamole Sauce
	{615, 0, 0},  // Guacamole Toast with Shrimp
	{616, 0, 0},  // Mexican Baked Eggs
	{617, 0, 0},  // Egg Salad and Guacamole Sandwich
	{618, 0, 0},  // Fish Quesadilla
	{621, 0, 0},  // Oat Pancake with Cream Cheese and Tomatoes
	{622, 1, 0},  // Zucchini and Cheddar Frittata
	{629, 1, 0},  // Broccoli Fritters
	{633, 0, 0},  // Cheesy Oatmeal
	{641, 0, 0},  // Broccoli and Cheese Souffle
	{647, 1, 0},  // Zucchini Fritters with Cheese, Garlic and Herbs
	{648, 1, 0},  // Zucchini Crepes
	{649, 1, 0},  // Vegetable Frittata
	{656, 1, 0},  // Baked Chicken Breast with Vegetable Sauté and Tzatziki
	{718, 1, 0},  // Chicken and Celery Salad
	{722, 0, 0},  // Smoked Chicken Salad with Kiwi Sauce
	{725, 3, 0},  // Turkey Pot Roast with Mushrooms and Mashed Potatoes
	{726, 1, 0},  // Turkey Skewers in Soy-Sesame Marinade with Asian Cucumbers
	{735, 1, 0},  // Quick Skillet Zucchini and Yogurt Bake
	{737, 1, 0},  // Turkey Ham and Cheese Fritters
	{740, 2, 0},  // Pumpkin and Yogurt Waffles with Rice Flour
	{744, 1, 0},  // Perfect Draniki (potato pancakes)
	{747, 0, 0},  // Chicken and Baba Ganoush (Eggplant Dip) Sandwich
	{748, 1, 0},  // Greek Bowl
	{749, 0, 0},  // Green Bulgur with Salmon
	{754, 3, 0},  // Chicken and Pea Bake with Spiced Quinoa and Zucchini
	{756, 3, 0},  // Baked Turkey and Eggplant Loaf with Mint Couscous and Tza…
	{762, 0, 0},  // Chicken and Vegetable Burrito
	{765, 1, 0},  // Cauliflower Pilaf with Roast Beef and Quinoa with Mushrooms
	{769, 3, 0},  // Zucchini Lasagna with Beef
	{777, 1, 1},  // Oat-Crusted Chicken Schnitzels with Vegetable Sauté and R…
	{781, 3, 0},  // Turkey Meatballs with Feta, Spinach and Mint
	{782, 3, 0},  // Lemon-Rosemary Chicken with Roasted Root Vegetables and T…
	{786, 1, 0},  // Turkey Skewers with Sage and Spiced Quinoa with Zucchini
	{794, 0, 0},  // Pesto Shrimp Pasta with Burst Cherry Tomatoes
	{797, 3, 0},  // Chicken Thighs with Indian-Style Vegetables
	{800, 0, 0},  // Chicken Sandwich in Spiced Yogurt
	{803, 1, 0},  // Egg Burger with Homemade Baked Chicken Ham
	{804, 0, 0},  // Sicilian Tuna Pasta
	{812, 3, 0},  // Beef with Pumpkin
	{821, 0, 0},  // Baked Trout with Spinach, Spiced Quinoa and Zucchini
	{822, 3, 0},  // Turkey Cutlets in Mushroom Sauce with Vegetable Sauté
	{823, 0, 0},  // Udon with Chicken and Vegetables
	{824, 3, 0},  // Turkey and Spinach Lasagna (Lazy Cannelloni)
	{826, 3, 0},  // Beef Stroganoff with Mashed Potatoes
	{833, 3, 0},  // Cauliflower Chakhokhbili with Bulgur
	{835, 3, 0},  // Beef Stew with Beans (Zharkoe)
	{836, 1, 0},  // Spiced Turkey Shashlik (Skewers) with Biryani Rice and Tu…
	{838, 0, 0},  // Shrimp Paella with Ratatouille
	{839, 3, 0},  // Sheet Pan Smoked Paprika Chicken with Chickpeas and Carrots
	{848, 1, 0},  // Tender Baked Chicken Fillet with Spiced Quinoa and Zucchini
	{860, 0, 0},  // Asian-Style Shrimp with Spiced Biryani Rice
	{865, 0, 0},  // Wok with Chicken, Vegetables and Udon, Asian Cucumbers
	{868, 0, 0},  // Bean and Salmon Bake with Ratatouille
	{886, 2, 0},  // Oat waffles
	{889, 1, 0},  // Chicken with quinoa and grilled vegetables
	{891, 3, 2},  // Turkey patties with buckwheat
	{892, 3, 0},  // Slow-braised beef in tomato
	{896, 3, 0},  // Beef Stew with Pumpkin
	{897, 3, 0},  // Village-style potato bake
	{899, 0, 0},  // Salad with pan-fried prawns and parmesan
	{905, 1, 0},  // Pasta Bolognese with zucchini
	{906, 0, 0},  // One-Pan Roasted Salmon with Broccoli, Potatoes and Chive-…
	{907, 3, 0},  // Beef Plov with Carrots and Whole Garlic
	{908, 3, 0},  // Buckwheat with beef and mushrooms
	{909, 3, 0},  // Turkey with chickpeas, pumpkin and spinach, with couscous
	{910, 1, 0},  // Baked chicken orzo with lemon, spinach and feta
	{913, 1, 0},  // Chicken breast with buckwheat and braised zucchini
	{1011, 3, 0}, // Beans and Greens with Turkey
	{1051, 3, 0}, // Sheet Pan Beef Meatballs, Brussels Sprouts, and Pumpkin w…
	{1056, 3, 0}, // Broccoli Cheddar Cheese Egg Cups
	{1064, 0, 0}, // Pan-Seared Salmon with Green Sauce + Lemony Potatoes
	{1065, 0, 0}, // Salmon with Almond Crust + Lemony Broccoli
	{1066, 0, 0}, // Salmon and Broccoli Sheet Pan Dinner
	{1068, 0, 0}, // Salmon with Citrus + Broccoli
	{1069, 0, 0}, // Salmon with Green Sauce + Lemony Cauliflower
	{1085, 1, 0}, // Chicken Piccata
	{1087, 1, 0}, // Chicken and Veggie Sesame Stir-Fry
	{1092, 3, 0}, // Turkey Apple Meatballs + Lemony Spinach
	{1113, 0, 0}, // Orange-Glazed Salmon + Broccoli
	{1114, 0, 0}, // Salmon Baked with Garlic Butter Tomatoes
	{1125, 3, 0}, // Coconut Chicken and Pumpkin Curry
	{1158, 0, 0}, // Banana + Greek Yogurt
	{1161, 0, 0}, // Cheese + Cucumber
	{1162, 0, 0}, // Berries + Greek Yogurt
	{1163, 0, 0}, // Hummus + Cucumber + Rice Cake
	{1164, 1, 0}, // Boiled Egg + Cucumber
	{1165, 0, 0}, // Mango + Greek Yogurt
	{1166, 0, 0}, // Peanut Butter Toast + Banana
	{1168, 0, 0}, // Mandarin + Cheese
	{1169, 0, 0}, // Kiwi + Greek Yogurt
	{1170, 3, 0}, // Томлёная индейка
	{1171, 0, 0}, // Лимонная куриная грудка с пастой
	{1174, 1, 0}, // Паста болоньезе с кабачком и морковью
	{1175, 3, 0}, // Запеканка с курицей и грибами
	{1176, 0, 0}, // Toast Fingers with Cucumber Yogurt Dip
	{1177, 0, 0}, // Pasta with Yogurt-Parmesan Sauce and Peas
	{1178, 3, 6}, // Mini Zucchini Pancakes with Yogurt Dip
	{1179, 3, 0}, // Mediterranean Chicken Bake with Chickpeas, Olives and Art…
	{1180, 3, 0}, // Keema Matar: Spiced Beef with Peas, Pita and Cucumber
	{1181, 3, 0}, // Stuffed Zucchini Boats with Beef, Tomato Sauce and Cheese
	{1182, 1, 0}, // Salade Niçoise with Canned Tuna, Potatoes, Green Beans an…
	{1183, 3, 0}, // Chicken and Kale Soup with White Beans
	{1184, 0, 0}, // Shrimp Fried Rice with Egg, Peas and Carrots
	{1185, 1, 2}, // Breakfast Burritos with Sweet Potato Hash, Black Beans an…
	{1186, 1, 0}, // Country Breakfast Bowls with Roasted Potatoes, Scrambled …
	{1187, 3, 3}, // Egg Muffins with Spinach, Tomato, Corn and Feta
	{1188, 0, 0}, // Turkish Eggs (Cilbir) with Garlic Yogurt and Spiced Butter
	{1189, 0, 0}, // Guacamole Toast with Fried Eggs
	{1190, 3, 0}, // Savory Cheddar and Green Onion Waffles with Sour Cream
	{1191, 0, 0}, // Green Shakshuka with Brussels Sprouts, Kale, Spinach and …
	{1192, 0, 0}, // Smoky White Bean Shakshuka with Feta
	{1193, 1, 0}, // Kasha Bowls with Browned Champignons, Onion, Fried Egg an…
	{1194, 0, 0}, // Savory Parmesan Oatmeal with Champignons, Spinach and Fri…
	{1195, 0, 0}, // Creamy Pesto Pasta with Chicken and Broccoli
	{1196, 0, 0}, // Shrimp Saganaki with Tomatoes and Feta
	{1197, 3, 0}, // Creamy Beef and Spinach Pasta Bake
	{1198, 0, 0}, // Teriyaki Salmon with Steamed Rice and Broccoli
	{1199, 1, 0}, // Beef Bulgogi Bowl with Rice and Sesame Spinach
	{1200, 0, 0}, // Shrimp Lo Mein with Carrot and Zucchini
	{1201, 3, 2}, // Beef and Bean Enchiladas with Homemade Red Sauce
	{1202, 1, 0}, // Sheet Pan Garlic Herb Butter Chicken with Potatoes and Gr…
	{1203, 3, 2}, // Chicken and Beef Kotlety (Pozharsky-Style) with Dill and …
	{1204, 3, 4}, // Beef Kofta Tray Bake with Red Onion, Zucchini and Tahini …
	{1205, 0, 0}, // Pan-Fried Salmon with Pesto-Dressed Potatoes, Green Beans…
	{1206, 0, 0}, // One-Pot Salmon with Spinach, Cherry Tomatoes and Orzo
	{1207, 3, 0}, // Mujadara with Bulgur, Crispy Onions and Shirazi Salad
	{1208, 0, 0}, // Pan-Seared Salmon with Lentils and Swiss Chard
	{1209, 3, 0}, // Beef Stroganoff with Champignons and Buckwheat
	{1210, 0, 0}, // Soba Noodle Salad with Honey-Sesame Dressing, Eggs and Ve…
	{1211, 3, 0}, // Green Moong Dal (Whole Mung Bean Curry) with Pita
	{1212, 1, 0}, // Arayes: Beef-Stuffed Crispy Pita with Tahini Sauce
	{1213, 3, 2}, // Zucchini and Cheese Waffles with Soft-Boiled Eggs and Tom…
	{1214, 3, 2}, // Crispy Potato and Cheddar Waffles with Fried Eggs and Rocket
	{1215, 3, 2}, // Turkey Ham and Cheese Waffles with Tomato and Cucumber Salad
	{1217, 3, 2}, // Cheddar-Chive Cornmeal Waffles with Fried Eggs and Sour C…
	{1218, 2, 2}, // Buckwheat Waffles with Mushrooms, Eggs and Sour Cream
}

// markHomeKeeps — keeps_days из разметки в доме org, источник manual. Повторный запуск ничего не меняет: размеченное
// уже manual и пропускается.
func markHomeKeeps(tx *gorm.DB, org uint, marks []homeRecipeMark) error {
	var n int64
	for _, m := range marks {
		res := tx.Exec(`UPDATE recipes SET keeps_days = ?, keeps_source = ?
			WHERE id = ? AND organization_id = ? AND keeps_source <> ?`,
			m.days, recipeterms.Manual, m.id, org, recipeterms.Manual)
		if res.Error != nil {
			return res.Error
		}
		n += res.RowsAffected
	}
	log.Printf("recipe keeps: org %d, marked %d of %d", org, n, len(marks))
	return nil
}

// markHomePieces — штук в порции у штучных блюд из разметки в доме org, только где штуки ещё не заданы.
func markHomePieces(tx *gorm.DB, org uint, marks []homeRecipeMark) error {
	var n, want int64
	for _, m := range marks {
		if m.pieces <= 0 {
			continue
		}
		want++
		res := tx.Exec(`UPDATE recipes SET pieces_per_serving = ?
			WHERE id = ? AND organization_id = ? AND pieces_per_serving IS NULL`, m.pieces, m.id, org)
		if res.Error != nil {
			return res.Error
		}
		n += res.RowsAffected
	}
	log.Printf("recipe pieces: org %d, marked %d of %d", org, n, want)
	return nil
}
