package relay

import (
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"keyway/internal/convert"
)

// TestReasoningEffortOf 三协议入站的推理强度解析口径
func TestReasoningEffortOf(t *testing.T) {
	cases := []struct {
		name    string
		inbound string
		body    string
		want    string
	}{
		{name: "chat顶层effort", inbound: "openai", body: `{"model":"gpt-5","reasoning_effort":"high","messages":[]}`, want: "high"},
		{name: "responses嵌套effort", inbound: "openai", body: `{"model":"gpt-5","reasoning":{"effort":"low"}}`, want: "low"},
		{name: "chat未开启", inbound: "openai", body: `{"model":"gpt-4o","messages":[]}`, want: ""},
		{name: "顶层优先于嵌套", inbound: "openai", body: `{"reasoning_effort":"medium","reasoning":{"effort":"low"}}`, want: "medium"},
		{name: "anthropic预算", inbound: "anthropic", body: `{"model":"claude-sonnet-4","max_tokens":8192,"thinking":{"type":"enabled","budget_tokens":1024}}`, want: "thinking:1024"},
		{name: "anthropic预算为零", inbound: "anthropic", body: `{"thinking":{"budget_tokens":0}}`, want: ""},
		{name: "anthropic未开启", inbound: "anthropic", body: `{"model":"claude-3-5-haiku","max_tokens":100}`, want: ""},
		{name: "非法JSON", inbound: "openai", body: `{`, want: ""},
	}
	for _, tc := range cases {
		if got := reasoningEffortOf(tc.inbound, []byte(tc.body)); got != tc.want {
			t.Fatalf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

// TestSniffUsage 回归：透传流式行含 "data:" 前缀时也要能解析 usage（线上 e2e 发现的 bug）
func TestSniffUsage(t *testing.T) {
	cases := []struct {
		name string
		line string
		want convert.Usage
	}{
		{
			name: "SSE行带前缀",
			line: `data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":8}}`,
			want: convert.Usage{PromptTokens: 12, CompletionTokens: 8},
		},
		{
			name: "完整响应体",
			line: `{"usage":{"prompt_tokens":5,"completion_tokens":7}}`,
			want: convert.Usage{PromptTokens: 5, CompletionTokens: 7},
		},
		{
			name: "无usage行",
			line: `data: {"choices":[{"index":0,"delta":{"content":"hi"}}]}`,
			want: convert.Usage{},
		},
	}
	for _, c := range cases {
		got := sniffUsage(convert.Usage{}, []byte(c.line))
		if got != c.want {
			t.Fatalf("%s: got %+v want %+v", c.name, got, c.want)
		}
	}
}

// TestCopyForwardHeadersStripsIPAndSensitive 确认透传请求头不会把用户真实 IP、反代链路头、
// Cookie/来源头或 hop-by-hop 头泄露给 OpenAI/Anthropic 等上游
func TestCopyForwardHeadersStripsIPAndSensitive(t *testing.T) {
	src := http.Header{}
	src.Set("Authorization", "Bearer kw-secret")
	src.Set("x-api-key", "kw-secret")
	src.Set("x-goog-api-key", "kw-secret")
	src.Set("X-Forwarded-For", "1.2.3.4, 5.6.7.8")
	src.Set("X-Real-IP", "1.2.3.4")
	src.Set("Forwarded", "for=1.2.3.4;proto=https")
	src.Set("CF-Connecting-IP", "1.2.3.4")
	src.Set("True-Client-IP", "1.2.3.4")
	src.Set("CF-IPCountry", "CN")
	src.Set("X-Forwarded-Proto", "https")
	src.Set("X-Forwarded-Host", "keyway.internal.local")
	src.Set("Via", "1.1 nginx")
	src.Set("Cookie", "keyway_session=top-secret-session")
	src.Set("Origin", "https://keyway.internal.local")
	src.Set("Referer", "https://keyway.internal.local/keys")
	src.Set("X-Keyway-CSRF", "1")
	src.Set("Sec-Fetch-Site", "same-origin")
	src.Set("Sec-Ch-Ua", `"Chromium";v="130"`)
	src.Set("Connection", "keep-alive, X-Custom-Hop")
	src.Set("X-Custom-Hop", "drop-me")
	src.Set("Proxy-Authorization", "Basic abc")
	// 正常业务协议头应保留
	src.Set("User-Agent", "codex_cli_rs/0.1.0")
	src.Set("OpenAI-Beta", "responses=experimental")
	src.Set("anthropic-beta", "prompt-caching-2024-07-31")
	src.Set("originator", "codex_cli_rs")

	dst := http.Header{}
	copyForwardHeaders(dst, src)

	forbidden := []string{
		"Authorization", "x-api-key", "x-goog-api-key",
		"X-Forwarded-For", "X-Real-IP", "Forwarded",
		"CF-Connecting-IP", "True-Client-IP", "CF-IPCountry",
		"X-Forwarded-Proto", "X-Forwarded-Host", "Via",
		"Cookie", "Origin", "Referer", "X-Keyway-CSRF",
		"Sec-Fetch-Site", "Sec-Ch-Ua", "Connection", "X-Custom-Hop", "Proxy-Authorization",
	}
	for _, h := range forbidden {
		if v := dst.Get(h); v != "" {
			t.Errorf("敏感/IP 头 %s 不应透传给上游，实际=%q", h, v)
		}
	}
	for k, want := range map[string]string{
		"User-Agent":     "codex_cli_rs/0.1.0",
		"OpenAI-Beta":    "responses=experimental",
		"anthropic-beta": "prompt-caching-2024-07-31",
		"originator":     "codex_cli_rs",
	} {
		if got := dst.Get(k); got != want {
			t.Errorf("正常协议头 %s 应保留 %q，实际 %q", k, want, got)
		}
	}
}

// TestTruncateUserAgent 落库 User-Agent 的长度截断（≤512B 且不撕裂多字节字符）
func TestTruncateUserAgent(t *testing.T) {
	ascii := strings.Repeat("a", 600)
	if got := truncateUserAgent(ascii); len(got) != 512 {
		t.Fatalf("ASCII 超长应截到 512B，实际 %d", len(got))
	}
	if got := truncateUserAgent(strings.Repeat("a", 100)); len(got) != 100 {
		t.Fatalf("短 UA 应原样保留，实际 %d", len(got))
	}
	// 多字节边界：以中文填充，截断点落在 UTF-8 续字节中间时应回退到字符边界
	cjk := strings.Repeat("中", 200) // 每字符 3B，共 600B，512B 处必然撕裂
	got := truncateUserAgent(cjk)
	if !utf8.ValidString(got) {
		t.Fatalf("截断后应为合法 UTF-8，实际 %q", got)
	}
	if want := len(strings.Repeat("中", 170)); len(got) != want { // 170×3 = 510B
		t.Fatalf("多字节截断应回退到 510B（170 个完整字符），实际 %dB", len(got))
	}
	if got := truncateUserAgent(""); got != "" {
		t.Fatalf("空 UA 应保持空串，实际 %q", got)
	}
}

// TestAppendAnthropicMessagesQuery 验证 /v1/messages 查询参数透传（如 ?beta=true）与凭据参数剔除
func TestAppendAnthropicMessagesQuery(t *testing.T) {
	cases := []struct {
		name      string
		target    string
		reqURL    string
		wantQuery string
	}{
		{
			name:      "透传beta=true",
			target:    "https://api.example.com/v1/messages",
			reqURL:    "http://localhost/v1/messages?beta=true",
			wantQuery: "https://api.example.com/v1/messages?beta=true",
		},
		{
			name:      "无查询参数保持原样",
			target:    "https://api.example.com/v1/messages",
			reqURL:    "http://localhost/v1/messages",
			wantQuery: "https://api.example.com/v1/messages",
		},
		{
			name:      "剔除敏感凭据参数保留beta",
			target:    "https://api.example.com/v1/messages",
			reqURL:    "http://localhost/v1/messages?beta=true&key=kw-secret&api_key=kw-secret2",
			wantQuery: "https://api.example.com/v1/messages?beta=true",
		},
		{
			name:      "目标URL已有查询参数时合并",
			target:    "https://api.example.com/v1/messages?foo=bar",
			reqURL:    "http://localhost/v1/messages?beta=true",
			wantQuery: "https://api.example.com/v1/messages?beta=true&foo=bar",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, tc.reqURL, nil)
			got := appendAnthropicMessagesQuery(tc.target, req)
			if got != tc.wantQuery {
				t.Fatalf("got %q want %q", got, tc.wantQuery)
			}
		})
	}
	if got := appendAnthropicMessagesQuery("https://api.example.com/v1/messages", nil); got != "https://api.example.com/v1/messages" {
		t.Fatalf("nil request 应返回原 URL，实际 %q", got)
	}
}
