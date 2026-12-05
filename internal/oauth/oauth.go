// Package oauth — сервер авторизации OAuth 2.1 для MCP: человек подключает к дому своё ИИ-приложение.
//
// Поток: приложение находит нас по /.well-known/*, регистрируется сам (RFC 7591), открывает /oauth/authorize →
// мы отправляем человека на экран согласия в приложении (/app/oauth-consent) → он выбирает дом и жмёт «Разрешить» →
// приложение меняет код на токены (PKCE S256, RFC 8707 resource) → ходит в /mcp с Bearer-токеном.
// Подключить может только тот, у кого в доме manage_recipes (основной админ и админы); права (rights.go) проверяются заново на каждом вызове.
// Коды и токены хранятся только хэшем. docs/work/recipes-mcp/PRD.md во фронте.
package oauth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"podlevskikh/awesomeProject/internal/mail"
	"podlevskikh/awesomeProject/internal/middleware"
	"podlevskikh/awesomeProject/internal/models"
	"podlevskikh/awesomeProject/internal/notify"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// Scope — прежнее право, только рецепты дома; остальные права — rights.go. offline_access — приложение просит его, чтобы получить токен обновления.
	Scope        = "recipes"
	ScopeOffline = "offline_access"
	AccessTTL    = time.Hour
	RefreshTTL   = 60 * 24 * time.Hour
	CodeTTL      = 60 * time.Second
	RequestTTL   = 10 * time.Minute
	// maxBody — предел тела регистрации и обмена кода: они открыты всем без входа.
	maxBody = 32 * 1024
	// DefaultIssuer — адрес сервера на проде.
	DefaultIssuer = "https://www.helperday.app"
	// LocalClientName — программа на этом же компьютере (адрес возврата — localhost); приложение показывает её словами.
	LocalClientName = "localhost"
	// RefreshGrace — повтор того же токена обновления в эти секунды (потерянный ответ, повтор запроса)
	// не считаем утечкой: выдаём новую пару, но не чаще одного раза.
	RefreshGrace = 30 * time.Second
)

// Server — обработчики OAuth.
type Server struct {
	DB *gorm.DB

	annMu     sync.Mutex
	announced map[string]time.Time
}

// Connected — подключили ИИ-приложение (метрика mcp_connected); ставит server.NewRouter. Вызывается после коммита.
var Connected func(c *gin.Context, userID, orgID uint, clientName string)

// New — сервер OAuth над базой.
func New(db *gorm.DB) *Server { return &Server{DB: db} }

// Issuer — наш адрес: OAUTH_ISSUER, для localhost — адрес запроса (локальные проверки), иначе прод.
// По Host/X-Forwarded-* строим адрес только для localhost: их подставляет кто угодно.
func Issuer(r *http.Request) string {
	if v := strings.TrimRight(strings.TrimSpace(os.Getenv("OAUTH_ISSUER")), "/"); v != "" {
		return v
	}
	if r != nil && isLoopbackHost(r.Host) {
		return "http://" + r.Host
	}
	return DefaultIssuer
}

// MCPURL — адрес MCP-сервера (он же resource в токенах).
func MCPURL(r *http.Request) string { return Issuer(r) + "/mcp" }

// ResourceMetadataURL — куда отправляет WWW-Authenticate при 401 на /mcp.
func ResourceMetadataURL(r *http.Request) string {
	return Issuer(r) + "/.well-known/oauth-protected-resource/mcp"
}

func consentURL(r *http.Request) string {
	if v := strings.TrimSpace(os.Getenv("OAUTH_CONSENT_URL")); v != "" {
		return v
	}
	return Issuer(r) + "/app/oauth-consent"
}

func isLoopbackHost(hostport string) bool {
	h := hostport
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		h = host
	}
	h = strings.Trim(strings.ToLower(h), "[]")
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// Register вешает маршруты OAuth на роутер. authMw — вход в приложение (для экрана согласия и «Подключений»).
func (s *Server) Register(router *gin.Engine, authMw gin.HandlerFunc, registerLimit, authorizeLimit, tokenLimit, revokeLimit gin.HandlerFunc) {
	router.GET("/.well-known/oauth-protected-resource", s.protectedResource)
	router.GET("/.well-known/oauth-protected-resource/mcp", s.protectedResource)
	router.GET("/.well-known/oauth-authorization-server", s.serverMetadata)
	router.POST("/oauth/register", registerLimit, s.register)
	router.GET("/oauth/authorize", authorizeLimit, s.authorize)
	router.POST("/oauth/token", tokenLimit, s.token)
	router.POST("/oauth/revoke", revokeLimit, s.revoke)
	router.GET("/oauth/requests/:id", authMw, s.getRequest)
	router.POST("/oauth/requests/:id/decision", authMw, s.decide)
	router.POST("/oauth/requests/:id/release", authMw, s.release)
	router.GET("/me/connections", authMw, s.listConnections)
	router.PUT("/me/connections/:id/rights", authMw, s.setRights)
	router.DELETE("/me/connections/:id", authMw, s.revokeConnection)
}

func (s *Server) protectedResource(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"resource":                 MCPURL(c.Request),
		"authorization_servers":    []string{Issuer(c.Request)},
		"scopes_supported":         Offered(),
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "Helper's Day",
	})
}

func (s *Server) serverMetadata(c *gin.Context) {
	iss := Issuer(c.Request)
	c.JSON(http.StatusOK, gin.H{
		"issuer":                 iss,
		"authorization_endpoint": iss + "/oauth/authorize",
		"token_endpoint":         iss + "/oauth/token",
		"registration_endpoint":  iss + "/oauth/register",
		"revocation_endpoint":    iss + "/oauth/revoke",
		"revocation_endpoint_auth_methods_supported":     []string{"none"},
		"response_types_supported":                       []string{"code"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"scopes_supported":                               append(Offered(), ScopeOffline),
		"authorization_response_iss_parameter_supported": true, // RFC 9207: iss есть в каждом ответе
	})
}

// ── Регистрация клиента (RFC 7591) ──────────────────────────────────────────

// redirectNames — адреса возврата ИИ-приложений, которым отдаём код: точный адрес → название приложения.
// Личных адресов ChatGPT (…/connector/oauth/<id>) здесь нет намеренно: они для серверов без iss, а мы его отдаём (RFC 9207);
// с ними чужой коннектор мог бы увести код на свой token endpoint.
// Список закрытый и точный: с любым адресом чужой сайт сам зарегистрировался бы и попросил доступ к дому.
// Новый адрес — только по справке самого приложения или из его запроса на регистрацию, и только адрес,
// на который код нельзя увести другому (общие переадресаторы с «*» в пути сюда не добавляем).
var redirectNames = map[string]string{
	"https://claude.ai/api/mcp/auth_callback":                          "Claude", // claude.com/docs/connectors/building/authentication
	"https://claude.com/api/mcp/auth_callback":                         "Claude",
	"https://chatgpt.com/connector_platform_oauth_redirect":            "ChatGPT", // developers.openai.com/apps-sdk/build/auth
	"https://grok.com/connectors-oauth-exchange-code/":                 "Grok",    // из запроса Grok; в справке xAI адреса нет
	"https://www.perplexity.ai/rest/connections/oauth_callback":        "Perplexity",
	"https://enterprise.perplexity.ai/rest/connections/oauth_callback": "Perplexity",
}

// redirectClient — чей это адрес возврата. ok = false — код туда не отдаём.
// Имя, которое клиент прислал сам, не показываем: его выбирает кто угодно («Helper's Day официальный»).
func redirectClient(raw string) (name string, ok bool) {
	if len(raw) > 500 {
		return "", false
	}
	if n, ok := redirectNames[raw]; ok {
		return n, true
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Fragment != "" || !isLoopbackHost(u.Host) {
		return "", false
	}
	return LocalClientName, true
}

// displayName — как назвать клиента на экране согласия и в «Подключениях».
func displayName(redirect string) string {
	n, _ := redirectClient(redirect)
	return n
}

// sameRedirect — адрес из запроса совпадает с зарегистрированным; у локальных адресов порт не важен (RFC 8252).
func sameRedirect(registered, got string) bool {
	if registered == got {
		return true
	}
	a, err1 := url.Parse(registered)
	b, err2 := url.Parse(got)
	if err1 != nil || err2 != nil || a.Scheme != "http" || b.Scheme != "http" {
		return false
	}
	return isLoopbackHost(a.Host) && isLoopbackHost(b.Host) && a.Hostname() == b.Hostname() && a.Path == b.Path && a.RawQuery == b.RawQuery
}

func (s *Server) register(c *gin.Context) {
	var in struct {
		RedirectURIs []string `json:"redirect_uris"`
		ClientName   string   `json:"client_name"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBody)
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_client_metadata", "error_description": "bad JSON"})
		return
	}
	if len(in.RedirectURIs) == 0 || len(in.RedirectURIs) > 10 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_redirect_uri", "error_description": "1–10 redirect_uris required"})
		return
	}
	// Из списка оставляем знакомые адреса (RFC 7591 §3.2.1 это разрешает): приложение может прислать и запасные.
	var kept []string
	for _, u := range in.RedirectURIs {
		if _, ok := redirectClient(u); ok {
			kept = append(kept, u)
		}
	}
	if len(kept) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_redirect_uri", "error_description": "redirect_uri not allowed"})
		return
	}
	// Секретов не выдаём: клиент публичный, код защищает PKCE. Просил другое — отвечаем, что будет none.
	name := strings.TrimSpace(in.ClientName)
	if r := []rune(name); len(r) > 60 {
		name = string(r[:60])
	}
	if name == "" {
		name = displayName(kept[0])
	}
	s.cleanup(time.Now())
	uris, _ := json.Marshal(kept)
	cl := models.OAuthClient{ClientID: "hd_" + randomHex(16), Name: name, RedirectURIs: string(uris)}
	if err := s.DB.Create(&cl).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "server_error"})
		return
	}
	c.JSON(http.StatusCreated, gin.H{
		"client_id":                  cl.ClientID,
		"client_id_issued_at":        cl.CreatedAt.Unix(),
		"client_name":                cl.Name,
		"redirect_uris":              kept,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
}

func (s *Server) client(clientID string) (*models.OAuthClient, []string) {
	var cl models.OAuthClient
	if clientID == "" || s.DB.Where("client_id = ?", clientID).First(&cl).Error != nil {
		return nil, nil
	}
	var uris []string
	_ = json.Unmarshal([]byte(cl.RedirectURIs), &uris)
	return &cl, uris
}

// ── Авторизация ─────────────────────────────────────────────────────────────

var challengeRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43,128}$`)

// scopeOK — что попросило приложение: только знакомые права. Это ещё не доступ: что дать, выбирает человек на экране согласия.
func scopeOK(raw string) (string, bool) {
	var out []string
	on, asked := enabled(), false
	for _, r := range strings.Fields(raw) {
		if _, known := rightCaps[r]; !known && r != ScopeOffline {
			return "", false
		}
		asked = asked || r != ScopeOffline
		// Выключенное на сервере не предлагаем; всё попрошенное выключено — отказ, а не доступ к чему-то другому.
		if (r == ScopeOffline || on[r]) && !contains(out, r) {
			out = append(out, r)
		}
	}
	scope := strings.Join(out, " ")
	return scope, !asked || onlyRights(scope) != ""
}

// resourceOK — RFC 8707: токен выдаём только для нашего MCP-сервера.
func resourceOK(r *http.Request, res string) bool {
	if res == "" {
		return true
	}
	res = strings.TrimRight(res, "/")
	return res == MCPURL(r) || res == Issuer(r)
}

// repeated — параметр прислали дважды (OAuth 2.1 это запрещает: каждая сторона могла бы прочесть своё значение).
func repeated(v url.Values) bool {
	for _, vs := range v {
		if len(vs) > 1 {
			return true
		}
	}
	return false
}

func redirectWith(base string, params url.Values) string {
	u, err := url.Parse(base)
	if err != nil {
		return base
	}
	q := u.Query()
	for k, vs := range params {
		for _, v := range vs {
			q.Set(k, v)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (s *Server) authorize(c *gin.Context) {
	q := c.Request.URL.Query()
	if repeated(q) {
		c.String(http.StatusBadRequest, "Repeated parameter.")
		return
	}
	cl, uris := s.client(q.Get("client_id"))
	redirect := q.Get("redirect_uri")
	if cl == nil {
		c.String(http.StatusBadRequest, "Unknown client. Remove the connector in your AI app and add it again.")
		return
	}
	okRedirect := false
	for _, u := range uris {
		okRedirect = okRedirect || sameRedirect(u, redirect)
	}
	// И сам адрес должен быть в списке: «http://x@localhost», «…#f» и адрес, убранный из списка, не проходят.
	if _, ok := redirectClient(redirect); !ok {
		okRedirect = false
	}
	if redirect == "" || !okRedirect {
		c.String(http.StatusBadRequest, "redirect_uri does not match the registered one.")
		return
	}
	// Дальше ошибки — обратно клиенту, как велит OAuth.
	state := q.Get("state")
	back := func(code, desc string) {
		c.Redirect(http.StatusFound, redirectWith(redirect, url.Values{"error": {code}, "error_description": {desc}, "state": {state}, "iss": {Issuer(c.Request)}}))
	}
	if q.Get("response_type") != "code" {
		back("unsupported_response_type", "response_type must be code")
		return
	}
	if q.Get("code_challenge_method") != "S256" || !challengeRe.MatchString(q.Get("code_challenge")) {
		back("invalid_request", "PKCE with S256 is required")
		return
	}
	scope, ok := scopeOK(q.Get("scope"))
	if !ok {
		back("invalid_scope", "unknown scope")
		return
	}
	if !resourceOK(c.Request, q.Get("resource")) {
		back("invalid_target", "unknown resource")
		return
	}
	if len(state) > 500 {
		back("invalid_request", "state is too long")
		return
	}
	now := time.Now()
	s.cleanup(now)
	mark := browserMark(c)
	req := models.OAuthRequest{ID: randomToken(24), ClientID: cl.ClientID, RedirectURI: redirect, State: state,
		CodeChallenge: q.Get("code_challenge"), Scope: scope, Resource: MCPURL(c.Request), BrowserHash: hash(mark),
		ExpiresAt: now.Add(RequestTTL)}
	if err := s.DB.Create(&req).Error; err != nil {
		back("server_error", "try again")
		return
	}
	setBrowserMark(c, mark)
	c.Redirect(http.StatusFound, consentURL(c.Request)+"?req="+url.QueryEscape(req.ID))
}

// cleanup — убрать отработавшее, чтобы таблицы не росли: истёкшие запросы и коды, истёкшие и отозванные токены,
// давно отозванные подключения, клиентов без подключений старше недели. Не чаще раза в 10 минут.
func (s *Server) cleanup(now time.Time) {
	if !cleanupGate.allow(now) {
		return
	}
	day := now.Add(-24 * time.Hour)
	s.DB.Where("expires_at < ?", now).Delete(&models.OAuthRequest{})
	s.DB.Where("expires_at < ?", day).Delete(&models.OAuthCode{})
	s.DB.Where("expires_at < ? OR revoked_at < ?", day, day).Delete(&models.OAuthToken{})
	s.DB.Where("revoked_at < ?", now.Add(-30*24*time.Hour)).Delete(&models.OAuthGrant{})
	s.DB.Where("created_at < ? AND client_id NOT IN (?)", now.Add(-7*24*time.Hour),
		s.DB.Model(&models.OAuthGrant{}).Select("client_id")).Delete(&models.OAuthClient{})
}

type gate struct {
	mu   sync.Mutex
	last time.Time
}

func (g *gate) allow(now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if now.Sub(g.last) < 10*time.Minute {
		return false
	}
	g.last = now
	return true
}

var cleanupGate = &gate{}

// Метка браузера (M3, найдено при проверке безопасности 04.12.2026): запрос на доступ принимает только тот браузер,
// в котором подключение начали. Иначе чужая ссылка на согласие, присланная человеку, подключила бы его дом
// к ИИ-аккаунту того, кто её прислал. Метка — случайная, в cookie только для /oauth/ (и /oauth/authorize: второе подключение в том же браузере
// не перебивает первое), в базе — её хеш.
const browserCookie = "hd_oauth_browser"

var browserMarkRe = regexp.MustCompile(`^[A-Za-z0-9_-]{32}$`)

// browserMark — метка этого браузера: прежняя, если есть (несколько подключений подряд в одном браузере), иначе новая.
func browserMark(c *gin.Context) string {
	if v, err := c.Cookie(browserCookie); err == nil && browserMarkRe.MatchString(v) {
		return v
	}
	return randomToken(24)
}

func setBrowserMark(c *gin.Context, mark string) {
	secure := c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https"
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(browserCookie, mark, int(RequestTTL/time.Second), "/oauth/", "", secure, true)
}

// sameBrowser — запрос открыт в том браузере, где его начали. Запросы без метки (созданные до неё) — как раньше.
func sameBrowser(c *gin.Context, req *models.OAuthRequest) bool {
	if req.BrowserHash == "" {
		return true
	}
	v, err := c.Cookie(browserCookie)
	return err == nil && subtle.ConstantTimeCompare([]byte(hash(v)), []byte(req.BrowserHash)) == 1
}

// pending — запрос на доступ, который открыл этот человек (или ещё никто).
func (s *Server) pending(c *gin.Context) (*models.OAuthRequest, uint, bool) {
	uid := c.GetUint(middleware.ContextKeyUserID)
	var req models.OAuthRequest
	if err := s.DB.Where("id = ? AND expires_at > ?", c.Param("id"), time.Now()).First(&req).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "request not found or expired", "code": "expired"})
		return nil, 0, false
	}
	// Чужой браузер запрос не берёт и не видит: ни дома, ни права, ни почты вошедшего.
	if !sameBrowser(c, &req) {
		c.JSON(http.StatusForbidden, gin.H{"error": "this connection was started in another browser", "code": "other_browser"})
		return nil, 0, false
	}
	if req.UserID != nil && *req.UserID != uid {
		c.JSON(http.StatusNotFound, gin.H{"error": "request not found or expired", "code": "expired"})
		return nil, 0, false
	}
	if req.UserID == nil {
		// Первый, кто открыл, — владелец запроса; гонку закрываем условием.
		res := s.DB.Model(&models.OAuthRequest{}).Where("id = ? AND user_id IS NULL", req.ID).Update("user_id", uid)
		if res.RowsAffected == 0 {
			s.DB.First(&req, "id = ?", req.ID)
			if req.UserID == nil || *req.UserID != uid {
				c.JSON(http.StatusNotFound, gin.H{"error": "request not found or expired", "code": "expired"})
				return nil, 0, false
			}
		}
		req.UserID = &uid
	}
	return &req, uid, true
}

// homes — дома, где человек может подключить коннектор (manage_recipes).
func (s *Server) homes(uid uint) []gin.H {
	var ms []models.Membership
	s.DB.Where("user_id = ? AND status = ?", uid, models.MembershipActive).Order("id").Find(&ms)
	out := []gin.H{}
	for i := range ms {
		if !middleware.Can(&ms[i], middleware.CapManageRecipes) {
			continue
		}
		var org models.Organization
		if s.DB.Select("id", "name").First(&org, ms[i].OrganizationID).Error != nil {
			continue
		}
		out = append(out, gin.H{"org_id": org.ID, "name": org.Name, "role": ms[i].Role})
	}
	return out
}

// onlyRights — права без offline_access.
func onlyRights(scope string) string {
	out := []string{}
	for _, r := range strings.Fields(scope) {
		if r != ScopeOffline {
			out = append(out, r)
		}
	}
	return strings.Join(out, " ")
}

func (s *Server) getRequest(c *gin.Context) {
	req, uid, ok := s.pending(c)
	if !ok {
		return
	}
	name := displayName(req.RedirectURI)
	// Чей это вход на самом деле: экран показывает его, а не то, что помнит вкладка.
	var u models.User
	s.DB.Select("id", "email").First(&u, uid)
	c.JSON(http.StatusOK, gin.H{"account": u.Email, "id": req.ID, "client_name": name, "local": name == LocalClientName, "scope": req.Scope, "rights": requestRights(onlyRights(req.Scope)), "homes": s.homes(uid),
		"expires_at": req.ExpiresAt})
}

// release — «Войти другим аккаунтом» на экране согласия: открывший отпускает запрос, и его берёт следующий вошедший.
// Отпустить может только тот, чей он сейчас; срок (RequestTTL) не продлевается.
func (s *Server) release(c *gin.Context) {
	req, uid, ok := s.pending(c)
	if !ok {
		return
	}
	res := s.DB.Model(&models.OAuthRequest{}).Where("id = ? AND user_id = ?", req.ID, uid).Update("user_id", nil)
	if res.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "db error"})
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) decide(c *gin.Context) {
	var in struct {
		Approve bool `json:"approve"`
		OrgID   uint `json:"org_id"`
		// Rights — что человек включил. Нет вовсе (экран прежней версии) — только рецепты; null — ошибка экрана.
		Rights json.RawMessage `json:"rights"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBody)
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	req, uid, ok := s.pending(c)
	if !ok {
		return
	}
	backErr := func(code string) {
		s.DB.Delete(&models.OAuthRequest{}, "id = ? AND user_id = ?", req.ID, uid)
		c.JSON(http.StatusOK, gin.H{"redirect": redirectWith(req.RedirectURI, url.Values{"error": {code}, "state": {req.State}, "iss": {Issuer(c.Request)}})})
	}
	if !in.Approve {
		backErr("access_denied")
		return
	}
	var m models.Membership
	if s.DB.Where("user_id = ? AND organization_id = ? AND status = ?", uid, in.OrgID, models.MembershipActive).First(&m).Error != nil ||
		!middleware.Can(&m, middleware.CapManageRecipes) {
		c.JSON(http.StatusForbidden, gin.H{"error": "only those who run the home can connect an app", "code": "forbidden"})
		return
	}
	rights := []string{Scope}
	if in.Rights != nil {
		var picked []string
		err := json.Unmarshal(in.Rights, &picked)
		if err == nil {
			rights, err = chosen(picked, Offered())
		}
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "choose at least one right of the offered ones", "code": "bad_rights"})
			return
		}
	}
	scope := withOffline(rights, req.Scope)
	name := displayName(req.RedirectURI)
	code := randomToken(32)
	err := s.DB.Transaction(func(tx *gorm.DB) error {
		// Запрос одноразовый: удалили — значит решение принято один раз. Отпущенный (release) за это время — уже не его.
		if res := tx.Delete(&models.OAuthRequest{}, "id = ? AND user_id = ?", req.ID, uid); res.Error != nil || res.RowsAffected == 0 {
			return errors.New("request already used")
		}
		// Роль могли понизить, пока человек думал: ждём и смотрим ещё раз. Иначе подключение, созданное между
		// понижением и отзывом, ожило бы при следующем повышении.
		var now models.Membership
		if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).First(&now, m.ID).Error; err != nil {
			return err
		}
		if now.Status != models.MembershipActive || !middleware.Can(&now, middleware.CapManageRecipes) {
			return errors.New("no longer allowed")
		}
		// Пароль могли сменить, пока человек думал: ждём и сверяем версию входа. Иначе подключение, одобренное
		// старым входом в ту же секунду, пережило бы смену пароля (MCP-58). Порядок замков: дом, затем человек.
		if tv, ok := c.Get(middleware.ContextKeyTokenVersion); ok {
			var ver int
			if err := tx.Raw("SELECT token_version FROM users WHERE id = ? FOR SHARE", uid).Scan(&ver).Error; err != nil {
				return err
			}
			if v, _ := tv.(int); v != ver {
				return errors.New("session ended")
			}
		}
		g := models.OAuthGrant{ClientID: req.ClientID, ClientName: name, UserID: uid, OrgID: in.OrgID, Scope: scope, Resource: req.Resource}
		if err := tx.Create(&g).Error; err != nil {
			return err
		}
		return tx.Create(&models.OAuthCode{CodeHash: hash(code), ClientID: req.ClientID, RedirectURI: req.RedirectURI,
			CodeChallenge: req.CodeChallenge, Scope: scope, Resource: req.Resource, UserID: uid, OrgID: in.OrgID,
			GrantID: g.ID, ExpiresAt: time.Now().Add(CodeTTL)}).Error
	})
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "request not found or expired", "code": "expired"})
		return
	}
	if Connected != nil {
		Connected(c, uid, in.OrgID, name)
	}
	c.JSON(http.StatusOK, gin.H{"redirect": redirectWith(req.RedirectURI, url.Values{"code": {code}, "state": {req.State},
		"iss": {Issuer(c.Request)}})})
}

// ── Токены ──────────────────────────────────────────────────────────────────

func tokenErr(c *gin.Context, code, desc string) {
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusBadRequest, gin.H{"error": code, "error_description": desc})
}

func (s *Server) token(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBody)
	if err := c.Request.ParseForm(); err != nil {
		tokenErr(c, "invalid_request", "form expected")
		return
	}
	f := c.Request.PostForm
	if repeated(f) {
		tokenErr(c, "invalid_request", "repeated parameter")
		return
	}
	switch f.Get("grant_type") {
	case "authorization_code":
		s.exchangeCode(c, f)
	case "refresh_token":
		s.refresh(c, f)
	default:
		tokenErr(c, "unsupported_grant_type", "authorization_code or refresh_token")
	}
}

// revoke — отзыв токена (RFC 7009): ИИ-приложение сообщает, что его отключили у себя.
// Любой токен подключения — доступа или обновления — закрывает всё подключение: в «Подключениях» оно пропадает.
// Ответ всегда 200, даже на неизвестный токен (RFC 7009, 2.2): по ответу не понять, был ли такой токен.
func (s *Server) revoke(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBody)
	if err := c.Request.ParseForm(); err != nil {
		tokenErr(c, "invalid_request", "form expected")
		return
	}
	f := c.Request.PostForm
	if repeated(f) || f.Get("token") == "" {
		tokenErr(c, "invalid_request", "token expected")
		return
	}
	// Закрывает только живой токен: истёкший или уже обменянный (старый токен обновления) подключение не трогает —
	// иначе его закрыл бы любой, у кого остался давний токен. Приложения у нас публичные (без секрета):
	// доказательство — сам токен; client_id необязателен, но если прислан чужой — отказ (RFC 7009, 2.1).
	var t models.OAuthToken
	now := time.Now()
	if s.DB.Where("token_hash = ? AND revoked_at IS NULL AND expires_at > ? AND used_at IS NULL", hash(f.Get("token")), now).First(&t).Error == nil {
		var g models.OAuthGrant
		if s.DB.First(&g, t.GrantID).Error == nil {
			if cid := f.Get("client_id"); cid != "" && cid != g.ClientID {
				tokenErr(c, "invalid_client", "token was issued to another client")
				return
			}
			s.revokeGrant(g.ID)
		}
	}
	c.Header("Cache-Control", "no-store")
	c.Status(http.StatusOK)
}

// activeGrant — подключение не отозвано, и у человека в доме всё ещё есть manage_recipes.
func (s *Server) activeGrant(id uint) (*models.OAuthGrant, bool) {
	var g models.OAuthGrant
	if s.DB.First(&g, id).Error != nil || g.RevokedAt != nil {
		return nil, false
	}
	var m models.Membership
	if s.DB.Where("user_id = ? AND organization_id = ? AND status = ?", g.UserID, g.OrgID, models.MembershipActive).First(&m).Error != nil ||
		!middleware.Can(&m, middleware.CapManageRecipes) {
		return nil, false
	}
	return &g, true
}

func (s *Server) exchangeCode(c *gin.Context, f url.Values) {
	var code models.OAuthCode
	if s.DB.Where("code_hash = ?", hash(f.Get("code"))).First(&code).Error != nil {
		tokenErr(c, "invalid_grant", "unknown code")
		return
	}
	if code.UsedAt != nil {
		// Код показали дважды — кто-то перехватил: отзываем подключение.
		s.revokeGrant(code.GrantID)
		tokenErr(c, "invalid_grant", "code already used")
		return
	}
	now := time.Now()
	if res := s.DB.Model(&models.OAuthCode{}).Where("id = ? AND used_at IS NULL", code.ID).Update("used_at", now); res.RowsAffected == 0 {
		s.revokeGrant(code.GrantID)
		tokenErr(c, "invalid_grant", "code already used")
		return
	}
	if now.After(code.ExpiresAt) {
		tokenErr(c, "invalid_grant", "code expired")
		return
	}
	if f.Get("client_id") != code.ClientID || f.Get("redirect_uri") != code.RedirectURI {
		tokenErr(c, "invalid_grant", "client_id or redirect_uri mismatch")
		return
	}
	if !pkceOK(f.Get("code_verifier"), code.CodeChallenge) {
		tokenErr(c, "invalid_grant", "PKCE verification failed")
		return
	}
	if !resourceOK(c.Request, f.Get("resource")) {
		tokenErr(c, "invalid_target", "unknown resource")
		return
	}
	g, ok := s.activeGrant(code.GrantID)
	if !ok {
		tokenErr(c, "invalid_grant", "access revoked")
		return
	}
	// Подключили то же самое ещё раз — действует новый выбор: прежнее, возможно более широкое, подключение закрываем.
	// «То же самое» — то же приложение (имя по адресу возврата, подделать нельзя), а не тот же client_id:
	// Claude, ChatGPT, Grok регистрируются заново при каждом подключении, а при «Отключить» у себя нам не сообщают —
	// без этого прежнее подключение жило бы до 60 дней рядом с новым (MCP-57).
	// Программы на компьютере (localhost) — по client_id: на двух компьютерах это два разных подключения.
	var old []uint
	q := s.DB.Model(&models.OAuthGrant{}).Where("user_id = ? AND org_id = ? AND id < ? AND revoked_at IS NULL", g.UserID, g.OrgID, g.ID)
	if g.ClientName == LocalClientName {
		q = q.Where("client_id = ?", g.ClientID)
	} else {
		q = q.Where("(client_id = ? OR client_name = ?)", g.ClientID, g.ClientName)
	}
	q.Pluck("id", &old)
	for _, id := range old {
		s.revokeGrant(id)
	}
	s.announce(c.Request, *g, false)
	s.issue(c, g)
}

// announce — о подключении (more — о том, что подключённому разрешили больше) узнаёт сам человек письмом,
// а о чужом — основной админ. Чужой, завладевший открытым приложением, молча ИИ не подключит.
func (s *Server) announce(r *http.Request, g models.OAuthGrant, more bool) {
	var u models.User
	var org models.Organization
	if s.DB.Select("id", "email", "locale").First(&u, g.UserID).Error != nil || s.DB.Select("id", "name").First(&org, g.OrgID).Error != nil {
		return
	}
	app := g.ClientName
	if app == LocalClientName {
		app = "AI"
	}
	if u.Email != "" && s.mayMail(g.ID, g.Scope, time.Now()) {
		mail.SendAsync(mail.AppConnected(u.Email, u.Locale, app, org.Name, Issuer(r)+"/app/connections", more))
	}
	notify.AppConnected(s.DB, g.OrgID, g.UserID, g.ID, app, g.Scope)
}

func (s *Server) refresh(c *gin.Context, f url.Values) {
	var t0 models.OAuthToken
	if s.DB.Where("token_hash = ? AND kind = ?", hash(f.Get("refresh_token")), models.OAuthRefresh).First(&t0).Error != nil {
		tokenErr(c, "invalid_grant", "unknown refresh token")
		return
	}
	var errCode, errDesc, access, refresh string
	var granted *models.OAuthGrant
	err := s.DB.Transaction(func(tx *gorm.DB) error {
		// Обмены одного подключения идут по очереди: иначе повтор успевал между отметкой «обменян» и выдачей пары
		// и оставлял две живые цепочки (MCP-59).
		var g models.OAuthGrant
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&g, t0.GrantID).Error; err != nil {
			errCode, errDesc = "invalid_grant", "access revoked"
			return nil
		}
		var t models.OAuthToken
		if err := tx.First(&t, t0.ID).Error; err != nil {
			return err
		}
		now := time.Now()
		fail := func(code, desc string, closeGrant bool) error {
			errCode, errDesc = code, desc
			if closeGrant {
				return revokeGrantTx(tx, g.ID, now)
			}
			return nil
		}
		give := func() error {
			if _, ok := s.activeGrant(g.ID); !ok {
				return fail("invalid_grant", "access revoked", false)
			}
			var err error
			access, refresh, err = issueTx(tx, g.ID, now)
			granted = &g
			return err
		}
		if t.UsedAt != nil {
			// Повтор сразу после обмена (ответ потерялся) — ещё одна пара, один раз; позже — утечка: отзываем подключение.
			// Цепочка остаётся одна: пару первого обмена закрываем — до приложения она, видимо, не дошла.
			if now.Sub(*t.UsedAt) > RefreshGrace || t.RevokedAt != nil {
				return fail("invalid_grant", "refresh token already used", true)
			}
			if cid := f.Get("client_id"); cid != "" && cid != g.ClientID {
				return fail("invalid_grant", "client_id mismatch", true)
			}
			if !resourceOK(c.Request, f.Get("resource")) {
				return fail("invalid_target", "unknown resource", false)
			}
			if err := tx.Model(&models.OAuthToken{}).Where("grant_id = ? AND (id = ? OR created_at >= ?) AND revoked_at IS NULL", g.ID, t.ID, *t.UsedAt).
				Update("revoked_at", now).Error; err != nil {
				return err
			}
			return give()
		}
		if t.RevokedAt != nil {
			// Отозван, но не обменян: его пару закрыли при повторе — у кого он, тот не настоящее приложение
			// (или подключение уже закрыто). Закрываем подключение: укравший не должен остаться единственным.
			return fail("invalid_grant", "refresh token revoked", true)
		}
		if now.After(t.ExpiresAt) {
			return fail("invalid_grant", "refresh token expired", false)
		}
		if err := tx.Model(&models.OAuthToken{}).Where("id = ?", t.ID).Update("used_at", now).Error; err != nil {
			return err
		}
		if cid := f.Get("client_id"); cid != "" && cid != g.ClientID {
			return fail("invalid_grant", "client_id mismatch", false)
		}
		if !resourceOK(c.Request, f.Get("resource")) {
			return fail("invalid_target", "unknown resource", false)
		}
		return give()
	})
	switch {
	case err != nil:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "server_error"})
	case errCode != "":
		tokenErr(c, errCode, errDesc)
	default:
		s.respondTokens(c, granted, access, refresh)
	}
}

func (s *Server) issue(c *gin.Context, g *models.OAuthGrant) {
	var access, refresh string
	err := s.DB.Transaction(func(tx *gorm.DB) error {
		var err error
		access, refresh, err = issueTx(tx, g.ID, time.Now())
		return err
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "server_error"})
		return
	}
	s.respondTokens(c, g, access, refresh)
}

// issueTx — новая пара токенов подключения.
func issueTx(tx *gorm.DB, grantID uint, now time.Time) (access, refresh string, err error) {
	access, refresh = "hd_at_"+randomToken(32), "hd_rt_"+randomToken(32)
	if err = tx.Create(&models.OAuthToken{TokenHash: hash(access), Kind: models.OAuthAccess, GrantID: grantID, ExpiresAt: now.Add(AccessTTL)}).Error; err != nil {
		return "", "", err
	}
	if err = tx.Create(&models.OAuthToken{TokenHash: hash(refresh), Kind: models.OAuthRefresh, GrantID: grantID, ExpiresAt: now.Add(RefreshTTL)}).Error; err != nil {
		return "", "", err
	}
	return access, refresh, nil
}

func (s *Server) respondTokens(c *gin.Context, g *models.OAuthGrant, access, refresh string) {
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"access_token": access, "token_type": "Bearer", "expires_in": int(AccessTTL.Seconds()),
		"refresh_token": refresh, "scope": withOffline(s.rightsOf(*g), g.Scope)})
}

func (s *Server) revokeGrant(id uint) {
	_ = revokeGrantTx(s.DB, id, time.Now())
}

// revokeGrantTx — закрыть подключение и все его токены (в транзакции, которая держит замок подключения).
func revokeGrantTx(tx *gorm.DB, id uint, now time.Time) error {
	if err := tx.Model(&models.OAuthGrant{}).Where("id = ? AND revoked_at IS NULL", id).Update("revoked_at", now).Error; err != nil {
		return err
	}
	return tx.Model(&models.OAuthToken{}).Where("grant_id = ? AND revoked_at IS NULL", id).Update("revoked_at", now).Error
}

// Access — кто стоит за токеном доступа на /mcp.
type Access struct {
	UserID    uint
	OrgID     uint
	GrantID   uint
	Client    string // название приложения: «Claude», «ChatGPT»…
	Scopes    []string
	ExpiresAt time.Time
}

// ErrInvalid — токен не годится (нет, истёк, отозван, прав больше нет).
var ErrInvalid = errors.New("invalid token")

// Verify — проверка токена доступа для /mcp: не истёк, не отозван, выдан для нашего MCP-адреса,
// у человека в доме всё ещё manage_recipes.
func (s *Server) Verify(r *http.Request, token string) (*Access, error) {
	if !strings.HasPrefix(token, "hd_at_") {
		return nil, ErrInvalid
	}
	var t models.OAuthToken
	if s.DB.Where("token_hash = ? AND kind = ?", hash(token), models.OAuthAccess).First(&t).Error != nil {
		return nil, ErrInvalid
	}
	now := time.Now()
	if t.RevokedAt != nil || now.After(t.ExpiresAt) {
		return nil, ErrInvalid
	}
	g, ok := s.activeGrant(t.GrantID)
	if !ok || (g.Resource != "" && g.Resource != MCPURL(r)) {
		return nil, ErrInvalid
	}
	if g.LastUsedAt == nil || now.Sub(*g.LastUsedAt) > time.Minute {
		s.DB.Model(&models.OAuthGrant{}).Where("id = ?", g.ID).Update("last_used_at", now)
	}
	return &Access{UserID: g.UserID, OrgID: g.OrgID, GrantID: g.ID, Client: g.ClientName, Scopes: s.rightsOf(*g), ExpiresAt: t.ExpiresAt}, nil
}

// ── Подключения ─────────────────────────────────────────────────────────────

// ownedHomes — дома, где человек — владелица (главный админ). Там она видит и отключает подключения всех (L5).
func (s *Server) ownedHomes(uid uint) []uint {
	var ids []uint
	s.DB.Model(&models.Membership{}).Where("user_id = ? AND status = ? AND role = ?", uid, models.MembershipActive, models.RoleOwner).
		Pluck("organization_id", &ids)
	return ids
}

// listConnections — свои подключения, а владелице — ещё и подключения других в её домах (mine=false, by — кто подключил).
// Права чужого подключения она не меняет (setRights — только своё), но отключить может.
func (s *Server) listConnections(c *gin.Context) {
	uid := c.GetUint(middleware.ContextKeyUserID)
	var gs []models.OAuthGrant
	q := s.DB.Where("revoked_at IS NULL")
	if owned := s.ownedHomes(uid); len(owned) > 0 {
		q = q.Where("user_id = ? OR org_id IN ?", uid, owned)
	} else {
		q = q.Where("user_id = ?", uid)
	}
	q.Order("created_at DESC").Find(&gs)
	out := []gin.H{}
	for _, g := range gs {
		if _, ok := s.activeGrant(g.ID); !ok {
			continue // ушли из дома или нет прав — подключение не работает
		}
		// Подключение без живого токена обновления (приложение так и не обменяло код или срок вышел) не показываем.
		var n int64
		s.DB.Model(&models.OAuthToken{}).Where("grant_id = ? AND kind = ? AND revoked_at IS NULL AND expires_at > ?",
			g.ID, models.OAuthRefresh, time.Now()).Count(&n)
		if n == 0 {
			continue
		}
		var org models.Organization
		s.DB.Select("id", "name").First(&org, g.OrgID)
		item := gin.H{"id": g.ID, "client_name": g.ClientName, "local": g.ClientName == LocalClientName || g.ClientName == "Claude Code (localhost)", "org_id": g.OrgID, "org_name": org.Name,
			"scope": g.Scope, "rights": s.rightsOf(g), "offered": Offered(), "created_at": g.CreatedAt, "last_used_at": g.LastUsedAt,
			"mine": g.UserID == uid}
		if g.UserID != uid {
			item["by"] = notify.MemberName(s.DB, g.OrgID, g.UserID)
		}
		out = append(out, item)
	}
	c.JSON(http.StatusOK, out)
}

// revokeConnection — «Отключить»: своё подключение или (владелица) подключение любого в её доме.
func (s *Server) revokeConnection(c *gin.Context) {
	uid := c.GetUint(middleware.ContextKeyUserID)
	var g models.OAuthGrant
	found := s.DB.Where("id = ? AND revoked_at IS NULL", middleware.ID(c, "id")).First(&g).Error == nil
	if found && g.UserID != uid {
		found = false
		for _, id := range s.ownedHomes(uid) {
			found = found || id == g.OrgID
		}
	}
	if !found {
		c.JSON(http.StatusNotFound, gin.H{"error": "connection not found"})
		return
	}
	s.revokeGrant(g.ID)
	c.JSON(http.StatusOK, gin.H{"revoked": true})
}

// ── Криптография ────────────────────────────────────────────────────────────

func randomBytes(n int) []byte {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return b
}

func randomToken(n int) string { return base64.RawURLEncoding.EncodeToString(randomBytes(n)) }
func randomHex(n int) string   { return hex.EncodeToString(randomBytes(n)) }

func hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func pkceOK(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(got), []byte(challenge)) == 1
}
