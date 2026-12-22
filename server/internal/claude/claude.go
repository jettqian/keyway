// Package claude Claude（Anthropic）账号 OAuth 登录与令牌管理。
//
// 复用 Claude Code CLI 的公开 OAuth client（PKCE public client）与官方远程授权码页
// （https://platform.claude.com/oauth/code/callback），无需本地回调端口即可在服务端
// 完成授权，取得 access/refresh token 后以 Bearer + anthropic-beta: oauth-2025-04-20
// 直连 Anthropic 官方 /v1/messages 端点，消耗 Claude Pro/Max 订阅额度。
// 社区方案，存在违反 Anthropic ToS 或账号受限风险——登录向导明示，用户自担。
//
// 令牌以加密 JSON 存于 keys.value_enc（kind=claude），复用 PurposeKey 加密；
// EnsureFresh 供转发/探测按需取有效 access_token（快过期自动刷新落库）。
package claude

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"keyway/internal/crypto"
	"keyway/internal/httpx"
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

	refreshMargin       = 5 * time.Minute
	pendingTTL          = 15 * time.Minute
	maxPendingPerUser   = 5
	maxTotalPending     = 500
	tokenHTTPTimeout    = 30 * time.Second
	profileHTTPTimeout  = 10 * time.Second
	refreshRetryBackoff = time.Minute
	refreshDeadBackoff  = time.Hour
	accessLifetime      = 7 * time.Hour
)

// ErrNotBackendURL claude 令牌被要求发往非 Anthropic 官方主机（拒绝发送，防令牌外泄）
var ErrNotBackendURL = errors.New("Claude 账号令牌只允许发往 Anthropic 官方后端（https://api.anthropic.com）")

// Bundle keys.value_enc（kind=claude）的明文结构
type Bundle struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	AccountID    string `json:"account_id,omitempty"`
	OrgID        string `json:"org_id,omitempty"`
	Plan         string `json:"plan,omitempty"`
	Email        string `json:"email,omitempty"`
	Scope        string `json:"scope,omitempty"`
	ExpiresAt    int64  `json:"expires_at"` // unix 秒
	RefreshedAt  int64  `json:"refreshed_at,omitempty"`
}

// AccountInfo 登录完成后的展示信息（不含任何令牌明文）
type AccountInfo struct {
	AccountID string `json:"accountId"`
	Plan      string `json:"plan"`
	Email     string `json:"email,omitempty"`
	ExpiresAt int64  `json:"expiresAt"`
}

// Manager Claude 账号登录与令牌管理器
type Manager struct {
	store  *store.Store
	secret string
	client *http.Client

	mu        sync.Mutex
	pending   map[string]pendingLogin // state → 待完成会话（一次性）
	refreshMu sync.Mutex
	refreshes map[int64]*refreshCall
	failures  map[int64]refreshFailure
}

type pendingLogin struct {
	Verifier  string
	UserID    int64
	ExpiresAt time.Time
}

type refreshCall struct {
	done   chan struct{}
	bundle Bundle
	err    error
}

type refreshFailure struct {
	until time.Time
	err   error
	dead  bool
}

// NewManager 构造管理器
func NewManager(st *store.Store, secret string) *Manager {
	cl, err := httpx.NewOAuthClient("", tokenHTTPTimeout)
	if err != nil {
		cl = &http.Client{Timeout: tokenHTTPTimeout}
	}
	return &Manager{
		store:     st,
		secret:    secret,
		client:    cl,
		pending:   map[string]pendingLogin{},
		refreshes: map[int64]*refreshCall{},
		failures:  map[int64]refreshFailure{},
	}
}

// ---------- 后端识别与请求头 ----------

// IsBackendURL 地址是否指向 Anthropic 官方后端（https + 主机名精确匹配 BackendHosts + 标准端口；
// 测试覆盖的本地主机允许 http 与随机端口）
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

// ApplyHeaders 注入 Claude OAuth 出站必需头：
//   - 使用 Authorization: Bearer <access_token> 并删除 x-api-key（Anthropic OAuth 不认 x-api-key）
//   - 缺省补齐 anthropic-version: 2023-06-01
//   - 确保 anthropic-beta 包含 oauth-2025-04-20（合并保留客户端已带的其他 beta 标志，不覆盖）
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

// ---------- 登录流程 ----------

// StartLogin 生成 Claude Code PKCE 授权链接（官方远程授权码页，无需 localhost 回调端口）
func (m *Manager) StartLogin(userID int64) (string, error) {
	verifier, err := randomToken(32)
	if err != nil {
		return "", fmt.Errorf("生成 code_verifier 失败: %w", err)
	}
	state, err := randomToken(32)
	if err != nil {
		return "", fmt.Errorf("生成 state 失败: %w", err)
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	m.mu.Lock()
	m.gcLocked()
	m.capUserPendingLocked(userID)
	m.capTotalPendingLocked()
	m.pending[state] = pendingLogin{Verifier: verifier, UserID: userID, ExpiresAt: time.Now().Add(pendingTTL)}
	m.mu.Unlock()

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

	m.mu.Lock()
	m.gcLocked()
	if state == "" {
		// 仅粘贴了纯 code 且当前用户恰有一条未过期会话时自动匹配
		var matched string
		count := 0
		for s, p := range m.pending {
			if p.UserID == userID {
				matched = s
				count++
			}
		}
		if count == 1 {
			state = matched
		} else {
			m.mu.Unlock()
			return nil, AccountInfo{}, errors.New("授权码缺少 state（请完整复制页面展示的 code#state 字符串）")
		}
	}
	p, ok := m.pending[state]
	if !ok {
		m.mu.Unlock()
		return nil, AccountInfo{}, errors.New("登录会话不存在或已过期，请重新发起")
	}
	if p.UserID != userID {
		m.mu.Unlock()
		return nil, AccountInfo{}, errors.New("登录会话与当前用户不匹配")
	}
	delete(m.pending, state)
	m.mu.Unlock()
	if time.Now().After(p.ExpiresAt) {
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
	expiresAt := now + 3600
	if tok.ExpiresIn > 0 {
		expiresAt = now + tok.ExpiresIn
	}
	bundle := Bundle{
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		Scope:        firstNonEmpty(tok.Scope, oauthScope),
		ExpiresAt:    expiresAt,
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

// ---------- 令牌刷新 ----------

// EnsureFresh 返回密钥当前有效的 access_token；临期或软过期时自动刷新并落库（按密钥 singleflight）
func (m *Manager) EnsureFresh(ctx context.Context, k *store.Key, client *http.Client) (string, error) {
	m.refreshMu.Lock()
	if f, ok := m.failures[k.ID]; ok && f.dead && time.Now().Before(f.until) {
		m.refreshMu.Unlock()
		return "", f.err
	}
	m.refreshMu.Unlock()

	b, err := DecryptBundle(m.secret, k.ValueEnc)
	if err != nil {
		return "", err
	}
	if time.Until(time.Unix(b.ExpiresAt, 0)) > refreshMargin && !softExpired(b, k) {
		return b.AccessToken, nil
	}
	nb, err := m.refresh(ctx, k.ID, client, false, true)
	if err != nil {
		return "", err
	}
	return nb.AccessToken, nil
}

func softExpired(b *Bundle, k *store.Key) bool {
	anchor := b.RefreshedAt
	if anchor <= 0 {
		anchor = k.CreatedAt
	}
	return anchor > 0 && time.Since(time.Unix(anchor, 0)) > accessLifetime
}

// RefreshNow 控制台手动刷新（无视退避）
func (m *Manager) RefreshNow(ctx context.Context, k *store.Key) error {
	return m.RefreshNowWithClient(ctx, k, nil)
}

// RefreshNowWithClient 控制台手动刷新并支持指定代理客户端（无视退避）
func (m *Manager) RefreshNowWithClient(ctx context.Context, k *store.Key, client *http.Client) error {
	_, err := m.refresh(ctx, k.ID, client, true, false)
	return err
}

// ForceRefresh 转发收到上游 401 时尝试强制刷新自愈（仍尊重退避保护）
func (m *Manager) ForceRefresh(ctx context.Context, k *store.Key, client *http.Client) (string, error) {
	nb, err := m.refresh(ctx, k.ID, client, true, true)
	if err != nil {
		return "", err
	}
	return nb.AccessToken, nil
}

func (m *Manager) refresh(ctx context.Context, keyID int64, client *http.Client, force, respectBackoff bool) (Bundle, error) {
	m.refreshMu.Lock()
	if f, ok := m.failures[keyID]; ok && respectBackoff && time.Now().Before(f.until) {
		m.refreshMu.Unlock()
		return Bundle{}, f.err
	}
	call, ok := m.refreshes[keyID]
	if !ok {
		call = &refreshCall{done: make(chan struct{})}
		m.refreshes[keyID] = call
		go m.runRefresh(keyID, client, force, call)
	}
	m.refreshMu.Unlock()

	select {
	case <-call.done:
		return call.bundle, call.err
	case <-ctx.Done():
		return Bundle{}, fmt.Errorf("等待 Claude 令牌刷新被取消: %w", ctx.Err())
	}
}

func (m *Manager) runRefresh(keyID int64, client *http.Client, force bool, call *refreshCall) {
	b, err := m.doRefresh(keyID, client, force)
	m.refreshMu.Lock()
	delete(m.refreshes, keyID)
	if err != nil {
		backoff := refreshRetryBackoff
		dead := false
		var te *tokenEndpointError
		if errors.As(err, &te) && te.Status >= 400 && te.Status < 500 {
			backoff = refreshDeadBackoff
			dead = true
		}
		until := time.Now().Add(backoff)
		m.failures[keyID] = refreshFailure{until: until, err: err, dead: dead}
		m.store.DB().Model(&store.Key{}).Where("id = ? AND cooldown_until < ?", keyID, until.Unix()).
			Update("cooldown_until", until.Unix())
	} else if f, ok := m.failures[keyID]; ok {
		delete(m.failures, keyID)
		m.store.DB().Model(&store.Key{}).Where("id = ? AND cooldown_until <= ?", keyID, f.until.Unix()).
			Update("cooldown_until", 0)
	}
	m.refreshMu.Unlock()
	call.bundle, call.err = b, err
	close(call.done)
}

func (m *Manager) doRefresh(keyID int64, client *http.Client, force bool) (Bundle, error) {
	var k store.Key
	if err := m.store.DB().First(&k, keyID).Error; err != nil {
		return Bundle{}, fmt.Errorf("读取密钥失败: %w", err)
	}
	b, err := DecryptBundle(m.secret, k.ValueEnc)
	if err != nil {
		return Bundle{}, err
	}
	if !force && time.Until(time.Unix(b.ExpiresAt, 0)) > refreshMargin && !softExpired(b, &k) {
		return *b, nil
	}
	if b.RefreshToken == "" {
		return Bundle{}, errors.New("缺少 refresh_token，请在控制台重新登录 Claude 账号")
	}
	if client == nil {
		client = m.client
	}
	ctx, cancel := context.WithTimeout(context.Background(), tokenHTTPTimeout)
	defer cancel()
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
		msg := "Claude 令牌刷新失败: " + err.Error()
		var te *tokenEndpointError
		if errors.As(err, &te) && te.Status >= 400 && te.Status < 500 {
			msg += "（refresh_token 已失效，请删除后重新登录 Claude 账号）"
		}
		m.markKeyError(keyID, msg)
		return Bundle{}, fmt.Errorf("Claude 令牌刷新失败: %w", err)
	}
	now := time.Now().Unix()
	nb := *b
	if tok.RefreshToken != "" {
		nb.RefreshToken = tok.RefreshToken
	}
	nb.AccessToken = tok.AccessToken
	if tok.ExpiresIn > 0 {
		nb.ExpiresAt = now + tok.ExpiresIn
	} else {
		nb.ExpiresAt = now + 3600
	}
	nb.RefreshedAt = now
	if tok.Scope != "" {
		nb.Scope = tok.Scope
	}
	if tok.Account != nil {
		if tok.Account.EmailAddress != "" {
			nb.Email = tok.Account.EmailAddress
		}
		if tok.Account.UUID != "" {
			nb.AccountID = tok.Account.UUID
		}
	}
	if err := m.persist(keyID, nb); err != nil {
		return Bundle{}, err
	}
	m.clearKeyError(keyID)
	return nb, nil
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

type tokenEndpointError struct {
	Status      int
	Code        string
	Description string
}

func (e *tokenEndpointError) Error() string {
	if e.Description != "" {
		return fmt.Sprintf("令牌端点返回 %d: %s（%s）", e.Status, e.Code, e.Description)
	}
	if e.Code != "" {
		return fmt.Sprintf("令牌端点返回 %d: %s", e.Status, e.Code)
	}
	return fmt.Sprintf("令牌端点返回 %d", e.Status)
}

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
		te := &tokenEndpointError{Status: resp.StatusCode}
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
	plain, err := crypto.Decrypt(secret, crypto.PurposeKey, enc)
	if err != nil {
		return nil, fmt.Errorf("解密 Claude 令牌失败: %w", err)
	}
	var b Bundle
	if err := json.Unmarshal(plain, &b); err != nil {
		return nil, fmt.Errorf("Claude 令牌数据损坏: %w", err)
	}
	return &b, nil
}

// EncryptBundle 加密 Bundle 为 value_enc
func EncryptBundle(secret string, b *Bundle) ([]byte, error) {
	raw, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	return crypto.Encrypt(secret, crypto.PurposeKey, raw)
}

func (m *Manager) createKey(userID int64, name string, b Bundle) (*store.Key, error) {
	auto := name == ""
	if auto {
		name = defaultName(b.AccountID, b.Email)
	}
	enc, err := EncryptBundle(m.secret, &b)
	if err != nil {
		return nil, fmt.Errorf("加密 Claude 令牌失败: %w", err)
	}
	k := &store.Key{
		UserID: userID, Name: name, ValueEnc: enc,
		Kind: store.KeyKindClaude, Status: 1, CreatedAt: time.Now().Unix(),
	}
	err = m.store.DB().Create(k).Error
	if err != nil && auto && strings.Contains(err.Error(), "UNIQUE") {
		k.ID = 0
		k.Name = fmt.Sprintf("%s-%04x", name, time.Now().UnixNano()&0xffff)
		err = m.store.DB().Create(k).Error
	}
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, fmt.Errorf("同名密钥已存在：%s", name)
		}
		return nil, fmt.Errorf("创建密钥失败: %w", err)
	}
	return k, nil
}

func (m *Manager) persist(keyID int64, b Bundle) error {
	enc, err := EncryptBundle(m.secret, &b)
	if err != nil {
		return fmt.Errorf("加密 Claude 令牌失败: %w", err)
	}
	if err := m.store.DB().Model(&store.Key{}).Where("id = ?", keyID).Update("value_enc", enc).Error; err != nil {
		return fmt.Errorf("刷新后的 Claude 令牌落库失败: %w", err)
	}
	return nil
}

func (m *Manager) markKeyError(keyID int64, msg string) {
	m.store.DB().Model(&store.Key{}).Where("id = ?", keyID).Update("last_error", msg)
}

func (m *Manager) clearKeyError(keyID int64) {
	m.store.DB().Model(&store.Key{}).Where("id = ?", keyID).Update("last_error", nil)
}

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

func randomToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func (m *Manager) gcLocked() {
	now := time.Now()
	for s, p := range m.pending {
		if now.After(p.ExpiresAt) {
			delete(m.pending, s)
		}
	}
}

func (m *Manager) capUserPendingLocked(userID int64) {
	for {
		n, oldest := 0, ""
		var oldestAt time.Time
		for s, p := range m.pending {
			if p.UserID != userID {
				continue
			}
			n++
			if oldest == "" || p.ExpiresAt.Before(oldestAt) {
				oldest, oldestAt = s, p.ExpiresAt
			}
		}
		if n < maxPendingPerUser {
			return
		}
		delete(m.pending, oldest)
	}
}

func (m *Manager) capTotalPendingLocked() {
	for len(m.pending) >= maxTotalPending {
		oldest := ""
		var oldestAt time.Time
		for s, p := range m.pending {
			if oldest == "" || p.ExpiresAt.Before(oldestAt) {
				oldest, oldestAt = s, p.ExpiresAt
			}
		}
		if oldest == "" {
			return
		}
		delete(m.pending, oldest)
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
