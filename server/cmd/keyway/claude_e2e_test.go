package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"keyway/internal/chatgpt"
	"keyway/internal/claude"
	"keyway/internal/store"
)

type anthropicUpstream struct {
	*httptest.Server
	mu      sync.Mutex
	paths   []string
	headers []http.Header
	respond func(w http.ResponseWriter)
}

func newAnthropicUpstream(t *testing.T) *anthropicUpstream {
	t.Helper()
	u := &anthropicUpstream{}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.paths = append(u.paths, r.URL.Path)
		u.headers = append(u.headers, r.Header.Clone())
		respond := u.respond
		u.mu.Unlock()
		if respond != nil {
			respond(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4","content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":2}}`))
	}))
	t.Cleanup(u.Close)
	return u
}

func allowLocalClaudeBackend(t *testing.T) {
	old := claude.BackendHosts
	claude.BackendHosts = []string{"127.0.0.1"}
	t.Cleanup(func() { claude.BackendHosts = old })
}

func seedClaudeKey(t *testing.T, c *ctx, name string, expiresAt int64) int64 {
	t.Helper()
	var u store.User
	if err := c.store.DB().Where("username = ?", "claude-user").First(&u).Error; err != nil {
		t.Fatal(err)
	}
	enc, err := claude.EncryptBundle(testChatGPTSecret, &claude.Bundle{
		AccessToken: "sk-ant-oat01-e2e", RefreshToken: "sk-ant-ort01-e2e",
		AccountID: "acct-cl-1", Plan: "max", Email: "cl@example.com",
		ExpiresAt: expiresAt, RefreshedAt: time.Now().Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	k := store.Key{UserID: u.ID, Name: name, ValueEnc: enc, Kind: store.KeyKindClaude, Status: 1, CreatedAt: time.Now().Unix()}
	if err := c.store.DB().Create(&k).Error; err != nil {
		t.Fatal(err)
	}
	return k.ID
}

func setupClaude(t *testing.T) (*ctx, *anthropicUpstream, int64, int64) {
	t.Helper()
	allowLocalClaudeBackend(t)
	c, upstream := setupApp(t)
	t.Cleanup(upstream.Close)
	if w := c.do("POST", "/api/auth/register", map[string]any{"username": "claude-user", "password": "password123"}, false); w.Code != 200 {
		t.Fatalf("注册失败: %d %s", w.Code, w.Body.String())
	}
	backend := newAnthropicUpstream(t)
	keyID := seedClaudeKey(t, c, "claude-acct", time.Now().Add(24*time.Hour).Unix())
	w := c.do("POST", "/api/channels", map[string]any{
		"name": "cl", "type": "anthropic", "baseUrls": []string{backend.URL},
		"keyIds": []int64{keyID}, "models": []string{"claude-sub"}, "priority": 10, "enabled": true,
	}, true)
	if w.Code != 200 {
		t.Fatalf("建渠道失败: %d %s", w.Code, w.Body.String())
	}
	var chResp struct {
		Channel struct {
			ID int64 `json:"id"`
		} `json:"channel"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &chResp)
	var tokResp struct {
		Plaintext string `json:"plaintext"`
	}
	tw := c.do("POST", "/api/tokens", map[string]any{"name": "t"}, true)
	_ = json.Unmarshal(tw.Body.Bytes(), &tokResp)
	c.token = tokResp.Plaintext
	return c, backend, keyID, chResp.Channel.ID
}

// Claude 转发形态 + 确认不透传真实 IP 与 Cookie
func TestE2EClaude转发与防IP透传(t *testing.T) {
	c, backend, _, _ := setupClaude(t)
	raw, _ := json.Marshal(map[string]any{
		"model": "claude-sub", "max_tokens": 32,
		"messages": []map[string]any{{"role": "user", "content": "hi"}},
	})
	req := httptest.NewRequest("POST", "/v1/messages", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", c.token)
	req.Header.Set("anthropic-beta", "prompt-caching-2024-07-31")
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.Header.Set("X-Real-IP", "203.0.113.9")
	req.Header.Set("CF-Connecting-IP", "203.0.113.9")
	req.Header.Set("Cookie", "keyway_session=leak-check")
	w := httptest.NewRecorder()
	c.e.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("Claude 转发失败: %d %s", w.Code, w.Body.String())
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.headers) != 1 {
		t.Fatalf("期望打上游 1 次，实际 %d", len(backend.headers))
	}
	h := backend.headers[0]
	if h.Get("Authorization") != "Bearer sk-ant-oat01-e2e" || h.Get("x-api-key") != "" {
		t.Fatalf("Claude OAuth 认证头错误: auth=%q x-api-key=%q", h.Get("Authorization"), h.Get("x-api-key"))
	}
	if !strings.Contains(h.Get("anthropic-beta"), "oauth-2025-04-20") ||
		!strings.Contains(h.Get("anthropic-beta"), "prompt-caching-2024-07-31") {
		t.Fatalf("anthropic-beta 合并异常: %q", h.Get("anthropic-beta"))
	}
	for _, stripped := range []string{"X-Forwarded-For", "X-Real-IP", "CF-Connecting-IP", "Cookie"} {
		if v := h.Get(stripped); v != "" {
			t.Fatalf("敏感/IP 头 %s 不应透传给上游，实际=%q", stripped, v)
		}
	}
}

// Claude 渠道校验：只能绑官方后端、不可与 API 密钥混绑；不服务 /v1/responses
func TestE2EClaude绑定校验与端点隔离(t *testing.T) {
	c, backend, keyID, _ := setupClaude(t)
	// /v1/responses 不应命中纯 claude 渠道
	wResp := c.do("POST", "/v1/responses", map[string]any{"model": "claude-sub", "input": "hi"}, false)
	if wResp.Code == 200 {
		t.Fatalf("claude 渠道不应服务 /v1/responses: %s", wResp.Body.String())
	}
	backend.mu.Lock()
	hits := len(backend.paths)
	backend.mu.Unlock()
	if hits != 0 {
		t.Fatalf("/v1/responses 不应请求 Claude 后端，实际 %d 次", hits)
	}

	// 绑第三方线路应被拒
	wBad := c.do("POST", "/api/channels", map[string]any{
		"name": "bad-cl", "type": "anthropic", "baseUrls": []string{"https://relay.example.com"},
		"keyIds": []int64{keyID}, "models": []string{"claude-sub"}, "enabled": true,
	}, true)
	if wBad.Code != http.StatusBadRequest || !strings.Contains(wBad.Body.String(), "Anthropic 官方后端") {
		t.Fatalf("第三方线路应被拒绝: %d %s", wBad.Code, wBad.Body.String())
	}

	// 导出不带 Claude 令牌，导入跳过
	wExp := c.do("GET", "/api/config/export?secrets=1", nil, true)
	if wExp.Code != 200 || strings.Contains(wExp.Body.String(), "sk-ant-oat01") || strings.Contains(wExp.Body.String(), "sk-ant-ort01") {
		t.Fatalf("完整导出不应包含 Claude 令牌: %s", wExp.Body.String())
	}
}

// 逐密钥测试必须遵循 proxy_only 策略，不得绕过直连暴露服务器 IP
func TestE2EProbeKeysRespectsProxyOnly(t *testing.T) {
	c, backend, keyID, _ := setupClaude(t)
	// 配一个不可达的个人代理 + proxy_only，如果 ProbeKeys 违规直连就会连上本地 backend（200）；
	// 正确行为是走代理失败、backend 命中数为 0
	wCh := c.do("POST", "/api/channels", map[string]any{
		"name": "cl-proxy-only", "type": "anthropic", "baseUrls": []string{backend.URL},
		"keyIds": []int64{keyID}, "models": []string{"claude-sub"},
		"proxyUrl": "http://127.0.0.1:1", "proxyPolicy": "proxy_only", "enabled": true,
	}, true)
	if wCh.Code != 200 {
		t.Fatalf("建仅代理渠道失败: %d %s", wCh.Code, wCh.Body.String())
	}
	var chResp struct {
		Channel struct {
			ID int64 `json:"id"`
		} `json:"channel"`
	}
	_ = json.Unmarshal(wCh.Body.Bytes(), &chResp)

	wTest := c.do("POST", fmt.Sprintf("/api/channels/%d/test_keys", chResp.Channel.ID), nil, true)
	if wTest.Code != 200 {
		t.Fatalf("test_keys 请求失败: %d %s", wTest.Code, wTest.Body.String())
	}
	backend.mu.Lock()
	hits := len(backend.paths)
	backend.mu.Unlock()
	if hits != 0 {
		t.Fatalf("proxy_only 渠道的逐密钥测试绝不应直连后端，实际直连 %d 次", hits)
	}
}

// ChatGPT 设备码登录 HTTP 端到端测试（/api/chatgpt/login/device/start + poll）
func TestE2EChatGPTDeviceLoginAPI(t *testing.T) {
	c, upstream := setupApp(t)
	t.Cleanup(upstream.Close)
	if w := c.do("POST", "/api/auth/register", map[string]any{"username": "dev-user", "password": "password123"}, false); w.Code != 200 {
		t.Fatalf("注册失败: %d %s", w.Code, w.Body.String())
	}

	// 构造带 chatgpt_account_id 的测试 JWT
	hdr := "eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9"
	payloadBytes, _ := json.Marshal(map[string]any{
		"email": "dev@example.com",
		"exp":   time.Now().Add(24 * time.Hour).Unix(),
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": "acct-dev-0001",
			"chatgpt_plan_type":  "plus",
		},
	})
	_ = payloadBytes
	// 复用标准 base64url 无 padding
	b64 := strings.TrimRight(strings.NewReplacer("+", "-", "/", "_").Replace(
		func() string {
			// 用 json 直接编码避免额外 import
			return "eyJlbWFpbCI6ImRldkBleGFtcGxlLmNvbSIsImV4cCI6MTk5OTk5OTk5OSwiaHR0cHM6Ly9hcGkub3BlbmFpLmNvbS9hdXRoIjp7ImNoYXRncHRfYWNjb3VudF9pZCI6ImFjY3QtZGV2LTAwMDEiLCJjaGF0Z3B0X3BsYW5fdHlwZSI6InBsdXMifX0"
		}(),
	), "=")
	fakeJWT := hdr + "." + b64 + ".sig"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/deviceauth/usercode":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"device_auth_id": "da-e2e", "user_code": "WXYZ-1234", "interval": 5, "expires_in": 900,
			})
		case "/deviceauth/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"authorization_code": "ac-e2e", "code_verifier": "cv-e2e",
			})
		case "/oauth/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": fakeJWT, "refresh_token": "rt-e2e", "expires_in": 86400,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	oldUC, oldDT, oldT := chatgpt.DeviceUserCodeURL, chatgpt.DeviceTokenURL, chatgpt.TokenURL
	chatgpt.DeviceUserCodeURL = srv.URL + "/deviceauth/usercode"
	chatgpt.DeviceTokenURL = srv.URL + "/deviceauth/token"
	chatgpt.TokenURL = srv.URL + "/oauth/token"
	t.Cleanup(func() {
		chatgpt.DeviceUserCodeURL, chatgpt.DeviceTokenURL, chatgpt.TokenURL = oldUC, oldDT, oldT
	})

	wStart := c.do("POST", "/api/chatgpt/login/device/start", map[string]any{}, true)
	if wStart.Code != 200 {
		t.Fatalf("device start 失败: %d %s", wStart.Code, wStart.Body.String())
	}
	var startResp struct {
		SessionID string `json:"sessionId"`
		UserCode  string `json:"userCode"`
	}
	_ = json.Unmarshal(wStart.Body.Bytes(), &startResp)
	if startResp.SessionID == "" || startResp.UserCode != "WXYZ-1234" {
		t.Fatalf("device start 响应异常: %s", wStart.Body.String())
	}

	wPoll := c.do("POST", "/api/chatgpt/login/device/poll", map[string]any{
		"sessionId": startResp.SessionID,
		"name":      "gpt-dev-e2e",
	}, true)
	if wPoll.Code != 200 || !strings.Contains(wPoll.Body.String(), `"status":"completed"`) || !strings.Contains(wPoll.Body.String(), `"gpt-dev-e2e"`) {
		t.Fatalf("device poll 应完成登录: %d %s", wPoll.Code, wPoll.Body.String())
	}
}
