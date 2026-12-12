package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"podlevskikh/awesomeProject/internal/auth"
	"podlevskikh/awesomeProject/internal/mail"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/observability"
	"podlevskikh/awesomeProject/internal/social"
)

// Вход через Apple, Google и код из письма: проверка, связывание с аккаунтом, регистрация, приглашение.
// Правила связывания — docs/work/social-login/PRD.md во фронте.

const (
	providerEmail     = "email"
	nonceTTL          = 10 * time.Minute
	ticketTTL         = 15 * time.Minute
	ticketMaxAttempts = 5
)

// proof — что доказал человек: способ входа и (или) почту.
type proof struct {
	Provider        string
	Subject         string // пусто у кода из письма
	Email           string
	Trusted         bool // владение почтой доказано
	Name            string
	ClientID        string
	RefreshTokenEnc string
}

func identityProof(id *social.Identity) proof {
	return proof{Provider: id.Provider, Subject: id.Subject, Email: id.Email, Trusted: id.EmailTrusted, Name: id.Name, ClientID: id.ClientID}
}

// ── Настройки и nonce ───────────────────────────────────────────────────────

// siteOrigin — адрес сайта без /app (туда Apple возвращает форму).
func siteOrigin(c *gin.Context) string { return strings.TrimSuffix(webOrigin(c), WebAppPrefix) }

func appleRedirectURI(c *gin.Context) string { return siteOrigin(c) + "/auth/apple/callback" }

// Providers — GET /auth/providers: какие способы включены. Клиент прячет остальные кнопки.
func (h *AuthHandler) Providers(c *gin.Context) {
	out := gin.H{"email_code": emailCodesEnabled(), "google": nil, "apple": nil, "qr": qrLoginEnabled()}
	if s := h.Social; s.Enabled(social.Google) {
		out["google"] = gin.H{"ios_client_id": s.GoogleIOSClientID, "web_client_id": s.GoogleWebClientID, "web_redirect_uri": webOrigin(c) + "/social-callback"}
	}
	if s := h.Social; s.Enabled(social.Apple) {
		out["apple"] = gin.H{"native": s.AppleBundleID != "", "web_client_id": s.AppleServicesID, "web_redirect_uri": appleRedirectURI(c)}
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, out)
}

// Nonce — POST /auth/nonce: одноразовый nonce для ID-токена. Провайдеру клиент передаёт его SHA-256.
func (h *AuthHandler) Nonce(c *gin.Context) {
	if !h.Social.Enabled(social.Apple) && !h.Social.Enabled(social.Google) {
		methodDisabled(c)
		return
	}
	raw, hash, err := newToken()
	if err == nil {
		err = h.db.Create(&models.AuthNonce{Hash: hash, ExpiresAt: time.Now().Add(nonceTTL)}).Error
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "nonce error"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"nonce": raw, "expires_in": int(nonceTTL.Seconds())})
}

type socialRequest struct {
	IDToken     string `json:"id_token" binding:"required"`
	Nonce       string `json:"nonce"    binding:"required"`
	Code        string `json:"code"` // код авторизации Apple — для отзыва при удалении
	Name        string `json:"name"` // Apple отдаёт имя только при первом входе и только клиенту
	InviteToken string `json:"invite_token"`
	Locale      string `json:"locale"`
	confirmation
}

// verifySocial разбирает тело и проверяет ID-токен; nonce гасится. При отказе сама отвечает (invalidStatus).
func (h *AuthHandler) verifySocial(c *gin.Context, invalidStatus int) (*socialRequest, *social.Identity, bool) {
	name := c.Param("provider")
	if !h.Social.Enabled(name) {
		methodDisabled(c)
		return nil, nil, false
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
	var req socialRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request", "code": "bad_request"})
		return nil, nil, false
	}
	if _, ok := h.openInvite(c, req.InviteToken); !ok {
		return nil, nil, false
	}
	id, err := h.Social.Verify(c.Request.Context(), name, req.IDToken, req.Nonce)
	if errors.Is(err, social.ErrUnavailable) {
		log.Printf("social: ключи %s недоступны: %v", name, err)
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "sign-in provider is unavailable", "code": "provider_unavailable"})
		return nil, nil, false
	}
	if err == nil {
		res := h.db.Model(&models.AuthNonce{}).Where("hash = ? AND used_at IS NULL AND expires_at > ?", auth.HashToken(req.Nonce), time.Now()).Update("used_at", time.Now())
		if res.Error != nil || res.RowsAffected != 1 {
			err = social.ErrInvalidToken
		}
	}
	if err != nil {
		c.JSON(invalidStatus, gin.H{"error": "sign-in was not confirmed", "code": "invalid_token"})
		return nil, nil, false
	}
	return &req, id, true
}

// appleRefresh меняет код авторизации Apple на (зашифрованный) refresh-токен. Не вышло — вход не ломаем,
// попробуем при следующем входе.
func (h *AuthHandler) appleRefresh(c *gin.Context, id *social.Identity, code string) string {
	if id.Provider != social.Apple || code == "" {
		return ""
	}
	redirect := ""
	if id.ClientID == h.Social.AppleServicesID {
		redirect = appleRedirectURI(c)
	}
	enc, err := h.Social.ExchangeAppleCode(c.Request.Context(), id.ClientID, code, redirect, id.Subject)
	if err != nil {
		log.Printf("social: токен отзыва Apple не получен: %v", err)
		return ""
	}
	return enc
}

// AppleCallback — POST /auth/apple/callback: возврат Apple на вебе (response_mode=form_post). Ничего не проверяем
// и не входим: передаём ответ странице приложения в части адреса после # (на сервер она не уходит), а страница
// сверяет state и отправляет токен обычным запросом.
func (h *AuthHandler) AppleCallback(c *gin.Context) {
	if !h.Social.Enabled(social.Apple) {
		methodDisabled(c)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
	q := url.Values{"provider": {social.Apple}}
	for _, k := range []string{"state", "id_token", "code", "error"} {
		if v := c.PostForm(k); v != "" {
			q.Set(k, v)
		}
	}
	var u struct {
		Name struct {
			First string `json:"firstName"`
			Last  string `json:"lastName"`
		} `json:"name"`
	}
	if json.Unmarshal([]byte(c.PostForm("user")), &u) == nil {
		if name := cleanPersonName(u.Name.First + " " + u.Name.Last); name != "" {
			q.Set("name", name)
		}
	}
	c.Header("Cache-Control", "no-store")
	c.Redirect(http.StatusSeeOther, webOrigin(c)+"/social-callback#"+q.Encode())
}

// cleanPersonName — имя для аккаунта: без лишних пробелов, не длиннее 60 знаков.
func cleanPersonName(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 60 {
		s = strings.TrimSpace(string(r[:60]))
	}
	return s
}

// ── Вход ────────────────────────────────────────────────────────────────────

// openInvite — действующее приглашение по токену (nil — токен не передан). При отказе сама отвечает.
func (h *AuthHandler) openInvite(c *gin.Context, token string) (*models.Invite, bool) {
	if token == "" {
		return nil, true
	}
	var inv models.Invite
	if err := h.db.Where("token = ?", token).First(&inv).Error; err != nil {
		inviteError(c, http.StatusNotFound, "invite_not_found", "invite not found")
		return nil, false
	}
	if deadInvite(c, &inv) {
		return nil, false
	}
	return &inv, true
}

// SocialSignIn — POST /auth/social/:provider: вход или следующий шаг.
func (h *AuthHandler) SocialSignIn(c *gin.Context) {
	req, id, ok := h.verifySocial(c, http.StatusUnauthorized)
	if !ok {
		return
	}
	p := identityProof(id)
	p.RefreshTokenEnc = h.appleRefresh(c, id, req.Code)
	h.resolve(c, p, req.InviteToken, req.Name, req.Locale)
}

// resolve решает, чей это вход: знакомый способ, связать с аккаунтом, подтвердить аккаунт или новый человек.
func (h *AuthHandler) resolve(c *gin.Context, p proof, inviteToken, name, locale string) {
	invite, ok := h.openInvite(c, inviteToken)
	if !ok {
		return
	}
	if n := cleanPersonName(name); n != "" {
		p.Name = n
	}
	if p.Subject != "" {
		var ident models.UserIdentity
		err := h.db.Where("provider = ? AND subject = ?", p.Provider, p.Subject).First(&ident).Error
		if err == nil {
			var alive int64
			if h.db.Model(&models.User{}).Where("id = ?", ident.UserID).Count(&alive).Error == nil && alive == 0 {
				// Аккаунт удалён прежней версией сервера, которая не знала о способах входа, — привязка осиротела.
				h.db.Delete(&ident)
				err = gorm.ErrRecordNotFound
			}
		}
		if err == nil {
			up := map[string]any{"last_used_at": time.Now()}
			if p.RefreshTokenEnc != "" {
				up["refresh_token_enc"], up["client_id"] = p.RefreshTokenEnc, p.ClientID
			}
			h.db.Model(&ident).Updates(up)
			h.finish(c, ident.UserID, p, invite, nil)
			return
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
			return
		}
	}
	if validEmail(p.Email) == "" {
		_ = queueAppleRevocation(h.db, p)
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "the provider did not share an email", "code": "email_required"})
		return
	}
	var user models.User
	err := h.db.Where("LOWER(email) = ?", p.Email).First(&user).Error
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		if invite != nil {
			n := p.Name
			if n == "" {
				n = cleanPersonName(invite.Name)
			}
			// После Apple имя не выпрашиваем: нет — человек добавит его в профиле.
			if n != "" || p.Provider == social.Apple {
				h.signUp(c, p, invite, n, "", locale, "", nil)
				return
			}
		}
		h.askSignup(c, p, inviteToken)
	case err != nil:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
	case p.Trusted && user.EmailVerifiedAt != nil:
		// Почту доказали оба раза — это тот же человек.
		added := false
		ok := h.finish(c, user.ID, p, invite, func(tx *gorm.DB) (err error) {
			added, err = attachIdentity(tx, user.ID, p)
			return err
		})
		if ok && added {
			mail.SendAsync(mail.MethodAdded(user.Email, user.Locale, providerTitle(p.Provider), webOrigin(c)))
		}
	case p.Trusted && user.PasswordHash == noPassword:
		// Пароля у аккаунта нет, почту раньше не доказывали, теперь доказали: подтверждать нечем и незачем.
		// Всё, чем пользовались до этого, закрываем — как при «не помню пароль» (TicketLink).
		ok := h.finish(c, user.ID, p, invite, func(tx *gorm.DB) error { return takeOver(tx, user.ID, noPassword, p) })
		if ok {
			h.RevokeAppleSoon()
		}
	default:
		h.askConfirm(c, p, inviteToken, &user)
	}
}

// takeOver — человек доказал почту аккаунта: прежний пароль, входы и всё подключённое перестают действовать.
func takeOver(tx *gorm.DB, userID uint, passwordHash string, p proof) error {
	if err := shutOut(tx, userID); err != nil {
		return err
	}
	if err := tx.Model(&models.User{}).Where("id = ?", userID).
		Updates(map[string]any{"password_hash": passwordHash, "email_verified_at": time.Now()}).Error; err != nil {
		return err
	}
	_, err := attachIdentity(tx, userID, p)
	return err
}

// joinInvite — вступить в дом по приглашению после входа способом p (внутри транзакции).
// Apple: почту и имя из приглашения не связываем с человеком, который мог их скрыть, — в приглашении их не остаётся
// (стирает joinHome), а имя, полученное от Apple, приглашение не заменяет.
// Приглашение уже забрано claimInvite — он идёт первым в транзакции, чтобы дом блокировался раньше строк аккаунта
// (тот же порядок у удаления аккаунта). joined=false — человек и так в доме.
// Кто уже в доме, приглашение не тратит (INV-12).
func joinInvite(tx *gorm.DB, invite *models.Invite, user *models.User, p proof) (joined bool, err error) {
	if !inviteFits(invite, user, p) {
		return false, errInviteOtherEmail
	}
	joinAs := *invite
	if p.Provider == social.Apple && p.Name != "" {
		joinAs.Name = ""
	}
	if joined, err = joinHome(tx, &joinAs, user.ID); err != nil {
		return false, err
	}
	if !joined {
		return false, reopenInvite(tx, invite)
	}
	return true, nil
}

var errInviteOtherEmail = errors.New("invite for another email")

// inviteFits — приглашение на почту принимает только её хозяин, как в JoinInvite. Скрытая почта Apple с ней
// не совпадёт никогда: помощнику и модератору верим ссылке, админу — нет.
func inviteFits(invite *models.Invite, user *models.User, p proof) bool {
	if invite.Email == "" || strings.EqualFold(invite.Email, user.Email) || p.Trusted && strings.EqualFold(invite.Email, p.Email) {
		return true
	}
	relay := p.Provider == social.Apple && (appleRelay(p.Email) || appleRelay(user.Email))
	return relay && invite.Role != models.RoleAdmin
}

func providerTitle(p string) string {
	switch p {
	case social.Apple:
		return "Apple"
	case social.Google:
		return "Google"
	}
	return p
}

// attachIdentity привязывает способ входа. Если у аккаунта уже привязан другой Apple/Google — не подменяем.
func attachIdentity(tx *gorm.DB, userID uint, p proof) (added bool, err error) {
	if p.Subject == "" {
		return false, nil
	}
	var n int64
	if err := tx.Model(&models.UserIdentity{}).Where("user_id = ? AND provider = ?", userID, p.Provider).Count(&n).Error; err != nil {
		return false, err
	}
	if n > 0 {
		return false, queueAppleRevocation(tx, p)
	}
	now := time.Now()
	err = tx.Create(&models.UserIdentity{UserID: userID, Provider: p.Provider, Subject: p.Subject, Email: p.Email,
		ClientID: p.ClientID, RefreshTokenEnc: p.RefreshTokenEnc, LastUsedAt: &now}).Error
	return err == nil, err
}

// queueAppleRevocation — полученный от Apple доступ не понадобился: отзываем, если этот Apple ни к кому не привязан.
func queueAppleRevocation(tx *gorm.DB, p proof) error {
	if p.RefreshTokenEnc == "" {
		return nil
	}
	return tx.Exec(`INSERT INTO apple_revocations (client_id, token_enc, attempts, next_at, created_at)
		SELECT ?, ?, 0, now(), now() WHERE NOT EXISTS (SELECT 1 FROM user_identities WHERE provider = ? AND subject = ?)`,
		p.ClientID, p.RefreshTokenEnc, social.Apple, p.Subject).Error
}

// dropTickets удаляет билеты; доступ Apple из незавершённых — в очередь отзыва. Вызывать в транзакции.
func dropTickets(tx *gorm.DB, where string, args ...any) error {
	if err := tx.Exec(`INSERT INTO apple_revocations (client_id, token_enc, attempts, next_at, created_at)
		SELECT t.client_id, t.refresh_token_enc, 0, now(), now() FROM auth_tickets t
		WHERE t.used_at IS NULL AND t.refresh_token_enc <> '' AND (`+where+`)
		  AND NOT EXISTS (SELECT 1 FROM user_identities i WHERE i.provider = t.provider AND i.subject = t.subject)`, args...).Error; err != nil {
		return err
	}
	return tx.Where(where, args...).Delete(&models.AuthTicket{}).Error
}

// dropForeignIdentities отключает способы входа с другой почтой, чем у аккаунта.
func dropForeignIdentities(tx *gorm.DB, userID uint) error {
	const foreign = "user_id = ? AND lower(email) <> (SELECT lower(email) FROM users WHERE id = ?)"
	if err := tx.Exec(`INSERT INTO apple_revocations (client_id, token_enc, attempts, next_at, created_at)
		SELECT client_id, refresh_token_enc, 0, now(), now() FROM user_identities
		WHERE `+foreign+` AND provider = ? AND refresh_token_enc <> ''`, userID, userID, social.Apple).Error; err != nil {
		return err
	}
	return tx.Where(foreign, userID, userID).Delete(&models.UserIdentity{}).Error
}

// dropIdentities отключает способы входа (все, кроме keep) и ставит отзыв Apple в очередь. Вызывать в транзакции.
func dropIdentities(tx *gorm.DB, userID, keep uint) error {
	if err := tx.Exec(`INSERT INTO apple_revocations (client_id, token_enc, attempts, next_at, created_at)
		SELECT client_id, refresh_token_enc, 0, now(), now() FROM user_identities
		WHERE user_id = ? AND id <> ? AND provider = ? AND refresh_token_enc <> ''`, userID, keep, social.Apple).Error; err != nil {
		return err
	}
	return tx.Where("user_id = ? AND id <> ?", userID, keep).Delete(&models.UserIdentity{}).Error
}

// shutOut закрывает всё, чем мог пользоваться прежний распорядитель аккаунта: входы, способы входа, подключения
// Claude, устройства для пушей, неиспользованные приглашения, незавершённые и обратимые смены почты, ссылки сброса.
// Устройства отвязывает endSessions — после токенов, как все.
func shutOut(tx *gorm.DB, userID uint) error {
	now := time.Now()
	if err := lockUser(tx, userID); err != nil {
		return err
	}
	if err := dropIdentities(tx, userID, 0); err != nil {
		return err
	}
	if err := CancelPendingEmailChanges(tx, userID, now); err != nil {
		return err
	}
	if err := tx.Model(&models.EmailChange{}).Where("user_id = ? AND revert_token_hash IS NOT NULL AND reverted_at IS NULL", userID).
		Update("revert_expires_at", now).Error; err != nil {
		return err
	}
	if err := tx.Model(&models.PasswordReset{}).Where("user_id = ? AND used_at IS NULL", userID).Update("used_at", now).Error; err != nil {
		return err
	}
	if err := models.RevokeAllOAuthGrants(tx, userID); err != nil {
		return err
	}
	if err := dropTickets(tx, "user_id = ?", userID); err != nil {
		return err
	}
	// Неиспользованные приглашения: иначе по своей ссылке он вернулся бы в дом позже.
	// В журнале — причина account_secured, автора нет: ссылки отозвал не человек, а защита аккаунта.
	if _, err := revokeInvites(tx, models.InviteRevokeAccountSecured, 0, "invited_by = ? OR role_set_by = ?", userID, userID); err != nil {
		return err
	}
	return endSessions(tx, userID, now)
}

// proveEmail отмечает, что почта доказана. Если до этого её никто не доказывал, аккаунт мог заранее завести
// чужой человек — закрываем всё, что он подключил. Вызывать вместе с установкой нового пароля.
func proveEmail(tx *gorm.DB, userID uint) error {
	res := tx.Model(&models.User{}).Where("id = ? AND email_verified_at IS NULL", userID).Update("email_verified_at", time.Now())
	if res.Error != nil || res.RowsAffected == 0 {
		return res.Error
	}
	return shutOut(tx, userID)
}

// finish — вступить в дом (если есть приглашение), выполнить extra и войти.
func (h *AuthHandler) finish(c *gin.Context, userID uint, p proof, invite *models.Invite, extra func(tx *gorm.DB) error) bool {
	var user models.User
	joined := false
	err := h.db.Transaction(func(tx *gorm.DB) error {
		if invite != nil {
			if err := claimInvite(tx, invite); err != nil {
				return err
			}
		}
		if err := tx.First(&user, userID).Error; err != nil {
			return err
		}
		if extra != nil {
			if err := extra(tx); err != nil {
				return err
			}
		}
		if invite == nil {
			return nil
		}
		var err error
		joined, err = joinInvite(tx, invite, &user, p)
		return err
	})
	if h.signInFailed(c, err) {
		return false
	}
	if joined {
		afterJoin(c, h.db, invite, &user)
	}
	h.signedIn(c, http.StatusOK, &user, invite)
	return true
}

// signInFailed отвечает на ошибку транзакции входа (true — ответ отправлен).
func (h *AuthHandler) signInFailed(c *gin.Context, err error) bool {
	var pg *pgconn.PgError
	switch {
	case err == nil:
		return false
	case errors.Is(err, errInviteGone):
		inviteError(c, http.StatusGone, "invite_used", "invite expired or already used")
	case errors.Is(err, errInviteOtherEmail):
		inviteError(c, http.StatusForbidden, "invite_other_email", "this invite is for another email")
	case errors.Is(err, errTicketGone):
		ticketExpired(c)
	case errors.As(err, &pg) && pg.Code == "23505":
		// Почту или способ входа заняли в эту же секунду — вход с начала найдёт аккаунт.
		c.JSON(http.StatusConflict, gin.H{"error": "this account was just created, sign in again", "code": "identity_taken"})
	default:
		log.Printf("social: вход не завершён: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "sign-in failed"})
	}
	return true
}

// signedIn — ответ входа. invite — дом из приглашения: приложение открывает его по номеру (названия бывают одинаковые).
func (h *AuthHandler) signedIn(c *gin.Context, status int, user *models.User, invite *models.Invite) {
	access, refresh, err := h.issueTokenPair(user.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to issue tokens"})
		return
	}
	memberships, _ := h.loadMemberships(user.ID)
	out := gin.H{"status": "ok", "access": access, "refresh": refresh, "user": user, "memberships": memberships}
	if invite != nil {
		out["organization_id"] = invite.OrganizationID
	}
	c.JSON(status, out)
}

// ── Билеты: следующий шаг входа ─────────────────────────────────────────────

var errTicketGone = errors.New("ticket gone")

func ticketExpired(c *gin.Context) {
	c.JSON(http.StatusGone, gin.H{"error": "this step has expired, sign in again", "code": "ticket_expired"})
}

func (h *AuthHandler) newTicket(t models.AuthTicket, p proof, inviteToken string) (string, error) {
	raw, hash, err := newToken()
	if err != nil {
		return "", err
	}
	t.TokenHash, t.ExpiresAt, t.InviteToken = hash, time.Now().Add(ticketTTL), inviteToken
	t.Provider, t.Subject, t.Email, t.EmailTrusted = p.Provider, p.Subject, p.Email, p.Trusted
	t.Name, t.ClientID, t.RefreshTokenEnc = p.Name, p.ClientID, p.RefreshTokenEnc
	return raw, h.db.Create(&t).Error
}

func ticketProof(t models.AuthTicket) proof {
	return proof{Provider: t.Provider, Subject: t.Subject, Email: t.Email, Trusted: t.EmailTrusted, Name: t.Name, ClientID: t.ClientID, RefreshTokenEnc: t.RefreshTokenEnc}
}

func (h *AuthHandler) askSignup(c *gin.Context, p proof, inviteToken string) {
	raw, err := h.newTicket(models.AuthTicket{Kind: models.TicketSignup}, p, inviteToken)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "signup", "ticket": raw, "email": p.Email, "name": p.Name, "invite": inviteToken != ""})
}

func (h *AuthHandler) askConfirm(c *gin.Context, p proof, inviteToken string, user *models.User) {
	raw, err := h.newTicket(models.AuthTicket{Kind: models.TicketLink, UserID: user.ID, TokenVersion: user.TokenVersion}, p, inviteToken)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "confirm", "ticket": raw, "email": p.Email, "provider": p.Provider,
		"has_password": user.PasswordHash != noPassword, "can_reset": p.Trusted})
}

func (h *AuthHandler) findTicket(raw, kind string) (*models.AuthTicket, bool) {
	var t models.AuthTicket
	err := h.db.Where("token_hash = ? AND kind = ? AND used_at IS NULL AND expires_at > ?", auth.HashToken(raw), kind, time.Now()).First(&t).Error
	return &t, err == nil
}

func claimTicket(tx *gorm.DB, id uint) error {
	res := tx.Model(&models.AuthTicket{}).Where("id = ? AND used_at IS NULL AND expires_at > ?", id, time.Now()).Update("used_at", time.Now())
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return errTicketGone
	}
	return nil
}

// TicketSignup — POST /auth/ticket/signup {ticket, name, org_name?, locale, timezone}: новый человек — дом или приглашение.
func (h *AuthHandler) TicketSignup(c *gin.Context) {
	var req struct {
		Ticket   string `json:"ticket" binding:"required"`
		Name     string `json:"name"`
		OrgName  string `json:"org_name"`
		Locale   string `json:"locale"`
		Timezone string `json:"timezone"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request", "code": "bad_request"})
		return
	}
	t, ok := h.findTicket(req.Ticket, models.TicketSignup)
	if !ok {
		ticketExpired(c)
		return
	}
	invite, ok := h.openInvite(c, t.InviteToken)
	if !ok {
		return
	}
	name := cleanPersonName(req.Name)
	if name == "" {
		name = t.Name
	}
	if invite == nil && strings.TrimSpace(req.OrgName) == "" {
		req.OrgName = ourHomeName(req.Locale) // онбординг: название дома не спрашиваем (PRD §3.5)
	}
	orgName, validHome := cleanHomeName(req.OrgName)
	if name == "" && invite != nil && t.Provider != social.Apple {
		c.JSON(http.StatusBadRequest, gin.H{"error": "name is required", "code": "name_required"})
		return
	}
	if invite == nil && !validHome {
		c.JSON(http.StatusBadRequest, gin.H{"error": "home name is required", "code": "org_name_required"})
		return
	}
	if name == "" && t.Provider != social.Apple {
		name = cleanPersonName(strings.SplitN(t.Email, "@", 2)[0]) // как при обычной регистрации
	}
	h.signUp(c, ticketProof(*t), invite, name, orgName, req.Locale, req.Timezone, t)
}

// signUp создаёт человека без пароля: в доме из приглашения или с новым домом.
func (h *AuthHandler) signUp(c *gin.Context, p proof, invite *models.Invite, name, orgName, locale, timezone string, t *models.AuthTicket) {
	user := models.User{Email: p.Email, PasswordHash: noPassword, Name: name, Locale: pickLocale(locale)}
	if p.Trusted {
		now := time.Now()
		user.EmailVerifiedAt = &now
	}
	var org models.Organization
	joined := false
	err := h.db.Transaction(func(tx *gorm.DB) error {
		if invite != nil {
			if err := claimInvite(tx, invite); err != nil {
				return err
			}
		}
		if t != nil {
			if err := claimTicket(tx, t.ID); err != nil {
				return err
			}
		}
		// Почту могли занять другим регистром (старые аккаунты) — уникальный индекс этого не увидит.
		var taken int64
		if err := tx.Model(&models.User{}).Where("LOWER(email) = ?", p.Email).Count(&taken).Error; err != nil {
			return err
		}
		if taken > 0 {
			return &pgconn.PgError{Code: "23505"}
		}
		if err := tx.Create(&user).Error; err != nil {
			return err
		}
		if _, err := attachIdentity(tx, user.ID, p); err != nil {
			return err
		}
		var err error
		if invite != nil {
			joined, err = joinInvite(tx, invite, &user, p)
			return err
		}
		org, err = createHome(tx, user.ID, orgName, timezone)
		return err
	})
	if err != nil && t == nil { // с билетом: он не использован, доступ отзовёт уборка
		_ = queueAppleRevocation(h.db, p)
	}
	if h.signInFailed(c, err) {
		return
	}
	if invite != nil {
		signupCompleted(c, h.db, user.ID, invite.OrganizationID, "invite", signupMethod(p.Provider))
	} else {
		signupCompleted(c, h.db, user.ID, org.ID, "owner", signupMethod(p.Provider))
	}
	if joined {
		afterJoin(c, h.db, invite, &user)
	} else if invite == nil {
		mail.SendAsync(mail.Welcome(user.Email, user.Locale, user.Name, org.Name, webOrigin(c), false))
	}
	h.signedIn(c, http.StatusOK, &user, invite)
}

// TicketLink — POST /auth/ticket/link {ticket, password | reset | new_password}: «Это ваш аккаунт?».
// Пароль подтверждает аккаунт. Без пароля (reset) или с новым — только если почту доказал провайдер или код:
// тогда прежний пароль, входы и способы входа перестают действовать. reset оставляет аккаунт без пароля.
func (h *AuthHandler) TicketLink(c *gin.Context) {
	var req struct {
		Ticket      string `json:"ticket" binding:"required"`
		Password    string `json:"password"`
		NewPassword string `json:"new_password"`
		Reset       bool   `json:"reset"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || (req.Password == "") == (req.NewPassword == "" && !req.Reset) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request", "code": "bad_request"})
		return
	}
	t, ok := h.findTicket(req.Ticket, models.TicketLink)
	if !ok {
		ticketExpired(c)
		return
	}
	var user models.User
	if h.db.First(&user, t.UserID).Error != nil || user.TokenVersion != t.TokenVersion || !strings.EqualFold(user.Email, t.Email) {
		ticketExpired(c)
		return
	}
	invite, ok := h.openInvite(c, t.InviteToken)
	if !ok {
		return
	}
	p := ticketProof(*t)
	if req.NewPassword != "" || req.Reset {
		if !t.EmailTrusted {
			c.JSON(http.StatusForbidden, gin.H{"error": "enter the password of this account", "code": "password_required"})
			return
		}
		hash := noPassword
		if req.NewPassword != "" {
			if len([]rune(req.NewPassword)) < 8 {
				c.JSON(http.StatusBadRequest, gin.H{"error": "password must be at least 8 characters", "code": "password_too_short"})
				return
			}
			var err error
			if hash, err = auth.HashPassword(req.NewPassword); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "password is too long", "code": "password_too_long"})
				return
			}
		}
		ok := h.finish(c, user.ID, p, invite, func(tx *gorm.DB) error {
			if err := lockUser(tx, user.ID); err != nil {
				return err
			}
			if err := claimTicket(tx, t.ID); err != nil {
				return err
			}
			return takeOver(tx, user.ID, hash, p)
		})
		if ok {
			mail.SendAsync(mail.PasswordChanged(user.Email, user.Locale, webOrigin(c)))
			h.RevokeAppleSoon()
		}
		return
	}
	// Попытка засчитывается до проверки пароля: параллельные запросы не дадут больше пяти.
	res := h.db.Model(&models.AuthTicket{}).Where("id = ? AND used_at IS NULL AND attempts < ?", t.ID, ticketMaxAttempts).Update("attempts", gorm.Expr("attempts + 1"))
	if res.Error != nil || res.RowsAffected != 1 {
		ticketExpired(c)
		return
	}
	if auth.CheckPasswordTimingSafe(req.Password, user.PasswordHash) != nil {
		c.JSON(http.StatusForbidden, gin.H{"error": "wrong password", "code": "wrong_password"})
		return
	}
	added := false
	ok = h.finish(c, user.ID, p, invite, func(tx *gorm.DB) (err error) {
		if err := lockUser(tx, user.ID); err != nil {
			return err
		}
		// Пароль проверили до замка: его могли сменить или сбросить.
		if err := sameUser(tx, &user); errors.Is(err, errSessionEnded) {
			return errTicketGone
		} else if err != nil {
			return err
		}
		if err := claimTicket(tx, t.ID); err != nil {
			return err
		}
		if t.EmailTrusted {
			if err := tx.Model(&models.User{}).Where("id = ? AND email_verified_at IS NULL", user.ID).Update("email_verified_at", time.Now()).Error; err != nil {
				return err
			}
		}
		added, err = attachIdentity(tx, user.ID, p)
		return err
	})
	if ok && added {
		mail.SendAsync(mail.MethodAdded(user.Email, user.Locale, providerTitle(p.Provider), webOrigin(c)))
	}
}

// ── Способы входа в профиле ─────────────────────────────────────────────────

// Methods — GET /auth/methods: пароль, почта, подключённые способы.
func (h *AuthHandler) Methods(c *gin.Context) {
	user, ok := h.currentUser(c)
	if !ok {
		return
	}
	h.writeMethods(c, user)
}

func (h *AuthHandler) writeMethods(c *gin.Context, user *models.User) {
	var list []models.UserIdentity
	if err := h.db.Where("user_id = ?", user.ID).Order("id").Find(&list).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	ids := make([]gin.H, 0, len(list))
	for _, i := range list {
		ids = append(ids, gin.H{"provider": i.Provider, "email": i.Email, "created_at": i.CreatedAt})
	}
	c.JSON(http.StatusOK, gin.H{"has_password": user.PasswordHash != noPassword, "email": user.Email,
		"email_verified": user.EmailVerifiedAt != nil, "email_code": emailCodesEnabled(), "identities": ids})
}

// AddMethod — POST /auth/methods/:provider {id_token, nonce, code?, password | reauth}.
func (h *AuthHandler) AddMethod(c *gin.Context) {
	user, ok := h.currentUser(c)
	if !ok {
		return
	}
	req, id, ok := h.verifySocial(c, http.StatusForbidden)
	if !ok {
		return
	}
	if req.empty() {
		reauthRequired(c)
		return
	}
	if !h.confirmed(c, user, req.confirmation) {
		return
	}
	p := identityProof(id)
	p.RefreshTokenEnc = h.appleRefresh(c, id, req.Code)
	taken := errors.New("taken")
	err := h.db.Transaction(func(tx *gorm.DB) error {
		// Пока мы ходили в Apple, пароль могли сменить: подтверждение уже не действует.
		var version int
		if err := tx.Raw("SELECT token_version FROM users WHERE id = ? FOR UPDATE", user.ID).Scan(&version).Error; err != nil {
			return err
		}
		if version != user.TokenVersion {
			return errReauthGone
		}
		if err := useReauth(tx, user, req.confirmation); err != nil {
			return err
		}
		added, err := attachIdentity(tx, user.ID, p)
		if err == nil && !added {
			return taken
		}
		return err
	})
	if err != nil {
		_ = queueAppleRevocation(h.db, p) // транзакция откатилась — доступ Apple не понадобился
	}
	var pg *pgconn.PgError
	switch {
	case errors.Is(err, errReauthGone):
		reauthRequired(c)
	case errors.Is(err, taken), errors.As(err, &pg) && pg.Code == "23505":
		c.JSON(http.StatusConflict, gin.H{"error": "already connected", "code": "identity_taken"})
	case err != nil:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
	default:
		mail.SendAsync(mail.MethodAdded(user.Email, user.Locale, providerTitle(p.Provider), webOrigin(c)))
		h.writeMethods(c, user)
	}
}

// RemoveMethod — DELETE /auth/methods/:provider {password | reauth}. Последний способ входа не отключить.
func (h *AuthHandler) RemoveMethod(c *gin.Context) {
	user, ok := h.currentUser(c)
	if !ok {
		return
	}
	var body confirmation
	if err := c.ShouldBindJSON(&body); err != nil || body.empty() {
		reauthRequired(c)
		return
	}
	var ident models.UserIdentity
	if h.db.Where("user_id = ? AND provider = ?", user.ID, c.Param("provider")).First(&ident).Error != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "not connected", "code": "not_connected"})
		return
	}
	if !h.confirmed(c, user, body) {
		return
	}
	last := errors.New("last")
	err := h.db.Transaction(func(tx *gorm.DB) error {
		// Строка человека под замком: два отключения сразу не оставят его без входа.
		var locked models.User
		if err := tx.Raw("SELECT * FROM users WHERE id = ? FOR UPDATE", user.ID).Scan(&locked).Error; err != nil {
			return err
		}
		if err := useReauth(tx, user, body); err != nil {
			return err
		}
		var others int64
		if err := tx.Model(&models.UserIdentity{}).Where("user_id = ? AND id <> ?", user.ID, ident.ID).Count(&others).Error; err != nil {
			return err
		}
		if locked.PasswordHash == noPassword && others == 0 && (!emailCodesEnabled() || appleRelay(locked.Email)) {
			return last
		}
		if err := tx.Exec(`INSERT INTO apple_revocations (client_id, token_enc, attempts, next_at, created_at)
			SELECT client_id, refresh_token_enc, 0, now(), now() FROM user_identities
			WHERE id = ? AND provider = ? AND refresh_token_enc <> ''`, ident.ID, social.Apple).Error; err != nil {
			return err
		}
		return tx.Delete(&ident).Error
	})
	switch {
	case errors.Is(err, errReauthGone):
		reauthRequired(c)
	case errors.Is(err, last):
		c.JSON(http.StatusConflict, gin.H{"error": "this is the only way to sign in", "code": "last_method"})
	case err != nil:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
	default:
		h.RevokeAppleSoon()
		mail.SendAsync(mail.MethodRemoved(user.Email, user.Locale, providerTitle(ident.Provider), webOrigin(c)))
		h.writeMethods(c, user)
	}
}

// appleRelay — скрытая почта Apple: после отключения Apple письма на неё могут перестать доходить.
func appleRelay(email string) bool {
	return strings.HasSuffix(email, "@privaterelay.appleid.com") || strings.HasSuffix(email, "@private.icloud.com")
}

// ── Отзыв Apple и уборка ────────────────────────────────────────────────────

const revokeMaxAttempts = 30

// RevokeAppleSoon — отзыв доступа Apple сразу, в фоне; не вышло — повторит RunAuthJobs.
func (h *AuthHandler) RevokeAppleSoon() {
	if !h.Social.Enabled(social.Apple) {
		return
	}
	go ProcessAppleRevocations(h.db, h.Social)
}

// ProcessAppleRevocations отзывает доступ по очереди apple_revocations. Строку «забираем» сдвигом next_at:
// два сервера не отзовут одно и то же.
func ProcessAppleRevocations(db *gorm.DB, s *social.Service) {
	if !s.Enabled(social.Apple) {
		return
	}
	var rows []models.AppleRevocation
	if db.Where("next_at <= ?", time.Now()).Order("id").Limit(100).Find(&rows).Error != nil {
		return
	}
	for _, r := range rows {
		res := db.Model(&models.AppleRevocation{}).Where("id = ? AND next_at <= ?", r.ID, time.Now()).
			Updates(map[string]any{"next_at": time.Now().Add(time.Hour), "attempts": gorm.Expr("attempts + 1")})
		if res.Error != nil || res.RowsAffected != 1 {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		err := s.RevokeApple(ctx, r.ClientID, r.TokenEnc)
		cancel()
		if err != nil && !errors.Is(err, social.ErrCodeRejected) && r.Attempts+1 < revokeMaxAttempts {
			log.Printf("social: отзыв Apple %d, попытка %d: %v", r.ID, r.Attempts+1, err)
			continue
		}
		if err != nil {
			observability.CaptureMessage("social: доступ Apple не отозван, повторов больше не будет: " + err.Error())
		}
		db.Delete(&models.AppleRevocation{}, r.ID)
	}
}

// RunAuthJobs — раз в час на ведущем сервере: отзыв Apple и уборка истёкших nonce, билетов и кодов.
func RunAuthJobs(db *gorm.DB, s *social.Service) {
	now := time.Now()
	// Вошёл через Apple, но регистрацию не закончил: доступ, который нам не нужен, отзываем.
	db.Exec(`INSERT INTO apple_revocations (client_id, token_enc, attempts, next_at, created_at)
		SELECT t.client_id, t.refresh_token_enc, 0, now(), now() FROM auth_tickets t
		WHERE t.expires_at < ? AND t.used_at IS NULL AND t.provider = ? AND t.refresh_token_enc <> ''
		  AND NOT EXISTS (SELECT 1 FROM user_identities i WHERE i.provider = t.provider AND i.subject = t.subject)`, now.Add(-24*time.Hour), social.Apple)
	db.Where("expires_at < ?", now.Add(-24*time.Hour)).Delete(&models.AuthTicket{})
	db.Where("expires_at < ?", now.Add(-time.Hour)).Delete(&models.AuthNonce{})
	db.Where("created_at < ?", now.Add(-48*time.Hour)).Delete(&models.EmailCode{})
	// Осиротевшие привязки (аккаунт удалила версия сервера, которая о них не знала).
	db.Exec(`INSERT INTO apple_revocations (client_id, token_enc, attempts, next_at, created_at)
		SELECT client_id, refresh_token_enc, 0, now(), now() FROM user_identities i
		WHERE provider = ? AND refresh_token_enc <> '' AND NOT EXISTS (SELECT 1 FROM users u WHERE u.id = i.user_id)`, social.Apple)
	db.Exec(`DELETE FROM user_identities i WHERE NOT EXISTS (SELECT 1 FROM users u WHERE u.id = i.user_id)`)
	ProcessAppleRevocations(db, s)
}
