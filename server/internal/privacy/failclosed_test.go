package privacy

import (
	"bytes"
	"errors"
	"net/http"
	"testing"

	"keyway/internal/store"
)

// TestFailClosedOnCorruptedPolicy 策略解析/校验失败时 L1（FilterHeaders）与 L2/L3
// （ProcessRequestBody）必须一致 Fail-Closed：返回阻断错误，绝不静默回落默认策略放行。
func TestFailClosedOnCorruptedPolicy(t *testing.T) {
	corrupt := map[string]string{
		"非法JSON":     `{"basic":`,
		"非法action":   `{"version":2,"content":{"enabled":true,"action":"nope"}}`,
		"非法自定义正则": `{"version":2,"content":{"enabled":true,"action":"redact","customRules":[{"name":"R","pattern":"(","enabled":true}]}}`,
	}
	for name, raw := range corrupt {
		t.Run(name, func(t *testing.T) {
			st, err := store.Open(store.Options{DataDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			// 绕过 SavePolicy 校验，模拟库中策略被写坏
			if err := st.SetSetting(policySettingKey(7), raw); err != nil {
				t.Fatal(err)
			}
			eng := NewEngine(st, "test-secret-key-32-bytes-minimum")

			// L1：必须 Fail-Closed 返回错误且不向 dst 写入任何头
			src := http.Header{}
			src.Set("User-Agent", "claude-cli/2.1.346")
			src.Set("Accept", "application/json")
			dst := http.Header{}
			if _, err := eng.FilterHeaders(7, dst, src); err == nil {
				t.Fatal("策略损坏时 FilterHeaders 必须 Fail-Closed 返回错误，不得静默回落默认策略放行")
			} else if len(dst) != 0 {
				t.Fatalf("Fail-Closed 时不应向下游写入任何请求头: %v", dst)
			}

			// L2/L3：同样 Fail-Closed，且与 L1 同为策略加载错误（不应误判为 block 命中）
			if _, err := eng.ProcessRequestBody(7, "openai", "gpt-5", []byte(`{"messages":[]}`), 0); err == nil {
				t.Fatal("策略损坏时 ProcessRequestBody 必须 Fail-Closed 返回错误")
			} else if errors.Is(err, ErrBlocked) {
				t.Fatalf("策略损坏属引擎异常而非 block 命中，不应误判为 ErrBlocked: %v", err)
			}
		})
	}
}

// TestFailClosedDefaultPassthroughZeroImpact 默认 v2 全关闭策略（含全新无策略用户）
// 必须 100% 透传标准 Claude Code 请求头与请求体（硬红线头除外），绝不误拦截。
func TestFailClosedDefaultPassthroughZeroImpact(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func() *Engine
	}{
		{"无策略新用户", func() *Engine { return NewEngine(nil, "test-secret-key-32-bytes-minimum") }},
		{"显式保存v2全关闭", func() *Engine {
			eng := NewEngine(nil, "test-secret-key-32-bytes-minimum")
			if _, err := eng.SavePolicy(9, DefaultPolicy()); err != nil {
				panic(err)
			}
			return eng
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng := tc.setup()
			src := http.Header{}
			src.Set("User-Agent", "claude-cli/2.1.346 (external, cli)")
			src.Set("Accept", "application/json")
			src.Set("Content-Type", "application/json")
			src.Set("anthropic-version", "2023-06-01")
			src.Set("anthropic-beta", "claude-code-20250219,interleaved-thinking-2025-05-14")
			src.Set("X-Stainless-Lang", "js")
			src.Set("X-Stainless-Timeout", "600")
			src.Set("X-App", "cli")
			src.Set("Authorization", "Bearer kw-secret")
			src.Set("X-Forwarded-For", "1.2.3.4")
			src.Set("Cookie", "keyway_session=secret")

			dst := http.Header{}
			stripped, err := eng.FilterHeaders(9, dst, src)
			if err != nil {
				t.Fatal(err)
			}
			for k, want := range map[string]string{
				"User-Agent":        "claude-cli/2.1.346 (external, cli)",
				"Accept":            "application/json",
				"Content-Type":      "application/json",
				"anthropic-version": "2023-06-01",
				"anthropic-beta":    "claude-code-20250219,interleaved-thinking-2025-05-14",
				"X-Stainless-Lang":  "js",
				"X-App":             "cli",
			} {
				if got := dst.Get(k); got != want {
					t.Errorf("默认关闭态标准客户端头 %s 应原样透传 %q，实际 %q", k, want, got)
				}
			}
			for _, h := range []string{"Authorization", "X-Forwarded-For", "Cookie"} {
				if v := dst.Get(h); v != "" {
					t.Errorf("硬红线头 %s 在默认关闭态仍必须剥离，实际=%q", h, v)
				}
			}
			if stripped != 3 {
				t.Errorf("默认关闭态仅应剥离 3 个硬红线头，实际剥离 %d", stripped)
			}

			// 请求体原样透传不改写、不脱敏、不拦截
			rawBody := []byte(`{"model":"claude-sonnet-4","metadata":{"user_id":"user_aaa_account_bbb_session_ccc"},"messages":[{"role":"user","content":"read /home/alice/code and mail alice@realcorp.com"}]}`)
			res, err := eng.ProcessRequestBody(9, "anthropic", "claude-sonnet-4", rawBody, stripped)
			if err != nil {
				t.Fatal(err)
			}
			if res.Modified || res.Blocked || !bytes.Equal(res.Body, rawBody) || res.Session != nil {
				t.Fatalf("默认关闭态应原样透传请求体: modified=%v blocked=%v body=%s", res.Modified, res.Blocked, res.Body)
			}
		})
	}
}

// TestFailClosedBlockUnifiedError 显式命中 block 策略时统一返回 ErrBlocked 阻断错误，
// 且观测记录不丢失。
func TestFailClosedBlockUnifiedError(t *testing.T) {
	eng := NewEngine(nil, "test-secret-key-32-bytes-minimum")
	p := DefaultPolicy()
	p.Content.Enabled = true
	p.Content.Action = ActionBlock
	p.Content.CustomTerms = []string{"ProjectOmega"}
	if _, err := eng.SavePolicy(11, p); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, body string }{
		{"API密钥命中", `{"messages":[{"role":"user","content":"my key is sk-proj-1234567890abcdefghijklmnop"}]}`},
		{"自定义敏感词命中", `{"messages":[{"role":"user","content":"内部代号 ProjectOmega 请保密"}]}`},
		{"未命中放行", `{"messages":[{"role":"user","content":"hello world"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := eng.ProcessRequestBody(11, "openai", "gpt-5", []byte(tc.body), 0)
			if tc.name == "未命中放行" {
				if err != nil || res.Blocked {
					t.Fatalf("未命中不应拦截: %v", err)
				}
				return
			}
			var be *BlockError
			if !errors.Is(err, ErrBlocked) || !errors.As(err, &be) {
				t.Fatalf("block 命中应统一返回 ErrBlocked 阻断错误，实际: %v", err)
			}
			if be.Reason == "" || !res.Blocked || res.BlockReason != be.Reason {
				t.Fatalf("阻断错误应携带可回显原因: reason=%q res=%+v", be.Reason, res)
			}
		})
	}
	if snap := eng.GetAudit(11); snap.TotalBlocked != 2 {
		t.Fatalf("block 命中应计入观测统计，实际 totalBlocked=%d", snap.TotalBlocked)
	}
}

// TestIsHardForbiddenHeaderUniqueAuthority 请求头硬红线唯一权威定义表驱动校验。
func TestIsHardForbiddenHeaderUniqueAuthority(t *testing.T) {
	forbidden := []string{
		// 认证与传输基础头
		"authorization", "x-api-key", "x-goog-api-key", "host", "content-length", "accept-encoding",
		// RFC 7230 hop-by-hop 头
		"connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"te", "trailers", "transfer-encoding", "upgrade",
		// 反代/边缘注入的客户端真实 IP 与链路头
		"x-forwarded-for", "x-real-ip", "forwarded", "via",
		"cf-connecting-ip", "true-client-ip", "cf-ipcountry", "cf-ray", "cf-visitor",
		"x-client-ip", "x-original-forwarded-for", "fastly-client-ip",
		"x-forwarded-host", "x-forwarded-proto", "x-forwarded-port", "x-forwarded-prefix",
		// 浏览器会话与来源头
		"cookie", "origin", "referer", "x-keyway-csrf",
		// 动态前缀
		"x-forwarded-custom", "cf-custom-header", "sec-fetch-mode", "sec-ch-ua",
	}
	for _, h := range forbidden {
		if !IsHardForbiddenHeader(h) {
			t.Errorf("硬红线头 %s 应被唯一权威定义拦截", h)
		}
	}
	for _, h := range []string{
		"content-type", "accept", "user-agent", "openai-beta", "anthropic-version", "anthropic-beta",
		"x-stainless-lang", "x-app", "x-session-id", "originator", "accept-language",
	} {
		if IsHardForbiddenHeader(h) {
			t.Errorf("普通协议/客户端头 %s 不应被硬红线误拦", h)
		}
	}
}

// TestHardForbiddenHeaderEnforcedInAllModes 硬红线头在默认透传与白名单两种模式下均强制剥离，
// 且 extraAllowedHeaders 显式配置也无法放行。
func TestHardForbiddenHeaderEnforcedInAllModes(t *testing.T) {
	src := http.Header{}
	for _, h := range []string{"Authorization", "X-Api-Key", "X-Forwarded-For", "CF-Connecting-IP", "Cookie", "Origin", "X-Forwarded-Custom"} {
		src.Set(h, "secret")
	}
	src.Set("anthropic-version", "2023-06-01")

	// 默认关闭态：仅剥硬红线，协议头透传
	engOff := NewEngine(nil, "test-secret-key-32-bytes-minimum")
	dstOff := http.Header{}
	if _, err := engOff.FilterHeaders(21, dstOff, src); err != nil {
		t.Fatal(err)
	}

	// 白名单态：extraAllowedHeaders 全配硬红线头也必须拒绝
	engWL := NewEngine(nil, "test-secret-key-32-bytes-minimum")
	p := DefaultPolicy()
	p.Basic.Enabled = true
	p.Basic.HeaderWhitelist = true
	p.Basic.ExtraAllowedHeaders = []string{
		"authorization", "x-api-key", "x-forwarded-for", "cf-connecting-ip", "cookie", "origin", "x-forwarded-custom",
	}
	if _, err := engWL.SavePolicy(21, p); err != nil {
		t.Fatal(err)
	}
	dstWL := http.Header{}
	if _, err := engWL.FilterHeaders(21, dstWL, src); err != nil {
		t.Fatal(err)
	}

	for _, h := range []string{"Authorization", "X-Api-Key", "X-Forwarded-For", "CF-Connecting-IP", "Cookie", "Origin", "X-Forwarded-Custom"} {
		if v := dstOff.Get(h); v != "" {
			t.Errorf("默认透传态硬红线头 %s 必须剥离，实际=%q", h, v)
		}
		if v := dstWL.Get(h); v != "" {
			t.Errorf("白名单态硬红线头 %s 即使加入 extraAllowedHeaders 也必须剥离，实际=%q", h, v)
		}
	}
	if got := dstWL.Get("anthropic-version"); got != "2023-06-01" {
		t.Errorf("白名单态协议头 anthropic-version 应保留，实际=%q", got)
	}
}
