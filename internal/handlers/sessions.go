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
// Порядок блокировок: дом → человек → refresh-токены → устройства. Строка человека нужна не для порядка, а по делу:
// обновление токена гасит старый и выдаёт новый, а «закончить все входы» новый мог не увидеть (он появился после
// начала запроса) — и вход переживал выход, смену и сброс пароля. Теперь они идут по очереди.

var errSessionEnded = errors.New("session ended")

func currentSessionID(c *gin.Context) string { return c.GetString(middleware.ContextKeySessionID) }

// lockUser — до конца транзакции входы человека не выдаются и не обновляются. Звать первым (после дома).
func lockUser(tx *gorm.DB, userID uint) error {
	var id uint
	return tx.Raw("SELECT id FROM users WHERE id = ? FOR NO KEY UPDATE", userID).Scan(&id).Error
}

// shareUser — обновления одного человека друг другу не мешают, но ждут lockUser (и он ждёт их).
func shareUser(tx *gorm.DB, userID uint) error {
	var id uint
	return tx.Raw("SELECT id FROM users WHERE id = ? FOR SHARE", userID).Scan(&id).Error
}

// sameUser — пароль проверили до замка, а с тех пор аккаунт не закрывали (смена и сброс пароля, смена почты меняют
// версию): иначе знающий прежний пароль вошёл бы или сменил пароль уже после сброса. Звать под shareUser или lockUser.
func sameUser(tx *gorm.DB, user *models.User) error {
	var now models.User
	if err := tx.Select("id", "token_version", "password_hash").First(&now, user.ID).Error; err != nil {
		return err
	}
	if now.TokenVersion != user.TokenVersion || now.PasswordHash != user.PasswordHash {
		return errSessionEnded
	}
	return nil
}

// signInChecked — новый вход человеку, чей пароль только что проверили.
func (h *AuthHandler) signInChecked(user *models.User) (access, refresh string, err error) {
	err = h.db.Transaction(func(tx *gorm.DB) error {
		if err := shareUser(tx, user.ID); err != nil {
			return err
		}
		if err := sameUser(tx, user); err != nil {
			return err
		}
		var err error
		access, refresh, err = issueTokens(tx, user.ID, "")
		return err
	})
	return
}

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
	if err := lockUser(tx, rt.UserID); err != nil {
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
	// Пока ждали, токен мог смениться: новый виден только следующему запросу.
	for range 2 {
		var ids []uint
		if err := tx.Raw(q, sessionID, time.Now()).Scan(&ids).Error; err != nil || len(ids) > 0 {
			return len(ids) > 0, err
		}
	}
	return false, nil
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
