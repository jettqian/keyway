// Package claude Claude（Anthropic）账号 OAuth 登录与令牌管理。
//
// 复用 Claude Code CLI 的公开 OAuth client（PKCE public client）与官方远程授权码页
// （https://platform.claude.com/oauth/code/callback），无需本地回调端口即可在服务端
// 完成授权，取得 access/refresh token 后以 Bearer + anthropic-beta: oauth-2025-04-20
// 直连 Anthropic 官方 /v1/messages 端点，消耗 Claude Pro/Max 订阅额度。
// 社区方案，存在违反 Anthropic ToS 或账号受限风险——登录向导明示，用户自担。
//
// v1.6.0 起本包瘦身为 oauthkey.Provider 的薄适配层：加密 Bundle 存取、
// singleflight 刷新协调、失败退避、软过期与 pending 会话管理沉淀在
// keyway/internal/oauthkey 深模块；本包只保留 Claude 协议特异部分
// （远程授权码 PKCE 登录、profile 补齐、anthropic-beta 头与 Anthropic Messages 端点）。
package claude

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"keyway/internal/httpx"
	"keyway/internal/oauthkey"
	"keyway/internal/store"
)

// Anthropic Claude Code OAuth 端点常量（对齐 Claude Code 2.1.x 官方 CLI）
var (
	AuthorizeURL = "https://claude.com/cai/oauth/authorize"
	TokenURL     = "https://platform.claude.com/v1/oauth/token"
	RedirectURI  = "https://platform.claude.com/oauth/code/callback"
	ProfileURL   = "https://api.anthropic.com/api/oauth/profile"
	// BackendHosts Claude OAuth 令牌只允许发往这些官方主机（防令牌外泄）
	BackendHosts = []string{"api.anthropic.com"}
)

const (
	oauthClientID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"
	oauthScope    = "user:profile user:inference user:sessions:claude_code user:mcp_servers"
	oauthBetaFlag = "oauth-2025-04-20"

	pendingTTL         = 15 * time.Minute
	maxPendingPerUser  = 5
	maxTotalPending    = 500
	profileHTTPTimeout = 10 * time.Second
)

// ErrNotBackendURL claude 令牌被要求发往非 Anthropic 官方主机（拒绝发送，防令牌外泄）
var ErrNotBackendURL = errors.New("Claude 账号令牌只允许发往 Anthropic 官方后端（https://api.anthropic.com）")

// Bundle keys.value_enc（kind=claude）的明文结构（oauthkey.Bundle 别名）
type Bundle = oauthkey.Bundle

// AccountInfo 登录完成后的展示信息（不含任何令牌明文）
type AccountInfo struct {
	AccountID string `json:"accountId"`
	Plan      string `json:"plan"`
	Email     string `json:"email,omitempty"`
	ExpiresAt int64  `json:"expiresAt"`
}

// 编译期断言：Manager 完整实现 oauthkey.Provider（接口漂移即编译失败）
var _ oauthkey.Provider = (*Manager)(nil)

// pendingLogin PKCE 待完成会话负载
type pendingLogin struct {
	Verifier string
}

// Manager Claude 账号登录与令牌管理器（oauthkey.Provider 实现）
type Manager struct {
	lc      *oauthkey.Lifecycle
	client  *http.Client
	pending *oauthkey.SessionStore[pendingLogin] // state → 待完成会话（一次性）
}

// NewManager 构造管理器
func NewManager(st *store.Store, secret string) *Manager {
	return &Manager{
		lc:      oauthkey.NewLifecycle(st, secret, "Claude", oauthkey.DefaultClient()),
		client:  oauthkey.DefaultClient(),
		pending: oauthkey.NewSessionStore[pendingLogin](oauthkey.SessionOptions{MaxPerUser: maxPendingPerUser, MaxTotal: maxTotalPending}),
	}
}

// ---------- oauthkey.Provider：统一分发面 ----------

// Kind 密钥类型（kind=claude）
func (m *Manager) Kind() string { return store.KeyKindClaude }

// DisplayName 展示名
func (m *Manager) DisplayName() string { return "Claude" }

// IsBackendURL 地址是否指向 Anthropic 官方后端（https + 主机名精确匹配
// BackendHosts + 标准端口；测试覆盖的本地主机允许 http 与随机端口）
func IsBackendURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, h := range BackendHosts {
		if host != h {
			continue
		}
		if host == "127.0.0.1" || host == "localhost" {
			return u.Scheme == "http" || u.Scheme == "https"
		}
		if u.Scheme != "https" {
			return false
		}
		if port := u.Port(); port != "" && port != "443" {
			return false
		}
		return true
	}
	return false
}

// BackendHint 后端线路提示
func (m *Manager) BackendHint() string {
	return "Anthropic 官方后端（https://api.anthropic.com）"
}

// ErrNotBackendURL 非后端地址错误
func (m *Manager) ErrNotBackendURL() error { return ErrNotBackendURL }

// IsBackendURL（Provider 分发面）
func (m *Manager) IsBackendURL(u string) bool { return IsBackendURL(u) }

// SupportsProtocol claude 密钥只服务 Anthropic Messages 出站协议
func (m *Manager) SupportsProtocol(proto string) bool { return proto == oauthkey.ProtoAnthropic }

// ProbeShapes 逐密钥探测形态：官方 OAuth 后端仅支持 Anthropic /v1/messages
func (m *Manager) ProbeShapes() []string { return []string{oauthkey.ProtoAnthropic} }

// EnsureFresh 返回密钥当前有效凭据（Provider 分发面；详见 oauthkey.Lifecycle）
func (m *Manager) EnsureFresh(ctx context.Context, k *store.Key, client *http.Client) (oauthkey.Credential, error) {
	b, err := m.lc.EnsureFresh(ctx, k, client, m)
	if err != nil {
		return oauthkey.Credential{}, err
	}
	return oauthkey.Credential{AccessToken: b.AccessToken, AccountID: b.AccountID}, nil
}

// ForceRefresh 强制刷新并返回新凭据（401 自愈路径，尊重退避）
func (m *Manager) ForceRefresh(ctx context.Context, k *store.Key, client *http.Client) (oauthkey.Credential, error) {
	b, err := m.lc.ForceRefresh(ctx, k, client, m)
	if err != nil {
		return oauthkey.Credential{}, err
	}
	return oauthkey.Credential{AccessToken: b.AccessToken, AccountID: b.AccountID}, nil
}

// RefreshNowWithClient 手动刷新并允许指定代理客户端（无视退避）
func (m *Manager) RefreshNowWithClient(ctx context.Context, k *store.Key, client *http.Client) error {
	return m.lc.RefreshNow(ctx, k, client, m)
}

// RefreshNow 控制台手动刷新（无视退避）
func (m *Manager) RefreshNow(ctx context.Context, k *store.Key) error {
	return m.RefreshNowWithClient(ctx, k, nil)
}

// ApplyHeaders 注入 Claude OAuth 出站必需头（Provider 分发面）：
//   - 使用 Authorization: Bearer <access_token> 并删除 x-api-key（Anthropic OAuth 不认 x-api-key）
//   - 缺省补齐 anthropic-version: 2023-06-01
//   - 确保 anthropic-beta 包含 oauth-2025-04-20（合并保留客户端已带的其他 beta 标志，不覆盖）
func (m *Manager) ApplyHeaders(h http.Header, cred oauthkey.Credential) {
	ApplyHeaders(h, cred.AccessToken)
}

// ApplyHeaders 注入 Claude OAuth 出站必需头（access_token 维度，包级保留）
func ApplyHeaders(h http.Header, accessToken string) {
	h.Del("x-api-key")
	h.Set("Authorization", "Bearer "+accessToken)
	if h.Get("anthropic-version") == "" {
		h.Set("anthropic-version", "2023-06-01")
	}
	ensureBetaFlag(h, oauthBetaFlag)
}

func ensureBetaFlag(h http.Header, flag string) {
	existing := h.Values("anthropic-beta")
	if len(existing) == 0 {
		h.Set("anthropic-beta", flag)
		return
	}
	var parts []string
	seen := map[string]bool{}
	for _, v := range existing {
		for _, item := range strings.Split(v, ",") {
			item = strings.TrimSpace(item)
			if item == "" || seen[item] {
				continue
			}
			seen[item] = true
			parts = append(parts, item)
		}
	}
	if !seen[flag] {
		parts = append(parts, flag)
	}
	h.Set("anthropic-beta", strings.Join(parts, ","))
}

// PrepareRequest Claude 出站请求体无需规范化（Provider 分发面，no-op）
func (m *Manager) PrepareRequest(body map[string]any) {}

// AdjustEndpoint Anthropic 官方端点走常规 /v1 前缀拼接
func (m *Manager) AdjustEndpoint(baseURL, path string) string {
	return httpx.UpstreamEndpoint(baseURL, path)
}

// UsageLimitReset Claude 后端无订阅额度重置语义（Provider 分发面，恒 false）
func (m *Manager) UsageLimitReset(body []byte) (int64, bool) { return 0, false }

// InspectMeta 解密密钥值并提取展示元信息（Provider 分发面）
func (m *Manager) InspectMeta(secret string, valueEnc []byte) *oauthkey.AccountMeta {
	if b, err := DecryptBundle(secret, valueEnc); err == nil {
		return &oauthkey.AccountMeta{AccountID: b.AccountID, Plan: b.Plan, Email: b.Email, ExpiresAt: b.ExpiresAt}
	}
	return nil
}

// ---------- oauthkey.Refresher：刷新差异步骤 ----------

// RefreshToken 以库中最新 bundle 为基础就地刷新（oauthkey.Lifecycle 回调）：
// 走 Anthropic 令牌端点（JSON 编码，scope 随行），尽力补齐账号邮箱
func (m *Manager) RefreshToken(ctx context.Context, client *http.Client, b *Bundle) error {
	if client == nil {
		client = m.client
	}
	payload := map[string]any{
		"grant_type":    "refresh_token",
		"refresh_token": b.RefreshToken,
		"client_id":     oauthClientID,
	}
	if b.Scope != "" {
		payload["scope"] = b.Scope
	}
	tok, err := m.exchangeToken(ctx, client, payload)
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	if tok.RefreshToken != "" { // 刷新响应可能不含 refresh_token（未轮转），保留旧值
		b.RefreshToken = tok.RefreshToken
	}
	b.AccessToken = tok.AccessToken
	if tok.ExpiresIn > 0 {
		b.ExpiresAt = now + tok.ExpiresIn
	} else {
		b.ExpiresAt = now + 3600
	}
	b.RefreshedAt = now
	if tok.Scope != "" {
		b.Scope = tok.Scope
	}
	if tok.Account != nil {
		if tok.Account.EmailAddress != "" {
			b.Email = tok.Account.EmailAddress
		}
		if tok.Account.UUID != "" {
			b.AccountID = tok.Account.UUID
		}
	}
	return nil
}

// ---------- 登录流程 ----------

// StartLogin 生成 Claude Code PKCE 授权链接（官方远程授权码页，无需 localhost 回调端口）
func (m *Manager) StartLogin(userID int64) (string, error) {
	verifier, err := oauthkey.RandomToken(32)
	if err != nil {
		return "", fmt.Errorf("生成 code_verifier 失败: %w", err)
	}
	state, err := oauthkey.RandomToken(32)
	if err != nil {
		return "", fmt.Errorf("生成 state 失败: %w", err)
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	m.pending.Put(state, pendingLogin{Verifier: verifier}, userID, pendingTTL)

	q := url.Values{}
	q.Set("code", "true")
	q.Set("client_id", oauthClientID)
	q.Set("response_type", "code")
	q.Set("redirect_uri", RedirectURI)
	q.Set("scope", oauthScope)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("state", state)
	return AuthorizeURL + "?" + q.Encode(), nil
}

// CompleteLogin 用用户从官方回调页复制的授权码完成登录（使用默认 HTTP 客户端）
func (m *Manager) CompleteLogin(ctx context.Context, userID int64, authCode, name string) (*store.Key, AccountInfo, error) {
	return m.CompleteLoginWithClient(ctx, userID, authCode, name, nil)
}

// CompleteLoginWithClient 完成 Claude 登录并创建 kind=claude 密钥，支持传入指定代理客户端。
// authCode 兼容 Anthropic 回调页展示的 `<code>#<state>`、完整回调 URL，以及在单待完成会话下的纯 code。
func (m *Manager) CompleteLoginWithClient(ctx context.Context, userID int64, authCode, name string, client *http.Client) (*store.Key, AccountInfo, error) {
	code, state, err := parseAuthCode(authCode)
	if err != nil {
		return nil, AccountInfo{}, err
	}

	if state == "" {
		// 仅粘贴了纯 code 且当前用户恰有一条未过期会话时自动匹配
		matched, ok := m.pending.MatchUnique(userID)
		if !ok {
			return nil, AccountInfo{}, errors.New("授权码缺少 state（请完整复制页面展示的 code#state 字符串）")
		}
		state = matched
	}
	p, owner, expiresAt, ok := m.pending.Peek(state)
	if !ok {
		return nil, AccountInfo{}, errors.New("登录会话不存在或已过期，请重新发起")
	}
	if owner != userID {
		return nil, AccountInfo{}, errors.New("登录会话与当前用户不匹配")
	}
	m.pending.Remove(state)
	if time.Now().After(expiresAt) {
		return nil, AccountInfo{}, errors.New("登录会话已过期，请重新发起")
	}

	if client == nil {
		client = m.client
	}
	tok, err := m.exchangeToken(ctx, client, map[string]any{
		"grant_type":    "authorization_code",
		"code":          code,
		"state":         state,
		"client_id":     oauthClientID,
		"redirect_uri":  RedirectURI,
		"code_verifier": p.Verifier,
	})
	if err != nil {
		return nil, AccountInfo{}, fmt.Errorf("换取 Claude 令牌失败: %w", err)
	}

	now := time.Now().Unix()
	expiresAtTok := now + 3600
	if tok.ExpiresIn > 0 {
		expiresAtTok = now + tok.ExpiresIn
	}
	bundle := Bundle{
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		Scope:        firstNonEmpty(tok.Scope, oauthScope),
		ExpiresAt:    expiresAtTok,
		RefreshedAt:  now,
	}
	if tok.Account != nil {
		bundle.AccountID = tok.Account.UUID
		bundle.Email = tok.Account.EmailAddress
	}
	if tok.Organization != nil {
		bundle.OrgID = tok.Organization.UUID
		if bundle.AccountID == "" {
			bundle.AccountID = tok.Organization.UUID
		}
	}

	// 尽力补齐账号邮箱与订阅计划（失败不阻塞登录）
	if bundle.Email == "" || bundle.Plan == "" {
		m.enrichProfile(ctx, client, &bundle)
	}
	if bundle.AccountID == "" {
		if bundle.Email != "" {
			bundle.AccountID = bundle.Email
		} else {
			bundle.AccountID = "claude-oauth"
		}
	}

	k, err := m.createKey(userID, name, bundle)
	if err != nil {
		return nil, AccountInfo{}, err
	}
	info := AccountInfo{
		AccountID: bundle.AccountID,
		Plan:      bundle.Plan,
		Email:     bundle.Email,
		ExpiresAt: bundle.ExpiresAt,
	}
	return k, info, nil
}

// parseAuthCode 解析用户粘贴的授权码，兼容：
//  1. <code>#<state>（Anthropic 回调页直接展示的复制串）
//  2. https://platform.claude.com/oauth/code/callback?code=...&state=...
//  3. 纯 <code>（state 返回空，由调用方尝试单会话自动匹配）
func parseAuthCode(raw string) (code, state string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", errors.New("授权码为空")
	}
	if strings.Contains(raw, "://") {
		u, perr := url.Parse(raw)
		if perr != nil {
			return "", "", fmt.Errorf("回调地址无法解析: %w", perr)
		}
		q := u.Query()
		if ec := q.Get("error"); ec != "" {
			if desc := q.Get("error_description"); desc != "" {
				return "", "", fmt.Errorf("Anthropic 拒绝授权: %s（%s）", ec, desc)
			}
			return "", "", fmt.Errorf("Anthropic 拒绝授权: %s", ec)
		}
		code, state = strings.TrimSpace(q.Get("code")), strings.TrimSpace(q.Get("state"))
		if code == "" {
			return "", "", errors.New("回调地址缺少 code 参数")
		}
		return code, state, nil
	}
	if idx := strings.IndexByte(raw, '#'); idx >= 0 {
		code = strings.TrimSpace(raw[:idx])
		state = strings.TrimSpace(raw[idx+1:])
		if code == "" || state == "" {
			return "", "", errors.New("授权码格式无效，应为 code#state")
		}
		return code, state, nil
	}
	return raw, "", nil
}

// ---------- 令牌交换与 Profile ----------

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Scope        string `json:"scope"`
	Account      *struct {
		UUID         string `json:"uuid"`
		EmailAddress string `json:"email_address"`
	} `json:"account"`
	Organization *struct {
		UUID string `json:"uuid"`
		Name string `json:"name"`
	} `json:"organization"`
}

// exchangeToken 走 Anthropic 令牌端点（JSON 编码）；
// 非 200 响应返回 *oauthkey.TokenEndpointError（4xx 由 Lifecycle 归类为死令牌退避）
func (m *Manager) exchangeToken(ctx context.Context, client *http.Client, body map[string]any) (*tokenResponse, error) {
	rawReq, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("构造令牌请求失败: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, TokenURL, bytes.NewReader(rawReq))
	if err != nil {
		return nil, fmt.Errorf("构造令牌请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求 Claude 令牌端点失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		te := &oauthkey.TokenEndpointError{Status: resp.StatusCode}
		rawErr, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		var e struct {
			Error       any    `json:"error"`
			Description string `json:"error_description"`
			Message     string `json:"message"`
		}
		if json.Unmarshal(rawErr, &e) == nil {
			switch v := e.Error.(type) {
			case string:
				te.Code = v
			case map[string]any:
				if t, ok := v["type"].(string); ok {
					te.Code = t
				}
				if msg, ok := v["message"].(string); ok && te.Description == "" {
					te.Description = msg
				}
			}
			if e.Description != "" {
				te.Description = e.Description
			} else if e.Message != "" && te.Description == "" {
				te.Description = e.Message
			}
		}
		return nil, te
	}
	var tok tokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil {
		return nil, fmt.Errorf("解析 Claude 令牌响应失败: %w", err)
	}
	if tok.AccessToken == "" {
		return nil, errors.New("令牌响应缺少 access_token")
	}
	return &tok, nil
}

// enrichProfile 尝试从 /api/oauth/profile 补齐账号邮箱与订阅类型（尽力而为，失败静默忽略）
func (m *Manager) enrichProfile(ctx context.Context, client *http.Client, b *Bundle) {
	if ProfileURL == "" || b.AccessToken == "" {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, profileHTTPTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodGet, ProfileURL, nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+b.AccessToken)
	req.Header.Set("anthropic-beta", oauthBetaFlag)
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	var prof struct {
		Account *struct {
			UUID               string `json:"uuid"`
			Email              string `json:"email"`
			EmailAddress       string `json:"email_address"`
			HasClaudeMax       bool   `json:"has_claude_max"`
			HasClaudePro       bool   `json:"has_claude_pro"`
			SubscriptionStatus string `json:"subscription_status"`
		} `json:"account"`
		Organization *struct {
			UUID             string `json:"uuid"`
			OrganizationType string `json:"organization_type"`
			RateLimitTier    string `json:"rate_limit_tier"`
		} `json:"organization"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 32<<10)).Decode(&prof) != nil {
		return
	}
	if prof.Account != nil {
		if b.AccountID == "" && prof.Account.UUID != "" {
			b.AccountID = prof.Account.UUID
		}
		if b.Email == "" {
			b.Email = firstNonEmpty(prof.Account.Email, prof.Account.EmailAddress)
		}
		if b.Plan == "" {
			switch {
			case prof.Account.HasClaudeMax:
				b.Plan = "max"
			case prof.Account.HasClaudePro:
				b.Plan = "pro"
			}
		}
	}
	if prof.Organization != nil {
		if b.OrgID == "" && prof.Organization.UUID != "" {
			b.OrgID = prof.Organization.UUID
		}
		if b.Plan == "" && prof.Organization.OrganizationType != "" {
			b.Plan = normalizeOrgPlan(prof.Organization.OrganizationType)
		}
	}
}

func normalizeOrgPlan(orgType string) string {
	lower := strings.ToLower(orgType)
	switch {
	case strings.Contains(lower, "max"):
		return "max"
	case strings.Contains(lower, "pro"):
		return "pro"
	case strings.Contains(lower, "team"):
		return "team"
	case strings.Contains(lower, "enterprise"):
		return "enterprise"
	default:
		return orgType
	}
}

// ---------- 存取 ----------

// DecryptBundle 解密密钥值
func DecryptBundle(secret string, enc []byte) (*Bundle, error) {
	return oauthkey.DecryptBundle(secret, enc)
}

// EncryptBundle 加密 Bundle 为 value_enc
func EncryptBundle(secret string, b *Bundle) ([]byte, error) {
	return oauthkey.EncryptBundle(secret, b)
}

// createKey 落 kind=claude 密钥（自动命名优先邮箱前缀，回退 account_id 后 6 位）
func (m *Manager) createKey(userID int64, name string, b Bundle) (*store.Key, error) {
	return m.lc.CreateKey(userID, name, store.KeyKindClaude, func(b *Bundle) string {
		return defaultName(b.AccountID, b.Email)
	}, b)
}

// persist 刷新后落库新令牌（测试桩用薄封装）
func (m *Manager) persist(keyID int64, b Bundle) error { return m.lc.Persist(keyID, b) }

// ---------- 工具 ----------

func defaultName(accountID, email string) string {
	if email != "" {
		if at := strings.IndexByte(email, '@'); at > 0 {
			prefix := email[:at]
			if len(prefix) > 12 {
				prefix = prefix[:12]
			}
			return "claude-" + prefix
		}
	}
	if len(accountID) > 6 {
		accountID = accountID[len(accountID)-6:]
	}
	if accountID == "" {
		accountID = "acct"
	}
	return "claude-" + accountID
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
