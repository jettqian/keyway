// Package oauthkey OAuth 账号密钥的统一抽象层：
//
//   - Provider / Registry（本文件）：按 key.Kind 注册与分发的供应商接口，
//     relay / probe / api 通过 Registry 统一消费，消除跨包按 kind 分支；
//   - Lifecycle：chatgpt / claude 共享的令牌生命周期骨架（加密 Bundle 存取、
//     singleflight 刷新协调、失败退避与密钥冷却联动、软过期、EnsureFresh /
//     ForceRefresh / RefreshNow 主流程）；
//   - SessionStore：待完成登录会话的 TTL 存储与上限淘汰。
//
// 新增第三个 OAuth 账号密钥供应商时，只需实现 Provider（组合 Lifecycle 与
// SessionStore 沉淀通用机制）并在启动装配处 Register，无需修改
// relay / probe / api 的分发逻辑。
package oauthkey

import (
	"context"
	"net/http"
	"sync"

	"keyway/internal/store"
)

// 出站协议标记：relay / probe 各端点用于判定 OAuth 密钥兼容性的"协议"取值。
// 核心管线（chat/messages/gemini）传实际出站协议（入站协议或 convert 后的
// 渠道 type）；responses / passthrough 管线传对应端点标记。
const (
	// ProtoOpenAIPassthrough completions/embeddings/images 透传端点
	//（现有 OAuth 账号后端均不提供，全部供应商返回不支持）
	ProtoOpenAIPassthrough = "openai-passthrough"
	// ProtoOpenAIResponses OpenAI Responses API（/responses 端点）
	ProtoOpenAIResponses = "openai-responses"
	// ProtoOpenAI OpenAI Chat Completions 协议
	ProtoOpenAI = "openai"
	// ProtoAnthropic Anthropic Messages 协议
	ProtoAnthropic = "anthropic"
	// ProtoGemini Google Gemini 协议
	ProtoGemini = "gemini"
)

// Credential 出站凭据：供应商解出的当前有效访问令牌与账号标识
// （AccountID 为 ChatGPT 的 chatgpt-account-id；Claude 为空）
type Credential struct {
	AccessToken string
	AccountID   string
}

// AccountMeta OAuth 账号密钥的展示元信息（不含任何令牌明文）
type AccountMeta struct {
	AccountID string
	Plan      string
	Email     string
	ExpiresAt int64
}

// Provider OAuth 账号密钥供应商：每个供应商一个实现，注册进 Registry 后由
// relay / probe / api 按 key.Kind 统一分发。接口只覆盖跨包共享的窄能力面；
// 登录流程（授权链接 / 设备码轮询等供应商特异交互）不在此列，由 api 的
// 具体 HTTP 端点直接对接各供应商管理器。
type Provider interface {
	// Kind 该供应商服务的密钥类型（store.KeyKind*）
	Kind() string
	// DisplayName 展示名（错误文案用，如 "ChatGPT"、"Claude"）
	DisplayName() string
	// IsBackendURL 地址是否指向该供应商允许的官方后端（防令牌外泄）
	IsBackendURL(u string) bool
	// BackendHint 后端线路提示（绑定校验错误文案用）
	BackendHint() string
	// ErrNotBackendURL 非后端地址错误（拒绝发送时回报）
	ErrNotBackendURL() error
	// SupportsProtocol 该供应商密钥是否服务给定出站协议（协议取值见 Proto* 常量）
	SupportsProtocol(proto string) bool
	// ProbeShapes 逐密钥探测的端点形态序列（如 chatgpt 仅 responses、
	// claude 仅 anthropic；nil = 常规密钥按渠道推断）
	ProbeShapes() []string

	// EnsureFresh 返回密钥当前有效凭据；临期或软过期时自动刷新落库
	//（按密钥 singleflight）。client 为刷新请求的 HTTP 客户端（nil = 供应商默认）
	EnsureFresh(ctx context.Context, k *store.Key, client *http.Client) (Credential, error)
	// ForceRefresh 强制刷新并返回新凭据（上游 401 自愈路径，仍尊重失败退避）
	ForceRefresh(ctx context.Context, k *store.Key, client *http.Client) (Credential, error)
	// RefreshNowWithClient 控制台手动刷新（无视失败退避）
	RefreshNowWithClient(ctx context.Context, k *store.Key, client *http.Client) error

	// ApplyHeaders 注入出站所需的鉴权头（含 Bearer / 供应商特有头，
	// 就地修改；密钥级错误重发场景由调用方以新凭据再次调用）
	ApplyHeaders(h http.Header, cred Credential)
	// PrepareRequest 出站请求体规范化（就地修改；无需要的供应商 no-op）
	PrepareRequest(body map[string]any)
	// AdjustEndpoint 按供应商形态拼接出站端点（常规 /v1 前缀或纯追加）
	AdjustEndpoint(baseURL, path string) string
	// UsageLimitReset 解析 429 错误体里的订阅额度重置时间（秒）；
	// ok=false 表示错误体与额度耗尽无关
	UsageLimitReset(body []byte) (seconds int64, ok bool)
	// InspectMeta 解密密钥值并提取展示元信息（不回显令牌明文）；
	// 解密失败返回 nil
	InspectMeta(secret string, valueEnc []byte) *AccountMeta
}

// Registry OAuth 账号密钥供应商注册表：按 key.Kind 注册与分发。
// 启动期构造并注册完毕，之后只读（并发安全）。
type Registry struct {
	mu        sync.RWMutex
	providers map[string]Provider
	names     []string // 展示名（注册顺序）
}

// NewRegistry 构造注册表并注册初始供应商集（可空）
func NewRegistry(ps ...Provider) *Registry {
	r := &Registry{providers: map[string]Provider{}}
	for _, p := range ps {
		r.Register(p)
	}
	return r
}

// Register 注册供应商（重复 kind 覆盖）
func (r *Registry) Register(p Provider) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.providers[p.Kind()]; !exists {
		r.names = append(r.names, p.DisplayName())
	}
	r.providers[p.Kind()] = p
}

// Lookup 按密钥类型查供应商（未注册返回 false）
func (r *Registry) Lookup(kind string) (Provider, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.providers[kind]
	return p, ok
}

// IsOAuthKind kind 是否为已注册的 OAuth 账号密钥类型
// （替代散落各处的 store.IsOAuthKey 硬编码判断）
func (r *Registry) IsOAuthKind(kind string) bool {
	_, ok := r.Lookup(kind)
	return ok
}

// Supports kind 是否服务给定出站协议（未注册 kind 返回 false）
func (r *Registry) Supports(kind, proto string) bool {
	p, ok := r.Lookup(kind)
	return ok && p.SupportsProtocol(proto)
}

// DisplayNames 已注册供应商的展示名列表（注册顺序）
func (r *Registry) DisplayNames() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, len(r.names))
	copy(out, r.names)
	return out
}

// Count 已注册供应商数量
func (r *Registry) Count() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.providers)
}
