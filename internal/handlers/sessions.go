package handlers

import (
	"errors"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
)

// Вход на одном устройстве — цепочка refresh-токенов с одним SessionID. Уведомления живут столько же, сколько вход:
// вышел (в том числе без сети — телефон дошлёт позже), сменил пароль или почту на другом устройстве, вход истёк —
// на этом устройстве уведомлений больше нет, и следующий человек подключает свои сразу.
//
// Порядок блокировок: сначала refresh-токены, потом устройства.

var errSessionEnded = errors.New("session ended")

func currentSessionID(c *gin.Context) string { return c.GetString(middleware.ContextKeySessionID) }

// endSession заканчивает вход по отпечатку любого его токена, хоть уже сменённого (ответ с новым мог не дойти).
func endSession(tx *gorm.DB, tokenHash string, now time.Time) error {
	var rt models.RefreshToken
	err := tx.Where("token_hash = ?", tokenHash).First(&rt).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if rt.SessionID == "" { // вход до этой версии: о других токенах и устройствах не знаем
		return tx.Model(&models.RefreshToken{}).Where("id = ? AND revoked_at IS NULL", rt.ID).Update("revoked_at", now).Error
	}
	if err := tx.Model(&models.RefreshToken{}).Where("session_id = ? AND revoked_at IS NULL", rt.SessionID).Update("revoked_at", now).Error; err != nil {
		return err
	}
	return dropDevices(tx, "session_id = ?", rt.SessionID)
}

// liveSession — у входа есть действующий токен. lock держит его до конца транзакции: выход подождёт.
func liveSession(tx *gorm.DB, sessionID string, lock bool) (bool, error) {
	q := "SELECT id FROM refresh_tokens WHERE session_id = ? AND revoked_at IS NULL AND expires_at > ?"
	if lock {
		q += " FOR SHARE"
	}
	var ids []uint
	err := tx.Raw(q, sessionID, time.Now()).Scan(&ids).Error
	return len(ids) > 0, err
}

// dropDevices — устройства без входа вместе с квитанциями их пушей.
func dropDevices(tx *gorm.DB, where string, args ...any) error {
	ids := tx.Model(&models.PushDevice{}).Select("id").Where(where, args...)
	if err := tx.Where("device_id IN (?)", ids).Delete(&models.PushTicket{}).Error; err != nil {
		return err
	}
	return tx.Where(where, args...).Delete(&models.PushDevice{}).Error
}

// dropOtherDevices — завершены все входы, кроме keep (пусто — все без исключения).
func dropOtherDevices(tx *gorm.DB, userID uint, keep string) error {
	if keep == "" {
		return dropDevices(tx, "user_id = ?", userID)
	}
	return dropDevices(tx, "user_id = ? AND session_id <> ?", userID, keep)
}

// dropExpiredDevices — входы, которые истекли сами (RunRetention).
func dropExpiredDevices(db *gorm.DB, now time.Time) error {
	return dropDevices(db, `session_id <> '' AND NOT EXISTS (SELECT 1 FROM refresh_tokens r
		WHERE r.session_id = push_devices.session_id AND r.expires_at > ?)`, now)
}
