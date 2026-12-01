package shopping

import (
	"log"

	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/notify"
)

// Fresh — перед чтением и отметками: заканчивает забытые походы и подстраивает список под меню.
// Одно и то же для приложения и ИИ-приложений.
func Fresh(db *gorm.DB, org uint) {
	done, err := Expire(db, org)
	if err != nil {
		log.Printf("shopping: expire org %d: %v", org, err)
	}
	NotifyTrips(db, org, done)
	if err := SyncNow(db, org); err != nil {
		log.Printf("shopping: sync org %d: %v", org, err)
	}
}

// NotifyTrips — пуш помощникам «Куплено 7 из 10».
func NotifyTrips(db *gorm.DB, org uint, done []Finished) {
	for _, f := range done {
		if f.TripID != nil {
			notify.TripFinished(db, org, f.UserID, *f.TripID, f.Bought, f.Total)
		}
	}
}
