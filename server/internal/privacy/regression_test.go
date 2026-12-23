package privacy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestPrivacyNumberRoundTrip(t *testing.T) {
	e := NewEngine(nil, "test")
	p := DefaultPolicy()
	p.Enhanced.Enabled = true
	p.Enhanced.StripMetadata = true
	p.Content.Enabled = true
	if _, err := e.SavePolicy(1, p); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"user":"remove","seed":9007199254740993,"input":"/home/alice/project"}`)
	res, err := e.ProcessRequestBody(1, "openai", "model", raw, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Modified || len(res.Matches) == 0 {
		t.Fatal("未执行脱敏")
	}
	for name, b := range map[string][]byte{"请求": res.Body, "响应": res.Session.RestoreBody(res.Body, "application/json")} {
		if !bytes.Contains(b, []byte("9007199254740993")) {
			t.Errorf("%s数字被改写: %s", name, b)
		}
	}
	if _, err := e.ProcessRequestBody(1, "openai", "model", append(raw, []byte("{}")...), 0); err == nil {
		t.Error("应拒绝尾随 JSON")
	}
}

func TestMultiDelta(t *testing.T) {
	const ph = "{{HOME_PATH_12345678}}"
	s := &Session{restoreEnabled: true, local: map[string]string{ph: "alice"}}
	for _, tc := range []struct{ name, first, last string }{
		{"OpenAI多候选", `{"choices":[{"index":0,"delta":{"content":"ok"}},{"index":1,"delta":{"content":"{{HOME_"}}]}`, `{"choices":[{"index":1,"delta":{"content":"PATH_12345678}}"}},{"index":0,"delta":{"content":"%s"}}]}`},
		{"并行工具", `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"ok"}},{"index":1,"function":{"arguments":"{{HOME_"}}]}}]}`, `{"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"PATH_12345678}}"}},{"index":0,"function":{"arguments":"%s"}}]}}]}`},
		{"Gemini多候选", `{"candidates":[{"index":0,"content":{"parts":[{"text":"ok"}]}},{"index":1,"content":{"parts":[{"text":"{{HOME_"}]}}]}`, `{"candidates":[{"index":1,"content":{"parts":[{"text":"PATH_12345678}}"}]}},{"index":0,"content":{"parts":[{"text":"%s"}]}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewStreamRestorer(s)
			for i, payload := range []string{tc.first, fmt.Sprintf(tc.last, ph)} {
				lines := r.FeedLine([]byte("data: " + payload + "\n"))
				if len(lines) != 1 || !json.Valid(bytes.TrimPrefix(lines[0], []byte("data: "))) {
					t.Fatalf("帧异常: %s", lines)
				}
				got := string(lines[0])
				if i == 0 && (!strings.Contains(got, "ok") || strings.Contains(got, "{{")) || i == 1 && strings.Count(got, "alice") != 2 {
					t.Errorf("候选或工具参数还原错误: %s", got)
				}
			}
			if out := r.Flush(); len(out) != 0 {
				t.Errorf("重复帧: %s", out)
			}
		})
	}
}

func TestHeaderOnlyAudit(t *testing.T) {
	e := NewEngine(nil, "test")
	p := DefaultPolicy()
	p.Content.Enabled = true
	p.Content.Action = ActionBlock
	if _, err := e.SavePolicy(1, p); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ProcessRequestBody(1, "openai", "model", []byte("{}"), 3); err != nil {
		t.Fatal(err)
	}
	a := e.GetAudit(1)
	if len(a.Events) != 1 || a.Events[0].HeadersStripped != 3 || a.TotalBlocked != 0 {
		t.Fatalf("纯请求头统计错误: %+v", a)
	}
}

func TestIndependentFinish(t *testing.T) {
	r := NewStreamRestorer(&Session{restoreEnabled: true, local: map[string]string{"{{HOME_PATH_12345678}}": "alice"}})
	r.FeedLine([]byte("data: " + `{"choices":[{"index":0,"delta":{"content":"{{"}},{"index":1,"delta":{"content":"{{HOME_"}}]}` + "\n"))
	lines := r.FeedLine([]byte("data: " + `{"choices":[{"index":0,"finish_reason":"stop","delta":{}}]}` + "\n"))
	if len(lines) != 2 || !bytes.HasSuffix(lines[0], []byte("\n\n")) || bytes.Contains(lines[0], []byte("HOME")) {
		t.Fatalf("结束帧混入其他候选: %s", lines)
	}
	lines = r.FeedLine([]byte("data: " + `{"id":9007199254740993,"choices":[{"index":1,"delta":{"content":"PATH_12345678}}"}}]}` + "\n"))
	if len(lines) != 1 || !bytes.Contains(lines[0], []byte("alice")) || !bytes.Contains(lines[0], []byte("9007199254740993")) {
		t.Fatalf("候选还原异常: %s", lines)
	}
}

func TestDefaultPrivacyAndOptOut(t *testing.T) {
	e := NewEngine(nil, "test")
	raw := []byte(`{"metadata":{"user_id":"member-001"},"prompt_cache_key":"project-a","input":"read /home/alice/code"}`)
	// v2 默认关闭三层拦截与改写，原样透传标准客户端请求
	res, err := e.ProcessRequestBody(1, "openai", "test", raw, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.Modified || res.Blocked || !bytes.Equal(res.Body, raw) || res.Session != nil {
		t.Fatalf("默认策略应原样透传不改写: modified=%v body=%s", res.Modified, res.Body)
	}
	// 显式开启 L2+L3 后按规则替换、脱敏并还原响应
	p := e.GetPolicy(1)
	p.Enhanced.Enabled = true
	p.Enhanced.StripMetadata = true
	p.Content.Enabled = true
	if _, err := e.SavePolicy(1, p); err != nil {
		t.Fatal(err)
	}
	redacted, err := e.ProcessRequestBody(1, "openai", "test", raw, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(redacted.MetadataPseudonymized) != 2 || bytes.Contains(redacted.Body, []byte("member-001")) || bytes.Contains(redacted.Body, []byte("project-a")) {
		t.Errorf("显式开启 L2 应替换用户标识和缓存键: %s", redacted.Body)
	}
	if redacted.Blocked || redacted.Action != ActionRedact || bytes.Contains(redacted.Body, []byte("/home/alice")) || !bytes.Contains(redacted.Body, []byte("{{HOME_PATH_")) {
		t.Errorf("显式开启 L3 应脱敏并允许转发: %s", redacted.Body)
	}
	if redacted.Session == nil || !bytes.Contains(redacted.Session.RestoreBody(redacted.Body, "application/json"), []byte("/home/alice/code")) {
		t.Error("显式开启 L3 未还原响应")
	}
	// 再次关闭后恢复原样透传
	p.Enhanced.Enabled = false
	p.Content.Enabled = false
	if _, err := e.SavePolicy(1, p); err != nil {
		t.Fatal(err)
	}
	unchanged, err := e.ProcessRequestBody(1, "openai", "test", raw, 0)
	if err != nil || !bytes.Equal(unchanged.Body, raw) {
		t.Fatalf("用户关闭保护后不应改写: %v", err)
	}
}
