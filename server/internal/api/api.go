package api

import (
	"crypto/subtle"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	"keyway/internal/auth"
	"keyway/internal/breaker"
	"keyway/internal/chatgpt"
	"keyway/internal/claude"
	"keyway/internal/fxrate"
	"keyway/internal/oauthkey"
	"keyway/internal/privacy"
	"keyway/internal/probe"
	"keyway/internal/proxyman"
	"keyway/internal/store"
)

// Server 控制台 API
type Server struct {
	Store   *store.Store
	Secret  string
	Auth    *auth.Service
	Probe   *probe.Engine
	PM      *proxyman.Manager
	Fx      *fxrate.Engine
	Breaker *breaker.Engine
	BaseURL string
	// OAuth OAuth 账号密钥供应商注册表：密钥列表展示 / 手动刷新 / 渠道绑定校验
	// 等按 kind 分发的逻辑统一走注册表（v1.6.0）
	OAuth *oauthkey.Registry
	// chatgpt / claude 两个具体登录流（授权链接 / 设备码轮询）的供应商特异
	// 交互端点使用，由注册表解析缓存；登录流 HTTP 路由保留具体入口
	chatgpt *chatgpt.Manager
	claude  *claude.Manager
	Privacy *privacy.Engine // 三层隐私保护引擎
}

func New(st *store.Store, secret string, a *auth.Service, p *probe.Engine, pm *proxyman.Manager, fx *fxrate.Engine, bk *breaker.Engine, baseURL string, oauth *oauthkey.Registry, pv *privacy.Engine) *Server {
	if oauth == nil {
		oauth = oauthkey.NewRegistry()
	}
	s := &Server{Store: st, Secret: secret, Auth: a, Probe: p, PM: pm, Fx: fx, Breaker: bk, BaseURL: baseURL, OAuth: oauth, Privacy: pv}
	if p, ok := oauth.Lookup(store.KeyKindChatGPT); ok {
		s.chatgpt, _ = p.(*chatgpt.Manager)
	}
	if p, ok := oauth.Lookup(store.KeyKindClaude); ok {
		s.claude, _ = p.(*claude.Manager)
	}
	return s
}

const sessionCookie = "keyway_session"
const feishuStateCookie = "keyway_feishu_state"

func (s *Server) fail(c *gin.Context, status int, msg string) {
	c.JSON(status, gin.H{"message": msg})
}

func (s *Server) ok(c *gin.Context, data any) {
	c.JSON(http.StatusOK, data)
}

// ---------- 中间件 ----------

// SessionAuth 会话鉴权（/api）
func (s *Server) SessionAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		token, err := c.Cookie(sessionCookie)
		if err != nil || token == "" {
			s.fail(c, http.StatusUnauthorized, "未登录")
			c.Abort()
			return
		}
		if c.Request.Method != http.MethodGet && c.GetHeader("X-Keyway-CSRF") != "1" {
			s.fail(c, http.StatusForbidden, "CSRF 校验失败")
			c.Abort()
			return
		}
		u, err := s.Auth.UserFromSession(token)
		if err != nil {
			s.fail(c, http.StatusUnauthorized, err.Error())
			c.Abort()
			return
		}
		c.Set("user", u)
		c.Set("session", token)
		c.Next()
	}
}

// AdminAuth 管理员鉴权
func (s *Server) AdminAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		u := currentUser(c)
		if u == nil || u.Role != 100 {
			s.fail(c, http.StatusForbidden, "需要管理员权限")
			c.Abort()
			return
		}
		c.Next()
	}
}

func currentUser(c *gin.Context) *store.User {
	v, _ := c.Get("user")
	u, _ := v.(*store.User)
	return u
}

// ---------- 认证路由 ----------

func (s *Server) RegisterAuthRoutes(r *gin.RouterGroup) {
	r.POST("/auth/register", s.handleRegister)
	r.POST("/auth/login", s.handleLogin)
	r.POST("/auth/logout", s.handleLogout)
	r.GET("/auth/public-info", s.handlePublicInfo)
	r.GET("/auth/feishu/url", s.handleFeishuURL)
}

// HandleFeishuCallback 飞书 OAuth 回调（注册在根路由）
func (s *Server) HandleFeishuCallback(c *gin.Context) {
	base := s.requestBase(c)
	state := c.Query("state")
	storedState, cookieErr := c.Cookie(feishuStateCookie)
	// state 必须同时通过签名校验和浏览器绑定校验，防止登录 CSRF。
	if cookieErr != nil || subtle.ConstantTimeCompare([]byte(storedState), []byte(state)) != 1 || !s.validState(state) {
		s.clearCookie(c, feishuStateCookie)
		c.Redirect(http.StatusFound, base+"/login?feishu=state_error")
		return
	}
	s.clearCookie(c, feishuStateCookie)
	code := c.Query("code")
	if code == "" {
		c.Redirect(http.StatusFound, base+"/login?feishu=missing_code")
		return
	}
	u, token, err := s.Auth.FeishuCallback(code, base)
	if err != nil {
		c.Redirect(http.StatusFound, base+"/login?feishu=error")
		return
	}
	s.setSessionCookie(c, token)
	c.Redirect(http.StatusFound, base+"/")
	_ = u
}

// requestBase 对外地址：优先配置，其次从请求推导
func (s *Server) requestBase(c *gin.Context) string {
	if s.BaseURL != "" {
		return strings.TrimSuffix(s.BaseURL, "/")
	}
	scheme := "https"
	if c.Request.TLS == nil && c.GetHeader("X-Forwarded-Proto") == "" {
		scheme = "http"
	}
	if p := c.GetHeader("X-Forwarded-Proto"); p != "" {
		scheme = p
	}
	return scheme + "://" + c.Request.Host
}

func (s *Server) validState(state string) bool {
	// 透传给 auth 校验（HMAC+TTL）
	return s.Auth.VerifyFeishuState(state)
}

func (s *Server) handlePublicInfo(c *gin.Context) {
	feishu, _ := s.Store.GetSetting("feishu_enabled")
	// 注册策略以 auth 包权威实现为准（空值回退 open），避免展示与实际判断分叉
	s.ok(c, gin.H{"feishuEnabled": feishu == "1", "registerMode": s.Auth.RegisterMode()})
}

// RegisterRoutes 会话内路由
func (s *Server) RegisterRoutes(r *gin.RouterGroup) {
	r.GET("/auth/me", s.handleMe)
	r.PUT("/auth/password", s.handleChangePassword)

	r.GET("/keys", s.handleListKeys)
	r.POST("/keys", s.handleCreateKey)
	r.PUT("/keys/:id", s.handleUpdateKey)
	r.PUT("/keys/:id/status", s.handleUpdateKeyStatus)
	r.PUT("/keys/:id/refresh", s.handleRefreshKey)
	r.DELETE("/keys/:id", s.handleDeleteKey)
	r.GET("/proxies", s.handleListPublicProxies)
	r.POST("/chatgpt/login/start", s.handleChatGPTLoginStart)
	r.POST("/chatgpt/login/complete", s.handleChatGPTLoginComplete)
	r.POST("/chatgpt/login/device/start", s.handleChatGPTDeviceStart)
	r.POST("/chatgpt/login/device/poll", s.handleChatGPTDevicePoll)
	r.POST("/claude/login/start", s.handleClaudeLoginStart)
	r.POST("/claude/login/complete", s.handleClaudeLoginComplete)

	r.GET("/channels", s.handleListChannels)
	r.POST("/channels", s.handleCreateChannel)
	r.PUT("/channels/:id", s.handleUpdateChannel)
	r.DELETE("/channels/:id", s.handleDeleteChannel)
	r.POST("/channels/:id/test", s.handleTestChannel)
	r.POST("/channels/:id/test_keys", s.handleTestKeys)

	r.GET("/templates", s.handleListTemplates)
	r.PUT("/models/bindings", s.handleUpdateModelBindings)
	r.GET("/models/catalog", s.handleListCatalogModels)

	r.GET("/breakers", s.handleListBreakers)
	r.POST("/breakers/reset", s.handleResetBreaker)

	r.GET("/tokens", s.handleListTokens)
	r.POST("/tokens", s.handleCreateToken)
	r.PUT("/tokens/:id", s.handleUpdateToken)
	r.POST("/tokens/:id/reveal", s.handleRevealToken)
	r.POST("/tokens/:id/revoke", s.handleRevokeToken)
	r.DELETE("/tokens/:id", s.handleDeleteToken)

	r.GET("/logs", s.handleLogs)
	r.GET("/logs/export", s.handleLogsExport)
	r.GET("/stats", s.handleStats)
	r.GET("/stats/export", s.handleStatsExport)
	r.GET("/stats/links", s.handleStatsLinks)
	r.GET("/exchange-rate", s.handleExchangeRate)

	r.GET("/config/export", s.handleConfigExport)
	r.POST("/config/import", s.handleConfigImport)

	r.GET("/privacy/policy", s.handleGetPrivacyPolicy)
	r.PUT("/privacy/policy", s.handleUpdatePrivacyPolicy)
	r.POST("/privacy/test", s.handleTestPrivacy)
	r.GET("/privacy/events", s.handleGetPrivacyEvents)
	r.DELETE("/privacy/events", s.handleClearPrivacyEvents)
	r.POST("/privacy/vault/clear", s.handleClearPrivacyVault)

	admin := r.Group("/admin", s.AdminAuth())
	{
		admin.GET("/users", s.handleAdminUsers)
		admin.PUT("/users/:id/status", s.handleAdminUserStatus)
		admin.POST("/users/:id/reset_password", s.handleAdminResetPassword)
		admin.GET("/stats", s.handleAdminStats)
		admin.GET("/stats/links", s.handleAdminStatsLinks)
		admin.GET("/pricing", s.handleAdminPricing)
		admin.PUT("/pricing/:model", s.handleAdminUpdatePricing)
		admin.DELETE("/pricing/:model", s.handleAdminDeletePricing)
		admin.POST("/pricing/sync_remote", s.handleAdminSyncPricing)
		admin.GET("/models", s.handleAdminListCatalogModels)
		admin.POST("/models", s.handleAdminCreateCatalogModel)
		admin.PUT("/models/:id", s.handleAdminUpdateCatalogModel)
		admin.DELETE("/models/:id", s.handleAdminDeleteCatalogModel)
		admin.GET("/proxies", s.handleAdminProxies)
		admin.POST("/proxies", s.handleAdminCreateProxy)
		admin.PUT("/proxies/:id", s.handleAdminUpdateProxy)
		admin.DELETE("/proxies/:id", s.handleAdminDeleteProxy)
		admin.GET("/proxy_usage", s.handleAdminProxyUsage)
		admin.GET("/templates", s.handleAdminTemplates)
		admin.POST("/templates", s.handleAdminCreateTemplate)
		admin.PUT("/templates/:id", s.handleAdminUpdateTemplate)
		admin.DELETE("/templates/:id", s.handleAdminDeleteTemplate)
		admin.GET("/settings", s.handleAdminSettings)
		admin.PUT("/settings", s.handleAdminUpdateSettings)
		admin.POST("/exchange-rate/sync", s.handleAdminSyncExchangeRate)
		admin.GET("/invites", s.handleAdminListInvites)
		admin.POST("/invites", s.handleAdminCreateInvites)
		admin.DELETE("/invites/:code", s.handleAdminDeleteInvite)
		admin.GET("/stats/export", s.handleAdminStatsExport)
	}
}

func (s *Server) setSessionCookie(c *gin.Context, token string) {
	s.setCookie(c, sessionCookie, token, 7*24*3600)
}

func (s *Server) setCookie(c *gin.Context, name, value string, maxAge int) {
	sameSite := http.SameSiteStrictMode
	if name == feishuStateCookie {
		// OAuth 顶层 GET 回调来自飞书站点，state Cookie 需允许该跨站跳转。
		sameSite = http.SameSiteLaxMode
	}
	http.SetCookie(c.Writer, &http.Cookie{
		Name: name, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: requestIsHTTPS(c), SameSite: sameSite,
	})
}

func requestIsHTTPS(c *gin.Context) bool {
	if c.Request.TLS != nil {
		return true
	}
	proto := strings.TrimSpace(strings.Split(c.GetHeader("X-Forwarded-Proto"), ",")[0])
	return strings.EqualFold(proto, "https")
}

func (s *Server) clearCookie(c *gin.Context, name string) {
	s.setCookie(c, name, "", -1)
}

func (s *Server) handleRegister(c *gin.Context) {
	var req struct {
		Username   string `json:"username"`
		Password   string `json:"password"`
		InviteCode string `json:"inviteCode"`
	}
	if err := c.BindJSON(&req); err != nil {
		s.fail(c, http.StatusBadRequest, "非法请求体")
		return
	}
	u, token, err := s.Auth.Register(req.Username, req.Password, req.InviteCode)
	if err != nil {
		s.fail(c, http.StatusBadRequest, err.Error())
		return
	}
	s.setSessionCookie(c, token)
	s.ok(c, gin.H{"user": userDTO(u)})
}

func (s *Server) handleLogin(c *gin.Context) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := c.BindJSON(&req); err != nil {
		s.fail(c, http.StatusBadRequest, "非法请求体")
		return
	}
	u, token, err := s.Auth.Login(req.Username, req.Password)
	if err != nil {
		s.fail(c, http.StatusUnauthorized, err.Error())
		return
	}
	s.setSessionCookie(c, token)
	s.ok(c, gin.H{"user": userDTO(u)})
}

func (s *Server) handleLogout(c *gin.Context) {
	if token, err := c.Cookie(sessionCookie); err == nil {
		s.Auth.Logout(token)
	}
	s.clearCookie(c, sessionCookie)
	s.ok(c, gin.H{})
}

func (s *Server) handleMe(c *gin.Context) {
	s.ok(c, gin.H{"user": userDTO(currentUser(c))})
}

func (s *Server) handleChangePassword(c *gin.Context) {
	var req struct {
		OldPassword string `json:"oldPassword"`
		NewPassword string `json:"newPassword"`
	}
	if err := c.BindJSON(&req); err != nil {
		s.fail(c, http.StatusBadRequest, "非法请求体")
		return
	}
	if err := s.Auth.ChangePassword(currentUser(c).ID, req.OldPassword, req.NewPassword); err != nil {
		s.fail(c, http.StatusBadRequest, err.Error())
		return
	}
	// 改密后吊销全部会话，要求重新登录
	if token, err := c.Cookie(sessionCookie); err == nil {
		s.Auth.Logout(token)
	}
	s.clearCookie(c, sessionCookie)
	s.ok(c, gin.H{})
}

func (s *Server) handleFeishuURL(c *gin.Context) {
	u, err := s.Auth.FeishuAuthorizeURL(s.requestBase(c))
	if err != nil {
		s.ok(c, gin.H{"url": ""})
		return
	}
	if parsed, parseErr := url.Parse(u); parseErr == nil {
		if state := parsed.Query().Get("state"); state != "" {
			s.setCookie(c, feishuStateCookie, state, 5*60)
		}
	}
	s.ok(c, gin.H{"url": u})
}

func userDTO(u *store.User) gin.H {
	dto := gin.H{
		"id":        u.ID,
		"username":  u.Username,
		"role":      u.Role,
		"status":    u.Status,
		"hasFeishu": u.FeishuUserID != nil,
		"createdAt": u.CreatedAt,
	}
	if u.LastLoginAt != nil {
		dto["lastLoginAt"] = *u.LastLoginAt
	}
	return dto
}

func trimOrEmpty(s string) string {
	return strings.TrimSpace(s)
}
