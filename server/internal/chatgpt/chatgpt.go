// Package chatgpt ChatGPT 账号 OAuth 登录与令牌管理（FR-K9~K12，v1.5.81）。
//
// 复用 Codex CLI 的公开 OAuth client（PKCE public client）走
// "Sign in with ChatGPT"，取得 access/refresh token 后直接调用 ChatGPT 后端
// Responses 端点，消耗 Plus 订阅额度（与 API 余额隔离）。社区方案，违反 OpenAI
// ToS、有封号风险——登录向导明示，用户自担。
//
// v1.6.0 起本包瘦身为 oauthkey.Provider 的薄适配层：加密 Bundle 存取、
// singleflight 刷新协调、失败退避、软过期与 pending 会话管理沉淀在
// keyway/internal/oauthkey 深模块；本包只保留 ChatGPT 协议特异部分
// （Device Code 登录、JWT 解析、chatgpt-account-id 头与 /codex/responses 端点）。
package chatgpt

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
	"strconv"
	"strings"
	"time"

	"keyway/internal/httpx"
	"keyway/internal/oauthkey"
	"keyway/internal/store"
)

// OpenAI OAuth 端点与 Codex CLI 公开 client 常量（对齐 codex-rs login 模块）
var (
	AuthorizeURL      = "https://auth.openai.com/oauth/authorize"
	TokenURL          = "https://auth.openai.com/oauth/token"
	DeviceUserCodeURL = "https://auth.openai.com/api/accounts/deviceauth/usercode"
	DeviceTokenURL    = "https://auth.openai.com/api/accounts/deviceauth/token"
	DeviceVerifyURL   = "https://auth.openai.com/codex/device"
	DeviceCallbackURI = "https://auth.openai.com/deviceauth/callback"
	// BackendHosts ChatGPT 后端允许的主机名：chatgpt 密钥的令牌只允许发往这些主机
	// （渠道绑定校验 + 出站兜底，v1.5.82）；测试可覆盖为本地 httptest 主机
	BackendHosts = []string{"chatgpt.com"}
)

const (
	oauthClientID = "app_EMoamEEZ73f0CkXaXp7hrann"
	redirectURI   = "http://localhost:1455/auth/callback"
	oauthScope    = "openid profile email offline_access"

	// pendingTTL 待完成登录会话有效期（粘贴回调地址的人工窗口）
	pendingTTL = 10 * time.Minute
	// devicePendingTTL 设备码登录默认有效期（与 OpenAI 15 分钟窗口对齐）
	devicePendingTTL = 15 * time.Minute
	// defaultDeviceInterval 设备码默认轮询间隔（秒）
	defaultDeviceInterval = 5
	// maxDeviceInterval 退避后的最大轮询间隔（秒）
	maxDeviceInterval = 30
	// 待完成登录会话上限（单用户 / 全局）
	maxPendingPerUser = 5
	maxTotalPending   = 500
)

// ErrNotBackendURL chatgpt 令牌被要求发往非 ChatGPT 后端主机（拒绝发送，防令牌外泄）
var ErrNotBackendURL = errors.New("ChatGPT 账号令牌只允许发往 ChatGPT 后端")

// Bundle keys.value_enc（kind=chatgpt）的明文结构（oauthkey.Bundle 别名）
type Bundle = oauthkey.Bundle

// AccountInfo 登录完成后的展示信息（不含任何令牌明文）
type AccountInfo struct {
	AccountID string `json:"accountId"`
	Plan      string `json:"plan"`
	Email     string `json:"email,omitempty"`
	ExpiresAt int64  `json:"expiresAt"`
}

// DeviceLoginSession 设备码登录发起结果（展示给用户去浏览器输入确认）
type DeviceLoginSession struct {
	SessionID       string `json:"sessionId"`
	UserCode        string `json:"userCode"`
	VerificationURL string `json:"verificationUrl"`
	Interval        int    `json:"interval"`  // 建议轮询间隔（秒）
	ExpiresAt       int64  `json:"expiresAt"` // unix 秒
}

// DevicePollResult 设备码轮询状态：pending | completed | expired
type DevicePollResult struct {
	Status   string       `json:"status"`
	Interval int          `json:"interval,omitempty"`
	Key      *store.Key   `json:"-"`
	Account  *AccountInfo `json:"account,omitempty"`
}

// 编译期断言：Manager 完整实现 oauthkey.Provider（接口漂移即编译失败）
var _ oauthkey.Provider = (*Manager)(nil)

// pendingLogin PKCE 待完成会话负载
type pendingLogin struct {
	Verifier string
}

// pendingDeviceAuth 设备码待完成会话负载
type pendingDeviceAuth struct {
	DeviceAuthID string
	UserCode     string
	Interval     int // 秒
	LastPollAt   time.Time
}

// Manager ChatGPT 账号登录与令牌管理器（oauthkey.Provider 实现）
type Manager struct {
	lc      *oauthkey.Lifecycle
	client  *http.Client
	pending *oauthkey.SessionStore[pendingLogin]      // state → PKCE 待完成会话
	device  *oauthkey.SessionStore[pendingDeviceAuth] // sessionID → 设备码待完成会话
}

// NewManager 构造管理器
func NewManager(st *store.Store, secret string) *Manager {
	return &Manager{
		lc:      oauthkey.NewLifecycle(st, secret, "ChatGPT", oauthkey.DefaultClient()),
		client:  oauthkey.DefaultClient(),
		pending: oauthkey.NewSessionStore[pendingLogin](oauthkey.SessionOptions{MaxPerUser: maxPendingPerUser, MaxTotal: maxTotalPending}),
		device:  oauthkey.NewSessionStore[pendingDeviceAuth](oauthkey.SessionOptions{MaxPerUser: maxPendingPerUser, MaxTotal: maxTotalPending}),
	}
}

// ---------- oauthkey.Provider：统一分发面 ----------

// Kind 密钥类型（kind=chatgpt）
func (m *Manager) Kind() string { return store.KeyKindChatGPT }

// DisplayName 展示名
func (m *Manager) DisplayName() string { return "ChatGPT" }

// IsBackendURL 地址是否指向 ChatGPT Codex 后端：
// 生产环境要求 https + 主机名精确匹配 BackendHosts + 标准端口（空或 443）+ /backend-api/codex 路径前缀；
// 测试覆盖的本地主机（127.0.0.1 / localhost）允许 http 与随机端口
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
		path := strings.TrimSuffix(u.Path, "/")
		return path == "/backend-api/codex" || strings.HasPrefix(path, "/backend-api/codex/")
	}
	return false
}

// BackendHint 后端线路提示
func (m *Manager) BackendHint() string {
	return "ChatGPT 后端（https://chatgpt.com/backend-api/codex）"
}

// ErrNotBackendURL 非后端地址错误
func (m *Manager) ErrNotBackendURL() error { return ErrNotBackendURL }

// IsBackendURL 地址是否指向 ChatGPT Codex 后端（Provider 分发面）
func (m *Manager) IsBackendURL(u string) bool { return IsBackendURL(u) }

// SupportsProtocol chatgpt 密钥只服务 OpenAI Responses 端点（后端 responses-only）
func (m *Manager) SupportsProtocol(proto string) bool { return proto == oauthkey.ProtoOpenAIResponses }

// ProbeShapes 逐密钥探测形态：ChatGPT 后端 responses-only，其余形态必然失败
func (m *Manager) ProbeShapes() []string { return []string{oauthkey.ProtoOpenAIResponses} }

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

// RefreshNow 强制刷新（控制台手动刷新端点用；无视失败退避）
func (m *Manager) RefreshNow(ctx context.Context, k *store.Key) error {
	return m.RefreshNowWithClient(ctx, k, nil)
}

// ApplyHeaders 出站 ChatGPT 后端的请求头（Provider 分发面）：Bearer 鉴权 +
// chatgpt-account-id 恒设；Codex 协议头（OpenAI-Beta、originator）仅缺省时补齐
// ——客户端已带则透传原值（非 Codex 客户端直连后端的功能必需项，不做指纹伪装）
func (m *Manager) ApplyHeaders(h http.Header, cred oauthkey.Credential) {
	h.Del("anthropic-version")
	h.Del("anthropic-beta")
	h.Set("Authorization", "Bearer "+cred.AccessToken)
	if cred.AccountID != "" {
		ApplyHeaders(h, cred.AccountID)
	}
}

// PrepareRequest ChatGPT 后端的 Responses 请求体规范化（就地修改）：
//   - 缺省 store 时补 store:false（后端要求存储关闭；Codex 客户端本就携带）；
//   - input 为字符串时展开为标准 message 数组（后端只收数组，官方 API 两种都收）
func PrepareRequest(m map[string]any) {
	if _, ok := m["store"]; !ok {
		m["store"] = false
	}
	if in, ok := m["input"].(string); ok {
		m["input"] = []any{map[string]any{
			"type": "message",
			"role": "user",
			"content": []any{map[string]any{
				"type": "input_text",
				"text": in,
			}},
		}}
	}
}

// PrepareRequest 请求体规范化（Provider 分发面）
func (m *Manager) PrepareRequest(body map[string]any) { PrepareRequest(body) }

// ApplyHeaders 出站 ChatGPT 后端的必需请求头（accountID 维度，包级保留）：
// chatgpt-account-id 恒设；Codex 协议头（OpenAI-Beta、originator）仅缺省时补齐
// ——客户端已带则透传原值，不改写客户端已有的任何头（非 Codex 客户端直连后端的
// 功能必需项，不做指纹伪装）
func ApplyHeaders(h http.Header, accountID string) {
	h.Set("chatgpt-account-id", accountID)
	if h.Get("OpenAI-Beta") == "" {
		h.Set("OpenAI-Beta", "responses=experimental")
	}
	if h.Get("originator") == "" {
		h.Set("originator", "codex_cli_rs")
	}
}

// AdjustEndpoint ChatGPT 后端端点无 /v1 段，纯追加拼接
func (m *Manager) AdjustEndpoint(baseURL, path string) string {
	return httpx.UpstreamEndpointBare(baseURL, path)
}

// UsageLimitReset 解析 429 错误体里的订阅额度重置时间（秒）。
// ok=true 表示这是订阅额度耗尽（error.type=usage_limit_reached）；
// seconds 优先取 resets_in_seconds，其次 resets_at（unix 秒）换算；都缺省时为 0，
// 由调用方回落长冷却
func UsageLimitReset(body []byte) (seconds int64, ok bool) {
	var e struct {
		Error struct {
			Type            string `json:"type"`
			ResetsInSeconds int64  `json:"resets_in_seconds"`
			ResetsAt        int64  `json:"resets_at"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &e) != nil || e.Error.Type != "usage_limit_reached" {
		return 0, false
	}
	if e.Error.ResetsInSeconds > 0 {
		return e.Error.ResetsInSeconds, true
	}
	if d := e.Error.ResetsAt - time.Now().Unix(); e.Error.ResetsAt > 0 && d > 0 {
		return d, true
	}
	return 0, true
}

// UsageLimitReset（Provider 分发面）
func (m *Manager) UsageLimitReset(body []byte) (int64, bool) { return UsageLimitReset(body) }

// InspectMeta 解密密钥值并提取展示元信息（Provider 分发面）
func (m *Manager) InspectMeta(secret string, valueEnc []byte) *oauthkey.AccountMeta {
	if b, err := DecryptBundle(secret, valueEnc); err == nil {
		return &oauthkey.AccountMeta{AccountID: b.AccountID, Plan: b.Plan, Email: b.Email, ExpiresAt: b.ExpiresAt}
	}
	return nil
}

// ---------- oauthkey.Refresher：刷新差异步骤 ----------

// RefreshToken 以库中最新 bundle 为基础就地刷新（oauthkey.Lifecycle 回调）：
// 走 OpenAI 令牌端点（form 编码），从 JWT claims 补齐账号与计划类型
func (m *Manager) RefreshToken(ctx context.Context, client *http.Client, b *Bundle) error {
	if client == nil {
		client = m.client
	}
	tok, err := exchangeToken(ctx, client, TokenURL, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {b.RefreshToken},
		"client_id":     {oauthClientID},
	})
	if err != nil {
		return err
	}
	if tok.RefreshToken != "" { // 刷新响应可能不含 refresh_token（未轮转），保留旧值
		b.RefreshToken = tok.RefreshToken
	}
	b.AccessToken = tok.AccessToken
	b.ExpiresAt = expiryOf(tok)
	b.RefreshedAt = time.Now().Unix() // 必须重置软过期锚点，避免 7h 后每次请求重复刷新
	if email := emailOf(tok); email != "" {
		b.Email = email
	}
	if c, perr := parseJWTClaims(tok.AccessToken); perr == nil && c.Auth != nil {
		if c.Auth.AccountID != "" {
			b.AccountID = c.Auth.AccountID
		}
		if c.Auth.PlanType != "" {
			b.Plan = c.Auth.PlanType
		}
	}
	return nil
}

// ---------- 登录流程 ----------

// StartLogin 生成 PKCE 授权链接；state 与发起用户绑定（complete 时校验归属）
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

	m.pending.Put(state, pendingLogin{Verifier: verifier}, userID, pendingTTL)

	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", oauthClientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", oauthScope)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("id_token_add_organizations", "true")
	q.Set("codex_cli_simplified_flow", "true")
	q.Set("originator", "codex_cli_rs")
	q.Set("state", state)
	return AuthorizeURL + "?" + q.Encode(), nil
}

// CompleteLogin 用用户粘贴的回调地址完成登录并创建 kind=chatgpt 密钥（使用默认 HTTP 客户端）。
func (m *Manager) CompleteLogin(ctx context.Context, userID int64, callbackURL, name string) (*store.Key, AccountInfo, error) {
	return m.CompleteLoginWithClient(ctx, userID, callbackURL, name, nil)
}

// CompleteLoginWithClient 同 CompleteLogin，支持传入指定代理客户端（nil = 管理器默认客户端）。
// callbackUrl 接受完整 URL（localhost:1455 页面报错不影响复制地址栏）。
// name 为空时自动命名（chatgpt-<account_id 后 6 位>，重名加随机后缀）
func (m *Manager) CompleteLoginWithClient(ctx context.Context, userID int64, callbackURL, name string, client *http.Client) (*store.Key, AccountInfo, error) {
	code, state, err := parseCallback(callbackURL)
	if err != nil {
		return nil, AccountInfo{}, err
	}
	p, owner, expiresAt, ok := m.pending.Peek(state)
	if !ok {
		return nil, AccountInfo{}, errors.New("登录会话不存在或已过期，请重新发起")
	}
	// 先校验用户归属，再一次性消费，避免跨用户误删他人会话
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
	tok, err := exchangeToken(ctx, client, TokenURL, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {oauthClientID},
		"code_verifier": {p.Verifier},
	})
	if err != nil {
		return nil, AccountInfo{}, fmt.Errorf("换取令牌失败: %w", err)
	}
	bundle, err := bundleFromToken(tok)
	if err != nil {
		return nil, AccountInfo{}, err
	}
	k, err := m.createKey(userID, name, bundle)
	if err != nil {
		return nil, AccountInfo{}, err
	}
	info := AccountInfo{AccountID: bundle.AccountID, Plan: bundle.Plan, Email: bundle.Email, ExpiresAt: bundle.ExpiresAt}
	return k, info, nil
}

// StartDeviceLogin 发起 OpenAI Codex 设备码登录（POST /api/accounts/deviceauth/usercode）。
// 适用于服务端 Web 控制台与无 localhost 回调端口场景；client 为 nil 时走管理器默认客户端。
func (m *Manager) StartDeviceLogin(ctx context.Context, userID int64, client *http.Client) (*DeviceLoginSession, error) {
	if client == nil {
		client = m.client
	}
	reqBody, _ := json.Marshal(map[string]string{"client_id": oauthClientID})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, DeviceUserCodeURL, bytes.NewReader(reqBody))
	if err != nil {
		return nil, fmt.Errorf("构造设备码请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("originator", "codex_cli_rs")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求设备码端点失败: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return nil, parseDeviceError(resp.StatusCode, raw, "获取设备码失败")
	}
	var payload struct {
		DeviceAuthID string          `json:"device_auth_id"`
		UserCode     string          `json:"user_code"`
		UserCodeAlt  string          `json:"usercode"`
		Interval     json.RawMessage `json:"interval"`
		ExpiresIn    json.RawMessage `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("解析设备码响应失败: %w", err)
	}
	userCode := strings.TrimSpace(payload.UserCode)
	if userCode == "" {
		userCode = strings.TrimSpace(payload.UserCodeAlt)
	}
	if payload.DeviceAuthID == "" || userCode == "" {
		return nil, errors.New("设备码响应缺少 device_auth_id 或 user_code")
	}
	interval := parseFlexInt(payload.Interval, defaultDeviceInterval)
	if interval < defaultDeviceInterval {
		interval = defaultDeviceInterval
	}
	if interval > maxDeviceInterval {
		interval = maxDeviceInterval
	}
	ttl := devicePendingTTL
	if expSec := parseFlexInt(payload.ExpiresIn, 0); expSec > 0 {
		ttl = time.Duration(expSec) * time.Second
	}
	sessionID, err := randomToken(24)
	if err != nil {
		return nil, fmt.Errorf("生成设备会话标识失败: %w", err)
	}
	expiresAt := time.Now().Add(ttl)

	m.device.Put(sessionID, pendingDeviceAuth{
		DeviceAuthID: payload.DeviceAuthID,
		UserCode:     userCode,
		Interval:     interval,
	}, userID, ttl)

	return &DeviceLoginSession{
		SessionID:       sessionID,
		UserCode:        userCode,
		VerificationURL: DeviceVerifyURL,
		Interval:        interval,
		ExpiresAt:       expiresAt.Unix(),
	}, nil
}

// PollDeviceLogin 轮询设备码授权状态；用户确认后自动换取 OAuth 令牌并创建 kind=chatgpt 密钥。
// 服务端按 interval 节流，防止前端异常高频轮询触发上游 429。
func (m *Manager) PollDeviceLogin(ctx context.Context, userID int64, sessionID, name string, client *http.Client) (*DevicePollResult, error) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, errors.New("缺少设备会话标识")
	}
	p, owner, _, ok := m.device.Peek(sessionID)
	if !ok {
		return &DevicePollResult{Status: "expired"}, nil
	}
	if owner != userID {
		return nil, errors.New("设备登录会话与当前用户不匹配")
	}
	now := time.Now()
	// 节流保留：距上次轮询不足 interval-1s 时不打上游（LastPollAt 原子更新，
	// 并发轮询只有一个会通过）
	reserved := m.device.UpdateIf(sessionID,
		func(dp *pendingDeviceAuth) bool {
			return dp.LastPollAt.IsZero() || now.Sub(dp.LastPollAt) >= deviceMinGap(dp.Interval)
		},
		func(dp *pendingDeviceAuth) { dp.LastPollAt = now },
	)
	if !reserved {
		return &DevicePollResult{Status: "pending", Interval: p.Interval}, nil
	}
	deviceAuthID, userCode, interval := p.DeviceAuthID, p.UserCode, p.Interval

	if client == nil {
		client = m.client
	}
	reqBody, _ := json.Marshal(map[string]string{
		"device_auth_id": deviceAuthID,
		"user_code":      userCode,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, DeviceTokenURL, bytes.NewReader(reqBody))
	if err != nil {
		return nil, fmt.Errorf("构造设备轮询请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("originator", "codex_cli_rs")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("轮询设备授权状态失败: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))

	// OpenAI 设备码端点在用户尚未确认时返回 403/404（按 codex-rs 约定）
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusNotFound {
		return &DevicePollResult{Status: "pending", Interval: interval}, nil
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		nextInterval := interval + 5
		if nextInterval > maxDeviceInterval {
			nextInterval = maxDeviceInterval
		}
		m.device.Mutate(sessionID, func(dp *pendingDeviceAuth) { dp.Interval = nextInterval })
		return &DevicePollResult{Status: "pending", Interval: nextInterval}, nil
	}
	if resp.StatusCode != http.StatusOK {
		code := extractErrorCode(raw)
		switch code {
		case "authorization_pending":
			return &DevicePollResult{Status: "pending", Interval: interval}, nil
		case "slow_down":
			nextInterval := interval + 5
			if nextInterval > maxDeviceInterval {
				nextInterval = maxDeviceInterval
			}
			m.device.Mutate(sessionID, func(dp *pendingDeviceAuth) { dp.Interval = nextInterval })
			return &DevicePollResult{Status: "pending", Interval: nextInterval}, nil
		case "expired_token":
			m.device.Remove(sessionID)
			return &DevicePollResult{Status: "expired"}, nil
		default:
			if resp.StatusCode >= 400 && resp.StatusCode < 500 {
				m.device.Remove(sessionID)
			}
			return nil, parseDeviceError(resp.StatusCode, raw, "设备授权失败")
		}
	}

	var pollResp struct {
		AuthorizationCode string `json:"authorization_code"`
		CodeVerifier      string `json:"code_verifier"`
	}
	if err := json.Unmarshal(raw, &pollResp); err != nil {
		return nil, fmt.Errorf("解析设备授权响应失败: %w", err)
	}
	if pollResp.AuthorizationCode == "" || pollResp.CodeVerifier == "" {
		return nil, errors.New("设备授权响应缺少 authorization_code 或 code_verifier")
	}

	// 一次性消费设备会话，再换取正式 OAuth 令牌
	m.device.Remove(sessionID)

	tok, err := exchangeToken(ctx, client, TokenURL, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {pollResp.AuthorizationCode},
		"redirect_uri":  {DeviceCallbackURI},
		"client_id":     {oauthClientID},
		"code_verifier": {pollResp.CodeVerifier},
	})
	if err != nil {
		return nil, fmt.Errorf("设备码换取令牌失败: %w", err)
	}
	bundle, err := bundleFromToken(tok)
	if err != nil {
		return nil, err
	}
	k, err := m.createKey(userID, name, bundle)
	if err != nil {
		return nil, err
	}
	info := &AccountInfo{AccountID: bundle.AccountID, Plan: bundle.Plan, Email: bundle.Email, ExpiresAt: bundle.ExpiresAt}
	return &DevicePollResult{Status: "completed", Key: k, Account: info}, nil
}

// deviceMinGap 设备码轮询的最小间隔（interval 秒 - 1s，下限 1s）
func deviceMinGap(intervalSec int) time.Duration {
	g := time.Duration(intervalSec)*time.Second - time.Second
	if g < time.Second {
		g = time.Second
	}
	return g
}

// parseCallback 从粘贴内容提取 code 与 state（容忍整段 URL 或纯查询串）
func parseCallback(raw string) (code, state string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", errors.New("回调地址为空")
	}
	if !strings.Contains(raw, "://") {
		raw = redirectURI + "?" + strings.TrimPrefix(raw, "?")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("回调地址无法解析: %w", err)
	}
	q := u.Query()
	if errCode := q.Get("error"); errCode != "" {
		if desc := q.Get("error_description"); desc != "" {
			return "", "", fmt.Errorf("OpenAI 拒绝授权: %s（%s）", errCode, desc)
		}
		return "", "", fmt.Errorf("OpenAI 拒绝授权: %s", errCode)
	}
	code, state = q.Get("code"), q.Get("state")
	if code == "" || state == "" {
		return "", "", errors.New("回调地址缺少 code/state，请完整复制登录后浏览器地址栏 URL")
	}
	return code, state, nil
}

// ---------- 存取 ----------

// DecryptBundle 解密密钥值（api 列表 DTO / probe 复用）
func DecryptBundle(secret string, enc []byte) (*Bundle, error) {
	return oauthkey.DecryptBundle(secret, enc)
}

// EncryptBundle 加密 Bundle 为 value_enc（登录创建与刷新落库共用）
func EncryptBundle(secret string, b *Bundle) ([]byte, error) {
	return oauthkey.EncryptBundle(secret, b)
}

// createKey 落 kind=chatgpt 密钥（自动命名 chatgpt-<account_id 后 6 位>）
func (m *Manager) createKey(userID int64, name string, b Bundle) (*store.Key, error) {
	return m.lc.CreateKey(userID, name, store.KeyKindChatGPT, func(b *Bundle) string {
		return defaultName(b.AccountID)
	}, b)
}

// persist 刷新后落库新令牌（测试桩用薄封装）
func (m *Manager) persist(keyID int64, b Bundle) error { return m.lc.Persist(keyID, b) }

// ---------- 令牌交换与 JWT 解析 ----------

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

// exchangeToken 走 OpenAI 令牌端点交换/刷新令牌（form 编码）；
// 非 200 响应返回 *oauthkey.TokenEndpointError（4xx 由 Lifecycle 归类为死令牌退避）
func exchangeToken(ctx context.Context, client *http.Client, tokenURL string, form url.Values) (*tokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("构造令牌请求失败: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求令牌端点失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		te := &oauthkey.TokenEndpointError{Status: resp.StatusCode}
		var e struct {
			Error       string `json:"error"`
			Description string `json:"error_description"`
		}
		if json.NewDecoder(resp.Body).Decode(&e) == nil {
			te.Code, te.Description = e.Error, e.Description
		}
		return nil, te
	}
	var tok tokenResponse
	if err := json.NewDecoder(resp.Body).Decode(&tok); err != nil {
		return nil, fmt.Errorf("解析令牌响应失败: %w", err)
	}
	if tok.AccessToken == "" {
		return nil, errors.New("令牌响应缺少 access_token")
	}
	return &tok, nil
}

// bundleFromToken 从登录令牌响应构造存储 Bundle；
// JWT 仅解 payload 提取 claim，不验签——签名校验由 OpenAI 后端在每次调用时完成，
// 网关只提取展示与转发所需字段
func bundleFromToken(tok *tokenResponse) (Bundle, error) {
	claims, err := parseJWTClaims(tok.AccessToken)
	if err != nil {
		return Bundle{}, fmt.Errorf("解析 access_token 失败: %w", err)
	}
	b := Bundle{
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		ExpiresAt:    expiryOf(tok),
		Email:        emailOf(tok),
		RefreshedAt:  time.Now().Unix(),
	}
	if claims.Auth != nil {
		b.AccountID = claims.Auth.AccountID
		b.Plan = claims.Auth.PlanType
	}
	if b.AccountID == "" {
		return Bundle{}, errors.New("令牌缺少 chatgpt_account_id（非 ChatGPT 账号令牌？）")
	}
	return b, nil
}

// expiryOf access_token 到期时刻：JWT exp 优先，其次 expires_in，都缺省兜底 1h
// （缺省到期 = 当前时刻会让此后每个请求都触发刷新）
func expiryOf(tok *tokenResponse) int64 {
	if c, err := parseJWTClaims(tok.AccessToken); err == nil && c.Exp > 0 {
		return c.Exp
	}
	if tok.ExpiresIn > 0 {
		return time.Now().Unix() + tok.ExpiresIn
	}
	return time.Now().Add(time.Hour).Unix()
}

// emailOf 账号邮箱：access_token 顶层 email 或 profile claim，其次 id_token 的 email
func emailOf(tok *tokenResponse) string {
	if c, err := parseJWTClaims(tok.AccessToken); err == nil {
		if c.Email != "" {
			return c.Email
		}
		if c.Profile != nil && c.Profile.Email != "" {
			return c.Profile.Email
		}
	}
	if tok.IDToken != "" {
		if c, err := parseJWTClaims(tok.IDToken); err == nil {
			return c.Email
		}
	}
	return ""
}

type jwtClaims struct {
	Email   string      `json:"email"`
	Exp     int64       `json:"exp"`
	Auth    *jwtAuth    `json:"https://api.openai.com/auth"`
	Profile *jwtProfile `json:"https://api.openai.com/profile"`
}

type jwtAuth struct {
	AccountID string `json:"chatgpt_account_id"`
	PlanType  string `json:"chatgpt_plan_type"`
}

type jwtProfile struct {
	Email string `json:"email"`
}

// parseJWTClaims 解析 JWT payload（base64url，容忍缺省 padding）
func parseJWTClaims(token string) (*jwtClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("不是合法的 JWT 结构")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("JWT payload 解码失败: %w", err)
	}
	var c jwtClaims
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("JWT payload 解析失败: %w", err)
	}
	return &c, nil
}

// ---------- 工具 ----------

// defaultName 自动命名：chatgpt-<account_id 后 6 位>
func defaultName(accountID string) string {
	if len(accountID) > 6 {
		accountID = accountID[len(accountID)-6:]
	}
	return "chatgpt-" + accountID
}

// randomToken n 字节随机数的 base64url（无 padding）编码
func randomToken(n int) (string, error) {
	return oauthkey.RandomToken(n)
}

// parseFlexInt 解析可能是 JSON 数字或数字字符串的整型字段（OpenAI interval 可能返回 "5" 或 5）
func parseFlexInt(raw json.RawMessage, fallback int) int {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return fallback
	}
	if n, err := strconv.Atoi(strings.Trim(s, `"`)); err == nil {
		return n
	}
	return fallback
}

func extractErrorCode(raw []byte) string {
	var e struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if json.Unmarshal(raw, &e) == nil {
		if e.Error != "" {
			return e.Error
		}
		return e.Code
	}
	return ""
}

func parseDeviceError(status int, raw []byte, prefix string) error {
	var e struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
		Message     string `json:"message"`
		Detail      string `json:"detail"`
	}
	if json.Unmarshal(raw, &e) == nil {
		detail := firstNonEmpty(e.Description, e.Message, e.Detail, e.Error)
		if detail != "" {
			return fmt.Errorf("%s（HTTP %d）: %s", prefix, status, detail)
		}
	}
	return fmt.Errorf("%s（HTTP %d）", prefix, status)
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
