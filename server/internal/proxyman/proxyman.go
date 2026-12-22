package proxyman

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"keyway/internal/crypto"
	"keyway/internal/store"
)

// Path 出站路径：直连 / 个人代理 / 公共代理
type Path struct {
	ProxyURL string // "" = 直连
	Via      string // direct | personal | proxy:{id}
	ProxyID  int64  // 公共代理 ID（公共路径时非零）
}

// 出站策略（渠道级 proxy_policy，DESIGN §5.4）
const (
	ProxyPolicyAuto       = "auto"        // 直连优先（默认，历史行为）
	ProxyPolicyProxyFirst = "proxy_first" // 代理优先，直连兜底
	ProxyPolicyProxyOnly  = "proxy_only"  // 仅代理，直连不参与尝试
)

// NormalizeProxyPolicy 空值/未知值回退 auto（存量数据与容错）
func NormalizeProxyPolicy(p string) string {
	switch p {
	case ProxyPolicyProxyFirst, ProxyPolicyProxyOnly:
		return p
	default:
		return ProxyPolicyAuto
	}
}

// Manager 公共代理池管理：解密缓存 + 按用户流量统计（仅统计，DESIGN §5.4 FR-P2）
type Manager struct {
	store  *store.Store
	secret string

	mu     sync.Mutex
	loadAt time.Time
	urls   map[int64]string // proxyID → 解密后 URL

	cmu      sync.Mutex
	counters map[string]int64 // "day|userID|proxyID" → bytes
}

func New(st *store.Store, secret string) *Manager {
	return &Manager{store: st, secret: secret, counters: map[string]int64{}}
}

// Reload 管理端变更后调用，使缓存立即失效
func (m *Manager) Reload() {
	m.mu.Lock()
	m.loadAt = time.Time{}
	m.mu.Unlock()
}

// PublicProxyInfo 面向普通用户的公共代理摘要（不含代理 URL 明文，供登录/刷新时选择出口）
type PublicProxyInfo struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Note string `json:"note,omitempty"`
}

// ListPublic 返回已启用的公共代理摘要（不含 URL 明文）
func (m *Manager) ListPublic() []PublicProxyInfo {
	var proxies []store.Proxy
	m.store.DB().Where("enabled = 1").Order("id").Find(&proxies)
	out := make([]PublicProxyInfo, 0, len(proxies))
	for _, p := range proxies {
		out = append(out, PublicProxyInfo{ID: p.ID, Name: p.Name, Note: p.Note})
	}
	return out
}

// ResolvePublic 按 ID 解析启用中的公共代理 URL（不存在或已停用返回 false）
func (m *Manager) ResolvePublic(id int64) (string, bool) {
	if id <= 0 {
		return "", false
	}
	urls := m.list()
	u, ok := urls[id]
	return u, ok
}

// list 公共代理（缓存 30s）
func (m *Manager) list() map[int64]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.urls != nil && time.Since(m.loadAt) < 30*time.Second {
		return m.urls
	}
	var proxies []store.Proxy
	m.store.DB().Where("enabled = 1").Order("id").Find(&proxies)
	urls := map[int64]string{}
	for i := range proxies {
		if b, err := crypto.Decrypt(m.secret, "proxy", proxies[i].URLEnc); err == nil {
			urls[proxies[i].ID] = string(b)
		}
	}
	m.urls = urls
	m.loadAt = time.Now()
	return urls
}

// Paths 路径集合，按渠道出站策略展开（总上限 4，DESIGN §5.10）：
//   - auto：直连 → 个人代理 → 公共代理（历史行为）
//   - proxy_first：个人代理 → 公共代理 → 直连（代理健康时流量走代理，代理全挂直连兜底）
//   - proxy_only：个人代理 → 公共代理（直连不参与；无任何代理时返回空，渠道不可用）
func (m *Manager) Paths(personalProxyURL string, allowPublic bool, policy string) []Path {
	var proxyPaths []Path
	if personalProxyURL != "" {
		proxyPaths = append(proxyPaths, Path{ProxyURL: personalProxyURL, Via: "personal"})
	}
	if allowPublic {
		urls := m.list()
		ids := make([]int64, 0, len(urls))
		for id := range urls {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		for _, id := range ids {
			u := urls[id]
			if len(proxyPaths) >= 4 {
				break
			}
			proxyPaths = append(proxyPaths, Path{ProxyURL: u, Via: fmt.Sprintf("proxy:%d", id), ProxyID: id})
		}
	}
	direct := Path{ProxyURL: "", Via: "direct"}
	switch NormalizeProxyPolicy(policy) {
	case ProxyPolicyProxyOnly:
		return proxyPaths
	case ProxyPolicyProxyFirst:
		if len(proxyPaths) < 4 {
			return append(proxyPaths, direct)
		}
		return proxyPaths
	default:
		return append([]Path{direct}, proxyPaths...)
	}
}

// Record 记录公共代理出站流量（内存累计，批量落库）
func (m *Manager) Record(userID, proxyID, bytes int64) {
	if proxyID == 0 || bytes <= 0 {
		return
	}
	key := time.Now().Format("2006-01-02") + "|" + fmt.Sprint(userID) + "|" + fmt.Sprint(proxyID)
	m.cmu.Lock()
	m.counters[key] += bytes
	m.cmu.Unlock()
}

// Start 流量统计落库循环（30s 批量 UPSERT proxy_usage）
func (m *Manager) Start(stop <-chan struct{}) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			m.Flush()
			return
		case <-ticker.C:
			m.Flush()
		}
	}
}

// Flush 立即把累计流量写入 proxy_usage
func (m *Manager) Flush() {
	m.cmu.Lock()
	snapshot := m.counters
	m.counters = map[string]int64{}
	m.cmu.Unlock()
	for key, bytes := range snapshot {
		parts := strings.Split(key, "|")
		if len(parts) != 3 || bytes <= 0 {
			continue
		}
		day := parts[0]
		userID, err1 := strconv.ParseInt(parts[1], 10, 64)
		proxyID, err2 := strconv.ParseInt(parts[2], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		m.store.DB().Exec(`
			INSERT INTO proxy_usage (user_id, proxy_id, day, bytes) VALUES (?, ?, ?, ?)
			ON CONFLICT(user_id, proxy_id, day) DO UPDATE SET bytes = bytes + excluded.bytes
		`, userID, proxyID, day, bytes)
	}
}
