package httpx

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// UpstreamEndpoint 在渠道 base_url 后拼出上游端点：
// OpenAI/Anthropic 兼容站的对话端点位于 /v1 之下（/v1/chat/completions、
// /v1/responses、/v1/messages）；base_url 已以 /v1 结尾时直接拼接，避免 /v1/v1。
// 传入的 path 不带 /v1 前缀（如 "/chat/completions"、"/responses"、"/messages"）
func UpstreamEndpoint(baseURL, path string) string {
	b := strings.TrimSuffix(baseURL, "/")
	if strings.HasSuffix(b, "/v1") {
		return b + path
	}
	return b + "/v1" + path
}

// UpstreamEndpointBare 纯追加拼接（不插 /v1）。ChatGPT 后端（base_url=
// https://chatgpt.com/backend-api/codex）的端点无 /v1 段，/v1/v1 逻辑会拼出
// 不存在的 /codex/v1/responses 而被边缘质询 403（v1.5.81 修复）
func UpstreamEndpointBare(baseURL, path string) string {
	return strings.TrimSuffix(baseURL, "/") + path
}

// GeminiEndpoint 保留线路路径前缀，以请求版本拼接 Gemini 模型方法。
func GeminiEndpoint(baseURL, version, model, action string) string {
	base := strings.TrimRight(baseURL, "/")
	base = strings.TrimSuffix(strings.TrimSuffix(base, "/v1"), "/v1beta")
	target := UpstreamEndpointBare(base, "/"+version+"/models/"+url.PathEscape(model)+":"+action)
	if action == "streamGenerateContent" {
		target += "?alt=sse"
	}
	return target
}

// Pool 按代理 URL 复用的 HTTP 客户端池（"" = 直连）
type Pool struct {
	mu                    sync.Mutex
	clients               map[string]*http.Client
	responseHeaderTimeout time.Duration // ≤0 = 不限制
}

// NewPool 创建客户端池；responseHeaderTimeoutSec 限制上游响应头等待
// （默认场景见 config.KEYWAY_RESPONSE_HEADER_TIMEOUT_S），0 = 不限制
func NewPool(responseHeaderTimeoutSec int) *Pool {
	return &Pool{
		clients:               map[string]*http.Client{},
		responseHeaderTimeout: time.Duration(responseHeaderTimeoutSec) * time.Second,
	}
}

// Get 获取（或创建）指定代理的客户端
func (p *Pool) Get(proxyURL string) (*http.Client, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if cl, ok := p.clients[proxyURL]; ok {
		return cl, nil
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	transport := &http.Transport{
		DialContext:         dialer.DialContext,
		MaxIdleConns:        64,
		MaxIdleConnsPerHost: 32,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	// 仅限制响应头等待；流式 body 阶段不受影响（长流式不被切断）
	if p.responseHeaderTimeout > 0 {
		transport.ResponseHeaderTimeout = p.responseHeaderTimeout
	}
	if proxyURL != "" {
		u, err := ParseProxyURL(proxyURL)
		if err != nil {
			return nil, err
		}
		transport.Proxy = http.ProxyURL(u)
	}
	cl := &http.Client{
		Transport:     transport,
		CheckRedirect: safeCheckRedirect,
	}
	p.clients[proxyURL] = cl
	return cl, nil
}

// safeCheckRedirect 重定向安全回调：最多 10 跳；跨主机或协议变更时剥离所有凭据头
// （Go 标准库仅自动剥离 Authorization/Cookie，自定义的 x-api-key、x-goog-api-key、
// chatgpt-account-id 需显式清理，防止重定向外泄凭据或账号标识）
func safeCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("stopped after 10 redirects")
	}
	origin := via[0].URL
	if !strings.EqualFold(req.URL.Scheme, origin.Scheme) || !strings.EqualFold(req.URL.Host, origin.Host) {
		req.Header.Del("Authorization")
		req.Header.Del("x-api-key")
		req.Header.Del("x-goog-api-key")
		req.Header.Del("chatgpt-account-id")
		req.Header.Del("Cookie")
		req.Header.Del("Proxy-Authorization")
	}
	return nil
}

// NewOAuthClient 构造用于 OAuth 令牌请求/设备码轮询的短超时客户端：
// proxyURL 非空时强制走指定代理；为空时尊重环境 HTTPS_PROXY（与 http.DefaultTransport 一致）
func NewOAuthClient(proxyURL string, timeout time.Duration) (*http.Client, error) {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	transport := &http.Transport{
		DialContext:         dialer.DialContext,
		MaxIdleConns:        16,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		Proxy:               http.ProxyFromEnvironment,
	}
	if strings.TrimSpace(proxyURL) != "" {
		u, err := ParseProxyURL(strings.TrimSpace(proxyURL))
		if err != nil {
			return nil, err
		}
		transport.Proxy = http.ProxyURL(u)
	}
	return &http.Client{
		Transport:     transport,
		Timeout:       timeout,
		CheckRedirect: safeCheckRedirect,
	}, nil
}

// ParseProxyURL 校验代理地址（http/https/socks5）
func ParseProxyURL(u string) (*url.URL, error) {
	parsed, err := url.Parse(u)
	if err != nil {
		return nil, fmt.Errorf("代理地址无效: %w", err)
	}
	if parsed.Hostname() == "" {
		return nil, fmt.Errorf("代理地址缺少主机名")
	}
	switch parsed.Scheme {
	case "http", "https", "socks5":
		return parsed, nil
	}
	return nil, fmt.Errorf("不支持的代理协议: %s", parsed.Scheme)
}
