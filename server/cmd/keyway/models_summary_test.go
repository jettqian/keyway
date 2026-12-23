package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"keyway/internal/store"
)

const modelsSummaryPath = "/api/public/models-summary"

func TestPublicModelsSummary(t *testing.T) {
	c, upstream := setupApp(t)
	defer upstream.Close()
	now := time.Now().Unix()
	model, url, ip := "claude-test", "https://private.example/v1", "192.0.2.4"
	msg := "dial tcp 192.0.2.4:443 " + url + " sk-keyway-private via socks5://alice:password@proxy.example"
	ok, ttft, slow := 200, int64(45), int64(999)
	input, output, cached := 0.01234, 0.00442, 0.2
	const updated = "2026-01-02T03:04:05Z"
	ch := store.Channel{Name: "private-channel", Enabled: 1, LastOkAt: &now,
		BaseURLsJSON: `["https://private.example"]`, LastError: &msg,
		ModelsJSON: `["claude-test","gemini-4-test","private.example","sk-upstream-secret"]`}
	db := c.store.DB()
	if err := db.Create(&ch).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range []any{
		&store.User{Username: "alice"},
		&store.Setting{Key: "usd_cny_rate", Value: "7.1"},
		&store.Setting{Key: "usd_cny_rate_updated_at", Value: updated},
		&store.CatalogModel{Name: model, PricingModel: "vendor/test", Note: msg},
		&store.CatalogModel{Name: url},
		&store.ModelPricing{Model: "vendor/test", InputPerM: 1.234, CachedInputPerM: &cached, OutputPerM: 4, Source: "manual"},
		&store.ModelPricing{Model: "gemini-4-test", Source: url},
		&store.BreakerState{ChannelID: ch.ID, Model: "gemini-4-test", CooldownUntil: now + 600, LastError: msg},
		&store.Log{Model: &model, ChannelID: &ch.ID, CreatedAt: now - 100, StatusCode: &ok, TtftMs: &slow, Error: &msg},
		&store.Log{Model: &model, ChannelID: &ch.ID, CreatedAt: now, StatusCode: &ok, TtftMs: &ttft, InputCost: &input, OutputCost: &output, LineURL: &url},
		&store.Log{Model: &model, CreatedAt: now - 15*86400, StatusCode: &ok},
		&store.Log{Model: &ip, CreatedAt: now},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}

	// 约束测试库仅可读，匿名请求不得写入探测、熔断或会话状态。
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := db.Exec("PRAGMA query_only = ON").Error; err != nil {
		t.Fatal(err)
	}
	w := c.do("GET", modelsSummaryPath, nil, false)
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("匿名查询应返回 JSON，得到 %d %s", w.Code, w.Body)
	}
	for _, secret := range []string{"user_id", "username", "alice", "password", "private", "192.0.2.4", "proxy.example", "sk-", "https://", "dial tcp", "base_url", "line_url", "channel_id", "token"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Fatalf("响应泄露敏感内容 %q", secret)
		}
	}
	var got struct {
		Rate      float64                   `json:"usd_cny_rate"`
		Updated   string                    `json:"usd_cny_rate_updated_at"`
		Days      int                       `json:"window_days"`
		Generated int64                     `json:"generated_at"`
		Models    []map[string]any          `json:"models"`
		Agents    map[string]map[string]any `json:"agent_channels"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Rate != 7.1 || got.Updated != updated || got.Days != 14 || got.Generated < now || got.Generated > time.Now().Unix() {
		t.Fatalf("汇率或窗口异常 %s", w.Body)
	}
	want := map[string]any{
		"model": model, "pricing_model": "vendor/test", "currency": "USD", "price_source": "manual",
		"in_usd_1m": 1.234, "cached_usd_1m": cached, "out_usd_1m": 4.0, "in_cny_1m": 8.76, "out_cny_1m": 28.4,
		"req_count": 2.0, "ok_count": 1.0, "cost_usd": 0.0168, "avg_ttft_ms": 45.0,
		"channels_total": 1.0, "channels_healthy": 1.0, "available": true, "unavail_reason": "",
	}
	if len(got.Models) != 2 || !reflect.DeepEqual(got.Models[0], want) {
		t.Fatalf("模型聚合异常 %v", got.Models)
	}
	if m := got.Models[1]; m["model"] != "gemini-4-test" || m["available"] != false || m["channels_healthy"] != 0.0 || m["unavail_reason"] != "breaker_open" {
		t.Errorf("熔断状态异常 %v", m)
	}
	if a := got.Agents["claude"]; a["available"] != true || !reflect.DeepEqual(a["healthy_models"], []any{model}) || a["reason"] != "" {
		t.Errorf("claude 状态异常 %v", a)
	}
	if a := got.Agents["agy"]; a["available"] != false || !reflect.DeepEqual(a["healthy_models"], []any{}) || a["reason"] != "breaker_open" {
		t.Errorf("agy 状态异常 %v", a)
	}
	if got.Agents["opencode"]["available"] != false {
		t.Errorf("opencode 状态异常 %v", got.Agents)
	}
}

func TestPublicModelsSummaryParameters(t *testing.T) {
	c, upstream := setupApp(t)
	defer upstream.Close()
	for _, days := range []string{"", "0", "-1", "91", "1.5", "x", "%2B2", "%zz", "1&days=2"} {
		t.Run("days="+days, func(t *testing.T) {
			if w := c.do("GET", modelsSummaryPath+"?days="+days, nil, false); w.Code != 400 {
				t.Errorf("非法参数应返回 400，得到 %d", w.Code)
			}
		})
	}
	for days, want := range map[string]float64{"1": 1, "90": 90} {
		t.Run("days="+days, func(t *testing.T) {
			w := c.do("GET", modelsSummaryPath+"?days="+days, nil, false)
			var got map[string]any
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got["window_days"] != want || got["usd_cny_rate"] != 7.0 || !reflect.DeepEqual(got["models"], []any{}) {
				t.Errorf("边界参数或缺省值异常 %d %s", w.Code, w.Body)
			}
		})
	}
	for _, method := range []string{"POST", "PUT", "DELETE", "HEAD", "PATCH"} {
		if w := c.do(method, modelsSummaryPath, nil, false); w.Code != 404 && w.Code != 405 {
			t.Errorf("%s 应拒绝访问，得到 %d", method, w.Code)
		}
	}
}

func TestPublicModelsSummaryError(t *testing.T) {
	c, upstream := setupApp(t)
	defer upstream.Close()
	if err := c.store.DB().Create(&store.Channel{Enabled: 1, ModelsJSON: "private-invalid-json"}).Error; err != nil {
		t.Fatal(err)
	}
	w := c.do("GET", modelsSummaryPath, nil, false)
	var body map[string]string
	if w.Code != 500 || json.Unmarshal(w.Body.Bytes(), &body) != nil || !reflect.DeepEqual(body, map[string]string{"message": "查询模型汇总失败"}) {
		t.Errorf("内部错误应仅返回固定提示，得到 %d %s", w.Code, w.Body)
	}
}
