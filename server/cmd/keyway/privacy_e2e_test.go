package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// TestE2EPrivacyThreeTiers 端到端验证三层隐私保护：
//   - L1：默认开启，上游收不到客户端真实 IP、User-Agent、Cloudflare 头、X-Device-ID/X-Stainless-*、Cookie；
//   - L2：清洗 Claude Code metadata.user_id 与 Platform/Shell 等环境信息；
//   - L3：脱敏工具调用与正文里的本地路径、Git SSH、API Key，且流式 SSE 跨分片返回时无损还原为真值；
//   - 观测接口只存安全预览，绝不包含任何敏感原值；block 模式拦截后上游零命中。
func TestE2EPrivacyThreeTiers(t *testing.T) {
	var mu sync.Mutex
	var gotHeaders http.Header
	var gotBody string
	hits := 0

	placeholderFinder := regexp.MustCompile(`\{\{[A-Z0-9_]{2,24}_[0-9a-f]{8}\}\}`)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		hits++
		gotHeaders = r.Header.Clone()
		gotBody = string(raw)
		mu.Unlock()

		// 找出上游看到的占位符，并在流式 SSE 中把它们拆成多个 chunk 吐回，验证跨帧还原！
		phs := placeholderFinder.FindAllString(string(raw), -1)
		reply := "ok"
		if len(phs) > 0 {
			reply = "restored: " + strings.Join(phs, " | ")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		// 故意按 5 字节一小块切开，确保每个 {{TYPE_xxxxxxxx}} 都被劈成 3~4 个独立 SSE 事件
		for i := 0; i < len(reply); i += 5 {
			end := i + 5
			if end > len(reply) {
				end = len(reply)
			}
			ev, _ := json.Marshal(map[string]any{
				"type":  "content_block_delta",
				"index": 0,
				"delta": map[string]any{"type": "text_delta", "text": reply[i:end]},
			})
			fmt.Fprintf(w, "data: %s\n\n", ev)
		}
		fmt.Fprint(w, "data: {\"type\":\"message_stop\"}\n\n")
	}))
	defer upstream.Close()

	c, defaultUp := setupApp(t)
	defer defaultUp.Close()

	if w := c.do("POST", "/api/auth/register", map[string]any{"username": "priv-user", "password": "password123"}, false); w.Code != 200 {
		t.Fatalf("注册失败: %d %s", w.Code, w.Body.String())
	}
	kw := c.do("POST", "/api/keys", map[string]any{"name": "an-key", "value": "sk-upstream"}, true)
	var kResp struct{ Key struct{ ID int64 } }
	_ = json.Unmarshal(kw.Body.Bytes(), &kResp)
	cw := c.do("POST", "/api/channels", map[string]any{
		"name": "an-ch", "type": "anthropic", "baseUrls": []string{upstream.URL},
		"keyIds": []int64{kResp.Key.ID}, "models": []string{"claude-priv"}, "enabled": true,
	}, true)
	if cw.Code != 200 {
		t.Fatalf("建渠道失败: %d %s", cw.Code, cw.Body.String())
	}
	tw := c.do("POST", "/api/tokens", map[string]any{"name": "tok"}, true)
	var tResp struct{ Plaintext string }
	_ = json.Unmarshal(tw.Body.Bytes(), &tResp)
	c.token = tResp.Plaintext

	// 开启 L1 + L2 + L3（redact + 流式还原）
	pw := c.do("PUT", "/api/privacy/policy", map[string]any{
		"basic": map[string]any{"enabled": true, "headerWhitelist": true, "stripUserAgent": true},
		"enhanced": map[string]any{
			"enabled": true, "stripMetadata": true, "stripSystemEnv": true, "stripImageMeta": true,
		},
		"content": map[string]any{
			"enabled": true, "action": "redact", "restoreResponse": true,
			"secrets": true, "paths": true, "emails": true, "gitSsh": true,
			"hostIdent": true, "internalDomains": true, "pii": true,
		},
	}, true)
	if pw.Code != 200 {
		t.Fatalf("保存隐私策略失败: %d %s", pw.Code, pw.Body.String())
	}

	secretKey := "sk-proj-abcde12345fghij67890klmno"
	reqJSON, _ := json.Marshal(map[string]any{
		"model":      "claude-priv",
		"max_tokens": 128,
		"stream":     true,
		"seed":       9007199254740993,
		"metadata":   map[string]any{"user_id": "user_111_account_222_session_333"},
		"system": []map[string]any{
			{"type": "text", "text": "Working directory: /home/alice/project\nPlatform: linux\nShell: /bin/zsh"},
		},
		"messages": []map[string]any{
			{
				"role":    "user",
				"content": "Read /home/alice/.ssh/config from git@github.com:alice/private-project.git using " + secretKey,
			},
		},
	})

	req := httptest.NewRequest("POST", "/v1/messages", bytes.NewReader(reqJSON))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", c.token)
	req.Header.Set("User-Agent", "claude-cli/2.1.346")
	req.Header.Set("X-Forwarded-For", "198.51.100.7")
	req.Header.Set("CF-Connecting-IP", "198.51.100.7")
	req.Header.Set("X-Device-ID", "mac-device-007")
	req.Header.Set("X-Stainless-OS", "MacOS")
	req.Header.Set("Cookie", "keyway_session=must-not-leak")
	w := httptest.NewRecorder()
	c.e.ServeHTTP(w, req)

	if w.Code != 200 {
		t.Fatalf("转发失败: %d %s", w.Code, w.Body.String())
	}

	// 1. 验证上游收到的 Header 与 Body 均不含任何泄露
	mu.Lock()
	h, body := gotHeaders, gotBody
	mu.Unlock()
	for _, stripped := range []string{"User-Agent", "X-Forwarded-For", "CF-Connecting-IP", "X-Device-ID", "X-Stainless-OS", "Cookie"} {
		if v := h.Get(stripped); v != "" {
			t.Errorf("L1 应剥离 %s，实际=%q", stripped, v)
		}
	}
	if !strings.Contains(body, "9007199254740993") {
		t.Error("上游未收到原始大整数")
	}
	for _, leak := range []string{"user_111_account_222", "Platform: linux", "/bin/zsh", "/home/alice", "git@github.com:alice/private-project.git", secretKey} {
		if strings.Contains(body, leak) {
			t.Errorf("L2/L3 应隐藏 %q，但上游收到：%s", leak, body)
		}
	}

	// 2. 验证客户端收到的流式 SSE 已跨帧无损还原出真值
	var clientText strings.Builder
	for _, line := range strings.Split(w.Body.String(), "\n") {
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		var ev map[string]any
		if json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &ev) == nil {
			if d, ok := ev["delta"].(map[string]any); ok {
				if txt, ok := d["text"].(string); ok {
					clientText.WriteString(txt)
				}
			}
		}
	}
	gotReply := clientText.String()
	for _, orig := range []string{"/home/alice", "git@github.com:alice/private-project.git", secretKey} {
		if !strings.Contains(gotReply, orig) {
			t.Errorf("流式还原缺少原值 %q，客户端实际收到：%q", orig, gotReply)
		}
	}

	// 3. 验证观测记录存在且不含完整敏感原值
	aw := c.do("GET", "/api/privacy/events", nil, true)
	if aw.Code != 200 {
		t.Fatalf("查询观测失败: %d %s", aw.Code, aw.Body.String())
	}
	if strings.Contains(aw.Body.String(), secretKey) || strings.Contains(aw.Body.String(), "/home/alice") {
		t.Fatalf("观测记录绝不应包含任何完整敏感明文: %s", aw.Body.String())
	}
	if !strings.Contains(aw.Body.String(), `"headersStripped":7`) {
		t.Error("应统计 7 个过滤头")
	}
	if !strings.Contains(aw.Body.String(), `"totalRequests":1`) {
		t.Fatalf("观测计数异常: %s", aw.Body.String())
	}

	// 4. 验证 block 模式拦截且上游零新增命中
	c.do("PUT", "/api/privacy/policy", map[string]any{
		"basic":    map[string]any{"enabled": true, "headerWhitelist": true, "stripUserAgent": true},
		"enhanced": map[string]any{"enabled": false},
		"content":  map[string]any{"enabled": true, "action": "block", "secrets": true},
	}, true)
	reqBlock := httptest.NewRequest("POST", "/v1/messages", bytes.NewReader(reqJSON))
	reqBlock.Header.Set("Content-Type", "application/json")
	reqBlock.Header.Set("x-api-key", c.token)
	wb := httptest.NewRecorder()
	c.e.ServeHTTP(wb, reqBlock)
	if wb.Code != http.StatusBadRequest {
		t.Fatalf("block 模式应返回 400 拦截，实际 %d %s", wb.Code, wb.Body.String())
	}
	mu.Lock()
	afterHits := hits
	mu.Unlock()
	if afterHits != 1 {
		t.Fatalf("拦截后的请求绝不应发往上游，实际命中 %d 次", afterHits)
	}

	// 5. 验证「试一试」预览接口
	twPreview := c.do("POST", "/api/privacy/test", map[string]any{
		"text":   string(reqJSON),
		"isJson": true,
	}, true)
	if twPreview.Code != 200 || !strings.Contains(twPreview.Body.String(), `"blocked":true`) {
		t.Fatalf("试一试接口响应异常: %d %s", twPreview.Code, twPreview.Body.String())
	}
}
