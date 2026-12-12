package plans

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/clock"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/weekplan"
)

// Проверка планов недели перед релизом (scripts/release-check.sh → cmd/plancheck, кейс MIG-09 во фронте).
// 12.12.2026 чистка убранных рецептов (recipestore.SweepRemoved) заменила их только в днях, а в плане недели рецепт
// остался: «Заменить» в проверке меню падала на Validate (plan_invalid, 500). Тесты и смоук этого не видели: они не
// правят планы, которые лежали в базе до миграции. Audit проверяет каждый такой план тем же путём, что правка.

// Problem — план, который не править и не утвердить. Только номера (дом, план, слот, рецепт): ни названий, ни имён —
// вывод идёт в лог проверки.
type Problem struct {
	Org    uint
	Plan   uint
	Week   time.Time
	State  string
	Reason string
}

func (p Problem) String() string {
	plan := "план"
	if p.Plan != 0 {
		plan = fmt.Sprintf("план %d", p.Plan)
	}
	return fmt.Sprintf("дом %d, %s (%s, неделя %s): %s", p.Org, plan, p.State, p.Week.Format(dateFormat), p.Reason)
}

// Audit — планы дома (черновик и утверждённый) с текущей недели:
//   - в слотах с завтрашнего дня нет рецептов не из дома (убранных или удалённых): чистка обязана их заменить;
//   - план на свежем входе проходит ту же проверку, что при правке и утверждении: weekplan.Replan без изменённых слотов
//     (всё остаётся как было) и weekplan.Validate;
//   - настоящие «Снять» в слоте и утверждение черновика (tryEdit) не падают ошибкой, которая у клиента — 500.
//
// Ничего не пишет: пробные правки — в транзакции, которая откатывается. checked — сколько планов проверено.
func Audit(db *gorm.DB, org uint) (checked int, out []Problem, err error) {
	today := clock.OrgToday(db, org)
	from := today.AddDate(0, 0, 1) // с завтра убранный рецепт уходит из меню (как ReplaceGone): сегодня не меняется
	rows, err := plansFrom(db, org, today)
	if err != nil {
		return 0, nil, err
	}
	active := activeRecipes(db, org)
	for _, row := range rows {
		p, err := Load(db, org, row.ID)
		if err != nil {
			return checked, out, err
		}
		checked++
		bad := func(format string, args ...any) {
			out = append(out, Problem{Org: org, Plan: row.ID, Week: row.Week, State: row.State, Reason: fmt.Sprintf(format, args...)})
		}
		gone := p.goneKeys(active, from)
		if len(gone) > 0 {
			ids := make([]uint, 0, len(gone))
			for _, k := range gone {
				ids = append(ids, p.slotPlan(k).RecipeID)
			}
			var kept []uint // строка рецепта ещё есть (убран), иначе удалён
			if err := db.Model(&models.Recipe{}).Where("id IN ? AND organization_id = ?", ids, org).Pluck("id", &kept).Error; err != nil {
				return checked, out, err
			}
			for i, k := range gone {
				how := "удалён"
				if contains(kept, ids[i]) {
					how = "убран из дома"
				}
				bad("слот %s: рецепт %d %s", k, ids[i], how)
			}
		}
		g, err := gather(db, org, p.Row.Week, p.Row.Version+1, pinsOf(p), nil)
		if err != nil {
			return checked, out, err
		}
		core := weekplan.Replan(p.Core, g.in, weekplan.SlotKey{})
		if verr := weekplan.Validate(g.in, core); verr != nil {
			bad("правка упадёт (plan_invalid): %s", oneLine(verr))
		}
		if reason := tryEdit(db, org, p); reason != "" {
			bad("%s", reason)
		}
	}
	return checked, out, nil
}

// answered — ошибки, на которые клиент получает понятный ответ (400, 404, 409, «уже в дне»), а не 500: как
// handlers.planError. Остальное (plan_invalid, ошибка базы) — проблема.
func answered(err error) bool {
	for _, known := range []error{ErrVersion, ErrStale, ErrNotFound, ErrInDay, ErrBadSlot, ErrBadRecipe, ErrSalty,
		ErrNotPinnable, ErrPastWeek, ErrFarWeek, ErrAutoplanOff, ErrState, ErrNoMove, ErrBadRules, ErrNotKidMeal} {
		if errors.Is(err, known) {
			return true
		}
	}
	return false
}

// tryEdit — «Снять» в слоте плана с завтрашнего дня (с конца недели: там дни ещё не заведены; слот в заведённом или
// зафиксированном дне — следующий) и утверждение черновика настоящим кодом, в транзакции, которая откатывается.
// Пусто — прошло или получило понятный ответ; иначе — причина.
func tryEdit(db *gorm.DB, org uint, p *Plan) string {
	from := wdate(tomorrow(db, org))
	keys := make([]weekplan.SlotKey, 0, len(p.Core.Slots))
	for _, sp := range p.Core.Slots {
		if sp.Key.Date >= from {
			keys = append(keys, sp.Key)
		}
	}
	slices.SortFunc(keys, func(a, b weekplan.SlotKey) int {
		return cmp.Or(cmp.Compare(b.Date, a.Date), cmp.Compare(a.String(), b.String()))
	})
	dry := func(f func(tx *gorm.DB) error) error {
		tx := db.Begin()
		if tx.Error != nil {
			return tx.Error
		}
		defer tx.Rollback()
		return f(tx)
	}
	for i, k := range keys {
		if i == 5 {
			break // пять слотов подряд в заведённых днях — правку проверят другие недели
		}
		err := dry(func(tx *gorm.DB) error {
			out, _, err := EditPlan(tx, org, p.Row.ID, p.Row.Version, Edit{Action: "unpin", Slot: k})
			if out != nil {
				return nil // план записан, день не встал целиком — клиент видит план («нужно пересобрать»)
			}
			return err
		})
		if err == nil {
			break
		}
		if !answered(err) {
			return fmt.Sprintf("«Снять» в слоте %s: %s", k, oneLine(err))
		}
	}
	if p.Row.State != models.PlanDraft {
		return ""
	}
	err := dry(func(tx *gorm.DB) error {
		out, err := Approve(tx, org, p.Row.ID, p.Row.Version, nil, false)
		if out != nil {
			return nil
		}
		return err
	})
	if err != nil && !answered(err) {
		return "утверждение: " + oneLine(err)
	}
	return ""
}

// oneLine — ошибка одной строкой (errors.Join даёт несколько).
func oneLine(err error) string { return strings.ReplaceAll(err.Error(), "\n", "; ") }
