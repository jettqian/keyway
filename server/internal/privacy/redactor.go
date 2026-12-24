package privacy

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"keyway/internal/jsonx"
)

const (
	vaultMaxEntriesPerUser = 10000
	vaultEntryTTL          = 24 * time.Hour
)

// ErrBlocked 内容保护策略设为 block 且命中敏感信息时的统一阻断错误锚点：
// privacy 引擎单点完成 Fail-Closed 决策，relay 侧凭 errors.Is(err, ErrBlocked)
// 翻译 400，其余隐私错误一律 503，不再二次判定 Blocked 状态。
var ErrBlocked = errors.New("请求命中隐私保护规则，已被拦截")

// BlockError 显式阻断错误：Reason 为可直接回显给客户端的拦截原因
type BlockError struct{ Reason string }

func (e *BlockError) Error() string { return e.Reason }
func (e *BlockError) Unwrap() error { return ErrBlocked }

// placeholderRe 占位符格式：{{CATEGORY_xxxxxxxx}}（8 位十六进制 HMAC 摘要）
var placeholderRe = regexp.MustCompile(`\{\{[A-Z0-9_]{2,24}_[0-9a-f]{8}\}\}`)

// 内置高精度检测规则
var (
	rePrivateKey = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)

	// 主流厂商 API Key / 访问令牌
	reAPIKey = regexp.MustCompile(`\b(?:sk-ant-(?:oat|ort|api)\d{2}-[A-Za-z0-9_-]{20,}|sk-proj-[A-Za-z0-9_-]{20,}|sk-svcacct-[A-Za-z0-9_-]{20,}|sk-live-[A-Za-z0-9_-]{20,}|sk-[A-Za-z0-9]{20,}|AIza[0-9A-Za-z_-]{35}|AKIA[0-9A-Z]{16}|gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{22,}|glpat-[A-Za-z0-9_-]{20,}|xox[baprs]-[A-Za-z0-9-]{16,}|kw-[A-Za-z0-9_-]{24,}|rk_live_[A-Za-z0-9]{20,}|sk_live_[A-Za-z0-9]{20,})\b`)

	// 标准 JWT（header.payload.signature，均以 eyJ 开头）
	reJWT = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)

	// 数据库/中间件含密码连接串
	reDBURI = regexp.MustCompile(`\b(?:postgres|postgresql|mysql|mariadb|mongodb(?:\+srv)?|redis|rediss|amqp|amqps)://[^:\s"'` + "`" + `]+:[^@\s"'` + "`" + `]+@[^\s"'` + "`" + `<>]+`)

	// 环境变量 / 配置文件中的凭据赋值（仅替换捕获组 1 即秘密值，保留键名让模型看懂代码）
	reSecretAssign = regexp.MustCompile(`(?i)\b(?:[A-Z0-9_]*(?:PASSWORD|PASSWD|SECRET|API_KEY|API_SECRET|ACCESS_TOKEN|REFRESH_TOKEN|AUTH_TOKEN|PRIVATE_KEY|CLIENT_SECRET))\s*[:=]\s*["']?([^\s"'` + "`" + `,;}{]{8,})["']?`)

	// Git SSH 与 SSH 连接串
	reGitSSH = regexp.MustCompile(`\b(?:git@[A-Za-z0-9._-]+:[A-Za-z0-9._/-]+(?:\.git)?|ssh://[A-Za-z0-9._-]+@[A-Za-z0-9._:-]+(?:/[^\s"'` + "`" + `<>]*)?)`)

	// 用户主目录前缀（仅脱敏 /home/<user>、/Users/<user>、C:\Users\<user> 前缀，
	// 保留后续相对项目路径让 Coding Agent 正常读写文件，且回复时可完美拼接还原）
	reUnixHomePath = regexp.MustCompile(`(?:/home|/Users)/[A-Za-z0-9._-]+`)
	reWinHomePath  = regexp.MustCompile(`[A-Za-z]:\\Users\\[^\\\s"'` + "`" + `<>]+`)

	// 邮箱地址
	reEmail = regexp.MustCompile(`\b[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b`)

	// 主机/终端标识（如 alice@workstation、root@prod-db-01，右侧排除紧跟 '.' 避免误伤被豁免的 example.com 邮箱）
	reHostIdent = regexp.MustCompile(`(?:^|[^A-Za-z0-9._-])([a-zA-Z][a-zA-Z0-9._-]{1,31}@[a-zA-Z0-9][a-zA-Z0-9_-]{1,62})(?:$|[^A-Za-z0-9._-])`)

	// 常见内部域名后缀
	reInternalDomain = regexp.MustCompile(`\b(?:[A-Za-z0-9-]+\.)+(?:internal|corp|local|lan|intra|home\.arpa)\b`)

	// 中国大陆手机号、18 位居民身份证、13~19 位银行卡号（后两者额外做校验码/Luhn 校验防误报）
	reCNPhone    = regexp.MustCompile(`(?:\b|[^\d])(1[3-9]\d{9})(?:\b|[^\d])`)
	reCNIDCard   = regexp.MustCompile(`\b([1-9]\d{5}(?:19|20)\d{2}(?:0[1-9]|1[0-2])(?:0[1-9]|[12]\d|3[01])\d{3}[0-9Xx])\b`)
	reCreditCard = regexp.MustCompile(`\b(\d{4}[ -]?\d{4}[ -]?\d{4}[ -]?\d{4}(?:[ -]?\d{1,3})?)\b`)

	// IPv4 地址（仅在开启 PublicIP 时启用，并剔除内网/回环与版本号前缀 v1.2.3.4）
	reIPv4 = regexp.MustCompile(`(?:^|[^A-Za-z0-9.])((?:\d{1,3}\.){3}\d{1,3})(?:$|[^A-Za-z0-9.])`)
)

// exemptEmailDomains 示例/保留域名下的邮箱默认不脱敏（借鉴 magpie 防误杀）
var exemptEmailDomains = []string{
	"example.com", "example.org", "example.net",
	".test", ".invalid", ".localhost", ".example",
}

// skipJSONKeys JSON 递归脱敏时绝不触碰的协议结构键与签名键
var skipJSONKeys = map[string]bool{
	"model":              true,
	"role":               true,
	"type":               true,
	"id":                 true,
	"tool_use_id":        true,
	"tool_call_id":       true,
	"call_id":            true,
	"name":               true,
	"media_type":         true,
	"mimeType":           true,
	"mime_type":          true,
	"signature":          true,
	"thinking_signature": true,
	"encrypted_content":  true,
	"data":               true,
	"index":              true,
	"stop_reason":        true,
	"finish_reason":      true,
	"status":             true,
}

// ---------- 内存占位符映射表（永不落盘） ----------

type vaultEntry struct {
	original string
	lastUsed time.Time
}

type userVault struct {
	mu      sync.RWMutex
	entries map[string]vaultEntry // placeholder → original
}

func (v *userVault) put(placeholder, original string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := time.Now()
	if len(v.entries) >= vaultMaxEntriesPerUser {
		v.evictLocked(now)
	}
	v.entries[placeholder] = vaultEntry{original: original, lastUsed: now}
}

func (v *userVault) lookup(placeholder string) (string, bool) {
	v.mu.RLock()
	ent, ok := v.entries[placeholder]
	v.mu.RUnlock()
	if !ok {
		return "", false
	}
	if time.Since(ent.lastUsed) > vaultEntryTTL {
		return "", false
	}
	return ent.original, true
}

func (v *userVault) size() int {
	v.mu.RLock()
	defer v.mu.RUnlock()
	return len(v.entries)
}

func (v *userVault) evictLocked(now time.Time) {
	// 先清理过期项
	for k, ent := range v.entries {
		if now.Sub(ent.lastUsed) > vaultEntryTTL {
			delete(v.entries, k)
		}
	}
	if len(v.entries) < vaultMaxEntriesPerUser {
		return
	}
	// 仍满则淘汰最旧的 20%
	type kv struct {
		k string
		t time.Time
	}
	list := make([]kv, 0, len(v.entries))
	for k, ent := range v.entries {
		list = append(list, kv{k: k, t: ent.lastUsed})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].t.Before(list[j].t) })
	dropN := len(list) / 5
	if dropN < 1 {
		dropN = 1
	}
	for i := 0; i < dropN; i++ {
		delete(v.entries, list[i].k)
	}
}

func (e *Engine) getVault(userID int64) *userVault {
	e.mu.RLock()
	v, ok := e.vaults[userID]
	e.mu.RUnlock()
	if ok {
		return v
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if v, ok = e.vaults[userID]; ok {
		return v
	}
	v = &userVault{entries: map[string]vaultEntry{}}
	e.vaults[userID] = v
	return v
}

func (e *Engine) peekVault(userID int64) *userVault {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.vaults[userID]
}

// ClearVault 清空指定用户的内存占位符映射表
func (e *Engine) ClearVault(userID int64) {
	e.mu.Lock()
	delete(e.vaults, userID)
	e.mu.Unlock()
}

// ---------- 请求处理与会话 ----------

// ProcessResult 请求体经 L2+L3 处理后的完整结果
type ProcessResult struct {
	Body        []byte
	Modified    bool
	Blocked     bool
	BlockReason string
	Action      string
	MetadataChanges
	SystemEnvStripped int
	ImageMetaStripped int
	Matches           []MatchSummary
	TotalMatches      int
	Session           *Session // 非 nil 且 HasReplacements 时用于响应侧自动还原
}

// Session 单次请求的脱敏还原会话（关联内存 Vault，支持多轮上下文中的全部已知占位符）
type Session struct {
	restoreEnabled bool
	local          map[string]string // 本次请求新产生的映射（试一试预览不污染全局 Vault）
	vault          *userVault        // 线上请求共享用户内存 Vault（含前几轮历史占位符）
}

// Active 当前会话是否需要执行响应还原
func (s *Session) Active() bool {
	if s == nil || !s.restoreEnabled {
		return false
	}
	if len(s.local) > 0 {
		return true
	}
	return s.vault != nil && s.vault.size() > 0
}

func (s *Session) lookup(placeholder string) (string, bool) {
	if s == nil {
		return "", false
	}
	if v, ok := s.local[placeholder]; ok {
		return v, true
	}
	if s.vault != nil {
		return s.vault.lookup(placeholder)
	}
	return "", false
}

// ProcessRequestBody 按用户已保存的隐私策略对请求 JSON 执行 L2 增强保护 + L3 内容保护。
// Fail-Closed 单点决策：策略解析/编译异常或 body 非法时返回 error（上层应返回 503，
// 绝不放行未脱敏明文）；block 命中时返回 BlockError（errors.Is(err, ErrBlocked) 判定，
// 上层应返回 400）。默认 v2 全关闭态原样透传，不触发任何错误。
func (e *Engine) ProcessRequestBody(userID int64, protocol, model string, rawBody []byte, headersStripped int) (*ProcessResult, error) {
	cp, err := e.getCompiled(userID)
	if err != nil {
		return nil, fmt.Errorf("隐私保护引擎异常: %w", err)
	}
	res, err := e.processBodyWithCompiled(userID, cp, rawBody, false)
	if err != nil {
		return nil, err
	}
	// 记录观测摘要（不含任何敏感明文）
	e.RecordEvent(userID, PrivacyEvent{
		Protocol:          protocol,
		Model:             model,
		Action:            res.Action,
		HeadersStripped:   headersStripped,
		MetadataChanges:   res.MetadataChanges,
		SystemEnvStripped: res.SystemEnvStripped,
		ImageMetaStripped: res.ImageMetaStripped,
		TotalMatches:      res.TotalMatches,
		Matches:           res.Matches,
	})
	if res.Blocked {
		// Fail-Closed 单点决策：block 命中统一转为阻断错误，relay 仅按错误类型翻译状态码
		return res, &BlockError{Reason: res.BlockReason}
	}
	return res, nil
}

// TestPreview 「试一试」预览接口：用临时策略（不写入全局 Vault、不记入观测日志）
// 演练 L2/L3 清洗脱敏与响应还原效果
func (e *Engine) TestPreview(userID int64, p Policy, rawText string, isJSON bool) (*PreviewResult, error) {
	if err := p.ValidateAndNormalize(); err != nil {
		return nil, err
	}
	cp, err := compilePolicy(p)
	if err != nil {
		return nil, err
	}
	if isJSON {
		res, err := e.processBodyWithCompiled(userID, cp, []byte(rawText), true)
		if err != nil {
			return nil, err
		}
		restored := string(res.Body)
		if res.Session != nil && res.Session.Active() {
			restored = string(res.Session.RestoreBody(res.Body, "application/json"))
		}
		return &PreviewResult{
			Output:            string(res.Body),
			Restored:          restored,
			Blocked:           res.Blocked,
			BlockReason:       res.BlockReason,
			Action:            res.Action,
			MetadataChanges:   res.MetadataChanges,
			SystemEnvStripped: res.SystemEnvStripped,
			ImageMetaStripped: res.ImageMetaStripped,
			Matches:           res.Matches,
			TotalMatches:      res.TotalMatches,
		}, nil
	}
	// 纯文本试一试
	rc := e.newRedactor(userID, cp, true)
	out := rc.redactString(rawText)
	matches, total := rc.summaries()
	blocked := cp.policy.Content.Enabled && cp.policy.Content.Action == ActionBlock && total > 0
	finalOut := rawText
	if cp.policy.Content.Enabled && cp.policy.Content.Action == ActionRedact {
		finalOut = out
	}
	sess := &Session{
		restoreEnabled: cp.policy.Content.Enabled && cp.policy.Content.Action == ActionRedact && cp.policy.Content.RestoreResponse,
		local:          rc.localMap,
	}
	restored := finalOut
	if sess.Active() {
		restored = sess.RestoreText(finalOut)
	}
	return &PreviewResult{
		Output:       finalOut,
		Restored:     restored,
		Blocked:      blocked,
		BlockReason:  blockMessage(matches),
		Action:       cp.policy.Content.Action,
		Matches:      matches,
		TotalMatches: total,
	}, nil
}

// PreviewResult 「试一试」返回结构
type PreviewResult struct {
	Output      string `json:"output"`
	Restored    string `json:"restored"`
	Blocked     bool   `json:"blocked"`
	BlockReason string `json:"blockReason,omitempty"`
	Action      string `json:"action"`
	MetadataChanges
	SystemEnvStripped int            `json:"systemEnvStripped"`
	ImageMetaStripped int            `json:"imageMetaStripped"`
	Matches           []MatchSummary `json:"matches,omitempty"`
	TotalMatches      int            `json:"totalMatches"`
}

func (e *Engine) processBodyWithCompiled(userID int64, cp *compiledPolicy, rawBody []byte, dryRun bool) (*ProcessResult, error) {
	enhOn := cp.policy.Enhanced.Enabled
	contentOn := cp.policy.Content.Enabled
	if !enhOn && !contentOn {
		return &ProcessResult{Body: rawBody, Action: "clean"}, nil
	}
	var root map[string]any
	if err := jsonx.Decode(rawBody, &root); err != nil {
		// 非 JSON 对象（罕见）但已开启脱敏：Fail-Closed 拒绝放行
		return nil, fmt.Errorf("隐私保护要求合法 JSON 请求体: %w", err)
	}

	res := &ProcessResult{
		Body:   rawBody,
		Action: "clean",
	}

	// L2 增强保护
	if enh := cp.policy.Enhanced; enhOn {
		if enh.StripMetadata {
			res.MetadataChanges = e.cleanMetadata(userID, root, enh.PreservePromptCacheKey)
		}
		if enh.StripSystemEnv {
			preserveWorkdir := contentOn && cp.policy.Content.Paths && cp.policy.Content.Action == ActionRedact
			res.SystemEnvStripped = stripSystemEnvironment(root, preserveWorkdir)
		}
		if enh.StripImageMeta {
			res.ImageMetaStripped = stripImagesMetadata(root)
		}
		res.Modified = res.MetadataCount() > 0 || res.SystemEnvStripped > 0 || res.ImageMetaStripped > 0
	}

	// L3 内容保护
	if contentOn {
		rc := e.newRedactor(userID, cp, dryRun)
		applyReplace := cp.policy.Content.Action == ActionRedact
		changed := rc.walkValue(root, "", applyReplace)
		matches, total := rc.summaries()
		res.Matches = matches
		res.TotalMatches = total
		if total > 0 {
			res.Action = cp.policy.Content.Action
		}
		if total > 0 && cp.policy.Content.Action == ActionBlock {
			res.Blocked = true
			res.BlockReason = blockMessage(matches)
			return res, nil
		}
		if changed && applyReplace {
			res.Modified = true
		}
		if applyReplace && cp.policy.Content.RestoreResponse {
			var vault *userVault
			if !dryRun {
				vault = e.getVault(userID)
			}
			res.Session = &Session{
				restoreEnabled: true,
				local:          rc.localMap,
				vault:          vault,
			}
		}
	}

	if res.Modified {
		encoded, err := json.Marshal(root)
		if err != nil {
			return nil, fmt.Errorf("脱敏后重新序列化请求体失败: %w", err)
		}
		res.Body = encoded
	}
	return res, nil
}

func blockMessage(matches []MatchSummary) string {
	if len(matches) == 0 {
		return ""
	}
	seen := map[string]bool{}
	var cats []string
	for _, m := range matches {
		if !seen[m.Category] {
			seen[m.Category] = true
			cats = append(cats, m.Category)
		}
	}
	return fmt.Sprintf("请求包含敏感内容（%s），已被隐私保护策略拦截", strings.Join(cats, "、"))
}

// ---------- 核心脱敏执行器 ----------

type redactor struct {
	userID   int64
	secret   string
	cp       *compiledPolicy
	dryRun   bool
	vault    *userVault
	localMap map[string]string        // placeholder → original
	counts   map[string]*MatchSummary // placeholder → summary
	order    []string
}

func (e *Engine) newRedactor(userID int64, cp *compiledPolicy, dryRun bool) *redactor {
	var v *userVault
	if !dryRun {
		v = e.getVault(userID)
	}
	return &redactor{
		userID:   userID,
		secret:   e.secret,
		cp:       cp,
		dryRun:   dryRun,
		vault:    v,
		localMap: map[string]string{},
		counts:   map[string]*MatchSummary{},
	}
}

func (r *redactor) summaries() ([]MatchSummary, int) {
	out := make([]MatchSummary, 0, len(r.order))
	total := 0
	for _, ph := range r.order {
		m := r.counts[ph]
		out = append(out, *m)
		total += m.Count
	}
	return out, total
}

func (r *redactor) makePlaceholder(category, original string) string {
	mac := hmac.New(sha256.New, []byte(r.secret))
	fmt.Fprintf(mac, "privacy:%d:%s:%s", r.userID, category, original)
	tag := hex.EncodeToString(mac.Sum(nil))[:8]
	ph := fmt.Sprintf("{{%s_%s}}", category, tag)
	r.localMap[ph] = original
	if r.vault != nil {
		r.vault.put(ph, original)
	}
	if s, ok := r.counts[ph]; ok {
		s.Count++
	} else {
		r.counts[ph] = &MatchSummary{
			Category:    category,
			Placeholder: ph,
			Length:      len([]rune(original)),
			Preview:     safePreview(original),
			Count:       1,
		}
		r.order = append(r.order, ph)
	}
	return ph
}

func (r *redactor) isExempt(val string) bool {
	if val == "" || placeholderRe.MatchString(val) || strings.Contains(val, "{{") {
		return true
	}
	if r.cp.neverMaskSet[val] {
		return true
	}
	for _, sub := range r.cp.neverMaskSubs {
		if strings.Contains(val, sub) {
			return true
		}
	}
	return false
}

func (r *redactor) walkValue(v any, key string, applyReplace bool) bool {
	changed := false
	switch x := v.(type) {
	case map[string]any:
		// 跳过 Anthropic thinking / redacted_thinking 块，绝不破坏签名
		if t, ok := x["type"].(string); ok && (t == "thinking" || t == "redacted_thinking") {
			return false
		}
		for k, val := range x {
			if skipJSONKeys[k] {
				continue
			}
			if s, ok := val.(string); ok {
				if s == "" || strings.HasPrefix(s, "data:image/") {
					continue
				}
				out := r.redactString(s)
				if out != s {
					if applyReplace {
						x[k] = out
					}
					changed = true
				}
				continue
			}
			if r.walkValue(val, k, applyReplace) {
				changed = true
			}
		}
	case []any:
		for i, item := range x {
			if s, ok := item.(string); ok {
				if s == "" || strings.HasPrefix(s, "data:image/") {
					continue
				}
				out := r.redactString(s)
				if out != s {
					if applyReplace {
						x[i] = out
					}
					changed = true
				}
				continue
			}
			if r.walkValue(item, key, applyReplace) {
				changed = true
			}
		}
	}
	return changed
}

// redactString 按规则优先级顺序对一段文本执行脱敏
func (r *redactor) redactString(text string) string {
	if text == "" {
		return text
	}
	c := r.cp.policy.Content
	out := text

	// 1. 密钥与凭据（最高优先级，避免被后续通用规则切碎）
	if c.Secrets {
		out = r.replaceAll(out, rePrivateKey, "PRIVATE_KEY", nil)
		out = r.replaceAll(out, reDBURI, "DB_URI", nil)
		out = r.replaceAll(out, reAPIKey, "API_KEY", nil)
		out = r.replaceAll(out, reJWT, "JWT", nil)
		out = r.replaceSubmatch(out, reSecretAssign, 1, "SECRET", nil)
	}

	// 2. Git / SSH 私有仓库与连接地址（优先于普通邮箱/路径）
	if c.GitSSH {
		out = r.replaceAll(out, reGitSSH, "GIT_SSH", nil)
	}

	// 3. 用户自定义敏感词（长词优先，防短词截断长词）
	if len(c.CustomTerms) > 0 {
		terms := append([]string(nil), c.CustomTerms...)
		sort.Slice(terms, func(i, j int) bool { return len(terms[i]) > len(terms[j]) })
		for _, term := range terms {
			if term == "" || r.isExempt(term) || !strings.Contains(out, term) {
				continue
			}
			// 逐次替换并计次
			for strings.Contains(out, term) {
				ph := r.makePlaceholder("CUSTOM", term)
				out = strings.Replace(out, term, ph, 1)
			}
		}
	}

	// 4. 用户自定义正则规则
	for _, rule := range r.cp.customRules {
		out = r.replaceAll(out, rule.re, rule.category, nil)
	}

	// 5. 本机用户主目录路径前缀（/home/<user>、/Users/<user>、C:\Users\<user>）
	if c.Paths {
		out = r.replaceAll(out, reUnixHomePath, "HOME_PATH", nil)
		out = r.replaceAll(out, reWinHomePath, "HOME_PATH", nil)
	}

	// 6. 邮箱地址（豁免 example.com/.test/.invalid 等示例域名）
	if c.Emails {
		out = r.replaceAll(out, reEmail, "EMAIL", func(m string) bool {
			return !isExemptEmail(m)
		})
	}

	// 7. 主机/终端标识（alice@workstation 等无 TLD 的 user@host，绝不误伤邮箱）
	if c.HostIdent {
		out = r.replaceSubmatch(out, reHostIdent, 1, "HOST_ID", func(m string) bool {
			at := strings.IndexByte(m, '@')
			if at <= 0 {
				return false
			}
			host := strings.ToLower(m[at+1:])
			// 忽略常见装饰词或极短词
			return len(host) >= 3 && host != "latest" && host != "next" && host != "beta"
		})
	}

	// 8. 内部域名（默认后缀 + 用户自定义后缀）
	if c.InternalDomains {
		out = r.replaceAll(out, reInternalDomain, "INTERNAL_DOMAIN", nil)
		if r.cp.customDomainRe != nil {
			out = r.replaceAll(out, r.cp.customDomainRe, "INTERNAL_DOMAIN", nil)
		}
	}

	// 9. PII（手机号 / 身份证带校验码 / 银行卡带 Luhn 校验）
	if c.PII {
		out = r.replaceSubmatch(out, reCNIDCard, 1, "ID_CARD", isValidCNIDCard)
		out = r.replaceSubmatch(out, reCreditCard, 1, "CARD", isValidLuhnCard)
		out = r.replaceSubmatch(out, reCNPhone, 1, "PHONE", nil)
	}

	// 10. 公网 IPv4（可选，排除私有/回环/保留网段）
	if c.PublicIP {
		out = r.replaceSubmatch(out, reIPv4, 1, "PUBLIC_IP", isPublicIPv4)
	}

	return out
}

func (r *redactor) replaceAll(text string, re *regexp.Regexp, category string, check func(string) bool) string {
	return re.ReplaceAllStringFunc(text, func(m string) string {
		if r.isExempt(m) {
			return m
		}
		if check != nil && !check(m) {
			return m
		}
		return r.makePlaceholder(category, m)
	})
}

// replaceSubmatch 仅替换正则的第 groupIdx 个捕获组，保留周围边界字符或前缀键名
func (r *redactor) replaceSubmatch(text string, re *regexp.Regexp, groupIdx int, category string, check func(string) bool) string {
	locs := re.FindAllStringSubmatchIndex(text, -1)
	if len(locs) == 0 {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	last := 0
	for _, loc := range locs {
		if len(loc) <= groupIdx*2+1 {
			continue
		}
		gs, ge := loc[groupIdx*2], loc[groupIdx*2+1]
		if gs < 0 || ge <= gs || gs < last {
			continue
		}
		val := text[gs:ge]
		if r.isExempt(val) || (check != nil && !check(val)) {
			continue
		}
		b.WriteString(text[last:gs])
		b.WriteString(r.makePlaceholder(category, val))
		last = ge
	}
	if last == 0 {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
}

// ---------- 防误报校验器 ----------

func isExemptEmail(email string) bool {
	lower := strings.ToLower(email)
	at := strings.LastIndexByte(lower, '@')
	if at < 0 {
		return true
	}
	user, domain := lower[:at], lower[at+1:]
	if strings.HasPrefix(user, "noreply") || strings.HasPrefix(user, "no-reply") {
		return true
	}
	for _, ex := range exemptEmailDomains {
		if strings.HasPrefix(ex, ".") {
			if strings.HasSuffix(domain, ex) {
				return true
			}
		} else if domain == ex || strings.HasSuffix(domain, "."+ex) {
			return true
		}
	}
	return false
}

// isValidCNIDCard GB 11643-1999 18 位中国居民身份证校验码验证
func isValidCNIDCard(id string) bool {
	if len(id) != 18 {
		return false
	}
	weights := [17]int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2}
	checkChars := "10X98765432"
	sum := 0
	for i := 0; i < 17; i++ {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
		sum += int(id[i]-'0') * weights[i]
	}
	want := checkChars[sum%11]
	got := id[17]
	if got == 'x' {
		got = 'X'
	}
	return got == want
}

// isValidLuhnCard 银行卡号 Luhn 校验（13~19 位数字）
func isValidLuhnCard(raw string) bool {
	digits := make([]int, 0, 19)
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if ch >= '0' && ch <= '9' {
			digits = append(digits, int(ch-'0'))
		} else if ch != ' ' && ch != '-' {
			return false
		}
	}
	if len(digits) < 13 || len(digits) > 19 {
		return false
	}
	sum := 0
	alt := false
	for i := len(digits) - 1; i >= 0; i-- {
		d := digits[i]
		if alt {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
		alt = !alt
	}
	return sum%10 == 0
}

func isPublicIPv4(s string) bool {
	ip := net.ParseIP(s)
	if ip == nil {
		return false
	}
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	if v4.IsLoopback() || v4.IsPrivate() || v4.IsLinkLocalUnicast() || v4.IsLinkLocalMulticast() ||
		v4.IsMulticast() || v4.IsUnspecified() {
		return false
	}
	// 排除 CGNAT 100.64.0.0/10 与文档示例网段 192.0.2.0/24、198.51.100.0/24、203.0.113.0/24
	if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
		return false
	}
	if (v4[0] == 192 && v4[1] == 0 && v4[2] == 2) ||
		(v4[0] == 198 && v4[1] == 51 && v4[2] == 100) ||
		(v4[0] == 203 && v4[1] == 0 && v4[2] == 113) ||
		v4[0] >= 224 || v4[0] == 0 {
		return false
	}
	return true
}
