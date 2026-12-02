package recipeimport

import "testing"

// RIMP-14: «Сейчас готовим: да/нет» — рецепт сразу в ротации или выключен. Без строки — да.
func TestParseCookingNow(t *testing.T) {
	text := `## Торт
Тип: Десерт
Ккал: 450 · Сейчас готовим: нет
Ингредиенты:
Мука — 50 г

## Pancakes
Cooking now: Yes
Ingredients:
Flour — 50 g

## Суп
Ингредиенты:
Свёкла — 80 г
Как готовить:
Готовим: свёклу натереть.

## Сало
В меню: не готовим
Ингредиенты:
Сало — 30 г

## Пирог
Сейчас готовим: может быть
Ингредиенты:
Мука — 50 г
`
	items := Parse(text)
	if len(items) != 5 {
		t.Fatalf("рецептов: %d %+v", len(items), items)
	}
	want := []struct {
		on, set, ok bool
	}{{false, true, true}, {true, true, true}, {true, false, true}, {false, true, true}, {true, false, false}}
	for i, w := range want {
		it := items[i]
		if it.CookingNow != w.on || it.CookingSet != w.set || it.OK() != w.ok {
			t.Fatalf("%s: cooking_now=%v set=%v ok=%v, ждали %+v (%+v)", it.Name, it.CookingNow, it.CookingSet, it.OK(), w, it.Errors)
		}
	}
	if items[0].Kcal != 450 || items[0].DishType != "Десерт" {
		t.Fatalf("строка с «·» разобрана не вся: %+v", items[0])
	}
	if items[2].Instructions != "Готовим: свёклу натереть." {
		t.Fatalf("«Готовим:» в шагах — не подпись: %q", items[2].Instructions)
	}
	if e := items[4].Errors; len(e) != 1 || e[0].Code != ErrBadValue || e[0].Field != "cooking_now" || e[0].Value != "может быть" {
		t.Fatalf("непонятное значение: %+v", e)
	}
}

func TestYesNo(t *testing.T) {
	for v, want := range map[string]bool{"да": true, "Да.": true, "YES": true, "1": true, "нет": false, "No": false,
		"не готовим": false, "Сейчас не готовим": false, "off": false, "**нет**": false} {
		if on, ok := YesNo(v); !ok || on != want {
			t.Fatalf("%q → %v %v", v, on, ok)
		}
	}
	for _, v := range []string{"", "может быть", "иногда"} {
		if _, ok := YesNo(v); ok {
			t.Fatalf("%q понят как да/нет", v)
		}
	}
}

func TestParseCSVCookingNow(t *testing.T) {
	rows, err := ParseCSV([]byte("Название;Тип блюда;Ингредиенты;Сейчас готовим\nТорт;Десерт;Мука — 50 г;нет\nСуп;Обед;Свёкла — 80 г;\nПирог;Десерт;Мука — 50 г;иногда\n"))
	if err != nil || len(rows) != 3 {
		t.Fatalf("таблица: %v %+v", err, rows)
	}
	if !rows[0].OK || rows[0].Item.CookingNow || !rows[1].OK || !rows[1].Item.CookingNow || rows[2].OK {
		t.Fatalf("столбец «Сейчас готовим»: %+v", rows)
	}
}
