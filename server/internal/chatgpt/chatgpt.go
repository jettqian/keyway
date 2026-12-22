// Package chatgpt ChatGPT 账号 OAuth 登录与令牌管理（FR-K9~K12，v1.5.81）。
//
// 复用 Codex CLI 的公开 OAuth client（PKCE public client）走
// "Sign in with ChatGPT"，取得 access/refresh token 后直接调用 ChatGPT 后端
// Responses 端点，消耗 Plus 订阅额度（与 API 余额隔离）。社区方案，违反 OpenAI
// ToS、有封号风险——登录向导明示，用户自担。
//
// 令牌以加密 JSON 存于 keys.value_enc（kind=chatgpt），复用 PurposeKey 加密；
// EnsureFresh 供转发/探测按需取有效 access_token（快过期自动刷新落库）。
package chatgpt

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
	"strconv"
	"strings"
	"sync"
	"time"

	"keyway/internal/crypto"
	"keyway/internal/httpx"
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

	// refreshMargin 剩余有效期不足该值即触发刷新
	refreshMargin = 5 * time.Minute
	// pendingTTL 待完成登录会话有效期（粘贴回调地址的人工窗口）
	pendingTTL = 10 * time.Minute
	// devicePendingTTL 设备码登录默认有效期（与 OpenAI 15 分钟窗口对齐）
	devicePendingTTL = 15 * time.Minute
	// maxPendingPerUser 单用户待完成登录会话上限（超出淘汰最早的，防内存表被刷满）
	maxPendingPerUser = 5
	// maxTotalPending 全局待完成登录会话上限（防多用户场景下内存无界增长）
	maxTotalPending = 500
	// defaultDeviceInterval 设备码默认轮询间隔（秒）
	defaultDeviceInterval = 5
	// maxDeviceInterval 退避后的最大轮询间隔（秒）
	maxDeviceInterval = 30
	// tokenHTTPTimeout 令牌交换/刷新请求超时
	tokenHTTPTimeout = 30 * time.Second
	// refreshRetryBackoff 刷新暂时失败（网络/令牌端点 5xx）后的退避：期内直接返回
	// 上次错误，不再发起网络请求——否则令牌端点不可达时每个请求都要卡满超时
	refreshRetryBackoff = time.Minute
	// refreshDeadBackoff 令牌端点明确拒绝（4xx，如 invalid_grant）后的退避：
	// refresh_token 已失效，只能重新登录，长退避避免反复打令牌端点
	refreshDeadBackoff = time.Hour
	// accessLifetime access_token 的实际寿命保守估计：上游会在 JWT exp 声明到期前
	// 静默失效（实测约 18 小时后 401，官方 CLI 靠 refresh_token 高频轮换），超过
	// 该时长即主动刷新，避免把失效令牌发给上游吃 401
	accessLifetime = 7 * time.Hour
)

// ErrNotBackendURL chatgpt 令牌被要求发往非 ChatGPT 后端主机（拒绝发送，防令牌外泄）
var ErrNotBackendURL = errors.New("ChatGPT 账号令牌只允许发往 ChatGPT 后端")

// Bundle keys.value_enc（kind=chatgpt）的明文结构
type Bundle struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	AccountID    string `json:"account_id"`
	Plan         string `json:"plan"`
	Email        string `json:"email,omitempty"`
	ExpiresAt    int64  `json:"expires_at"` // unix 秒
	// RefreshedAt 本次 access_token 的获取时刻（unix 秒）。上游的实际令牌寿命
	// （实测约 8~10 小时）远短于 JWT exp 声明（约 10 天）——仅按 exp 惰性判断会
	// 在上游静默失效后持续 401；软过期兜底见 EnsureFresh（v1.5.82）
	RefreshedAt int64 `json:"refreshed_at,omitempty"`
}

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

// Manager ChatGPT 账号登录与令牌管理器
type Manager struct {
	store  *store.Store
	secret string
	client *http.Client // 默认 transport，尊重 HTTPS_PROXY（服务端出网走代理的场景）

	mu            sync.Mutex
	pending       map[string]pendingLogin       // state → PKCE 待完成会话（一次性，TTL 过期清理）
	devicePending map[string]*pendingDeviceAuth // sessionID → 设备码待完成会话
	refreshMu     sync.Mutex
	refreshes     map[int64]*refreshCall   // 按密钥 ID singleflight
	failures      map[int64]refreshFailure // 按密钥 ID 的刷新失败退避
}

type pendingLogin struct {
	Verifier  string
	UserID    int64
	ExpiresAt time.Time
}

type pendingDeviceAuth struct {
	DeviceAuthID string
	UserCode     string
	UserID       int64
	Interval     int // 秒
	ExpiresAt    time.Time
	LastPollAt   time.Time
}

// refreshCall 一次进行中的刷新；done 关闭后 bundle/err 可读
type refreshCall struct {
	done   chan struct{}
	bundle Bundle
	err    error
}

type refreshFailure struct {
	until time.Time
	err   error
	dead  bool // true = 4xx（如 invalid_grant），refresh_token 已彻底失效
}

// NewManager 构造管理器
func NewManager(st *store.Store, secret string) *Manager {
	cl, err := httpx.NewOAuthClient("", tokenHTTPTimeout)
	if err != nil {
		cl = &http.Client{Timeout: tokenHTTPTimeout}
	}
	return &Manager{
		store:         st,
		secret:        secret,
		client:        cl,
		pending:       map[string]pendingLogin{},
		devicePending: map[string]*pendingDeviceAuth{},
		refreshes:     map[int64]*refreshCall{},
		failures:      map[int64]refreshFailure{},
	}
}

// ---------- 后端识别与请求规范化 ----------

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

// ApplyHeaders 出站 ChatGPT 后端的必需请求头：chatgpt-account-id 恒设；Codex
// 协议头（OpenAI-Beta、originator）仅缺省时补齐——客户端已带则透传原值，不改写
// 客户端已有的任何头（非 Codex 客户端直连后端的功能必需项，不做指纹伪装）
func ApplyHeaders(h http.Header, accountID string) {
	h.Set("chatgpt-account-id", accountID)
	if h.Get("OpenAI-Beta") == "" {
		h.Set("OpenAI-Beta", "responses=experimental")
	}
	if h.Get("originator") == "" {
		h.Set("originator", "codex_cli_rs")
	}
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

	m.mu.Lock()
	m.gcLocked()
	m.capUserPendingLocked(userID)
	m.capTotalPendingLocked()
	m.pending[state] = pendingLogin{Verifier: verifier, UserID: userID, ExpiresAt: time.Now().Add(pendingTTL)}
	m.mu.Unlock()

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
	m.mu.Lock()
	p, ok := m.pending[state]
	if !ok {
		m.mu.Unlock()
		return nil, AccountInfo{}, errors.New("登录会话不存在或已过期，请重新发起")
	}
	// 先校验用户归属，再一次性消费，避免跨用户误删他人会话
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
	tok, err := m.exchangeToken(ctx, client, url.Values{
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

	m.mu.Lock()
	m.gcLocked()
	m.capUserDevicePendingLocked(userID)
	m.capTotalDevicePendingLocked()
	m.devicePending[sessionID] = &pendingDeviceAuth{
		DeviceAuthID: payload.DeviceAuthID,
		UserCode:     userCode,
		UserID:       userID,
		Interval:     interval,
		ExpiresAt:    expiresAt,
	}
	m.mu.Unlock()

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
	m.mu.Lock()
	p, ok := m.devicePending[sessionID]
	if !ok {
		m.mu.Unlock()
		return &DevicePollResult{Status: "expired"}, nil
	}
	if p.UserID != userID {
		m.mu.Unlock()
		return nil, errors.New("设备登录会话与当前用户不匹配")
	}
	now := time.Now()
	if now.After(p.ExpiresAt) {
		delete(m.devicePending, sessionID)
		m.mu.Unlock()
		return &DevicePollResult{Status: "expired"}, nil
	}
	minGap := time.Duration(p.Interval)*time.Second - time.Second
	if minGap < time.Second {
		minGap = time.Second
	}
	if !p.LastPollAt.IsZero() && now.Sub(p.LastPollAt) < minGap {
		interval := p.Interval
		m.mu.Unlock()
		return &DevicePollResult{Status: "pending", Interval: interval}, nil
	}
	p.LastPollAt = now
	deviceAuthID, userCode, interval := p.DeviceAuthID, p.UserCode, p.Interval
	m.mu.Unlock()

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
		m.mu.Lock()
		if cur, exists := m.devicePending[sessionID]; exists {
			cur.Interval = nextInterval
		}
		m.mu.Unlock()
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
			m.mu.Lock()
			if cur, exists := m.devicePending[sessionID]; exists {
				cur.Interval = nextInterval
			}
			m.mu.Unlock()
			return &DevicePollResult{Status: "pending", Interval: nextInterval}, nil
		case "expired_token":
			m.mu.Lock()
			delete(m.devicePending, sessionID)
			m.mu.Unlock()
			return &DevicePollResult{Status: "expired"}, nil
		default:
			if resp.StatusCode >= 400 && resp.StatusCode < 500 {
				m.mu.Lock()
				delete(m.devicePending, sessionID)
				m.mu.Unlock()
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
	m.mu.Lock()
	delete(m.devicePending, sessionID)
	m.mu.Unlock()

	tok, err := m.exchangeToken(ctx, client, url.Values{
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

// ---------- 令牌刷新 ----------

// EnsureFresh 返回密钥当前有效的 access_token 与 account_id；
// 剩余有效期不足 refreshMargin 时自动刷新并落库（按密钥 singleflight）。
// client 为刷新请求使用的 HTTP 客户端（转发传入渠道当前路径的代理客户端，
// nil = 默认客户端，尊重 HTTPS_PROXY）；ctx 只约束本次等待——刷新本身在后台
// 跑完并落库，不随请求取消中断（中断可能丢失已被服务端轮换的 refresh_token）
func (m *Manager) EnsureFresh(ctx context.Context, k *store.Key, client *http.Client) (string, string, error) {
	// refresh_token 已彻底失效（4xx invalid_grant）处于死令牌退避期：
	// 直接短路返回错误，避免拿旧 access_token 反复打上游吃 401
	m.refreshMu.Lock()
	if f, ok := m.failures[k.ID]; ok && f.dead && time.Now().Before(f.until) {
		m.refreshMu.Unlock()
		return "", "", f.err
	}
	m.refreshMu.Unlock()

	b, err := DecryptBundle(m.secret, k.ValueEnc)
	if err != nil {
		return "", "", err
	}
	if time.Until(time.Unix(b.ExpiresAt, 0)) > refreshMargin && !softExpired(b, k) {
		return b.AccessToken, b.AccountID, nil
	}
	nb, err := m.refresh(ctx, k.ID, client, false, true)
	if err != nil {
		return "", "", err
	}
	return nb.AccessToken, nb.AccountID, nil
}

// softExpired 软过期判定：access_token 的实际寿命远短于 JWT exp 声明（上游会
// 在声明到期前静默失效，实测约 18 小时后 401），因此获取时刻超过 accessLifetime
// 即视为过期强制刷新。RefreshedAt 缺省（v1.5.82 前的存量 bundle）回退密钥创建时刻，
// 保证存量令牌最多在创建后 accessLifetime 内被刷新一次
func softExpired(b *Bundle, k *store.Key) bool {
	anchor := b.RefreshedAt
	if anchor <= 0 {
		anchor = k.CreatedAt
	}
	return anchor > 0 && time.Since(time.Unix(anchor, 0)) > accessLifetime
}

// RefreshNow 强制刷新（控制台手动刷新端点用；无视失败退避）
func (m *Manager) RefreshNow(ctx context.Context, k *store.Key) error {
	return m.RefreshNowWithClient(ctx, k, nil)
}

// RefreshNowWithClient 强制刷新并允许指定代理客户端（控制台手动刷新用；无视失败退避）
func (m *Manager) RefreshNowWithClient(ctx context.Context, k *store.Key, client *http.Client) error {
	_, err := m.refresh(ctx, k.ID, client, true, false)
	return err
}

// ForceRefresh 强制刷新并返回新令牌（relay 收到上游 401 时调用——令牌可能在
// 软过期之前就被上游提前吊销，属自愈路径；但仍尊重失败退避，避免失效账号每次请求
// 都绕过退避反复轰炸令牌端点）
func (m *Manager) ForceRefresh(ctx context.Context, k *store.Key, client *http.Client) (string, string, error) {
	nb, err := m.refresh(ctx, k.ID, client, true, true)
	if err != nil {
		return "", "", err
	}
	return nb.AccessToken, nb.AccountID, nil
}

// refresh 带并发收敛与失败退避的令牌刷新：
//   - respectBackoff=true 时退避期内直接返回上次失败，不发网络请求；
//   - 同一密钥并发调用共享一次刷新（singleflight），刷新在后台 goroutine 执行；
//   - 调用方 ctx 取消只放弃等待，不中断刷新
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
		return Bundle{}, fmt.Errorf("等待令牌刷新被取消: %w", ctx.Err())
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
		// 密钥同步冷却：转发组合把它排到可用密钥之后
		m.store.DB().Model(&store.Key{}).Where("id = ? AND cooldown_until < ?", keyID, until.Unix()).
			Update("cooldown_until", until.Unix())
	} else if f, ok := m.failures[keyID]; ok {
		delete(m.failures, keyID)
		// 撤销刷新失败设下的冷却（更晚到期的冷却来自 429/402，保留）
		m.store.DB().Model(&store.Key{}).Where("id = ? AND cooldown_until <= ?", keyID, f.until.Unix()).
			Update("cooldown_until", 0)
	}
	m.refreshMu.Unlock()
	call.bundle, call.err = b, err
	close(call.done)
}

// doRefresh 以库中**最新**令牌刷新：调用方持有的密钥行可能早于上一次刷新的落库
// （请求开始时读出、刷新完成后才走到这里），用其中已被轮换掉的 refresh_token
// 刷新会触发服务端复用检测、整组令牌作废。非强制刷新时若库中令牌已是新的，
// 直接返回而不再刷新
func (m *Manager) doRefresh(keyID int64, client *http.Client, force bool) (Bundle, error) {
	var k store.Key
	if err := m.store.DB().First(&k, keyID).Error; err != nil {
		return Bundle{}, fmt.Errorf("读取密钥失败: %w", err)
	}
	b, err := DecryptBundle(m.secret, k.ValueEnc)
	if err != nil {
		return Bundle{}, err
	}
	// 软过期（实际寿命到限）与 exp 到期同权：任一命中都刷新
	if !force && time.Until(time.Unix(b.ExpiresAt, 0)) > refreshMargin && !softExpired(b, &k) {
		return *b, nil // 其他请求已刷新落库
	}
	if b.RefreshToken == "" {
		return Bundle{}, errors.New("缺少 refresh_token，请在控制台重新登录 ChatGPT 账号")
	}
	if client == nil {
		client = m.client
	}
	ctx, cancel := context.WithTimeout(context.Background(), tokenHTTPTimeout)
	defer cancel()
	tok, err := m.exchangeToken(ctx, client, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {b.RefreshToken},
		"client_id":     {oauthClientID},
	})
	if err != nil {
		msg := "令牌刷新失败: " + err.Error()
		var te *tokenEndpointError
		if errors.As(err, &te) && te.Status >= 400 && te.Status < 500 {
			msg += "（refresh_token 已失效，请删除后重新登录 ChatGPT 账号）"
		}
		m.markKeyError(keyID, msg)
		return Bundle{}, fmt.Errorf("令牌刷新失败: %w", err)
	}
	nb := *b // 刷新响应可能不含 refresh_token（未轮转），保留旧值
	if tok.RefreshToken != "" {
		nb.RefreshToken = tok.RefreshToken
	}
	nb.AccessToken = tok.AccessToken
	nb.ExpiresAt = expiryOf(tok)
	nb.RefreshedAt = time.Now().Unix() // 必须重置软过期锚点，避免 7h 后每次请求重复刷新
	if email := emailOf(tok); email != "" {
		nb.Email = email
	}
	if c, perr := parseJWTClaims(tok.AccessToken); perr == nil && c.Auth != nil {
		if c.Auth.AccountID != "" {
			nb.AccountID = c.Auth.AccountID
		}
		if c.Auth.PlanType != "" {
			nb.Plan = c.Auth.PlanType
		}
	}
	if err := m.persist(keyID, nb); err != nil {
		return Bundle{}, err
	}
	m.clearKeyError(keyID)
	return nb, nil
}

// ---------- 令牌交换与 JWT 解析 ----------

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

// tokenEndpointError 令牌端点返回的非 200 响应（4xx = 授权本身失效，需重登）
type tokenEndpointError struct {
	Status      int
	Code        string
	Description string
}

func (e *tokenEndpointError) Error() string {
	if e.Description != "" {
		return fmt.Sprintf("令牌端点返回 %d: %s（%s）", e.Status, e.Code, e.Description)
	}
	return fmt.Sprintf("令牌端点返回 %d", e.Status)
}

func (m *Manager) exchangeToken(ctx context.Context, client *http.Client, form url.Values) (*tokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, TokenURL, strings.NewReader(form.Encode()))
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
		te := &tokenEndpointError{Status: resp.StatusCode}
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

// ---------- 存取 ----------

// DecryptBundle 解密密钥值（api 列表 DTO / probe 复用）
func DecryptBundle(secret string, enc []byte) (*Bundle, error) {
	plain, err := crypto.Decrypt(secret, crypto.PurposeKey, enc)
	if err != nil {
		return nil, fmt.Errorf("解密 ChatGPT 令牌失败: %w", err)
	}
	var b Bundle
	if err := json.Unmarshal(plain, &b); err != nil {
		return nil, fmt.Errorf("ChatGPT 令牌数据损坏: %w", err)
	}
	return &b, nil
}

// EncryptBundle 加密 Bundle 为 value_enc（登录创建与刷新落库共用）
func EncryptBundle(secret string, b *Bundle) ([]byte, error) {
	raw, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	return crypto.Encrypt(secret, crypto.PurposeKey, raw)
}

// createKey 落 kind=chatgpt 密钥。name 为空时自动命名，撞名追加随机后缀重试一次；
// 用户显式命名撞名如实报错
func (m *Manager) createKey(userID int64, name string, b Bundle) (*store.Key, error) {
	auto := name == ""
	if auto {
		name = defaultName(b.AccountID)
	}
	enc, err := EncryptBundle(m.secret, &b)
	if err != nil {
		return nil, fmt.Errorf("加密令牌失败: %w", err)
	}
	k := &store.Key{
		UserID: userID, Name: name, ValueEnc: enc,
		Kind: store.KeyKindChatGPT, Status: 1, CreatedAt: time.Now().Unix(),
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

// persist 刷新后落库新令牌
func (m *Manager) persist(keyID int64, b Bundle) error {
	enc, err := EncryptBundle(m.secret, &b)
	if err != nil {
		return fmt.Errorf("加密令牌失败: %w", err)
	}
	if err := m.store.DB().Model(&store.Key{}).Where("id = ?", keyID).Update("value_enc", enc).Error; err != nil {
		return fmt.Errorf("刷新后的令牌落库失败: %w", err)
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

// defaultName 自动命名：chatgpt-<account_id 后 6 位>
func defaultName(accountID string) string {
	if len(accountID) > 6 {
		accountID = accountID[len(accountID)-6:]
	}
	return "chatgpt-" + accountID
}

// randomToken n 字节随机数的 base64url（无 padding）编码
func randomToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// gcLocked 清理过期待完成会话（调用方持 m.mu）
func (m *Manager) gcLocked() {
	now := time.Now()
	for s, p := range m.pending {
		if now.After(p.ExpiresAt) {
			delete(m.pending, s)
		}
	}
	for s, p := range m.devicePending {
		if now.After(p.ExpiresAt) {
			delete(m.devicePending, s)
		}
	}
}

// capUserPendingLocked 用户待完成会话达上限时淘汰最早发起的（调用方持 m.mu）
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

func (m *Manager) capUserDevicePendingLocked(userID int64) {
	for {
		n, oldest := 0, ""
		var oldestAt time.Time
		for s, p := range m.devicePending {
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
		delete(m.devicePending, oldest)
	}
}

func (m *Manager) capTotalDevicePendingLocked() {
	for len(m.devicePending) >= maxTotalPending {
		oldest := ""
		var oldestAt time.Time
		for s, p := range m.devicePending {
			if oldest == "" || p.ExpiresAt.Before(oldestAt) {
				oldest, oldestAt = s, p.ExpiresAt
			}
		}
		if oldest == "" {
			return
		}
		delete(m.devicePending, oldest)
	}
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
