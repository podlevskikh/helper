package models

import (
	"strings"
	"time"

	"gorm.io/gorm"
)

// Название задачи готовки впрок (PRD «еда без лишнего», раздел 2 «Слова»): «Готовка впрок» вместо «День заготовки» и
// «Заготовка». «Заготовка» теперь — только морозилка. Переводы — те же, что значение ключа "Prep day" в i18n приложения (сверено 17.12.2026).
var prepTitles = map[string]string{
	"ru": "Готовка впрок", "en": "Cooking ahead", "uk": "Готування впрок", "es": "Cocina anticipada",
	"fil": "Pagluluto nang maaga", "id": "Masak lebih awal", "el": "Μαγείρεμα εκ των προτέρων", "ne": "अग्रिम पकाइ",
	"si": "කලින් උයා තැබීම", "ar": "الطبخ المسبق",
}

// oldPrepTitles — стандартные названия прежних версий: «Заготовка» и «День заготовки» и «Prep day» приложения на
// языках интерфейса. Миграция 2026-12-routine-prep-title меняет только их; своё название человека не трогает.
var oldPrepTitles = map[string][]string{
	"ru":  {"Заготовка", "День заготовки"},
	"uk":  {"Заготовка", "День заготовки", "День заготовок"},
	"en":  {"Prep day", "Meal prep", "Meal prep day"},
	"es":  {"Día de preparación"},
	"fil": {"Araw ng paghahanda"},
	"id":  {"Hari persiapan"},
	"el":  {"Μέρα προετοιμασίας"},
	"ne":  {"तयारीको दिन"},
	"si":  {"සූදානම් කරන දිනය"},
	"ar":  {"يوم التحضير"},
}

// PrepTitle — «Готовка впрок» на языке lang (код интерфейса); неизвестный язык — по-русски.
func PrepTitle(lang string) string {
	if t, ok := prepTitles[lang]; ok {
		return t
	}
	return prepTitles["ru"]
}

// RenamedPrepTitle — новое название для стандартного старого (без учёта регистра и пробелов по краям). lang —
// язык записи, если известен: «День заготовки» одинаково по-русски и по-украински. ok=false — название своё.
func RenamedPrepTitle(title string, lang *string) (string, bool) {
	t := strings.ToLower(strings.TrimSpace(title))
	if t == "" {
		return "", false
	}
	var langs []string
	for l, olds := range oldPrepTitles {
		for _, o := range olds {
			if strings.ToLower(o) == t {
				langs = append(langs, l)
			}
		}
	}
	if len(langs) == 0 {
		return "", false
	}
	pick := langs[0]
	for _, l := range langs {
		if lang != nil && *lang == l {
			return PrepTitle(l), true
		}
		if l == "ru" {
			pick = l // без языка кириллица — русский: так у большинства домов
		}
	}
	return PrepTitle(pick), true
}

// HasPrepOn — в день date у дома уже есть готовка впрок (регулярная или разовая, NEW-07).
func HasPrepOn(db *gorm.DB, org uint, date time.Time) bool {
	var n int64
	db.Model(&ScheduleTask{}).Joins("JOIN daily_schedules ds ON ds.id = schedule_tasks.schedule_id").
		Where("schedule_tasks.organization_id = ? AND ds.date = ? AND schedule_tasks.task_type = ?", org, date, TaskPrep).Count(&n)
	return n > 0
}

// DropEmptyPrep — без пустых задач готовки впрок (CR-17, дома пачки): пусто обычно потому, что запаса хватает (П-3),
// и задачу не видит никто, ни в дне, ни в get_day, ни в пушах (решение 17.12). Разовую (без распорядка) человек
// завёл сам — её видно и пустой, пока план не поставит в неё готовки.
func DropEmptyPrep(db *gorm.DB, tasks []ScheduleTask) []ScheduleTask {
	ids := []uint{}
	for _, t := range tasks {
		if t.TaskType == TaskPrep && t.RoutineID != nil && PrepLinkOn(t.OrganizationID) {
			ids = append(ids, t.ID)
		}
	}
	if len(ids) == 0 {
		return tasks
	}
	var full []uint
	db.Model(&Cook{}).Where("task_id IN ? AND prep = ? AND state <> ?", ids, true, CookCancelled).Distinct().Pluck("task_id", &full)
	has := map[uint]bool{}
	for _, id := range full {
		has[id] = true
	}
	out := make([]ScheduleTask, 0, len(tasks))
	for _, t := range tasks {
		if t.TaskType == TaskPrep && t.RoutineID != nil && PrepLinkOn(t.OrganizationID) && !has[t.ID] {
			continue
		}
		out = append(out, t)
	}
	return out
}
