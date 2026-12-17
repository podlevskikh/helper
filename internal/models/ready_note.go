package models

import "time"

// ReadyNote — строка админу об изменении готового (PRD «еда без лишнего»: CR-04, CR-05, CR-08, CR-09, NEW-03):
// порция осталась без еды, переехала, кончилась. Код и параметры — машинные, текст на языке смотрящего пишет
// приложение (контракт — api-batches.md). Пишется только в домах пачки.
type ReadyNote struct {
	ID             uint      `gorm:"primaryKey" json:"id"`
	OrganizationID uint      `gorm:"index;not null" json:"-"`
	Code           string    `gorm:"type:varchar(32);not null" json:"code"`
	Params         string    `gorm:"type:text;not null;default:'{}'" json:"-"`
	BatchID        *uint     `json:"batch_id,omitempty"`
	CookID         *uint     `json:"cook_id,omitempty"`
	TaskID         *uint     `json:"task_id,omitempty"`
	CreatedAt      time.Time `gorm:"index" json:"created_at"`
}

// Коды строк ReadyNote.
const (
	NoteOrphan     = "ready_orphan"      // порция осталась без еды: лежит в холодильнике или морозилке
	NoteMoved      = "ready_moved"       // порция переехала в другую еду («Котлеты со вт → ужин ср»)
	NoteRecipeGone = "ready_recipe_gone" // рецепт удалили: порцию доедаем, план её не ставит
	NoteGone       = "ready_gone"        // готовое кончилось: еда получила другое блюдо
	NoteShort      = "ready_short"       // готового меньше: еда осталась без него, блюда на замену нет
	NoteMore       = "ready_more"        // «Вышло больше»: лишние порции в еду, в морозилку или в холодильник без еды
	NoteNotDone    = "ready_not_done"    // «Не сделано» (NEW-08): «Суп не сварили — обед ср и чт без супа», ждёт выбора
)
