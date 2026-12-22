package privacy

import (
	"sync"
	"time"
)

const maxEventsPerUser = 200

// MatchSummary 单次脱敏命中的安全摘要（绝不包含原值明文）
type MatchSummary struct {
	Category    string `json:"category"`
	Placeholder string `json:"placeholder"`
	Length      int    `json:"length"`
	Preview     string `json:"preview"` // 仅保留开头极短前缀 + …，绝不落盘完整原值
	Count       int    `json:"count"`
}

// PrivacyEvent 隐私保护观测事件（内存环形缓冲，不写盘、不含敏感明文）
type PrivacyEvent struct {
	ID                int64          `json:"id"`
	CreatedAt         int64          `json:"createdAt"`
	Protocol          string         `json:"protocol"`
	Model             string         `json:"model"`
	Action            string         `json:"action"` // redact | warn | block | clean
	HeadersStripped   int            `json:"headersStripped"`
	MetadataStripped  []string       `json:"metadataStripped,omitempty"`
	SystemEnvStripped int            `json:"systemEnvStripped"`
	ImageMetaStripped int            `json:"imageMetaStripped"`
	TotalMatches      int            `json:"totalMatches"`
	Matches           []MatchSummary `json:"matches,omitempty"`
}

// AuditSnapshot 观测页返回的数据快照（统计总览 + 最近事件列表）
type AuditSnapshot struct {
	TotalRequests int64            `json:"totalRequests"`
	TotalMatches  int64            `json:"totalMatches"`
	TotalBlocked  int64            `json:"totalBlocked"`
	ByCategory    map[string]int64 `json:"byCategory"`
	Events        []PrivacyEvent   `json:"events"`
	VaultSize     int              `json:"vaultSize"`
}

type userAudit struct {
	mu            sync.Mutex
	seq           int64
	totalRequests int64
	totalMatches  int64
	totalBlocked  int64
	byCategory    map[string]int64
	events        []PrivacyEvent
}

func (e *Engine) getAudit(userID int64) *userAudit {
	e.mu.RLock()
	a, ok := e.audits[userID]
	e.mu.RUnlock()
	if ok {
		return a
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if a, ok = e.audits[userID]; ok {
		return a
	}
	a = &userAudit{byCategory: map[string]int64{}}
	e.audits[userID] = a
	return a
}

// RecordEvent 记录一次隐私保护事件（仅有实质清洗或脱敏命中时才入队，零敏感明文）
func (e *Engine) RecordEvent(userID int64, ev PrivacyEvent) {
	if ev.HeadersStripped == 0 && ev.TotalMatches == 0 && len(ev.MetadataStripped) == 0 && ev.SystemEnvStripped == 0 && ev.ImageMetaStripped == 0 {
		return
	}
	a := e.getAudit(userID)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.seq++
	ev.ID = a.seq
	if ev.CreatedAt == 0 {
		ev.CreatedAt = time.Now().Unix()
	}
	a.totalRequests++
	a.totalMatches += int64(ev.TotalMatches)
	if ev.Action == ActionBlock {
		a.totalBlocked++
	}
	for _, m := range ev.Matches {
		a.byCategory[m.Category] += int64(m.Count)
	}
	if ev.HeadersStripped > 0 {
		a.byCategory["HEADER"] += int64(ev.HeadersStripped)
	}
	if len(ev.MetadataStripped) > 0 {
		a.byCategory["METADATA"] += int64(len(ev.MetadataStripped))
	}
	if ev.SystemEnvStripped > 0 {
		a.byCategory["SYSTEM_ENV"] += int64(ev.SystemEnvStripped)
	}
	if ev.ImageMetaStripped > 0 {
		a.byCategory["IMAGE_META"] += int64(ev.ImageMetaStripped)
	}
	// 最新在前
	a.events = append([]PrivacyEvent{ev}, a.events...)
	if len(a.events) > maxEventsPerUser {
		a.events = a.events[:maxEventsPerUser]
	}
}

// GetAudit 获取用户的隐私保护观测快照
func (e *Engine) GetAudit(userID int64) AuditSnapshot {
	a := e.getAudit(userID)
	a.mu.Lock()
	byCat := make(map[string]int64, len(a.byCategory))
	for k, v := range a.byCategory {
		byCat[k] = v
	}
	events := make([]PrivacyEvent, len(a.events))
	copy(events, a.events)
	snap := AuditSnapshot{
		TotalRequests: a.totalRequests,
		TotalMatches:  a.totalMatches,
		TotalBlocked:  a.totalBlocked,
		ByCategory:    byCat,
		Events:        events,
	}
	a.mu.Unlock()

	if v := e.peekVault(userID); v != nil {
		snap.VaultSize = v.size()
	}
	return snap
}

// ClearAudit 清空用户的隐私保护观测记录
func (e *Engine) ClearAudit(userID int64) {
	a := e.getAudit(userID)
	a.mu.Lock()
	a.totalRequests = 0
	a.totalMatches = 0
	a.totalBlocked = 0
	a.byCategory = map[string]int64{}
	a.events = nil
	a.mu.Unlock()
}

// safePreview 构造安全的脱敏预览：极短前缀 + …，防止在观测面板二次暴露完整敏感值
func safePreview(val string) string {
	r := []rune(val)
	switch {
	case len(r) <= 4:
		return "***"
	case len(r) <= 10:
		return string(r[:2]) + "…"
	default:
		return string(r[:4]) + "…"
	}
}
