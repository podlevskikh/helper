package notify

import (
	"fmt"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/models"
)

// PrepEveLink — накануне готовки впрок в доме пачки (CR-17): «Завтра готовка впрок» и сколько позиций и минут.
// Тем, кто ведёт дом, и исполнителю, если он есть. Пустую готовку впрок не называем.
func PrepEveLink(db *gorm.DB, orgID uint, date string, cooks, minutes int, assignee *uint) {
	if cooks == 0 {
		return
	}
	to := []uint{}
	for _, m := range activeMembers(db, orgID, models.RoleOwner) {
		to = append(to, m.UserID)
	}
	if assignee != nil && *assignee != 0 && !containsUint(to, *assignee) {
		to = append(to, *assignee)
	}
	for _, uid := range to {
		Enqueue(db, Item{OrgID: orgID, UserID: uid, Kind: KindPrepEve, DedupKey: fmt.Sprintf("prep-eve:%d:%d:%s", orgID, uid, date),
			Params: Params{Day: "tomorrow", Count: cooks, DayMin: minutes}, URL: "/shopping-menu"})
	}
}

func containsUint(l []uint, x uint) bool {
	for _, v := range l {
		if v == x {
			return true
		}
	}
	return false
}

// prepEveLink — текст накануне у дома пачки (Count > 0).
func prepEveLink(l string, p Params) (string, string) {
	body := tr(l, "prep_eve.link_count", "n", p.Count)
	if p.DayMin > 0 {
		body += ", " + tr(l, "prep_eve.link_min", "n", p.DayMin)
	}
	return tr(l, "prep_eve.link_title"), body + "."
}

func init() {
	keys := []string{"prep_eve.link_title", "prep_eve.link_count", "prep_eve.link_min"}
	for l, t := range map[string][3]string{
		"ru":  {"Завтра готовка впрок", "Позиций: {n}", "~{n} мин"},
		"en":  {"Cooking ahead tomorrow", "Items: {n}", "about {n} min"},
		"uk":  {"Завтра готування впрок", "Позицій: {n}", "~{n} хв"},
		"es":  {"Mañana toca cocina anticipada", "Elementos: {n}", "unos {n} min"},
		"el":  {"Αύριο μαγείρεμα εκ των προτέρων", "Πιάτα: {n}", "περίπου {n} λεπτά"},
		"ar":  {"غدًا الطبخ المسبق", "الأصناف: {n}", "نحو {n} دقيقة"},
		"id":  {"Besok masak lebih awal", "Item: {n}", "sekitar {n} menit"},
		"fil": {"Bukas ang pagluluto nang maaga", "Mga item: {n}", "mga {n} min"},
		"ne":  {"भोलि अग्रिम पकाइ", "परिकार: {n}", "करिब {n} मिनेट"},
		"si":  {"හෙට කලින් උයා තැබීම", "අයිතම: {n}", "මිනිත්තු {n} පමණ"},
	} {
		c := catalogs[l]
		for i, k := range keys {
			c[k] = t[i]
		}
	}
}
