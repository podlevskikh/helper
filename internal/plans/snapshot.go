package plans

import (
	"time"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/weekplan"
)

// SnapshotInput — вход ядра для недели week (понедельник) «как будто её собирают накануне, в воскресенье в 18:00»:
// для стенда сравнения подборов (cmd/pickstand). Заведённые дни, закреплённое и готовки базы не берутся — неделя
// собирается с чистого листа, иначе прошлые недели прототипной базы целиком зафиксированы. Только чтение.
func SnapshotInput(db *gorm.DB, org uint, week time.Time) (weekplan.Input, error) {
	g, err := gather(db, org, week, 0, nil, nil)
	if err != nil {
		return weekplan.Input{}, err
	}
	in := g.in
	// Часы дома — в UTC «по стенке»: Location в JSON не попадает, а ядро без неё считает в UTC.
	in.Now = time.Date(week.Year(), week.Month(), week.Day()-1, 18, 0, 0, 0, time.UTC)
	in.Location = nil
	in.Cooks = nil
	for i := range in.Slots {
		in.Slots[i].Pin, in.Slots[i].Shown = 0, false
	}
	var stock []weekplan.Pack
	for _, p := range in.Stock {
		if p.ReservedFor == nil {
			stock = append(stock, p)
		}
	}
	in.Stock = stock
	return in, nil
}
