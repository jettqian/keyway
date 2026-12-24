package oauthkey

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"keyway/internal/crypto"
	"keyway/internal/httpx"
	"keyway/internal/store"
)

// 生命周期骨架的共享行为参数（chatgpt / claude 一致，v1.5.82 起统一于此）
const (
	// refreshMargin 剩余有效期不足该值即触发刷新
	refreshMargin = 5 * time.Minute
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

// RetryBackoff / DeadBackoff 退避时长导出（测试断言与供应商定制用）
const (
	RetryBackoff = refreshRetryBackoff
	DeadBackoff  = refreshDeadBackoff
)

// Bundle OAuth 账号密钥 keys.value_enc 的统一明文结构（chatgpt / claude 共用，
// 供应商按需使用字段；chatgpt.Bundle / claude.Bundle 为其类型别名）
type Bundle struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	AccountID    string `json:"account_id,omitempty"`
	OrgID        string `json:"org_id,omitempty"` // claude 组织
	Plan         string `json:"plan,omitempty"`
	Email        string `json:"email,omitempty"`
	Scope        string `json:"scope,omitempty"` // claude OAuth scope
	ExpiresAt    int64  `json:"expires_at"`      // unix 秒
	// RefreshedAt 本次 access_token 的获取时刻（unix 秒）。上游的实际令牌寿命
	// （实测约 8~10 小时）远短于 JWT exp 声明（约 10 天）——仅按 exp 惰性判断会
	// 在上游静默失效后持续 401；软过期兜底见 EnsureFresh（v1.5.82）
	RefreshedAt int64 `json:"refreshed_at,omitempty"`
}

// EncryptBundle 加密 Bundle 为 value_enc（登录创建与刷新落库共用）
func EncryptBundle(secret string, b *Bundle) ([]byte, error) {
	raw, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	return crypto.Encrypt(secret, crypto.PurposeKey, raw)
}

// DecryptBundle 解密密钥值
func DecryptBundle(secret string, enc []byte) (*Bundle, error) {
	plain, err := crypto.Decrypt(secret, crypto.PurposeKey, enc)
	if err != nil {
		return nil, fmt.Errorf("解密 OAuth 令牌失败: %w", err)
	}
	var b Bundle
	if err := json.Unmarshal(plain, &b); err != nil {
		return nil, fmt.Errorf("OAuth 令牌数据损坏: %w", err)
	}
	return &b, nil
}

// TokenEndpointError 令牌端点返回的非 200 响应（4xx = 授权本身失效，需重登）
type TokenEndpointError struct {
	Status      int
	Code        string
	Description string
}

func (e *TokenEndpointError) Error() string {
	if e.Description != "" {
		return fmt.Sprintf("令牌端点返回 %d: %s（%s）", e.Status, e.Code, e.Description)
	}
	if e.Code != "" {
		return fmt.Sprintf("令牌端点返回 %d: %s", e.Status, e.Code)
	}
	return fmt.Sprintf("令牌端点返回 %d", e.Status)
}

// IsDeadTokenError 令牌端点 4xx（如 invalid_grant）：refresh_token 彻底失效，
// 触发长退避
func IsDeadTokenError(err error) bool {
	var te *TokenEndpointError
	return errors.As(err, &te) && te.Status >= 400 && te.Status < 500
}

// Refresher 令牌刷新的供应商差异步骤：以库中**最新** bundle 为输入就地刷新
// （更新 AccessToken / ExpiresAt / RefreshedAt，refresh_token 轮换时同步更新；
// 其余账号字段按供应商响应尽力补齐）。返回 *TokenEndpointError 时由 Lifecycle
// 统一归类退避
type Refresher interface {
	RefreshToken(ctx context.Context, client *http.Client, b *Bundle) error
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

// Lifecycle 一套 OAuth 账号密钥的生命周期骨架（每供应商实例化一次）：
//   - 加密 Bundle 存取（Persist / CreateKey）；
//   - 按密钥 ID 的 singleflight 刷新协调（同密钥并发刷新共享一次网络请求）；
//   - 失败退避（暂时失败短退避、死令牌长退避）与密钥冷却联动（cooldown_until）；
//   - 软过期判定（accessLifetime）与 EnsureFresh / ForceRefresh / RefreshNow 主流程。
//
// 供应商特异部分（令牌端点协议、响应字段解析、命名规则）通过 Refresher 与
// 回调注入，包内不出现任何 if kind == ... 分支
type Lifecycle struct {
	store  *store.Store
	secret string
	label  string // 错误文案里的供应商标签（如 "ChatGPT"）
	client *http.Client

	refreshMu sync.Mutex
	refreshes map[int64]*refreshCall   // 按密钥 ID singleflight
	failures  map[int64]refreshFailure // 按密钥 ID 的刷新失败退避
}

// NewLifecycle 构造生命周期骨架；client 为供应商默认出站客户端（尊重 HTTPS_PROXY）
func NewLifecycle(st *store.Store, secret, label string, client *http.Client) *Lifecycle {
	return &Lifecycle{
		store:     st,
		secret:    secret,
		label:     label,
		client:    client,
		refreshes: map[int64]*refreshCall{},
		failures:  map[int64]refreshFailure{},
	}
}

// DefaultClient 构造供应商默认客户端（OAuth 出站，尊重 HTTPS_PROXY）
func DefaultClient() *http.Client {
	cl, err := httpx.NewOAuthClient("", tokenHTTPTimeout)
	if err != nil {
		return &http.Client{Timeout: tokenHTTPTimeout}
	}
	return cl
}

// SoftExpired 软过期判定：access_token 的实际寿命远短于 JWT exp 声明（上游会
// 在声明到期前静默失效，实测约 18 小时后 401），因此获取时刻超过 accessLifetime
// 即视为过期强制刷新。RefreshedAt 缺省（v1.5.82 前的存量 bundle）回退密钥创建时刻，
// 保证存量令牌最多在创建后 accessLifetime 内被刷新一次
func (lc *Lifecycle) SoftExpired(b *Bundle, k *store.Key) bool {
	anchor := b.RefreshedAt
	if anchor <= 0 {
		anchor = k.CreatedAt
	}
	return anchor > 0 && time.Since(time.Unix(anchor, 0)) > accessLifetime
}

// EnsureFresh 返回密钥当前有效的令牌 Bundle；剩余有效期不足 refreshMargin 或已
// 软过期时自动刷新并落库（按密钥 singleflight）。client 为刷新请求使用的 HTTP
// 客户端（转发传入渠道当前路径的代理客户端，nil = 默认客户端）；ctx 只约束本次
// 等待——刷新本身在后台跑完并落库，不随请求取消中断（中断可能丢失已被服务端
// 轮换的 refresh_token）
func (lc *Lifecycle) EnsureFresh(ctx context.Context, k *store.Key, client *http.Client, r Refresher) (Bundle, error) {
	// refresh_token 已彻底失效（4xx invalid_grant）处于死令牌退避期：
	// 直接短路返回错误，避免拿旧 access_token 反复打上游吃 401
	lc.refreshMu.Lock()
	if f, ok := lc.failures[k.ID]; ok && f.dead && time.Now().Before(f.until) {
		lc.refreshMu.Unlock()
		return Bundle{}, f.err
	}
	lc.refreshMu.Unlock()

	b, err := DecryptBundle(lc.secret, k.ValueEnc)
	if err != nil {
		return Bundle{}, err
	}
	if time.Until(time.Unix(b.ExpiresAt, 0)) > refreshMargin && !lc.SoftExpired(b, k) {
		return *b, nil
	}
	return lc.refresh(ctx, k.ID, client, false, true, r)
}

// ForceRefresh 强制刷新并返回新令牌（上游 401 时调用——令牌可能在软过期之前
// 就被上游提前吊销，属自愈路径；但仍尊重失败退避，避免失效账号每次请求都绕过
// 退避反复轰炸令牌端点）
func (lc *Lifecycle) ForceRefresh(ctx context.Context, k *store.Key, client *http.Client, r Refresher) (Bundle, error) {
	return lc.refresh(ctx, k.ID, client, true, true, r)
}

// RefreshNow 手动刷新（控制台用；无视失败退避）
func (lc *Lifecycle) RefreshNow(ctx context.Context, k *store.Key, client *http.Client, r Refresher) error {
	_, err := lc.refresh(ctx, k.ID, client, true, false, r)
	return err
}

// refresh 带并发收敛与失败退避的令牌刷新：
//   - respectBackoff=true 时退避期内直接返回上次失败，不发网络请求；
//   - 同一密钥并发调用共享一次刷新（singleflight），刷新在后台 goroutine 执行；
//   - 调用方 ctx 取消只放弃等待，不中断刷新
func (lc *Lifecycle) refresh(ctx context.Context, keyID int64, client *http.Client, force, respectBackoff bool, r Refresher) (Bundle, error) {
	lc.refreshMu.Lock()
	if f, ok := lc.failures[keyID]; ok && respectBackoff && time.Now().Before(f.until) {
		lc.refreshMu.Unlock()
		return Bundle{}, f.err
	}
	call, ok := lc.refreshes[keyID]
	if !ok {
		call = &refreshCall{done: make(chan struct{})}
		lc.refreshes[keyID] = call
		go lc.runRefresh(keyID, client, force, r, call)
	}
	lc.refreshMu.Unlock()

	select {
	case <-call.done:
		return call.bundle, call.err
	case <-ctx.Done():
		return Bundle{}, fmt.Errorf("等待令牌刷新被取消: %w", ctx.Err())
	}
}

func (lc *Lifecycle) runRefresh(keyID int64, client *http.Client, force bool, r Refresher, call *refreshCall) {
	b, err := lc.doRefresh(keyID, client, force, r)
	lc.refreshMu.Lock()
	delete(lc.refreshes, keyID)
	if err != nil {
		backoff := refreshRetryBackoff
		dead := false
		if IsDeadTokenError(err) {
			backoff = refreshDeadBackoff
			dead = true
		}
		until := time.Now().Add(backoff)
		lc.failures[keyID] = refreshFailure{until: until, err: err, dead: dead}
		// 密钥同步冷却：转发组合把它排到可用密钥之后
		lc.store.DB().Model(&store.Key{}).Where("id = ? AND cooldown_until < ?", keyID, until.Unix()).
			Update("cooldown_until", until.Unix())
	} else if f, ok := lc.failures[keyID]; ok {
		delete(lc.failures, keyID)
		// 撤销刷新失败设下的冷却（更晚到期的冷却来自 429/402，保留）
		lc.store.DB().Model(&store.Key{}).Where("id = ? AND cooldown_until <= ?", keyID, f.until.Unix()).
			Update("cooldown_until", 0)
	}
	lc.refreshMu.Unlock()
	call.bundle, call.err = b, err
	close(call.done)
}

// doRefresh 以库中**最新**令牌刷新：调用方持有的密钥行可能早于上一次刷新的落库
// （请求开始时读出、刷新完成后才走到这里），用其中已被轮换掉的 refresh_token
// 刷新会触发服务端复用检测、整组令牌作废。非强制刷新时若库中令牌已是新的，
// 直接返回而不再刷新
func (lc *Lifecycle) doRefresh(keyID int64, client *http.Client, force bool, r Refresher) (Bundle, error) {
	var k store.Key
	if err := lc.store.DB().First(&k, keyID).Error; err != nil {
		return Bundle{}, fmt.Errorf("读取密钥失败: %w", err)
	}
	b, err := DecryptBundle(lc.secret, k.ValueEnc)
	if err != nil {
		return Bundle{}, err
	}
	// 软过期（实际寿命到限）与 exp 到期同权：任一命中都刷新
	if !force && time.Until(time.Unix(b.ExpiresAt, 0)) > refreshMargin && !lc.SoftExpired(b, &k) {
		return *b, nil // 其他请求已刷新落库
	}
	if b.RefreshToken == "" {
		return Bundle{}, fmt.Errorf("缺少 refresh_token，请在控制台重新登录%s账号", lc.label)
	}
	if client == nil {
		client = lc.client
	}
	ctx, cancel := context.WithTimeout(context.Background(), tokenHTTPTimeout)
	defer cancel()
	if err := r.RefreshToken(ctx, client, b); err != nil {
		msg := fmt.Sprintf("%s 令牌刷新失败: %s", lc.label, err.Error())
		if IsDeadTokenError(err) {
			msg += fmt.Sprintf("（refresh_token 已失效，请删除后重新登录%s账号）", lc.label)
		}
		lc.markKeyError(keyID, msg)
		return Bundle{}, fmt.Errorf("%s 令牌刷新失败: %w", lc.label, err)
	}
	if err := lc.Persist(keyID, *b); err != nil {
		return Bundle{}, err
	}
	lc.clearKeyError(keyID)
	return *b, nil
}

// CreateKey 落一把 OAuth 账号密钥。name 为空时以 autoName 的返回值自动命名
// （撞名追加随机后缀重试一次）；用户显式命名撞名如实报错
func (lc *Lifecycle) CreateKey(userID int64, name, kind string, autoName func(b *Bundle) string, b Bundle) (*store.Key, error) {
	auto := name == ""
	if auto {
		name = autoName(&b)
	}
	enc, err := EncryptBundle(lc.secret, &b)
	if err != nil {
		return nil, fmt.Errorf("加密令牌失败: %w", err)
	}
	k := &store.Key{
		UserID: userID, Name: name, ValueEnc: enc,
		Kind: kind, Status: 1, CreatedAt: time.Now().Unix(),
	}
	err = lc.store.DB().Create(k).Error
	if err != nil && auto && strings.Contains(err.Error(), "UNIQUE") {
		k.ID = 0
		k.Name = fmt.Sprintf("%s-%04x", name, time.Now().UnixNano()&0xffff)
		err = lc.store.DB().Create(k).Error
	}
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, fmt.Errorf("同名密钥已存在：%s", name)
		}
		return nil, fmt.Errorf("创建密钥失败: %w", err)
	}
	return k, nil
}

// Persist 刷新后落库新令牌
func (lc *Lifecycle) Persist(keyID int64, b Bundle) error {
	enc, err := EncryptBundle(lc.secret, &b)
	if err != nil {
		return fmt.Errorf("加密令牌失败: %w", err)
	}
	if err := lc.store.DB().Model(&store.Key{}).Where("id = ?", keyID).Update("value_enc", enc).Error; err != nil {
		return fmt.Errorf("刷新后的令牌落库失败: %w", err)
	}
	return nil
}

func (lc *Lifecycle) markKeyError(keyID int64, msg string) {
	lc.store.DB().Model(&store.Key{}).Where("id = ?", keyID).Update("last_error", msg)
}

func (lc *Lifecycle) clearKeyError(keyID int64) {
	lc.store.DB().Model(&store.Key{}).Where("id = ?", keyID).Update("last_error", nil)
}
