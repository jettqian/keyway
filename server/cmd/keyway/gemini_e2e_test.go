package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestE2EGemini原生转发(t *testing.T) {
	const body = `{"contents":[{"parts":[{"text":"ping"}]}],"tools":[{"functionDeclarations":[{"name":"ping"}]}]}`
	const delta = "data: " + `{"candidates":[{"content":{"parts":[{"text":": PING"}]}}]}` + "\r\n\r\n"
	const response = `{"candidates":[{"content":{"parts":[{"text":"pong","thoughtSignature":"signature"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":20,"cachedContentTokenCount":10,"candidatesTokenCount":2,"thoughtsTokenCount":3}}`
	mux := http.NewServeMux()
	for _, version := range []string{"v1", "v1beta"} {
		for _, action := range []string{"generateContent", "streamGenerateContent", "countTokens"} {
			mux.HandleFunc("/team/"+version+"/models/real-model:"+action, func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(r.Body)
				if err != nil || string(raw) != body {
					t.Errorf("上游请求体 = %s，读取错误 = %v", raw, err)
				}
				if r.Header.Get("x-goog-api-key") != "upstream-key" || r.Header.Get("Authorization") != "" {
					t.Error("上游应仅收到渠道的 Gemini 密钥")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
					if r.URL.RawQuery != "alt=sse" {
						t.Errorf("上游查询参数 = %q", r.URL.RawQuery)
					}
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, ": PING\r\n\r\n"+delta+": ping\n\ndata: "+response+"\n\n: PING")
					return
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, response)
			})
		}
	}
	upstream := httptest.NewServer(mux)
	defer upstream.Close()
	c, originalUpstream := setupApp(t)
	defer originalUpstream.Close()
	c.bootstrap(t, upstream.URL+"/team/v1")
	w := c.do(http.MethodPost, "/api/tokens", map[string]any{
		"name": "gemini", "channelIds": []int64{c.channelID}, "modelScope": "test-model",
	}, true)
	var token struct {
		Plaintext string `json:"plaintext"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &token); err != nil || w.Code != http.StatusOK || token.Plaintext == "" {
		t.Fatalf("创建 Gemini 网关令牌失败，状态码 %d，解析错误 %v", w.Code, err)
	}
	for _, path := range []string{
		"/v1/models/test-model:generateContent",
		"/v1beta/models/test-model:streamGenerateContent?alt=sse",
		"/v1beta/models/test-model:countTokens",
	} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
			req.Header.Set("x-goog-api-key", token.Plaintext)
			w := httptest.NewRecorder()
			c.e.ServeHTTP(w, req)
			want := response
			if strings.Contains(path, "streamGenerateContent") {
				want = delta + "data: " + response + "\n\n"
			}
			if w.Code != http.StatusOK || w.Body.String() != want {
				t.Fatalf("Gemini 响应 = %d %s，期望 %s", w.Code, w.Body.String(), want)
			}
		})
	}
	for _, tt := range []struct {
		name string
		path string
		key  string
		code int
	}{
		{"要求网关令牌", "/v1beta/models/test-model:generateContent", "", http.StatusUnauthorized},
		{"拒绝范围外模型", "/v1beta/models/test-stream:generateContent", token.Plaintext, http.StatusNotFound},
		{"拒绝未知方法", "/v1beta/models/test-model:unknown", token.Plaintext, http.StatusNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader(body))
			req.Header.Set("x-goog-api-key", tt.key)
			w := httptest.NewRecorder()
			c.e.ServeHTTP(w, req)
			if w.Code != tt.code || !strings.Contains(w.Body.String(), `"status":`) {
				t.Fatalf("Gemini 错误 = %d %s，期望状态码 %d", w.Code, w.Body.String(), tt.code)
			}
		})
	}
	if logs := c.waitLogs(t, "test-model", 3); len(logs) != 3 {
		t.Fatalf("Gemini 日志数 = %d，期望 3", len(logs))
	} else {
		for _, l := range logs {
			if l.Protocol == nil || *l.Protocol != "gemini" || l.Error != nil ||
				l.PromptTokens == nil || *l.PromptTokens != 20 ||
				l.CompletionTokens == nil || *l.CompletionTokens != 5 ||
				l.CachedTokens == nil || *l.CachedTokens != 10 {
				t.Errorf("Gemini 日志的协议、终止状态或用量不正确：%+v", l)
			}
		}
	}
}
