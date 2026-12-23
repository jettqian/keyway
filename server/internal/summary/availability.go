package summary

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"gorm.io/gorm"

	"keyway/internal/store"
)

const (
	noChannel   = "no_enabled_channel"
	noSuccess   = "no_recent_success"
	open        = "breaker_open"
	unreachable = "upstream_unreachable"
	balance     = "insufficient_balance"
)

// 不同渠道或模型的故障原因可能不同，优先展示可明确定位的故障。
func reason(a, b string) string {
	for _, r := range []string{balance, unreachable, open, noSuccess, noChannel} {
		if a == r || b == r {
			return r
		}
	}
	return noChannel
}

var paymentRequired = regexp.MustCompile(`(?i)(^|上游|http(?:/\d\.\d)?|status(?: code)?)[:： ]*402([^0-9]|$)|insufficient[_ ]balance|余额不足|额度不足|payment required`)

func failure(status int, message string) string {
	msg := strings.ToLower(message)
	if status == 402 || paymentRequired.MatchString(msg) {
		return balance
	}
	if status == 502 || status == 503 || status == 504 {
		return unreachable
	}
	for _, s := range []string{"dial tcp", "connection refused", "connection reset", "timeout", "no such host", "unreachable", "eof", "断连", "超时"} {
		if strings.Contains(msg, s) {
			return unreachable
		}
	}
	return noSuccess
}

type link struct {
	channel int64
	model   string
}

type recent struct {
	ChannelID int64
	Model     string
	LastOK    int64
	Status    int
	Message   string
}

// 只看每条链路最近三次尝试。一次失败切换不会抹掉近期成功，持续失败也不会被旧成功掩盖。
func recentAttempts(db *gorm.DB, since, now int64) (map[link]recent, error) {
	var rows []recent
	err := db.Raw(`WITH ranked AS (
		SELECT channel_id, model, created_at, status_code, error,
			ROW_NUMBER() OVER (PARTITION BY channel_id, model ORDER BY created_at DESC, id DESC) AS n
		FROM logs WHERE created_at BETWEEN ? AND ? AND channel_id IS NOT NULL AND model <> ''
	)
	SELECT channel_id, model, MAX(created_at) FILTER (WHERE `+successSQL+`) AS last_ok,
		MAX(status_code) FILTER (WHERE n=1) AS status, MAX(error) FILTER (WHERE n=1) AS message
	FROM ranked WHERE n <= 3 GROUP BY channel_id, model`, since, now).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[link]recent, len(rows))
	for _, r := range rows {
		out[link{r.ChannelID, r.Model}] = r
	}
	return out, nil
}

func (ms models) readChannels(db *gorm.DB, now int64) error {
	since := now - 7*day
	attempts, err := recentAttempts(db, since, now)
	if err != nil {
		return err
	}
	var states []store.BreakerState
	if err := db.Find(&states).Error; err != nil {
		return err
	}
	breakers := make(map[link]store.BreakerState, len(states))
	for _, s := range states {
		breakers[link{s.ChannelID, s.Model}] = s
	}
	var channels []store.Channel
	if err := db.Select("id, models_json, last_ok_at, last_error").Where("enabled = 1").Find(&channels).Error; err != nil {
		return err
	}
	for _, ch := range channels {
		var names []string
		if err := json.Unmarshal([]byte(ch.ModelsJSON), &names); err != nil {
			return fmt.Errorf("解析渠道 %d 模型: %w", ch.ID, err)
		}
		seen := make(map[string]bool, len(names))
		for _, name := range names {
			m := ms.get(name)
			if m == nil || seen[name] {
				continue
			}
			seen[name] = true
			m.ChannelsTotal++
			key := link{ch.ID, name}
			r := health(ch, attempts[key], breakers[key], since, now)
			if r == "" {
				m.ChannelsHealthy++
			} else {
				m.UnavailReason = reason(m.UnavailReason, r)
			}
		}
	}
	return nil
}

func health(ch store.Channel, a recent, b store.BreakerState, since, now int64) string {
	if b.CooldownUntil > now {
		return open
	}
	if a.LastOK > 0 && a.LastOK > b.OpenedAt {
		return ""
	}
	if a.ChannelID != 0 {
		if r := failure(a.Status, a.Message); r != noSuccess {
			return r
		}
	}
	// 冷却期结束仅允许半开试探，不能用其他模型的成功推断该链路已恢复。
	if b.ChannelID != 0 {
		return failure(0, b.LastError)
	}
	if a.ChannelID != 0 {
		return noSuccess
	}
	if ch.LastError != nil && *ch.LastError != "" {
		return failure(0, *ch.LastError)
	}
	if ch.LastOkAt != nil && *ch.LastOkAt >= since && *ch.LastOkAt <= now {
		return ""
	}
	return noSuccess
}

func agents(models []*Model) map[string]Agent {
	out := make(map[string]Agent, 3)
	for key, prefixes := range map[string][]string{
		"claude":   {"claude-"},
		"opencode": {"deepseek-", "glm-", "kimi-"},
		"agy":      {"gemini-4-"},
	} {
		a := Agent{HealthyModels: []string{}, Reason: noChannel}
		for _, m := range models {
			for _, prefix := range prefixes {
				if !strings.HasPrefix(bare(m.Model), prefix) {
					continue
				}
				if m.Available {
					a.HealthyModels = append(a.HealthyModels, m.Model)
				} else {
					a.Reason = reason(a.Reason, m.UnavailReason)
				}
				break
			}
		}
		a.Available = len(a.HealthyModels) > 0
		if a.Available {
			a.Reason = ""
		}
		out[key] = a
	}
	return out
}
