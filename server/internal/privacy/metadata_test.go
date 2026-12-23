package privacy

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMetadataIdentity(t *testing.T) {
	p := DefaultPolicy()
	p.Enhanced.Enabled = true
	p.Enhanced.StripMetadata = true
	raw := `{"user":"alice","safety_identifier":"alice","prompt_cache_key":"project-alice","session_id":"s1","device_id":"mac-001","metadata":{"user_id":"alice","account_id":"a1","session_id":"s1","hostname":"localbox","username":"alice","machine_id":"m1","installation_id":"i1","custom":"keep"},"previous_response_id":"resp_123","messages":[{"tool_call_id":"tool_1","content":"ok"}]}`
	process := func(secret string, id int64, body string) map[string]any {
		t.Helper()
		e := NewEngine(nil, secret)
		if _, err := e.SavePolicy(id, p); err != nil {
			t.Fatal(err)
		}
		r, err := e.ProcessRequestBody(id, "openai", "model", []byte(body), 0)
		if err != nil {
			t.Fatal(err)
		}
		preview, err := e.TestPreview(id, p, body, true)
		if err != nil || preview.Output != string(r.Body) {
			t.Fatalf("预览与转发不一致: %v", err)
		}
		var out map[string]any
		if err := json.Unmarshal(r.Body, &out); err != nil {
			t.Fatal(err)
		}
		audit := e.GetAudit(id)
		b, err := json.Marshal(audit)
		if err != nil || audit.VaultSize != 0 || strings.Contains(string(b), "alice") || strings.Contains(string(b), "localbox") {
			t.Fatal("审计或还原表保留原值")
		}
		return out
	}
	out := process("key-a", 1, raw)
	other := []map[string]any{process("key-a", 2, raw), process("key-b", 1, raw)}
	repeat := process("key-a", 1, raw)
	for _, key := range []string{"user", "safety_identifier", "prompt_cache_key", "session_id", "device_id"} {
		v, _ := out[key].(string)
		if v == "" || strings.Contains(v, "alice") || v != repeat[key] || v == other[0][key] || v == other[1][key] {
			t.Errorf("%s 未稳定隔离", key)
		}
	}
	if out["user"] == out["safety_identifier"] {
		t.Error("不同标识用途应隔离")
	}
	if process("key-a", 1, strings.Replace(raw, "project-alice", "other-project", 1))["prompt_cache_key"] == out["prompt_cache_key"] {
		t.Error("不同缓存键被合并")
	}
	meta, _ := out["metadata"].(map[string]any)
	if meta["custom"] != "keep" || len(meta) != 4 || meta["user_id"] == nil || meta["user_id"] == "alice" || meta["account_id"] == nil || meta["account_id"] == "a1" || meta["session_id"] != out["session_id"] {
		t.Errorf("嵌套字段不符: %v", meta)
	}
	if out["previous_response_id"] != "resp_123" || out["messages"].([]any)[0].(map[string]any)["tool_call_id"] != "tool_1" {
		t.Error("协议关联字段被改写")
	}
}

func TestMetadataPolicy(t *testing.T) {
	raw := `{"prompt_cache_key":"public-project","metadata":{"user_id":"alice","hostname":"host1"}}`
	for _, tc := range []struct {
		name, settings       string
		unchanged, keepCache bool
	}{
		{"关闭增强", `{"enabled":false,"stripMetadata":true}`, true, true},
		{"关闭清洗", `{"enabled":true,"stripMetadata":false}`, true, true},
		{"兼容现有配置", `{"enabled":true,"stripMetadata":true}`, false, false},
		{"保留缓存键", `{"enabled":true,"stripMetadata":true,"preservePromptCacheKey":true}`, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := DefaultPolicy()
			if err := json.Unmarshal([]byte(tc.settings), &p.Enhanced); err != nil {
				t.Fatal(err)
			}
			e := NewEngine(nil, "test")
			r, err := e.TestPreview(1, p, raw, true)
			if err != nil {
				t.Fatal(err)
			}
			if (r.Output == raw) != tc.unchanged || strings.Contains(r.Output, "public-project") != tc.keepCache || !strings.Contains(r.Output, "prompt_cache_key") {
				t.Fatalf("策略结果错误: %s", r.Output)
			}
		})
	}
}

func TestMetadataAndContentRules(t *testing.T) {
	e := NewEngine(nil, "test")
	p := DefaultPolicy()
	p.Enhanced.Enabled = true
	p.Enhanced.StripMetadata = true
	raw := `{"safety_identifier":"alice","prompt_cache_key":"private-project","metadata":{"user_id":"alice","session_id":"","device_id":{},"username":"alice"}}`
	preview, err := e.TestPreview(7, p, raw, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.MetadataStripped) != 3 || len(preview.MetadataPseudonymized) != 3 {
		t.Fatalf("字段分类异常: %+v", preview.MetadataChanges)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(preview.Output), &out); err != nil {
		t.Fatal(err)
	}
	p.Content.Enabled = true
	p.Content.Action = ActionBlock
	p.Content.CustomTerms = []string{out["safety_identifier"].(string), "private-project"}
	if _, err := e.SavePolicy(7, p); err != nil {
		t.Fatal(err)
	}
	r, err := e.ProcessRequestBody(7, "openai", "test", []byte(raw), 0)
	if err != nil {
		t.Fatal(err)
	}
	if r.Blocked || string(r.Body) != preview.Output {
		t.Fatal("生成的别名被内容规则二次处理")
	}
	a := e.GetAudit(7)
	if len(a.Events) != 1 || a.ByCategory["METADATA"] != 6 || len(a.Events[0].MetadataPseudonymized) != 3 {
		t.Fatalf("审计分类错误: %+v", a)
	}
	p.Enhanced.PreservePromptCacheKey = true
	r2, err := e.TestPreview(7, p, raw, true)
	if err != nil || !r2.Blocked {
		t.Fatalf("保留原始缓存键时仍应应用内容规则: %v", err)
	}
}
