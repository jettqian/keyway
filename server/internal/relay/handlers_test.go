package relay

import (
	"net/http"
	"testing"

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
