package claude

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"keyway/internal/store"
)

func setupStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(store.Options{DataDir: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestIsBackendURL(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"https://api.anthropic.com", true},
		{"https://api.anthropic.com/v1", true},
		{"https://api.anthropic.com:443", true},
		{"https://api.anthropic.com:8443", false},
		{"http://api.anthropic.com", false},
		{"https://api.anthropic.com.evil.example", false},
		{"https://chatgpt.com/backend-api/codex", false},
		{"not a url", false},
	}
	for _, tc := range cases {
		if got := IsBackendURL(tc.url); got != tc.want {
			t.Errorf("IsBackendURL(%q) = %v，期望 %v", tc.url, got, tc.want)
		}
	}
}

func TestApplyHeadersMergesBetaFlag(t *testing.T) {
	h := http.Header{}
	h.Set("x-api-key", "sk-should-be-removed")
	h.Set("anthropic-beta", "prompt-caching-2024-07-31, claude-code-20250219")
	ApplyHeaders(h, "sk-ant-oat01-token")

	if h.Get("x-api-key") != "" {
		t.Fatalf("x-api-key 必须被删除: %q", h.Get("x-api-key"))
	}
	if h.Get("Authorization") != "Bearer sk-ant-oat01-token" {
		t.Fatalf("Authorization 错误: %q", h.Get("Authorization"))
	}
	if h.Get("anthropic-version") != "2023-06-01" {
		t.Fatalf("缺省 anthropic-version 未补齐: %q", h.Get("anthropic-version"))
	}
	beta := h.Get("anthropic-beta")
	if !strings.Contains(beta, oauthBetaFlag) || !strings.Contains(beta, "prompt-caching-2024-07-31") {
		t.Fatalf("anthropic-beta 应保留原标志并追加 %s: %q", oauthBetaFlag, beta)
	}
}

func TestStartAndCompleteLogin(t *testing.T) {
	st := setupStore(t)
	secret := strings.Repeat("c", 32)
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/oauth/token":
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "sk-ant-oat01-fresh",
				"refresh_token": "sk-ant-ort01-fresh",
				"expires_in":    28800,
				"scope":         oauthScope,
				"account":       map[string]any{"uuid": "acct-uuid-123456", "email_address": "alice@example.com"},
				"organization":  map[string]any{"uuid": "org-uuid-1", "name": "Alice Org"},
			})
		case "/api/oauth/profile":
			if r.Header.Get("Authorization") != "Bearer sk-ant-oat01-fresh" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"account": map[string]any{"has_claude_max": true},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	oldTok, oldProf := TokenURL, ProfileURL
	TokenURL = srv.URL + "/v1/oauth/token"
	ProfileURL = srv.URL + "/api/oauth/profile"
	t.Cleanup(func() { TokenURL, ProfileURL = oldTok, oldProf })

	m := NewManager(st, secret)
	authURL, err := m.StartLogin(5)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(authURL, "code=true") || !strings.Contains(authURL, oauthClientID) {
		t.Fatalf("授权链接参数不完整: %s", authURL)
	}
	var state string
	for s := range m.pending.Snapshot() {
		state = s
	}

	// 跨用户尝试完成登录不应删掉原用户会话
	if _, _, err := m.CompleteLogin(context.Background(), 6, "code-1#"+state, ""); err == nil {
		t.Fatal("跨用户完成登录应被拒绝")
	}

	k, info, err := m.CompleteLogin(context.Background(), 5, "code-1#"+state, "")
	if err != nil {
		t.Fatal(err)
	}
	if k.Kind != store.KeyKindClaude || !strings.HasPrefix(k.Name, "claude-") {
		t.Fatalf("密钥元数据异常: %+v", k)
	}
	if info.Email != "alice@example.com" || info.Plan != "max" {
		t.Fatalf("账号信息异常: %+v", info)
	}
	if gotBody["grant_type"] != "authorization_code" || gotBody["code"] != "code-1" || gotBody["state"] != state {
		t.Fatalf("令牌交换请求体异常: %+v", gotBody)
	}
	b, err := DecryptBundle(secret, k.ValueEnc)
	if err != nil || b.AccessToken != "sk-ant-oat01-fresh" || b.RefreshToken != "sk-ant-ort01-fresh" || b.RefreshedAt <= 0 {
		t.Fatalf("落库 Bundle 异常: %+v %v", b, err)
	}
}

func TestRefreshSingleflightAndBackoff(t *testing.T) {
	st := setupStore(t)
	secret := strings.Repeat("c", 32)
	var mu sync.Mutex
	calls := 0
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		f := fail
		mu.Unlock()
		if f {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"revoked"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "sk-ant-oat01-rotated",
			"refresh_token": "sk-ant-ort01-rotated",
			"expires_in":    28800,
		})
	}))
	defer srv.Close()

	oldTok := TokenURL
	TokenURL = srv.URL
	t.Cleanup(func() { TokenURL = oldTok })

	m := NewManager(st, secret)
	enc, _ := EncryptBundle(secret, &Bundle{
		AccessToken: "old", RefreshToken: "rt-1", AccountID: "acct",
		ExpiresAt: time.Now().Add(-time.Minute).Unix(),
	})
	k := &store.Key{UserID: 1, Name: "claude-test", ValueEnc: enc, Kind: store.KeyKindClaude, Status: 1}
	st.DB().Create(k)

	// 并发 4 个 EnsureFresh → singleflight 只刷一次，并更新 RefreshedAt
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cred, err := m.EnsureFresh(context.Background(), k, nil)
			if err != nil || cred.AccessToken != "sk-ant-oat01-rotated" {
				t.Errorf("EnsureFresh 异常: tok=%q err=%v", cred.AccessToken, err)
			}
		}()
	}
	wg.Wait()
	if calls != 1 {
		t.Fatalf("并发应只刷新 1 次，实际 %d", calls)
	}
	var fresh store.Key
	st.DB().First(&fresh, k.ID)
	b, _ := DecryptBundle(secret, fresh.ValueEnc)
	if b.RefreshedAt <= 0 || b.RefreshToken != "sk-ant-ort01-rotated" {
		t.Fatalf("刷新落库异常: %+v", b)
	}

	// 模拟 4xx 死令牌退避：ForceRefresh 一次失败后，后续 EnsureFresh 与 ForceRefresh 均短路
	mu.Lock()
	fail = true
	mu.Unlock()
	if _, err := m.ForceRefresh(context.Background(), &fresh, nil); err == nil {
		t.Fatal("预期刷新失败")
	}
	if _, err := m.ForceRefresh(context.Background(), &fresh, nil); err == nil {
		t.Fatal("退避期内 ForceRefresh 应报错")
	}
	if _, err := m.EnsureFresh(context.Background(), &fresh, nil); err == nil {
		t.Fatal("死令牌退避期内 EnsureFresh 应报错")
	}
	if calls != 2 {
		t.Fatalf("退避期内不应再次请求令牌端点，实际累计 %d 次", calls)
	}
}
