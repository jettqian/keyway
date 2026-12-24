package privacy

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"keyway/internal/store"
)

func TestL1HeaderWhitelistProtection(t *testing.T) {
	eng := NewEngine(nil, "test-secret-key-32-bytes-minimum")
	src := http.Header{}
	src.Set("Authorization", "Bearer kw-secret")
	src.Set("X-Forwarded-For", "1.2.3.4")
	src.Set("X-Real-IP", "1.2.3.4")
	src.Set("CF-Connecting-IP", "1.2.3.4")
	src.Set("CF-IPCountry", "CN")
	src.Set("User-Agent", "claude-cli/2.1.346 (external, cli)")
	src.Set("X-Device-ID", "dev-macbook-123")
	src.Set("X-Stainless-OS", "MacOS")
	src.Set("X-Claude-Client", "claude-code")
	src.Set("X-Session-ID", "sess-999")
	src.Set("Cookie", "keyway_session=top-secret")
	src.Set("Origin", "https://keyway.local")
	src.Set("OpenAI-Beta", "responses=experimental")
	src.Set("Accept-Language", "zh-CN")
	src.Set("originator", "codex_cli_rs")
	src.Set("anthropic-version", "2023-06-01")
	src.Set("anthropic-beta", "prompt-caching-2024-07-31")
	src.Set("X-Custom-Allowed", "ok")

	p := DefaultPolicy()
	p.Basic.Enabled = true
	p.Basic.HeaderWhitelist = true
	p.Basic.StripUserAgent = true
	p.Basic.ExtraAllowedHeaders = []string{"x-custom-allowed", "x-forwarded-for", "cookie"} // 硬红线头即使加白名单也必须拒绝
	if _, err := eng.SavePolicy(1, p); err != nil {
		t.Fatal(err)
	}

	dst := http.Header{}
	stripped, err := eng.FilterHeaders(1, dst, src)
	if err != nil {
		t.Fatal(err)
	}
	if stripped == 0 {
		t.Fatal("应剥离多个敏感/设备指纹头")
	}

	for _, forbidden := range []string{
		"Authorization", "X-Forwarded-For", "X-Real-IP", "CF-Connecting-IP", "CF-IPCountry",
		"X-Device-ID", "X-Stainless-OS", "X-Claude-Client", "X-Session-ID", "Cookie", "Origin", "Originator", "Accept-Language",
	} {
		if v := dst.Get(forbidden); v != "" {
			t.Errorf("头 %s 不应透传，实际=%q", forbidden, v)
		}
	}
	if ua := dst.Get("User-Agent"); ua != "" {
		t.Errorf("客户端原 User-Agent 应被过滤置空，实际=%q", ua)
	}
	for k, want := range map[string]string{
		"OpenAI-Beta":       "responses=experimental",
		"anthropic-version": "2023-06-01",
		"anthropic-beta":    "prompt-caching-2024-07-31",
		"X-Custom-Allowed":  "ok",
	} {
		if got := dst.Get(k); got != want {
			t.Errorf("白名单协议头 %s 应保留 %q，实际 %q", k, want, got)
		}
	}
}

func TestL2MetadataSystemEnvAndImageExif(t *testing.T) {
	eng := NewEngine(nil, "test-secret-key-32-bytes-minimum")
	p := DefaultPolicy()
	p.Enhanced.Enabled = true
	p.Enhanced.StripMetadata = true
	p.Enhanced.StripSystemEnv = true
	p.Enhanced.StripImageMeta = true
	p.Content.Enabled = false // 单独验证 L2，开启 L3 时工作目录由路径规则处理。
	if _, err := eng.SavePolicy(1, p); err != nil {
		t.Fatal(err)
	}

	// 构造含 EXIF APP1 与 COM 注释段的最小 JPEG，以及含 tEXt 块的最小 PNG
	fakeJPEG := buildTestJPEGWithEXIF("GPS:39.9N,116.4E;Author:Alice")
	fakePNG := buildTestPNGWithText("Author", "Alice-Workstation")

	payload := map[string]any{
		"model":             "claude-sonnet-4",
		"user":              "alice-id",
		"safety_identifier": "macbook-serial-999",
		"metadata": map[string]any{
			"user_id": "user_aaa_account_bbb_session_ccc",
		},
		"system": []map[string]any{
			{"type": "text", "text": "You are an assistant.\nWorking directory: /home/alice/project\nPlatform: linux\nOS Version: Ubuntu 24.04\nShell: /bin/zsh\nKeep this instruction."},
		},
		"messages": []map[string]any{
			{
				"role": "user",
				"content": []map[string]any{
					{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/jpeg", "data": base64.StdEncoding.EncodeToString(fakeJPEG)}},
					{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(fakePNG)}},
				},
			},
		},
	}
	raw, _ := json.Marshal(payload)

	res, err := eng.ProcessRequestBody(1, "anthropic", "claude-sonnet-4", raw, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Modified || len(res.MetadataPseudonymized) != 3 || res.SystemEnvStripped < 4 || res.ImageMetaStripped != 2 {
		t.Fatalf("L2 清洗计数不符: meta=%v sysEnv=%d img=%d", res.MetadataChanges, res.SystemEnvStripped, res.ImageMetaStripped)
	}
	bodyStr := string(res.Body)
	for _, leak := range []string{"user_aaa_account_bbb", "alice-id", "macbook-serial-999", "Platform: linux", "Ubuntu 24.04", "/bin/zsh", "/home/alice/project"} {
		if strings.Contains(bodyStr, leak) {
			t.Errorf("L2 未清洗掉敏感信息 %q: %s", leak, bodyStr)
		}
	}
	if !strings.Contains(bodyStr, "Keep this instruction.") {
		t.Errorf("不应误删正常系统指令: %s", bodyStr)
	}

	// 验证剥离后的 JPEG/PNG 解码后不含 EXIF/tEXt 明文且文件头完整
	var out map[string]any
	if err := json.Unmarshal(res.Body, &out); err != nil {
		t.Fatal(err)
	}
	msgs := out["messages"].([]any)
	content := msgs[0].(map[string]any)["content"].([]any)
	jpegB64 := content[0].(map[string]any)["source"].(map[string]any)["data"].(string)
	jpegOut, _ := base64.StdEncoding.DecodeString(jpegB64)
	if bytes.Contains(jpegOut, []byte("GPS:39.9N")) || jpegOut[0] != 0xFF || jpegOut[1] != 0xD8 {
		t.Fatalf("JPEG EXIF 未剥离或损坏: %x", jpegOut)
	}
	pngURL := content[1].(map[string]any)["image_url"].(map[string]any)["url"].(string)
	pngOut, _ := base64.StdEncoding.DecodeString(strings.SplitN(pngURL, ",", 2)[1])
	if bytes.Contains(pngOut, []byte("Alice-Workstation")) || !bytes.Equal(pngOut[:8], pngSig) {
		t.Fatalf("PNG tEXt 未剥离或损坏: %x", pngOut)
	}
}

func TestL3RedactionStabilityThinkingProtectionAndRestore(t *testing.T) {
	eng := NewEngine(nil, "test-secret-key-32-bytes-minimum")
	p := DefaultPolicy()
	p.Enhanced.Enabled = true
	p.Enhanced.StripSystemEnv = true
	p.Content.Enabled = true
	p.Content.Action = ActionRedact
	p.Content.RestoreResponse = true
	p.Content.CustomDomains = []string{"acme.io"}
	p.Content.CustomTerms = []string{"ProjectOmega"}
	p.Content.NeverMask = []string{"sk-public-demo-00000000000000000000"}
	p.Content.CustomRules = []CustomRule{{Name: "EMP_ID", Pattern: `EMP-\d{6}`, Enabled: true}}
	if _, err := eng.SavePolicy(1, p); err != nil {
		t.Fatal(err)
	}

	reqMap := map[string]any{
		"model": "claude-sonnet-4",
		"system": []map[string]any{
			{"type": "text", "text": "Working directory: /home/alice/company-project\nPlatform: linux"},
		},
		"messages": []map[string]any{
			{
				"role": "assistant",
				"content": []map[string]any{
					// thinking 签名块绝对不可修改
					{"type": "thinking", "thinking": "Thinking about /home/alice and sk-ant-api03-abcdefghijklmnopqrstuvwxyz123456", "signature": "sig-must-stay-intact"},
				},
			},
			{
				"role": "user",
				"content": "SSH /home/alice/.ssh/id_rsa and win C:\\Users\\alice\\repo, git@github.com:alice/private-project.git, " +
					"alice@workstation, mail alice@realcorp.com (keep demo@example.com), host api.acme.io & db.prod.internal, " +
					"key sk-proj-1234567890abcdefghijklmnop, demo sk-public-demo-00000000000000000000, " +
					"codename ProjectOmega, emp EMP-123456, phone 13812345678, db postgres://admin:Sup3rPass!@db.local:5432/app",
			},
		},
	}
	raw, _ := json.Marshal(reqMap)
	res1, err := eng.ProcessRequestBody(1, "anthropic", "claude-sonnet-4", raw, 0)
	if err != nil {
		t.Fatal(err)
	}
	outStr := string(res1.Body)

	// 1. 敏感明文全部消失（仅 thinking 块内保留以保签名）
	var parsed map[string]any
	_ = json.Unmarshal(res1.Body, &parsed)
	userMsg := parsed["messages"].([]any)[1].(map[string]any)["content"].(string)
	for _, mustHide := range []string{
		"/home/alice", `C:\Users\alice`, "git@github.com:alice/private-project.git",
		"alice@workstation", "alice@realcorp.com", "api.acme.io", "db.prod.internal",
		"sk-proj-1234567890abcdefghijklmnop", "ProjectOmega", "EMP-123456", "13812345678",
		"Sup3rPass!",
	} {
		if strings.Contains(userMsg, mustHide) {
			t.Errorf("敏感内容 %q 未被脱敏: %s", mustHide, userMsg)
		}
	}
	// 2. 豁免与白名单保留
	if !strings.Contains(userMsg, "demo@example.com") {
		t.Errorf("示例域名邮箱不应误杀: %s", userMsg)
	}
	if !strings.Contains(userMsg, "sk-public-demo-00000000000000000000") {
		t.Errorf("neverMask 白名单值不应被脱敏: %s", userMsg)
	}
	// 3. L2+L3 协同：Working directory 保留结构且 /home/alice 变为稳定占位符
	sysText := parsed["system"].([]any)[0].(map[string]any)["text"].(string)
	if strings.Contains(sysText, "Platform: linux") || strings.Contains(sysText, "/home/alice") || !strings.Contains(sysText, "Working directory: {{HOME_PATH_") {
		t.Errorf("L2+L3 System 环境协同清洗异常: %q", sysText)
	}
	// 4. thinking 块完整无改动
	thinkBlock := parsed["messages"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)
	if thinkBlock["signature"] != "sig-must-stay-intact" || !strings.Contains(thinkBlock["thinking"].(string), "/home/alice") {
		t.Errorf("thinking 签名块不应被改写: %+v", thinkBlock)
	}

	// 5. 多轮稳定性：再次处理相同内容生成完全相同的占位符（不破坏 Prompt Caching）
	res2, err := eng.ProcessRequestBody(1, "anthropic", "claude-sonnet-4", raw, 0)
	if err != nil {
		t.Fatal(err)
	}
	if string(res2.Body) != outStr {
		t.Fatalf("同用户相同原值必须映射为相同占位符以保持 Prompt Caching:\n1: %s\n2: %s", outStr, string(res2.Body))
	}

	// 6. 非流式响应还原（含 Windows 路径反斜杠 JSON 转义安全）
	var homeWinPH, keyPH string
	for _, m := range res1.Matches {
		if m.Category == "HOME_PATH" && strings.HasPrefix(m.Preview, "C:") {
			homeWinPH = m.Placeholder
		}
		if m.Category == "API_KEY" {
			keyPH = m.Placeholder
		}
	}
	if homeWinPH == "" || keyPH == "" {
		t.Fatalf("缺少预期占位符: %+v", res1.Matches)
	}
	// 模拟上游返回含占位符的工具调用参数 JSON
	upstreamResp := `{"content":[{"type":"text","text":"Use ` + keyPH + ` at ` + homeWinPH + `\\repo"}],"arguments":"{\"path\":\"` + homeWinPH + `\\\\repo\"}"}`
	restoredBytes := res1.Session.RestoreBody([]byte(upstreamResp), "application/json")
	var restoredObj map[string]any
	if err := json.Unmarshal(restoredBytes, &restoredObj); err != nil {
		t.Fatalf("还原后的 JSON 非法: %v\nraw=%s", err, string(restoredBytes))
	}
	txt := restoredObj["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(txt, "sk-proj-1234567890abcdefghijklmnop") || !strings.Contains(txt, `C:\Users\alice\repo`) {
		t.Fatalf("非流式文本还原失败: %q", txt)
	}
	// 验证嵌套 arguments 字段依然可二次 JSON.Unmarshal 且反斜杠准确
	var argsObj map[string]string
	if err := json.Unmarshal([]byte(restoredObj["arguments"].(string)), &argsObj); err != nil {
		t.Fatalf("嵌套 arguments 还原后非合法 JSON: %v (%s)", err, restoredObj["arguments"])
	}
	if argsObj["path"] != `C:\Users\alice\repo` {
		t.Fatalf("嵌套 arguments 路径还原不准确: %q", argsObj["path"])
	}
}

func TestStreamRestorerCrossChunkAndTemplates(t *testing.T) {
	eng := NewEngine(nil, "test-secret-key-32-bytes-minimum")
	p := DefaultPolicy()
	p.Content.Enabled = true
	p.Content.Action = ActionRedact
	p.Content.RestoreResponse = true
	_, _ = eng.SavePolicy(2, p)

	raw, _ := json.Marshal(map[string]any{
		"messages": []map[string]any{
			{"role": "user", "content": `key sk-proj-9999999999abcdefghijklmnop and C:\Users\bob\app`},
		},
	})
	res, err := eng.ProcessRequestBody(2, "openai", "gpt-5", raw, 0)
	if err != nil {
		t.Fatal(err)
	}
	var keyPH, winPH string
	for _, m := range res.Matches {
		if m.Category == "API_KEY" {
			keyPH = m.Placeholder
		}
		if m.Category == "HOME_PATH" {
			winPH = m.Placeholder
		}
	}

	// 将 keyPH 切成 4 个跨 SSE 帧碎片，同时穿插普通 Go 模板 {{ .Name }}
	sr := NewStreamRestorer(res.Session)
	chunks := []string{
		"Template {{ .Name }} and key=",
		keyPH[:2],  // "{{"
		keyPH[2:9], // "API_KEY"
		keyPH[9:15],
		keyPH[15:] + " done!",
	}
	var assembled strings.Builder
	for _, ch := range chunks {
		line, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{{"delta": map[string]any{"content": ch}}},
		})
		for _, outLine := range sr.FeedLine(append([]byte("data: "), append(line, '\n')...)) {
			payload := strings.TrimSpace(strings.TrimPrefix(string(outLine), "data:"))
			var ev map[string]any
			if err := json.Unmarshal([]byte(payload), &ev); err != nil {
				t.Fatalf("输出 SSE 行非合法 JSON: %v (%s)", err, payload)
			}
			assembled.WriteString(ev["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)["content"].(string))
		}
	}
	for _, outLine := range sr.Flush() {
		payload := strings.TrimSpace(strings.TrimPrefix(string(outLine), "data:"))
		var ev map[string]any
		_ = json.Unmarshal([]byte(payload), &ev)
		assembled.WriteString(ev["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)["content"].(string))
	}
	want := "Template {{ .Name }} and key=sk-proj-9999999999abcdefghijklmnop done!"
	if assembled.String() != want {
		t.Fatalf("跨帧 SSE 还原不匹配:\ngot : %q\nwant: %q", assembled.String(), want)
	}

	// 验证 Anthropic input_json_delta 嵌套工具参数中 Windows 路径跨帧还原后可二次 JSON.parse
	sr2 := NewStreamRestorer(res.Session)
	jsonPieces := []string{`{"dir":"`, winPH[:5], winPH[5:], `\\src"}`}
	var argBuf strings.Builder
	for _, piece := range jsonPieces {
		line, _ := json.Marshal(map[string]any{
			"type":  "content_block_delta",
			"index": 1,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": piece},
		})
		for _, outLine := range sr2.FeedLine(append([]byte("data: "), append(line, '\n')...)) {
			payload := strings.TrimSpace(strings.TrimPrefix(string(outLine), "data:"))
			var ev map[string]any
			if err := json.Unmarshal([]byte(payload), &ev); err != nil {
				t.Fatalf("工具参数 SSE 帧非合法 JSON: %v", err)
			}
			argBuf.WriteString(ev["delta"].(map[string]any)["partial_json"].(string))
		}
	}
	var toolArgs map[string]string
	if err := json.Unmarshal([]byte(argBuf.String()), &toolArgs); err != nil {
		t.Fatalf("拼接后的工具调用参数无法 JSON.parse: %v (%s)", err, argBuf.String())
	}
	if toolArgs["dir"] != `C:\Users\bob\src` {
		t.Fatalf("工具参数路径还原异常: %q", toolArgs["dir"])
	}
}

func TestBlockAndWarnActions(t *testing.T) {
	eng := NewEngine(nil, "test-secret-key-32-bytes-minimum")
	raw := []byte(`{"messages":[{"role":"user","content":"my key is sk-proj-1234567890abcdefghijklmnop"}]}`)

	// warn 模式：记录命中但不改写 Body
	pWarn := DefaultPolicy()
	pWarn.Content.Enabled = true
	pWarn.Content.Action = ActionWarn
	_, _ = eng.SavePolicy(3, pWarn)
	rWarn, err := eng.ProcessRequestBody(3, "openai", "gpt-5", raw, 0)
	if err != nil || rWarn.Blocked || rWarn.TotalMatches != 1 || string(rWarn.Body) != string(raw) {
		t.Fatalf("warn 模式行为异常: blocked=%v matches=%d modified=%v", rWarn.Blocked, rWarn.TotalMatches, rWarn.Modified)
	}

	// block 模式：拦截请求（统一阻断错误，errors.Is 判定）
	pBlock := DefaultPolicy()
	pBlock.Content.Enabled = true
	pBlock.Content.Action = ActionBlock
	_, _ = eng.SavePolicy(3, pBlock)
	rBlock, err := eng.ProcessRequestBody(3, "openai", "gpt-5", raw, 0)
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("block 模式应返回统一阻断错误 ErrBlocked，实际: %v", err)
	}
	var be *BlockError
	if !errors.As(err, &be) || be.Reason == "" || !rBlock.Blocked || rBlock.BlockReason != be.Reason {
		t.Fatalf("block 模式阻断错误应携带可回显原因: %+v %v", rBlock, err)
	}
}

// 构造含 APP1 EXIF 段的最小合法 JPEG 测试数据
func buildTestJPEGWithEXIF(exifText string) []byte {
	var b bytes.Buffer
	b.Write([]byte{0xFF, 0xD8}) // SOI
	// APP1 EXIF
	exifData := append([]byte("Exif\x00\x00"), []byte(exifText)...)
	b.Write([]byte{0xFF, 0xE1})
	_ = binary.Write(&b, binary.BigEndian, uint16(len(exifData)+2))
	b.Write(exifData)
	// SOS + dummy scan + EOI
	b.Write([]byte{0xFF, 0xDA, 0x00, 0x04, 0x01, 0x02, 0xFF, 0xD9})
	return b.Bytes()
}

// 构造含 tEXt 元数据块的最小合法 PNG 测试数据
func buildTestPNGWithText(keyword, value string) []byte {
	writeChunk := func(b *bytes.Buffer, typ string, data []byte) {
		_ = binary.Write(b, binary.BigEndian, uint32(len(data)))
		b.WriteString(typ)
		b.Write(data)
		_ = binary.Write(b, binary.BigEndian, uint32(0)) // 测试用占位 CRC
	}
	var b bytes.Buffer
	b.Write(pngSig)
	writeChunk(&b, "IHDR", make([]byte, 13))
	writeChunk(&b, "tEXt", append(append([]byte(keyword), 0), []byte(value)...))
	writeChunk(&b, "IDAT", []byte{0x01, 0x02, 0x03})
	writeChunk(&b, "IEND", nil)
	return b.Bytes()
}

// TestDefaultPolicyPassthroughAndLegacyMigration 验证 v2 默认原样透传策略，
// 以及数据库中历史保存的旧版（无 version 字段）隐私开关升级后平滑失效。
func TestDefaultPolicyPassthroughAndLegacyMigration(t *testing.T) {
	st, err := store.Open(store.Options{DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// 模拟升级前库中保存的旧版全开隐私配置（无 version 字段）
	legacy := `{"basic":{"enabled":true,"headerWhitelist":true,"stripUserAgent":true},"enhanced":{"enabled":true,"stripMetadata":true,"preservePromptCacheKey":false,"stripSystemEnv":true,"stripImageMeta":true},"content":{"enabled":true,"action":"redact","restoreResponse":true,"secrets":true,"paths":true,"emails":true,"gitSsh":true,"hostIdent":true,"internalDomains":true,"pii":true,"publicIp":false}}`
	if err := st.SetSetting(policySettingKey(42), legacy); err != nil {
		t.Fatal(err)
	}

	eng := NewEngine(st, "test-secret-key-32-bytes-minimum")
	p := eng.GetPolicy(42)
	if p.Version != currentPolicyVersion || p.Basic.Enabled || p.Basic.HeaderWhitelist || p.Basic.StripUserAgent ||
		p.Enhanced.Enabled || p.Enhanced.StripMetadata || p.Content.Enabled {
		t.Fatalf("旧版隐私策略应平滑降级为 v2 默认关闭: %+v", p)
	}

	// 验证请求头：保留 Claude Code 标准客户端头，仍强制剥离认证/IP/Cookie 等硬红线头
	src := http.Header{}
	src.Set("User-Agent", "claude-cli/2.1.346 (external, cli)")
	src.Set("X-Stainless-Lang", "js")
	src.Set("X-Stainless-OS", "Linux")
	src.Set("X-App", "cli")
	src.Set("anthropic-version", "2023-06-01")
	src.Set("anthropic-beta", "claude-code-20250219,interleaved-thinking-2025-05-14")
	src.Set("Authorization", "Bearer kw-secret")
	src.Set("x-api-key", "kw-secret")
	src.Set("X-Forwarded-For", "1.2.3.4")
	src.Set("CF-Connecting-IP", "1.2.3.4")
	src.Set("Cookie", "keyway_session=secret")

	dst := http.Header{}
	if _, err := eng.FilterHeaders(42, dst, src); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{
		"User-Agent":        "claude-cli/2.1.346 (external, cli)",
		"X-Stainless-Lang":  "js",
		"X-Stainless-OS":    "Linux",
		"X-App":             "cli",
		"anthropic-version": "2023-06-01",
		"anthropic-beta":    "claude-code-20250219,interleaved-thinking-2025-05-14",
	} {
		if got := dst.Get(k); got != want {
			t.Errorf("默认透传应保留标准客户端头 %s=%q，实际 %q", k, want, got)
		}
	}
	for _, h := range []string{"Authorization", "x-api-key", "X-Forwarded-For", "CF-Connecting-IP", "Cookie"} {
		if v := dst.Get(h); v != "" {
			t.Errorf("硬红线头 %s 必须剥离，实际=%q", h, v)
		}
	}

	// 验证请求体：metadata.user_id 与正文原样透传不改写
	rawBody := []byte(`{"model":"claude-opus-4-6","metadata":{"user_id":"user_aaa_account_bbb_session_ccc"},"messages":[{"role":"user","content":"hi"}]}`)
	res, err := eng.ProcessRequestBody(42, "anthropic", "claude-opus-4-6", rawBody, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Modified || res.Blocked || !bytes.Equal(res.Body, rawBody) || res.Session != nil {
		t.Fatalf("默认透传不应改写请求体: modified=%v blocked=%v body=%s", res.Modified, res.Blocked, res.Body)
	}

	// 验证升级后用户显式重新保存策略时（写入 v2）可正常生效并持久化
	optIn := DefaultPolicy()
	optIn.Enhanced.Enabled = true
	optIn.Enhanced.StripMetadata = true
	if _, err := eng.SavePolicy(42, optIn); err != nil {
		t.Fatal(err)
	}
	eng2 := NewEngine(st, "test-secret-key-32-bytes-minimum")
	reloaded := eng2.GetPolicy(42)
	if reloaded.Version != currentPolicyVersion || !reloaded.Enhanced.Enabled || !reloaded.Enhanced.StripMetadata {
		t.Fatalf("升级后显式保存的 v2 策略应持久化生效: %+v", reloaded)
	}
}
