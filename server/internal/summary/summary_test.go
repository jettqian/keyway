package summary_test

import (
	"context"
	"testing"

	"keyway/internal/store"
	"keyway/internal/summary"
)

const now int64 = 1800000000

func database(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(store.Options{DataDir: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Error(err)
		}
	})
	return st
}

func insert(t *testing.T, st *store.Store, rows ...any) {
	t.Helper()
	for _, row := range rows {
		if err := st.DB().Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
}

func TestAvailability(t *testing.T) {
	recent, old := now-120, now-8*86400
	for _, tc := range []struct {
		name     string
		lastOK   *int64
		lastErr  string
		status   []int
		cooldown int64
		want     string
	}{
		{"仅渠道近期成功", &recent, "", nil, 0, ""},
		{"长期无成功", &old, "", nil, 0, "no_recent_success"},
		{"探测余额不足", &recent, "上游 402：额度不足", nil, 0, "insufficient_balance"},
		{"探测断连", nil, "dial tcp: connection refused", nil, 0, "upstream_unreachable"},
		{"同一秒恢复", nil, "上游 402", []int{402, 402, 402, 200}, 0, ""},
		{"孤立失败", &recent, "timeout", []int{200, 502}, 0, ""},
		{"旧成功后连续断连", &recent, "", []int{200, 502, 502, 502}, 0, "upstream_unreachable"},
		{"全部欠费", &recent, "", []int{402, 402}, 0, "insufficient_balance"},
		{"熔断优先", &recent, "", []int{200}, now + 10, "breaker_open"},
		{"冷却后恢复", &recent, "", []int{200}, now - 10, ""},
		{"流内失败", &recent, "", []int{-1}, 0, "no_recent_success"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := database(t)
			ch := store.Channel{Enabled: 1, ModelsJSON: `["glm-x","glm-x"]`, LastOkAt: tc.lastOK, LastError: &tc.lastErr}
			insert(t, st, &ch)
			model := "glm-x"
			if tc.cooldown != 0 {
				insert(t, st, &store.BreakerState{ChannelID: ch.ID, Model: model, CooldownUntil: tc.cooldown, OpenedAt: now - 20})
			}
			for _, status := range tc.status {
				row := store.Log{ChannelID: &ch.ID, Model: &model, StatusCode: &status, CreatedAt: now - 1}
				if status == -1 {
					status = 200
					msg := "stream error"
					row.Error = &msg
				}
				insert(t, st, &row)
			}
			got, err := summary.Query(context.Background(), st.DB(), 1, now)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Models) != 1 {
				t.Fatalf("模型数量错误: %+v", got.Models)
			}
			m := got.Models[0]
			agent := got.AgentChannels["opencode"]
			wantOK := tc.want == ""
			if m.ChannelsTotal != 1 || m.Available != wantOK || m.UnavailReason != tc.want || agent.Available != wantOK || agent.Reason != tc.want || len(agent.HealthyModels) != m.ChannelsHealthy {
				t.Fatalf("模型或家族状态错误: %+v %+v", m, agent)
			}
		})
	}
}

func TestPricesAndWindows(t *testing.T) {
	st := database(t)
	ch := store.Channel{Enabled: 1, ModelsJSON: `["a","b","c","d","zz/e"]`}
	insert(t, st, &ch, &store.CatalogModel{Name: "a", PricingModel: "custom/a"},
		&store.ModelPricing{Model: "a", InputPerM: 99},
		&store.ModelPricing{Model: "custom/a", InputPerM: 1.234, OutputPerM: 1.875},
		&store.ModelPricing{Model: "provider/b", InputPerM: 2},
		&store.ModelPricing{Model: "c", InputPerM: 3},
		&store.ModelPricing{Model: "other/c", InputPerM: 99},
		&store.ModelPricing{Model: "e", InputPerM: 4})
	for _, item := range []struct {
		name string
		at   int64
	}{
		{"a", now - 7*86400}, {"b", now - 7*86400 - 1}, {"d", now - 86400}, {"f", now + 1}, {"g", now - 86401},
	} {
		status := 200
		insert(t, st, &store.Log{Model: &item.name, ChannelID: &ch.ID, CreatedAt: item.at, StatusCode: &status})
	}
	got, err := summary.Query(context.Background(), st.DB(), 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Models) != 5 || got.USDCNYRate != 7 || got.USDCNYRateUpdatedAt != "" {
		t.Fatalf("窗口或汇率错误: %+v", got)
	}
	a, b, c, d, e := got.Models[0], got.Models[1], got.Models[2], got.Models[3], got.Models[4]
	if a.ReqCount != 0 || !a.Available || b.Available || d.ReqCount != 1 || d.InUSD1M != nil || d.AvgTTFTMs != nil {
		t.Fatalf("统计和可用性窗口应独立: %+v", got.Models)
	}
	if a.PricingModel != "custom/a" || a.InCNY1M == nil || *a.InCNY1M != 8.64 || a.OutCNY1M == nil || *a.OutCNY1M != 13.13 || b.PricingModel != "provider/b" || c.PricingModel != "c" || e.PricingModel != "e" {
		t.Fatalf("价目匹配或折算错误: %+v", got.Models)
	}
}

func TestModelUnionAndRedaction(t *testing.T) {
	st := database(t)
	healthy := now - 20
	port := "dial tcp 192.0.2.1:14020: connection refused"
	logOnly, secret := "kimi-log", "github_pat_0123456789abcdefghijkl"
	insert(t, st,
		&store.Setting{Key: "usd_cny_rate", Value: "7.1"},
		&store.Setting{Key: "usd_cny_rate_updated_at", Value: port},
		&store.CatalogModel{Name: "catalog", PricingModel: secret},
		&store.Channel{Enabled: 1, ModelsJSON: `["deepseek-test","glm-out"]`, LastError: &port},
		&store.Channel{Enabled: 1, ModelsJSON: `["deepseek-test"]`, LastOkAt: &healthy},
		&store.Channel{Enabled: 0, ModelsJSON: `["deepseek-test","disabled"]`, LastOkAt: &healthy},
		&store.ModelPricing{Model: "deepseek-test", InputPerM: 0.75},
		&store.Log{Model: &logOnly, CreatedAt: now},
		&store.Log{Model: &secret, CreatedAt: now})
	got, err := summary.Query(context.Background(), st.DB(), 14, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Models) != 4 || got.USDCNYRateUpdatedAt != "" {
		t.Fatalf("模型并集或敏感字段过滤异常: %+v", got)
	}
	cat, ds, glm, kimi := got.Models[0], got.Models[1], got.Models[2], got.Models[3]
	if cat.Model != "catalog" || cat.PricingModel != "" || cat.UnavailReason != "no_enabled_channel" || kimi.Model != logOnly || kimi.ReqCount != 1 || kimi.Available {
		t.Errorf("目录或日志模型异常: %+v %+v", cat, kimi)
	}
	if ds.ChannelsTotal != 2 || ds.ChannelsHealthy != 1 || !ds.Available || ds.UnavailReason != "" || ds.InCNY1M == nil || *ds.InCNY1M != 5.33 {
		t.Errorf("多渠道汇总或人民币舍入异常: %+v", ds)
	}
	if glm.UnavailReason != "upstream_unreachable" || !got.AgentChannels["opencode"].Available {
		t.Errorf("端口号误判为状态码或家族聚合错误: %+v", glm)
	}
}
