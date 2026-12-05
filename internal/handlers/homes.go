package handlers

import (
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
)

// «Мои дома» — docs/work/homes/PRD.md: завести ещё один дом своим аккаунтом и переименовать дом.

const (
	maxHomeName = 120
	// maxOwnedHomes — сколько домов один человек может вести основным админом. Обычному человеку столько не нужно.
	maxOwnedHomes = 10
)

var (
	errTooManyHomes = errors.New("too many homes")
	errUserGone     = errors.New("user not found")
)

// cleanHomeName — название дома: одна строка, 1…maxHomeName символов. Невидимые символы и смену направления текста
// убираем (их вставляют и клавиатуры), управляющие — отказ: название стоит в чужих пушах, письмах и на экране согласия.
func cleanHomeName(s string) (string, bool) {
	if !utf8.ValidString(s) {
		return "", false
	}
	s = strings.Map(func(r rune) rune {
		// Соединители букв (сингальский, персидский, эмодзи) — часть текста.
		if unicode.Is(unicode.Cf, r) && r != '\u200d' && r != '\u200c' {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if strings.ContainsFunc(s, unicode.IsControl) || !strings.ContainsFunc(s, visible) {
		return "", false
	}
	return s, utf8.RuneCountInString(s) <= maxHomeName
}

// visible — у символа есть вид: соединители и «пустые» буквы (хангыль, Брайль) названием не считаем.
func visible(r rune) bool {
	switch r {
	case '\u115f', '\u1160', '\u3164', '\uffa0', '\u2800':
		return false
	}
	return unicode.IsGraphic(r) && !unicode.IsSpace(r) && !unicode.IsMark(r)
}

func badHomeName(c *gin.Context) {
	c.JSON(http.StatusBadRequest, gin.H{"error": "home name must be 1..120 characters", "code": "bad_home_name"})
}

// CreateHome — POST /orgs {name, timezone} (вошедший, без дома): ещё один свой дом, вошедший в нём — основной админ.
func (h *AuthHandler) CreateHome(c *gin.Context) {
	user, ok := h.currentUser(c)
	if !ok {
		return
	}
	var body struct {
		Name     string `json:"name"`
		Timezone string `json:"timezone"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		badHomeName(c)
		return
	}
	name, ok := cleanHomeName(body.Name)
	if !ok {
		badHomeName(c)
		return
	}
	var org models.Organization
	ownedBefore := int64(-1) // сколько домов было до нового; -1 — нового не завели (повтор нажатия)
	err := h.db.Transaction(func(tx *gorm.DB) error {
		// Сначала человек: аккаунт, который в эту секунду удаляют, нового дома не заведёт (lockUser есть и в DeleteAccount),
		// а два запроса сразу не обойдут предел.
		if err := lockUser(tx, user.ID); err != nil {
			return err
		}
		var alive, owned int64
		if err := tx.Model(&models.User{}).Where("id = ?", user.ID).Count(&alive).Error; err != nil {
			return err
		}
		if alive == 0 {
			return errUserGone
		}
		if err := tx.Model(&models.Membership{}).
			Where("user_id = ? AND role = ? AND status = ?", user.ID, models.RoleOwner, models.MembershipActive).Count(&owned).Error; err != nil {
			return err
		}
		// Ответ не дошёл, нажали ещё раз: тот же дом, а не второй с тем же названием (удалить один дом нельзя).
		err := tx.Where("id IN (SELECT organization_id FROM memberships WHERE user_id = ? AND role = ? AND status = ?) AND name = ? AND created_at > ?",
			user.ID, models.RoleOwner, models.MembershipActive, name, time.Now().Add(-time.Minute)).Order("id DESC").First(&org).Error
		if err == nil || !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if owned >= maxOwnedHomes {
			return errTooManyHomes
		}
		org, err = createHome(tx, user.ID, name, body.Timezone)
		ownedBefore = owned
		return err
	})
	switch {
	case errors.Is(err, errTooManyHomes):
		c.JSON(http.StatusConflict, gin.H{"error": "too many homes", "code": "too_many_homes"})
		return
	case errors.Is(err, errUserGone):
		c.JSON(http.StatusUnauthorized, gin.H{"error": "user not found"})
		return
	case err != nil:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	memberships, err := h.loadMemberships(user.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	if ownedBefore >= 1 {
		trackEvent(h.db, eventWho{c: c, home: org.ID, role: string(models.RoleOwner), day: true}, "extra_home_created", map[string]any{"homes": int(ownedBefore) + 1})
	}
	c.JSON(http.StatusCreated, gin.H{"organization_id": org.ID, "memberships": memberships})
}

// RenameHome — PATCH /orgs/:orgId {name} (CapManageSettings: основной админ и админ).
func (h *AuthHandler) RenameHome(c *gin.Context) {
	m := middleware.MustMembership(c)
	var body struct {
		Name string `json:"name"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		badHomeName(c)
		return
	}
	name, ok := cleanHomeName(body.Name)
	if !ok {
		badHomeName(c)
		return
	}
	res := h.db.Model(&models.Organization{}).Where("id = ?", m.OrganizationID).Update("name", name)
	if res.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	if res.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "organization not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"organization_id": m.OrganizationID, "name": name})
}

// ourHomeNames — «Наш дом» на языках интерфейса (как «Our home» в словарях фронта): дом нового человека,
// который сохранил день из онбординга, не назвав дом.
var ourHomeNames = map[string]string{
	"en": "Our home", "ru": "Наш дом", "es": "Nuestra casa", "fil": "Bahay namin", "id": "Rumah kami",
	"el": "Το σπίτι μας", "uk": "Наш дім", "ne": "हाम्रो घर", "si": "අපේ ගෙදර", "ar": "منزلنا",
}

func ourHomeName(locale string) string { return ourHomeNames[pickLocale(locale)] }
