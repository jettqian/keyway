// Package summary 生成跨用户的公开模型汇总。响应只包含显式声明的公开字段。
package summary

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"keyway/internal/fxrate"
	"keyway/internal/pricing"
	"keyway/internal/store"
)

type Summary struct {
	USDCNYRate          float64          `json:"usd_cny_rate"`
	USDCNYRateUpdatedAt string           `json:"usd_cny_rate_updated_at"`
	WindowDays          int              `json:"window_days"`
	GeneratedAt         int64            `json:"generated_at"`
	Models              []*Model         `json:"models"`
	AgentChannels       map[string]Agent `json:"agent_channels"`
}

type Model struct {
	Model           string   `json:"model"`
	PricingModel    string   `json:"pricing_model"`
	InUSD1M         *float64 `json:"in_usd_1m"`
	CachedUSD1M     *float64 `json:"cached_usd_1m"`
	OutUSD1M        *float64 `json:"out_usd_1m"`
	InCNY1M         *float64 `json:"in_cny_1m"`
	OutCNY1M        *float64 `json:"out_cny_1m"`
	Currency        string   `json:"currency"`
	PriceSource     string   `json:"price_source"`
	ChannelsTotal   int      `json:"channels_total"`
	ChannelsHealthy int      `json:"channels_healthy"`
	Available       bool     `json:"available"`
	UnavailReason   string   `json:"unavail_reason"`
	ReqCount        int64    `json:"req_count"`
	OKCount         int64    `json:"ok_count"`
	CostUSD         float64  `json:"cost_usd"`
	AvgTTFTMs       *float64 `json:"avg_ttft_ms"`
}

type Agent struct {
	Available     bool     `json:"available"`
	HealthyModels []string `json:"healthy_models"`
	Reason        string   `json:"reason"`
}

const (
	day        = 86400
	successSQL = "status_code BETWEEN 200 AND 399 AND COALESCE(error,'') = ''"
)

// 渠道和入站日志的模型名可自由填写。只公开模型标识，点号仅用于版本号。
var (
	modelID     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_+-]*(\.[0-9][a-zA-Z0-9_+-]*)*(/[a-zA-Z0-9][a-zA-Z0-9_+-]*(\.[0-9][a-zA-Z0-9_+-]*)*)*$`)
	sensitiveID = regexp.MustCompile(`(?i)([0-9]+\.[0-9]+\.[0-9]+\.[0-9]+|sk-|AIza|gh[pousr]_|github_pat_|glpat-|xox[baprs]-|kw-|[rs]k_live_|hf_|gsk_|AKIA|bearer[-_]|api[-_]?key[-_]|[a-z0-9]{32,})`)
)

func publicID(name string) bool {
	return len(name) <= 255 && modelID.MatchString(name) && !sensitiveID.MatchString(name)
}

type models map[string]*Model

func (ms models) get(name string) *Model {
	if !publicID(name) {
		return nil
	}
	if ms[name] == nil {
		ms[name] = &Model{Model: name, UnavailReason: noChannel}
	}
	return ms[name]
}

// Query 在同一 SQLite 快照中读取，避免同步价目或调整渠道时拼出不一致的结果。
func Query(ctx context.Context, db *gorm.DB, days int, now int64) (*Summary, error) {
	out := &Summary{WindowDays: days, GeneratedAt: now, USDCNYRate: 7}
	ms := make(models)
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := out.readRate(tx); err != nil {
			return err
		}
		if err := ms.readUsage(tx, now-int64(days)*day, now); err != nil {
			return err
		}
		if err := ms.readChannels(tx, now); err != nil {
			return err
		}
		return ms.readPrices(tx, out.USDCNYRate)
	})
	if err != nil {
		return nil, fmt.Errorf("读取公开模型汇总: %w", err)
	}
	out.Models = make([]*Model, 0, len(ms))
	for _, m := range ms {
		m.Available = m.ChannelsHealthy > 0
		if m.Available {
			m.UnavailReason = ""
		}
		out.Models = append(out.Models, m)
	}
	sort.Slice(out.Models, func(i, j int) bool { return out.Models[i].Model < out.Models[j].Model })
	out.AgentChannels = agents(out.Models)
	return out, nil
}

func (s *Summary) readRate(db *gorm.DB) error {
	var settings []store.Setting
	if err := db.Where("key IN ?", []string{fxrate.KeyRate, fxrate.KeyUpdatedAt}).Find(&settings).Error; err != nil {
		return err
	}
	for _, v := range settings {
		switch v.Key {
		case fxrate.KeyRate:
			if rate, err := strconv.ParseFloat(v.Value, 64); err == nil && rate >= 0.5 && rate <= 20 {
				s.USDCNYRate = rate
			}
		case fxrate.KeyUpdatedAt:
			if _, err := time.Parse(time.RFC3339, v.Value); err == nil {
				s.USDCNYRateUpdatedAt = v.Value
			}
		}
	}
	return nil
}

func (ms models) readUsage(db *gorm.DB, since, now int64) error {
	var rows []struct {
		Model               string
		Attempts, Successes int64
		Cost                float64
		Latency             *float64
	}
	if err := db.Raw(`SELECT model, COUNT(*) AS attempts,
		COUNT(*) FILTER (WHERE `+successSQL+`) AS successes,
		ROUND(SUM(COALESCE(input_cost,0)+COALESCE(output_cost,0)),4) AS cost,
		AVG(ttft_ms) FILTER (WHERE `+successSQL+`) AS latency
		FROM logs WHERE created_at BETWEEN ? AND ? AND model <> '' GROUP BY model`, since, now).Scan(&rows).Error; err != nil {
		return err
	}
	for _, r := range rows {
		if m := ms.get(r.Model); m != nil {
			m.ReqCount, m.OKCount = r.Attempts, r.Successes
			m.CostUSD = r.Cost
			m.AvgTTFTMs = r.Latency
		}
	}
	return nil
}

func bare(name string) string {
	return name[strings.LastIndexByte(name, '/')+1:]
}

func (ms models) readPrices(db *gorm.DB, rate float64) error {
	var catalog []store.CatalogModel
	if err := db.Select("name, pricing_model").Where("enabled = 1").Find(&catalog).Error; err != nil {
		return err
	}
	for _, c := range catalog {
		if m := ms.get(c.Name); m != nil && publicID(c.PricingModel) {
			m.PricingModel = c.PricingModel
		}
	}
	type price struct {
		store.ModelPricing
		InCNY, OutCNY float64
	}
	var prices []price
	if err := db.Model(&store.ModelPricing{}).
		Select("model, input_per_m, cached_input_per_m, output_per_m, currency, source, ROUND(input_per_m * ?, 2) AS in_cny, ROUND(output_per_m * ?, 2) AS out_cny", rate, rate).
		Where("currency = ?", "USD").Order("model").Scan(&prices).Error; err != nil {
		return err
	}
	exact, suffix := map[string]*price{}, map[string]*price{}
	for i := range prices {
		p := &prices[i]
		if !publicID(p.Model) {
			continue
		}
		exact[p.Model] = p
		if key := bare(p.Model); suffix[key] == nil {
			suffix[key] = p
		}
	}
	for _, m := range ms {
		// 目录关联优先，同名后缀冲突按完整价目名字典序选取。
		for _, name := range []string{m.PricingModel, m.Model} {
			p := exact[name]
			if p == nil {
				p = exact[bare(name)]
			}
			if p == nil {
				p = suffix[bare(name)]
			}
			if p == nil {
				continue
			}
			m.PricingModel, m.Currency = p.Model, p.Currency
			switch p.Source {
			case pricing.SrcLiteLLM, pricing.SrcModelsDev, pricing.SrcManual, pricing.SrcImport:
				m.PriceSource = p.Source
			}
			m.InUSD1M, m.CachedUSD1M, m.OutUSD1M = &p.InputPerM, p.CachedInputPerM, &p.OutputPerM
			m.InCNY1M, m.OutCNY1M = &p.InCNY, &p.OutCNY
			break
		}
	}
	return nil
}
