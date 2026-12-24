package recipestore

import (
	"fmt"
	"net/http"

	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/recipeimport"
	"podlevskikh/awesomeProject/internal/recipeterms"
)

// ApplyPlan — проверить поля автоплана (PRD 8.4) и перенести в рецепт: nil — не трогаем, 0 у чисел — «неизвестно».
// Срок в морозилке без «можно заморозить: нет» включает морозилку; «нельзя» убирает срок.
func ApplyPlan(r *models.Recipe, p recipeimport.Plan) *Error {
	if e := checkPlan(p); e != nil {
		return e
	}
	if p.Needs != nil {
		n, err := p.Needs.Clean()
		if err != nil {
			return kitchenFail(err)
		}
		p.Needs = &n
	}
	setPlan(r, p)
	return nil
}

func checkPlan(p recipeimport.Plan) *Error {
	for _, n := range []struct {
		v     *int
		max   int
		field string
	}{{p.ActiveMin, recipeimport.MaxActiveMin, "active_min"}, {p.FridgeDays, recipeimport.MaxFridgeDays, "fridge_days"},
		{p.FreezerMonths, recipeimport.MaxFreezerMonths, "freezer_months"},
		{p.VacuumMonths, recipeimport.MaxFreezerMonths, "freezer_months_vacuum"},
		{p.KeepsDays, recipeimport.MaxFridgeDays, "keeps_days"}, {p.PiecesPerServing, recipeimport.MaxPieces, "pieces_per_serving"}} {
		if n.v != nil && (*n.v < 0 || *n.v > n.max) {
			return fail(http.StatusBadRequest, "bad_number", fmt.Sprintf("%s must be 0–%d", n.field, n.max))
		}
	}
	if p.Audience != nil {
		if _, ok := recipeimport.Audience(*p.Audience); !ok {
			return fail(http.StatusBadRequest, "bad_value", "audience must be family or child")
		}
	}
	if p.FreezerOK != nil && !*p.FreezerOK && ((p.FreezerMonths != nil && *p.FreezerMonths > 0) || (p.VacuumMonths != nil && *p.VacuumMonths > 0)) {
		return fail(http.StatusBadRequest, "bad_value", "freezer_months needs freezer_ok")
	}
	return nil
}

// setPlan — перенести уже проверенные поля (checkPlan или разбор загрузки).
func setPlan(r *models.Recipe, p recipeimport.Plan) {
	num := func(v *int, dst **int) {
		if v == nil {
			return
		}
		if *v == 0 {
			*dst = nil
			return
		}
		n := *v
		*dst = &n
	}
	num(p.ActiveMin, &r.ActiveMin)
	num(p.FridgeDays, &r.FridgeDays)
	num(p.PiecesPerServing, &r.PiecesPerServing)
	// keeps_days: 0 — «к столу», не «неизвестно». Человек поставил новое значение — оно ручное, оценка его не трогает.
	if p.KeepsDays != nil {
		if r.KeepsDays == nil || *r.KeepsDays != *p.KeepsDays || r.KeepsSource == "" {
			r.KeepsSource = recipeterms.Manual
		}
		d := *p.KeepsDays
		r.KeepsDays = &d
	}
	if p.MakeAhead != nil {
		r.MakeAhead = *p.MakeAhead
	}
	if p.KidOK != nil {
		r.KidOK = *p.KidOK
	}
	if p.FreezerOK != nil {
		r.FreezerOK = *p.FreezerOK
	}
	num(p.FreezerMonths, &r.FreezerMonths)
	num(p.VacuumMonths, &r.FreezerMonthsVacuum)
	switch {
	case !r.FreezerOK && p.FreezerOK != nil: // «нельзя» убирает и прежние сроки
		r.FreezerMonths, r.FreezerMonthsVacuum = nil, nil
	case r.FreezerMonths != nil || r.FreezerMonthsVacuum != nil: // срок без «можно» — значит можно
		r.FreezerOK = true
	}
	if p.Audience != nil {
		r.Audience, _ = recipeimport.Audience(*p.Audience)
		SyncFamilyMember(r)
	}
	if r.Audience == "" {
		r.Audience = recipeimport.AudienceFamily
	}
	if p.Needs != nil {
		r.Needs = *p.Needs
	}
}

// SyncFamilyMember — устаревшее «для кого» вслед за Audience, чтобы старое приложение показывало то же самое.
func SyncFamilyMember(r *models.Recipe) {
	switch {
	case r.Audience == recipeimport.AudienceChild:
		r.FamilyMember = "baby"
	case r.FamilyMember == "baby" || r.FamilyMember == "":
		r.FamilyMember = "all"
	}
}

// LegacyAudience — старое приложение сменило «для кого» (family_member): Audience идёт следом. Тот же
// family_member (форма шлёт его при любой правке) или пустой (новое приложение его не шлёт) ничего не меняет.
func LegacyAudience(r *models.Recipe, familyMember string) {
	if familyMember == "" || familyMember == r.FamilyMember {
		return
	}
	r.FamilyMember = familyMember
	r.Audience = recipeimport.AudienceFamily
	if familyMember == "baby" {
		r.Audience = recipeimport.AudienceChild
	}
}
