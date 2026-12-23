// Package privacy Keyway 独立三层隐私保护模块：
//   - 基础保护（L1）：请求头白名单、剥离真实 IP / User-Agent / Cloudflare / 设备标识头
//   - 增强保护（L2）：清理请求体非必要用户标识（metadata/user）、System Prompt 环境特征行、图片 EXIF/文本元数据
//   - 内容保护（L3）：按规则脱敏（密钥/路径/邮箱/SSH/主机标识/内部域名/PII/自定义），生成按用户稳定
//     占位符（不破坏 Prompt Caching），并在非流式与流式 SSE 响应（含工具调用参数分片）中无损换回原值；
//     原值仅驻留内存永不落盘，观测记录仅留类型/长度/安全前缀。
package privacy

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"keyway/internal/store"
)

// 内容保护动作
const (
	ActionRedact = "redact" // 脱敏为占位符并在响应中还原（默认）
	ActionWarn   = "warn"   // 仅记录观测与响应头告警，不改写请求体
	ActionBlock  = "block"  // 命中敏感内容直接拦截（400），绝不发往上游
)

// currentPolicyVersion 隐私策略配置版本号：
//   - v1（无 version 字段）：历史默认开启 L1/L2/L3，会剥离标准客户端头并改写 metadata.user_id；
//   - v2：默认全部关闭以原样透传标准客户端请求（升级时库中旧版策略平滑降级为 v2 默认关闭）。
const currentPolicyVersion = 2

// Policy 用户级三层隐私保护配置
type Policy struct {
	Version  int            `json:"version,omitempty"`
	Basic    BasicPolicy    `json:"basic"`
	Enhanced EnhancedPolicy `json:"enhanced"`
	Content  ContentPolicy  `json:"content"`
}

// BasicPolicy L1 基础保护：请求头白名单、剥离真实 IP / User-Agent / CF / 设备标识
type BasicPolicy struct {
	Enabled             bool     `json:"enabled"`
	HeaderWhitelist     bool     `json:"headerWhitelist"`
	StripUserAgent      bool     `json:"stripUserAgent"`
	ExtraAllowedHeaders []string `json:"extraAllowedHeaders,omitempty"`
}

// EnhancedPolicy L2 增强保护：Body 元数据、System 环境信息、图片 EXIF/文本元数据剥离
type EnhancedPolicy struct {
	Enabled                bool `json:"enabled"`
	StripMetadata          bool `json:"stripMetadata"`
	PreservePromptCacheKey bool `json:"preservePromptCacheKey"`
	StripSystemEnv         bool `json:"stripSystemEnv"`
	StripImageMeta         bool `json:"stripImageMeta"`
}

// ContentPolicy L3 内容保护：规则脱敏与响应还原
type ContentPolicy struct {
	Enabled         bool         `json:"enabled"`
	Action          string       `json:"action"`          // redact | warn | block
	RestoreResponse bool         `json:"restoreResponse"` // action=redact 时在流式/非流式响应中换回原值
	Secrets         bool         `json:"secrets"`         // API Key / 私钥 / JWT / DB 连接串 / SECRET 赋值
	Paths           bool         `json:"paths"`           // /home/<user>、/Users/<user>、C:\Users\<user>
	Emails          bool         `json:"emails"`          // 邮箱（自动豁免 example.com/.test/.invalid）
	GitSSH          bool         `json:"gitSsh"`          // git@host:org/repo.git、ssh://...
	HostIdent       bool         `json:"hostIdent"`       // alice@workstation 等主机/终端标识
	InternalDomains bool         `json:"internalDomains"` // .internal/.corp/.local/.lan/.intra 及自定义后缀
	PII             bool         `json:"pii"`             // 手机号 / 身份证（校验位）/ 银行卡（Luhn 校验）
	PublicIP        bool         `json:"publicIp"`        // 公网 IPv4（默认关，避免版本号/日志误伤）
	CustomDomains   []string     `json:"customDomains,omitempty"`
	NeverMask       []string     `json:"neverMask,omitempty"`
	CustomTerms     []string     `json:"customTerms,omitempty"`
	CustomRules     []CustomRule `json:"customRules,omitempty"`
}

// CustomRule 用户自定义正则脱敏规则
type CustomRule struct {
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
	Enabled bool   `json:"enabled"`
}

// DefaultPolicy 返回默认策略（v2 起默认关闭 L1/L2/L3 拦截与改写，坚持原样透传标准客户端请求；
// 认证头、真实 IP/反代头、Cookie/Origin/Referer 与 hop-by-hop 硬红线头仍由 FilterHeaders 强制剥离）。
func DefaultPolicy() Policy {
	return Policy{
		Version: currentPolicyVersion,
		Basic: BasicPolicy{
			Enabled:         false,
			HeaderWhitelist: false,
			StripUserAgent:  false,
		},
		Enhanced: EnhancedPolicy{
			Enabled:        false,
			StripMetadata:  false,
			StripSystemEnv: false,
			StripImageMeta: false,
		},
		Content: ContentPolicy{
			Enabled:         false,
			Action:          ActionRedact,
			RestoreResponse: true,
			Secrets:         true,
			Paths:           true,
			Emails:          true,
			GitSSH:          true,
			HostIdent:       true,
			InternalDomains: true,
			PII:             true,
			PublicIP:        false,
		},
	}
}

type compiledRule struct {
	category string
	re       *regexp.Regexp
}

type compiledPolicy struct {
	policy         Policy
	extraHeaders   map[string]bool
	neverMaskSet   map[string]bool
	neverMaskSubs  []string
	customDomainRe *regexp.Regexp
	customRules    []compiledRule
}

// ValidateAndNormalize 规范化并校验策略配置（含自定义正则编译校验）
func (p *Policy) ValidateAndNormalize() error {
	switch p.Content.Action {
	case "", ActionRedact:
		p.Content.Action = ActionRedact
	case ActionWarn, ActionBlock:
	default:
		return fmt.Errorf("不支持的内容保护动作：%s（仅支持 redact / warn / block）", p.Content.Action)
	}
	p.Basic.ExtraAllowedHeaders = cleanStringList(p.Basic.ExtraAllowedHeaders, 32, true)
	p.Content.CustomDomains = cleanStringList(p.Content.CustomDomains, 64, true)
	p.Content.NeverMask = cleanStringList(p.Content.NeverMask, 200, false)
	p.Content.CustomTerms = cleanStringList(p.Content.CustomTerms, 200, false)
	if len(p.Content.CustomRules) > 50 {
		return errors.New("自定义正则规则数量上限为 50 条")
	}
	for i := range p.Content.CustomRules {
		r := &p.Content.CustomRules[i]
		r.Name = strings.TrimSpace(r.Name)
		r.Pattern = strings.TrimSpace(r.Pattern)
		if r.Name == "" {
			r.Name = fmt.Sprintf("CUSTOM_%d", i+1)
		}
		if r.Pattern == "" {
			return fmt.Errorf("自定义规则「%s」正则表达式不能为空", r.Name)
		}
		if len(r.Pattern) > 512 {
			return fmt.Errorf("自定义规则「%s」正则表达式过长（≤512 字符）", r.Name)
		}
		if _, err := regexp.Compile(r.Pattern); err != nil {
			return fmt.Errorf("自定义规则「%s」正则语法错误: %w", r.Name, err)
		}
	}
	return nil
}

func compilePolicy(p Policy) (*compiledPolicy, error) {
	cp := &compiledPolicy{
		policy:       p,
		extraHeaders: map[string]bool{},
		neverMaskSet: map[string]bool{},
	}
	for _, h := range p.Basic.ExtraAllowedHeaders {
		lower := strings.ToLower(strings.TrimSpace(h))
		if lower != "" && !isHardForbiddenHeader(lower) {
			cp.extraHeaders[lower] = true
		}
	}
	for _, v := range p.Content.NeverMask {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		cp.neverMaskSet[v] = true
		cp.neverMaskSubs = append(cp.neverMaskSubs, v)
	}
	if len(p.Content.CustomDomains) > 0 {
		var alts []string
		for _, d := range p.Content.CustomDomains {
			d = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(d)), ".")
			if d != "" {
				alts = append(alts, regexp.QuoteMeta(d))
			}
		}
		if len(alts) > 0 {
			pat := `\b(?:[A-Za-z0-9-]+\.)+(?:` + strings.Join(alts, "|") + `)\b`
			re, err := regexp.Compile(pat)
			if err != nil {
				return nil, fmt.Errorf("内部域名规则编译失败: %w", err)
			}
			cp.customDomainRe = re
		}
	}
	for _, r := range p.Content.CustomRules {
		if !r.Enabled || strings.TrimSpace(r.Pattern) == "" {
			continue
		}
		re, err := regexp.Compile(r.Pattern)
		if err != nil {
			return nil, fmt.Errorf("自定义规则「%s」编译失败: %w", r.Name, err)
		}
		cp.customRules = append(cp.customRules, compiledRule{
			category: sanitizeCategory(r.Name),
			re:       re,
		})
	}
	return cp, nil
}

func sanitizeCategory(name string) string {
	var b strings.Builder
	for _, ch := range strings.ToUpper(strings.TrimSpace(name)) {
		if (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' {
			b.WriteRune(ch)
		} else if ch == '-' || ch == ' ' {
			b.WriteByte('_')
		}
		if b.Len() >= 20 {
			break
		}
	}
	out := strings.Trim(b.String(), "_")
	if out == "" {
		return "CUSTOM"
	}
	return out
}

func cleanStringList(in []string, limit int, lower bool) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if lower {
			s = strings.ToLower(s)
		}
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
		if len(out) >= limit {
			break
		}
	}
	return out
}

// Engine 隐私保护主引擎（按用户缓存编译后策略、内存 Vault 与观测摘要）
type Engine struct {
	store  *store.Store
	secret string

	mu       sync.RWMutex
	policies map[int64]*compiledPolicy
	vaults   map[int64]*userVault
	audits   map[int64]*userAudit
}

// NewEngine 构造隐私保护引擎；store 可为 nil（纯单元测试 / 试一试预览）
func NewEngine(st *store.Store, secret string) *Engine {
	return &Engine{
		store:    st,
		secret:   secret,
		policies: map[int64]*compiledPolicy{},
		vaults:   map[int64]*userVault{},
		audits:   map[int64]*userAudit{},
	}
}

func policySettingKey(userID int64) string {
	return fmt.Sprintf("privacy_policy_u%d", userID)
}

// GetPolicy 读取用户的隐私策略（缺省返回 DefaultPolicy）
func (e *Engine) GetPolicy(userID int64) Policy {
	cp, err := e.getCompiled(userID)
	if err != nil || cp == nil {
		return DefaultPolicy()
	}
	return cp.policy
}

// SavePolicy 校验并持久化用户的隐私策略，立即刷新内存缓存
func (e *Engine) SavePolicy(userID int64, p Policy) (Policy, error) {
	p.Version = currentPolicyVersion
	if err := p.ValidateAndNormalize(); err != nil {
		return Policy{}, err
	}
	cp, err := compilePolicy(p)
	if err != nil {
		return Policy{}, err
	}
	if e.store != nil {
		raw, err := json.Marshal(p)
		if err != nil {
			return Policy{}, err
		}
		if err := e.store.SetSetting(policySettingKey(userID), string(raw)); err != nil {
			return Policy{}, err
		}
	}
	e.mu.Lock()
	e.policies[userID] = cp
	e.mu.Unlock()
	return p, nil
}

func (e *Engine) getCompiled(userID int64) (*compiledPolicy, error) {
	e.mu.RLock()
	cp, ok := e.policies[userID]
	e.mu.RUnlock()
	if ok {
		return cp, nil
	}
	p := DefaultPolicy()
	if e.store != nil && userID > 0 {
		raw, err := e.store.GetSetting(policySettingKey(userID))
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(raw) != "" {
			var stored Policy
			if err := json.Unmarshal([]byte(raw), &stored); err != nil {
				return nil, fmt.Errorf("解析用户隐私策略失败: %w", err)
			}
			if stored.Version < currentPolicyVersion {
				// 升级兼容：旧版数据库保存的隐私开关平滑降级为 v2 默认关闭（原样透传），
				// 并回写库中记录避免后续重复触发迁移。
				p = DefaultPolicy()
				if migrated, merr := json.Marshal(p); merr == nil {
					_ = e.store.SetSetting(policySettingKey(userID), string(migrated))
				}
			} else {
				p = stored
				if err := p.ValidateAndNormalize(); err != nil {
					return nil, err
				}
			}
		}
	}
	compiled, err := compilePolicy(p)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	e.policies[userID] = compiled
	e.mu.Unlock()
	return compiled, nil
}
