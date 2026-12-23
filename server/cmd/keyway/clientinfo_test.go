package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"keyway/internal/store"
)

// TestE2E来源信息落库与查询（v1.5.94）：入站请求的来源 IP 与 User-Agent
// 在隐私头清洗前快照并落 logs；API 返回 clientIp/userAgent 且支持来源 IP 精确筛选
func TestE2E来源信息落库与查询(t *testing.T) {
	c, upstream := setupApp(t)
	defer upstream.Close()
	c.bootstrap(t, upstream.URL)

	// 带 X-Forwarded-For 与 User-Agent 的请求（gin 默认信任反代头，优先于 RemoteAddr）
	req := httptest.NewRequest("POST", "/v1/chat/completions",
		bytes.NewBufferString(`{"model":"test-model","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "kw-e2e-agent/9.9 (test)")
	req.Header.Set("X-Forwarded-For", "203.0.113.7")
	w := httptest.NewRecorder()
	c.e.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("请求失败: %d %s", w.Code, w.Body.String())
	}
	l := waitLastLog(t, c, func(l *store.Log) bool { return l.UserAgent == "kw-e2e-agent/9.9 (test)" })
	if l.ClientIP != "203.0.113.7" {
		t.Fatalf("应优先取可信反代头 X-Forwarded-For，实际 client_ip=%q", l.ClientIP)
	}

	// 无反代头无 UA：回退 RemoteAddr，UA 为空串
	req2 := httptest.NewRequest("POST", "/v1/chat/completions",
		bytes.NewBufferString(`{"model":"test-model","messages":[{"role":"user","content":"hi"}]}`))
	req2.Header.Set("Authorization", "Bearer "+c.token)
	req2.Header.Set("Content-Type", "application/json")
	req2.RemoteAddr = "198.51.100.23:55555"
	w2 := httptest.NewRecorder()
	c.e.ServeHTTP(w2, req2)
	if w2.Code != 200 {
		t.Fatalf("请求失败: %d %s", w2.Code, w2.Body.String())
	}
	l2 := waitLastLog(t, c, func(l *store.Log) bool { return l.ClientIP == "198.51.100.23" })
	if l2.UserAgent != "" {
		t.Fatalf("无 UA 请求应落空串，实际 %q", l2.UserAgent)
	}

	// 超长 UA 截断到 512B 内（含多字节字符不撕裂）
	longUA := strings.Repeat("中a", 400) // 1200B
	req3 := httptest.NewRequest("POST", "/v1/chat/completions",
		bytes.NewBufferString(`{"model":"test-model","messages":[{"role":"user","content":"hi"}]}`))
	req3.Header.Set("Authorization", "Bearer "+c.token)
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("User-Agent", longUA)
	w3 := httptest.NewRecorder()
	c.e.ServeHTTP(w3, req3)
	if w3.Code != 200 {
		t.Fatalf("请求失败: %d %s", w3.Code, w3.Body.String())
	}
	l3 := waitLastLog(t, c, func(l *store.Log) bool { return len(l.UserAgent) > 0 && l.ClientIP == "192.0.2.1" })
	if len(l3.UserAgent) > 512 {
		t.Fatalf("超长 UA 应截断到 ≤512B，实际 %dB", len(l3.UserAgent))
	}

	// API：日志列表返回来源字段，clientIp 筛选精确命中
	resp := c.do("GET", "/api/logs?page=1&pageSize=50", nil, true)
	if resp.Code != 200 {
		t.Fatalf("查询日志失败: %d %s", resp.Code, resp.Body.String())
	}
	var list struct {
		Logs []struct {
			ClientIP  string `json:"clientIp"`
			UserAgent string `json:"userAgent"`
		} `json:"logs"`
		Total int64 `json:"total"`
	}
	json.Unmarshal(resp.Body.Bytes(), &list)
	if list.Total < 3 {
		t.Fatalf("应至少 3 条日志，实际 %d", list.Total)
	}
	found := false
	for _, item := range list.Logs {
		if item.ClientIP == "203.0.113.7" && item.UserAgent == "kw-e2e-agent/9.9 (test)" {
			found = true
		}
	}
	if !found {
		t.Fatalf("日志列表应返回来源 IP 与 User-Agent，实际 %+v", list.Logs)
	}

	filtered := c.do("GET", "/api/logs?clientIp=203.0.113.7", nil, true)
	if filtered.Code != 200 {
		t.Fatalf("按来源 IP 筛选失败: %d %s", filtered.Code, filtered.Body.String())
	}
	var fl struct {
		Logs []struct {
			ClientIP string `json:"clientIp"`
		} `json:"logs"`
		Total int64 `json:"total"`
	}
	json.Unmarshal(filtered.Body.Bytes(), &fl)
	if fl.Total != 1 || len(fl.Logs) != 1 || fl.Logs[0].ClientIP != "203.0.113.7" {
		t.Fatalf("来源 IP 筛选应精确命中 1 条，实际 total=%d %+v", fl.Total, fl.Logs)
	}
}
