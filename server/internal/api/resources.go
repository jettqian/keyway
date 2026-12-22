package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"keyway/internal/chatgpt"
	"keyway/internal/claude"
	"keyway/internal/crypto"
	"keyway/internal/httpx"
	"keyway/internal/proxyman"
	"keyway/internal/store"
)

// ---------- 密钥池 ----------

func (s *Server) keyDTO(k *store.Key) gin.H {
	dto := gin.H{
		"id":            k.ID,
		"name":          k.Name,
		"note":          k.Note,
		"status":        k.Status,
		"kind":          k.Kind,
		"cooldownUntil": k.CooldownUntil,
		"createdAt":     k.CreatedAt,
	}
	if k.LastError != nil {
		dto["lastError"] = *k.LastError
	}
	// OAuth 账号密钥解出展示字段（不回显任何令牌明文）
	if k.Kind == store.KeyKindChatGPT {
		if b, err := chatgpt.DecryptBundle(s.Secret, k.ValueEnc); err == nil {
			dto["accountId"] = maskAccountID(b.AccountID)
			dto["plan"] = b.Plan
			dto["expiresAt"] = b.ExpiresAt
			if b.Email != "" {
				dto["email"] = b.Email
			}
		}
	} else if k.Kind == store.KeyKindClaude {
		if b, err := claude.DecryptBundle(s.Secret, k.ValueEnc); err == nil {
			dto["accountId"] = maskAccountID(b.AccountID)
			dto["plan"] = b.Plan
			dto["expiresAt"] = b.ExpiresAt
			if b.Email != "" {
				dto["email"] = b.Email
			}
		}
	}
	return dto
}

func maskAccountID(acct string) string {
	if len(acct) > 10 {
		return acct[:6] + "…" + acct[len(acct)-4:]
	}
	return acct
}

func (s *Server) handleListKeys(c *gin.Context) {
	var keys []store.Key
	s.Store.DB().Where("user_id = ? ORDER BY id", currentUser(c).ID).Find(&keys)
	out := make([]gin.H, 0, len(keys))
	for i := range keys {
		out = append(out, s.keyDTO(&keys[i]))
	}
	s.ok(c, gin.H{"keys": out})
}

func (s *Server) handleCreateKey(c *gin.Context) {
	var req struct {
		Name  string `json:"name"`
		Note  string `json:"note"`
		Value string `json:"value"`
	}
	if err := c.BindJSON(&req); err != nil || trimOrEmpty(req.Name) == "" || trimOrEmpty(req.Value) == "" {
		s.fail(c, http.StatusBadRequest, "名称与密钥值不能为空")
		return
	}
	enc, err := crypto.Encrypt(s.Secret, "key", []byte(req.Value))
	if err != nil {
		s.fail(c, http.StatusInternalServerError, "加密失败")
		return
	}
	k := store.Key{
		UserID: currentUser(c).ID, Name: trimOrEmpty(req.Name), ValueEnc: enc,
		Note: req.Note, Status: 1, CreatedAt: time.Now().Unix(),
	}
	if err := s.Store.DB().Create(&k).Error; err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			s.fail(c, http.StatusBadRequest, "同名密钥已存在")
			return
		}
		s.fail(c, http.StatusInternalServerError, "创建失败")
		return
	}
	s.ok(c, gin.H{"key": s.keyDTO(&k)})
}

func (s *Server) handleUpdateKey(c *gin.Context) {
	var req struct {
		Name  string `json:"name"`
		Note  string `json:"note"`
		Value string `json:"value"`
	}
	if err := c.BindJSON(&req); err != nil || trimOrEmpty(req.Name) == "" {
		s.fail(c, http.StatusBadRequest, "名称不能为空")
		return
	}
	k, ok := s.handleUpdateKeyEditGuard(c, trimOrEmpty(req.Value) != "")
	if !ok {
		return
	}
	updates := map[string]any{"name": trimOrEmpty(req.Name), "note": req.Note}
	if trimOrEmpty(req.Value) != "" {
		enc, err := crypto.Encrypt(s.Secret, "key", []byte(req.Value))
		if err != nil {
			s.fail(c, http.StatusInternalServerError, "加密失败")
			return
		}
		updates["value_enc"] = enc
		updates["cooldown_until"] = 0
		updates["last_error"] = nil
	}
	s.Store.DB().Model(k).Updates(updates)
	s.ok(c, gin.H{"key": s.keyDTO(k)})
}

func (s *Server) handleDeleteKey(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	res := s.Store.DB().Where("id = ? AND user_id = ?", id, currentUser(c).ID).Delete(&store.Key{})
	if res.RowsAffected == 0 {
		s.fail(c, http.StatusNotFound, "密钥不存在")
		return
	}
	s.ok(c, gin.H{})
}

// handleUpdateKeyStatus 启用/停用密钥（停用后不参与渠道轮换）
func (s *Server) handleUpdateKeyStatus(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	var req struct {
		Status int `json:"status"`
	}
	if err := c.BindJSON(&req); err != nil || (req.Status != 1 && req.Status != 2) {
		s.fail(c, http.StatusBadRequest, "status 须为 1（启用）或 2（停用）")
		return
	}
	res := s.Store.DB().Model(&store.Key{}).
		Where("id = ? AND user_id = ?", id, currentUser(c).ID).Update("status", req.Status)
	if res.RowsAffected == 0 {
		s.fail(c, http.StatusNotFound, "密钥不存在")
		return
	}
	s.ok(c, gin.H{})
}

// handleUpdateKeyEditGuard 提取本人密钥；chatgpt 密钥禁止改值（令牌由 OAuth 流程管理）
func (s *Server) handleUpdateKeyEditGuard(c *gin.Context, hasValue bool) (*store.Key, bool) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	var k store.Key
	if err := s.Store.DB().Where("id = ? AND user_id = ?", id, currentUser(c).ID).First(&k).Error; err != nil {
		s.fail(c, http.StatusNotFound, "密钥不存在")
		return nil, false
	}
	if hasValue && store.IsOAuthKey(k.Kind) {
		s.fail(c, http.StatusBadRequest, "账号登录型密钥不支持直接改值，请删除后重新登录或使用刷新")
		return nil, false
	}
	return &k, true
}

// handleListPublicProxies 返回已启用的公共代理摘要（不含明文 URL，供登录/刷新选出口）
func (s *Server) handleListPublicProxies(c *gin.Context) {
	if s.PM == nil {
		s.ok(c, gin.H{"proxies": []proxyman.PublicProxyInfo{}})
		return
	}
	s.ok(c, gin.H{"proxies": s.PM.ListPublic()})
}

// resolveOAuthClient 解析 OAuth 登录/刷新请求指定的出口代理：
// 优先 proxyUrl（自定义代理），其次 proxyId（公共代理池），缺省返回 nil（走默认客户端）
func (s *Server) resolveOAuthClient(proxyID int64, proxyURL string) (*http.Client, error) {
	raw := trimOrEmpty(proxyURL)
	if raw == "" && proxyID > 0 {
		if s.PM == nil {
			return nil, fmt.Errorf("公共代理池未初始化")
		}
		u, ok := s.PM.ResolvePublic(proxyID)
		if !ok {
			return nil, fmt.Errorf("所选公共代理不存在或已停用")
		}
		raw = u
	}
	if raw == "" {
		return nil, nil
	}
	return httpx.NewOAuthClient(raw, 30*time.Second)
}

// inferKeyProxyURL 查找绑定了 keyID 的用户渠道首选代理（手动刷新未显式指定代理时自动复用，
// 保持刷新与转发出口一致，且尊重渠道 proxy_policy）
func (s *Server) inferKeyProxyURL(userID, keyID int64) string {
	if s.PM == nil {
		return ""
	}
	var chans []store.Channel
	s.Store.DB().Where("user_id = ? AND enabled = 1", userID).Order("priority DESC, id").Find(&chans)
	for i := range chans {
		var ids []int64
		if json.Unmarshal([]byte(chans[i].KeyIDsJSON), &ids) != nil {
			continue
		}
		matched := false
		for _, id := range ids {
			if id == keyID {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		personal := ""
		if chans[i].ProxyURLEnc != nil {
			if plain, err := crypto.Decrypt(s.Secret, crypto.PurposeProxy, chans[i].ProxyURLEnc); err == nil {
				personal = string(plain)
			}
		}
		paths := s.PM.Paths(personal, chans[i].AllowPublicProxy == 1, chans[i].ProxyPolicy)
		for _, p := range paths {
			if p.ProxyURL != "" {
				return p.ProxyURL
			}
		}
	}
	return ""
}

// handleRefreshKey 手动刷新 OAuth 账号密钥令牌（支持 chatgpt 与 claude；可选代理参数）
func (s *Server) handleRefreshKey(c *gin.Context) {
	k, ok := s.loadOwnKey(c)
	if !ok {
		return
	}
	if !store.IsOAuthKey(k.Kind) {
		s.fail(c, http.StatusBadRequest, "仅账号登录型密钥（ChatGPT / Claude）支持刷新")
		return
	}
	var req struct {
		ProxyID  int64  `json:"proxyId"`
		ProxyURL string `json:"proxyUrl"`
	}
	if c.Request.Body != nil {
		_ = json.NewDecoder(io.LimitReader(c.Request.Body, 8<<10)).Decode(&req)
	}
	if req.ProxyID == 0 && trimOrEmpty(req.ProxyURL) == "" {
		req.ProxyURL = s.inferKeyProxyURL(currentUser(c).ID, k.ID)
	}
	cl, cerr := s.resolveOAuthClient(req.ProxyID, req.ProxyURL)
	if cerr != nil {
		s.fail(c, http.StatusBadRequest, cerr.Error())
		return
	}
	var err error
	switch k.Kind {
	case store.KeyKindChatGPT:
		if s.ChatGPT == nil {
			s.fail(c, http.StatusInternalServerError, "ChatGPT 令牌管理器未初始化")
			return
		}
		err = s.ChatGPT.RefreshNowWithClient(c.Request.Context(), k, cl)
	case store.KeyKindClaude:
		if s.Claude == nil {
			s.fail(c, http.StatusInternalServerError, "Claude 令牌管理器未初始化")
			return
		}
		err = s.Claude.RefreshNowWithClient(c.Request.Context(), k, cl)
	}
	if err != nil {
		s.fail(c, http.StatusBadGateway, err.Error())
		return
	}
	var fresh store.Key
	s.Store.DB().First(&fresh, k.ID)
	s.ok(c, gin.H{"key": s.keyDTO(&fresh)})
}

func (s *Server) loadOwnKey(c *gin.Context) (*store.Key, bool) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	var k store.Key
	if err := s.Store.DB().Where("id = ? AND user_id = ?", id, currentUser(c).ID).First(&k).Error; err != nil {
		s.fail(c, http.StatusNotFound, "密钥不存在")
		return nil, false
	}
	return &k, true
}

// handleChatGPTLoginStart 发起 ChatGPT 账号登录（PKCE 回调模式，备用）
func (s *Server) handleChatGPTLoginStart(c *gin.Context) {
	authURL, err := s.ChatGPT.StartLogin(currentUser(c).ID)
	if err != nil {
		s.fail(c, http.StatusInternalServerError, err.Error())
		return
	}
	s.ok(c, gin.H{"authUrl": authURL})
}

// handleChatGPTLoginComplete 粘贴回调地址完成登录并创建 kind=chatgpt 密钥
func (s *Server) handleChatGPTLoginComplete(c *gin.Context) {
	var req struct {
		CallbackURL string `json:"callbackUrl"`
		Name        string `json:"name"`
		ProxyID     int64  `json:"proxyId"`
		ProxyURL    string `json:"proxyUrl"`
	}
	if err := c.BindJSON(&req); err != nil || trimOrEmpty(req.CallbackURL) == "" {
		s.fail(c, http.StatusBadRequest, "缺少回调地址")
		return
	}
	cl, cerr := s.resolveOAuthClient(req.ProxyID, req.ProxyURL)
	if cerr != nil {
		s.fail(c, http.StatusBadRequest, cerr.Error())
		return
	}
	k, info, err := s.ChatGPT.CompleteLoginWithClient(c.Request.Context(), currentUser(c).ID, req.CallbackURL, trimOrEmpty(req.Name), cl)
	if err != nil {
		s.fail(c, http.StatusBadRequest, err.Error())
		return
	}
	s.ok(c, gin.H{"key": s.keyDTO(k), "account": info})
}

// handleChatGPTDeviceStart 发起 ChatGPT 设备码登录（推荐模式，无需 localhost 回调端口）
func (s *Server) handleChatGPTDeviceStart(c *gin.Context) {
	var req struct {
		ProxyID  int64  `json:"proxyId"`
		ProxyURL string `json:"proxyUrl"`
	}
	if c.Request.Body != nil {
		_ = json.NewDecoder(io.LimitReader(c.Request.Body, 8<<10)).Decode(&req)
	}
	cl, cerr := s.resolveOAuthClient(req.ProxyID, req.ProxyURL)
	if cerr != nil {
		s.fail(c, http.StatusBadRequest, cerr.Error())
		return
	}
	sess, err := s.ChatGPT.StartDeviceLogin(c.Request.Context(), currentUser(c).ID, cl)
	if err != nil {
		s.fail(c, http.StatusBadGateway, err.Error())
		return
	}
	s.ok(c, sess)
}

// handleChatGPTDevicePoll 轮询 ChatGPT 设备码授权状态；确认后自动落库 kind=chatgpt 密钥
func (s *Server) handleChatGPTDevicePoll(c *gin.Context) {
	var req struct {
		SessionID string `json:"sessionId"`
		Name      string `json:"name"`
		ProxyID   int64  `json:"proxyId"`
		ProxyURL  string `json:"proxyUrl"`
	}
	if err := c.BindJSON(&req); err != nil || trimOrEmpty(req.SessionID) == "" {
		s.fail(c, http.StatusBadRequest, "缺少设备会话标识")
		return
	}
	cl, cerr := s.resolveOAuthClient(req.ProxyID, req.ProxyURL)
	if cerr != nil {
		s.fail(c, http.StatusBadRequest, cerr.Error())
		return
	}
	res, err := s.ChatGPT.PollDeviceLogin(c.Request.Context(), currentUser(c).ID, trimOrEmpty(req.SessionID), trimOrEmpty(req.Name), cl)
	if err != nil {
		s.fail(c, http.StatusBadRequest, err.Error())
		return
	}
	out := gin.H{"status": res.Status}
	if res.Interval > 0 {
		out["interval"] = res.Interval
	}
	if res.Key != nil {
		out["key"] = s.keyDTO(res.Key)
	}
	if res.Account != nil {
		out["account"] = res.Account
	}
	s.ok(c, out)
}

// handleClaudeLoginStart 发起 Claude 账号远程授权码登录（PKCE + 官方回调展示页）
func (s *Server) handleClaudeLoginStart(c *gin.Context) {
	if s.Claude == nil {
		s.fail(c, http.StatusInternalServerError, "Claude 令牌管理器未初始化")
		return
	}
	authURL, err := s.Claude.StartLogin(currentUser(c).ID)
	if err != nil {
		s.fail(c, http.StatusInternalServerError, err.Error())
		return
	}
	s.ok(c, gin.H{"authUrl": authURL})
}

// handleClaudeLoginComplete 用 Anthropic 回调页展示的授权码完成登录并创建 kind=claude 密钥
func (s *Server) handleClaudeLoginComplete(c *gin.Context) {
	if s.Claude == nil {
		s.fail(c, http.StatusInternalServerError, "Claude 令牌管理器未初始化")
		return
	}
	var req struct {
		AuthCode string `json:"authCode"`
		Name     string `json:"name"`
		ProxyID  int64  `json:"proxyId"`
		ProxyURL string `json:"proxyUrl"`
	}
	if err := c.BindJSON(&req); err != nil || trimOrEmpty(req.AuthCode) == "" {
		s.fail(c, http.StatusBadRequest, "缺少授权码")
		return
	}
	cl, cerr := s.resolveOAuthClient(req.ProxyID, req.ProxyURL)
	if cerr != nil {
		s.fail(c, http.StatusBadRequest, cerr.Error())
		return
	}
	k, info, err := s.Claude.CompleteLoginWithClient(c.Request.Context(), currentUser(c).ID, req.AuthCode, trimOrEmpty(req.Name), cl)
	if err != nil {
		s.fail(c, http.StatusBadRequest, err.Error())
		return
	}
	s.ok(c, gin.H{"key": s.keyDTO(k), "account": info})
}

// ---------- 渠道 ----------

type channelInput struct {
	Name             string            `json:"name"`
	Type             string            `json:"type"`
	BaseURLs         []string          `json:"baseUrls"`
	KeyIDs           []int64           `json:"keyIds"`
	KeyStrategy      string            `json:"keyStrategy"`
	LineStrategy     string            `json:"lineStrategy"`
	ProxyURL         string            `json:"proxyUrl"`
	AllowPublicProxy bool              `json:"allowPublicProxy"`
	ProxyPolicy      string            `json:"proxyPolicy"` // auto | proxy_first | proxy_only
	Models           []string          `json:"models"`
	ModelMapping     map[string]string `json:"modelMapping"`
	ForwardMode      string            `json:"forwardMode"`
	Priority         int               `json:"priority"`
	PriceMultiplier  float64           `json:"priceMultiplier"`
	PricingMode      string            `json:"pricingMode"`
	CNYRatio         float64           `json:"cnyRatio"`
	IsDefault        bool              `json:"isDefault"`
	Enabled          bool              `json:"enabled"`
	// FromTemplateID 新建时可选：从预制模板快速开始（前端预填字段后提交，
	// 后端仅校验模板有效、自增 copy_count、记录来源标记，不干预字段值）
	FromTemplateID *int64 `json:"fromTemplateId"`
}

func (s *Server) validateChannel(in *channelInput) string {
	if trimOrEmpty(in.Name) == "" {
		return "名称不能为空"
	}
	if in.ForwardMode == "" {
		in.ForwardMode = "passthrough"
	}
	if in.ForwardMode != "passthrough" && in.ForwardMode != "convert" {
		return "转发模式必须为 passthrough 或 convert"
	}
	// 协议类型只在跨协议转换时才需要；透明转发沿用入站协议，无需选择
	if in.ForwardMode == "convert" && in.Type != "openai" && in.Type != "anthropic" {
		return "跨协议转换模式必须指定目标协议（openai 或 anthropic）"
	}
	if n := len(nonEmpty(in.BaseURLs)); n < 1 || n > 5 {
		return "线路数量须为 1~5"
	}
	// 启用中的渠道必须绑定密钥；草稿（停用）允许 0 把，便于先建后绑
	if in.Enabled {
		if len(in.KeyIDs) < 1 || len(in.KeyIDs) > 5 {
			return "启用中的渠道须绑定 1~5 把密钥（停用状态可作为草稿保存）"
		}
	} else if len(in.KeyIDs) > 5 {
		return "绑定密钥数量须为 0~5"
	}
	if in.KeyStrategy == "" {
		in.KeyStrategy = "ordered"
	}
	if in.LineStrategy == "" {
		in.LineStrategy = "auto"
	}
	in.ProxyPolicy = proxyman.NormalizeProxyPolicy(in.ProxyPolicy)
	if in.PricingMode == "" {
		in.PricingMode = "usd"
	}
	if in.PricingMode != "usd" && in.PricingMode != "cny_ratio" {
		return "计价模式须为 usd 或 cny_ratio"
	}
	if in.PriceMultiplier < 0 {
		return "价格倍率不能为负"
	}
	if in.PricingMode == "cny_ratio" && in.CNYRatio <= 0 {
		return "人民币渠道须填写换算比（$1 官方用量实收人民币金额）"
	}
	return ""
}

func (s *Server) applyChannelInput(ch *store.Channel, in *channelInput, copyFrom *int64) error {
	ch.Name = trimOrEmpty(in.Name)
	ch.Type = in.Type
	urls := nonEmpty(in.BaseURLs)
	ch.BaseURLsJSON = string(mustJSONStr(urls))
	if in.KeyIDs == nil {
		in.KeyIDs = []int64{}
	}
	ch.KeyIDsJSON = string(mustJSONStr(in.KeyIDs))
	ch.KeyStrategy = in.KeyStrategy
	ch.LineStrategy = in.LineStrategy
	ch.AllowPublicProxy = boolToInt(in.AllowPublicProxy)
	ch.ProxyPolicy = proxyman.NormalizeProxyPolicy(in.ProxyPolicy)
	ch.ModelsJSON = string(mustJSONStr(nonEmpty(in.Models)))
	ch.ModelMappingJSON = string(mustJSONStr(in.ModelMapping))
	ch.ForwardMode = in.ForwardMode
	ch.Priority = in.Priority
	if in.PriceMultiplier > 0 {
		ch.PriceMultiplier = in.PriceMultiplier
	} else {
		ch.PriceMultiplier = 1
	}
	if in.PricingMode == "cny_ratio" {
		ch.PricingMode = "cny_ratio"
		ch.CNYRatio = in.CNYRatio
	} else {
		ch.PricingMode = "usd"
		ch.CNYRatio = 0
	}
	ch.IsDefault = boolToInt(in.IsDefault)
	ch.Enabled = boolToInt(in.Enabled)
	if copyFrom != nil {
		ch.CopiedFromTemplateID = copyFrom
	}
	if trimOrEmpty(in.ProxyURL) != "" {
		enc, err := crypto.Encrypt(s.Secret, "proxy", []byte(in.ProxyURL))
		if err != nil {
			return err
		}
		ch.ProxyURLEnc = enc
	}
	return nil
}

func (s *Server) handleListChannels(c *gin.Context) {
	var chans []store.Channel
	s.Store.DB().Where("user_id = ? ORDER BY priority DESC, id", currentUser(c).ID).Find(&chans)
	out := make([]gin.H, 0, len(chans))
	for i := range chans {
		out = append(out, channelDTO(&chans[i]))
	}
	s.ok(c, gin.H{"channels": out})
}

func (s *Server) handleCreateChannel(c *gin.Context) {
	var in channelInput
	if err := c.BindJSON(&in); err != nil {
		s.fail(c, http.StatusBadRequest, "非法请求体")
		return
	}
	if msg := s.validateChannel(&in); msg != "" {
		s.fail(c, http.StatusBadRequest, msg)
		return
	}
	if msg := validatePersonalProxy(in.ProxyURL); msg != "" {
		s.fail(c, http.StatusBadRequest, msg)
		return
	}
	if msg := validateProxyOnly(in.ProxyPolicy, trimOrEmpty(in.ProxyURL) != "", in.AllowPublicProxy); msg != "" {
		s.fail(c, http.StatusBadRequest, msg)
		return
	}
	// 校验密钥归属
	if len(in.KeyIDs) > 0 && !s.ownsKeys(currentUser(c).ID, in.KeyIDs) {
		s.fail(c, http.StatusBadRequest, "包含不属于你的密钥")
		return
	}
	if msg := validateKeyBinding(s.keyKinds(in.KeyIDs), nonEmpty(in.BaseURLs)); msg != "" {
		s.fail(c, http.StatusBadRequest, msg)
		return
	}
	// 从模板开始：仅校验模板有效并记录来源，字段值以用户提交为准（前端预填模板配置）
	var tpl *store.ChannelTemplate
	if in.FromTemplateID != nil {
		var t store.ChannelTemplate
		if err := s.Store.DB().Where("id = ? AND enabled = 1", *in.FromTemplateID).First(&t).Error; err != nil {
			s.fail(c, http.StatusNotFound, "模板不存在或已停用")
			return
		}
		tpl = &t
	}
	ch := store.Channel{UserID: currentUser(c).ID, CreatedAt: time.Now().Unix()}
	if err := s.applyChannelInput(&ch, &in, in.FromTemplateID); err != nil {
		s.fail(c, http.StatusInternalServerError, "保存失败")
		return
	}
	if err := s.Store.DB().Create(&ch).Error; err != nil {
		s.fail(c, http.StatusInternalServerError, "创建失败")
		return
	}
	if tpl != nil {
		s.Store.DB().Model(tpl).UpdateColumn("copy_count", tpl.CopyCount+1)
	}
	if ch.IsDefault == 1 {
		s.clearOtherDefaults(ch.UserID, ch.ID)
	}
	s.ok(c, gin.H{"channel": channelDTO(&ch)})
}

func (s *Server) handleUpdateChannel(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	var ch store.Channel
	if err := s.Store.DB().Where("id = ? AND user_id = ?", id, currentUser(c).ID).First(&ch).Error; err != nil {
		s.fail(c, http.StatusNotFound, "渠道不存在")
		return
	}
	var in channelInput
	if err := c.BindJSON(&in); err != nil {
		s.fail(c, http.StatusBadRequest, "非法请求体")
		return
	}
	if msg := s.validateChannel(&in); msg != "" {
		s.fail(c, http.StatusBadRequest, msg)
		return
	}
	if msg := validatePersonalProxy(in.ProxyURL); msg != "" {
		s.fail(c, http.StatusBadRequest, msg)
		return
	}
	if msg := validateProxyOnly(in.ProxyPolicy, trimOrEmpty(in.ProxyURL) != "" || ch.ProxyURLEnc != nil, in.AllowPublicProxy); msg != "" {
		s.fail(c, http.StatusBadRequest, msg)
		return
	}
	if len(in.KeyIDs) > 0 && !s.ownsKeys(currentUser(c).ID, in.KeyIDs) {
		s.fail(c, http.StatusBadRequest, "包含不属于你的密钥")
		return
	}
	if msg := validateKeyBinding(s.keyKinds(in.KeyIDs), nonEmpty(in.BaseURLs)); msg != "" {
		s.fail(c, http.StatusBadRequest, msg)
		return
	}
	if err := s.applyChannelInput(&ch, &in, nil); err != nil {
		s.fail(c, http.StatusInternalServerError, "保存失败")
		return
	}
	var saveErr error
	if trimOrEmpty(in.ProxyURL) == "" {
		// 留空表示不变更
		saveErr = s.Store.DB().Model(&ch).Omit("proxy_url_enc").Updates(map[string]any{
			"name": ch.Name, "type": ch.Type, "base_urls_json": ch.BaseURLsJSON,
			"key_ids_json": ch.KeyIDsJSON, "key_strategy": ch.KeyStrategy, "line_strategy": ch.LineStrategy,
			"allow_public_proxy": ch.AllowPublicProxy, "proxy_policy": ch.ProxyPolicy,
			"models_json":        ch.ModelsJSON,
			"model_mapping_json": ch.ModelMappingJSON, "forward_mode": ch.ForwardMode, "priority": ch.Priority,
			"price_multiplier": ch.PriceMultiplier, "pricing_mode": ch.PricingMode, "cny_ratio": ch.CNYRatio,
			"is_default": ch.IsDefault, "enabled": ch.Enabled,
		}).Error
	} else {
		saveErr = s.Store.DB().Save(&ch).Error
	}
	if saveErr != nil {
		s.fail(c, http.StatusInternalServerError, "保存失败")
		return
	}
	if ch.IsDefault == 1 {
		s.clearOtherDefaults(ch.UserID, ch.ID)
	}
	// 改配后清理不再服务模型的熔断行（默认渠道承接任意模型，不清理）
	if ch.IsDefault != 1 {
		var models []string
		json.Unmarshal([]byte(ch.ModelsJSON), &models)
		s.Breaker.PruneModels(ch.ID, models)
	}
	s.ok(c, gin.H{"channel": channelDTO(&ch)})
}

func (s *Server) handleDeleteChannel(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	deleted, err := s.Store.DeleteChannel(c.Request.Context(), currentUser(c).ID, id)
	if err != nil {
		c.Error(err)
		s.fail(c, http.StatusInternalServerError, "删除渠道失败")
		return
	}
	if !deleted {
		s.fail(c, http.StatusNotFound, "渠道不存在")
		return
	}
	// 渠道已删：清理其熔断状态（行与内存计数），避免残留
	s.Breaker.Reset(id, "")
	s.ok(c, gin.H{})
}

// handleTestChannel 渠道连通性测试（线路×路径矩阵，FR-C2）
func (s *Server) handleTestChannel(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	var ch store.Channel
	if err := s.Store.DB().Where("id = ? AND user_id = ?", id, currentUser(c).ID).First(&ch).Error; err != nil {
		s.fail(c, http.StatusNotFound, "渠道不存在")
		return
	}
	results, err := s.Probe.ProbeChannel(&ch)
	if err != nil {
		s.fail(c, http.StatusBadRequest, err.Error())
		return
	}
	s.ok(c, gin.H{"results": results})
}

// handleTestKeys 逐密钥测试（FR-K6）
func (s *Server) handleTestKeys(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	var ch store.Channel
	if err := s.Store.DB().Where("id = ? AND user_id = ?", id, currentUser(c).ID).First(&ch).Error; err != nil {
		s.fail(c, http.StatusNotFound, "渠道不存在")
		return
	}
	results, err := s.Probe.ProbeKeys(&ch)
	if err != nil {
		s.fail(c, http.StatusBadRequest, err.Error())
		return
	}
	s.ok(c, gin.H{"results": results})
}

// ---------- 模板（用户侧只读）----------

func templateDTO(t *store.ChannelTemplate) gin.H {
	var urls, models []string
	json.Unmarshal([]byte(t.BaseURLsJSON), &urls)
	json.Unmarshal([]byte(t.ModelsJSON), &models)
	var mapping map[string]string
	json.Unmarshal([]byte(t.ModelMappingJSON), &mapping)
	return gin.H{
		"id": t.ID, "name": t.Name, "type": t.Type,
		"baseUrls": urls, "lineStrategy": t.LineStrategy,
		"models": models, "modelMapping": mapping,
		"priorityDefault":         t.PriorityDefault,
		"allowPublicProxyDefault": t.AllowPublicProxyDefault == 1,
		"note":                    t.Note, "enabled": t.Enabled == 1, "copyCount": t.CopyCount,
		"updatedAt": t.UpdatedAt,
	}
}

func (s *Server) handleListTemplates(c *gin.Context) {
	var tpls []store.ChannelTemplate
	s.Store.DB().Where("enabled = 1 ORDER BY id").Find(&tpls)
	out := make([]gin.H, 0, len(tpls))
	for i := range tpls {
		out = append(out, templateDTO(&tpls[i]))
	}
	s.ok(c, gin.H{"templates": out})
}

// ---------- 令牌 ----------

func tokenDTO(t *store.Token) gin.H {
	dto := gin.H{
		"id": t.ID, "name": t.Name, "keyPrefix": t.KeyPrefix,
		"channelIds": t.ChannelFilter(), "channelOrder": t.ChannelOrder(),
		"restricted": t.Restricted == 1,
		"revoked":    t.Revoked == 1, "createdAt": t.CreatedAt,
	}
	if t.ChannelID != nil {
		dto["channelId"] = *t.ChannelID
	}
	if t.ModelScope != nil {
		dto["modelScope"] = *t.ModelScope
	}
	if t.ExpiresAt != nil {
		dto["expiresAt"] = *t.ExpiresAt
	}
	return dto
}

func (s *Server) handleListTokens(c *gin.Context) {
	var tokens []store.Token
	s.Store.DB().Where("user_id = ? ORDER BY id DESC", currentUser(c).ID).Find(&tokens)
	out := make([]gin.H, 0, len(tokens))
	for i := range tokens {
		out = append(out, tokenDTO(&tokens[i]))
	}
	s.ok(c, gin.H{"tokens": out})
}

func (s *Server) handleCreateToken(c *gin.Context) {
	var req struct {
		Name       string  `json:"name"`
		ChannelID  *int64  `json:"channelId"`
		ChannelIDs []int64 `json:"channelIds"`
		ModelScope string  `json:"modelScope"`
		ExpiresAt  *int64  `json:"expiresAt"`
	}
	if err := c.BindJSON(&req); err != nil || trimOrEmpty(req.Name) == "" {
		s.fail(c, http.StatusBadRequest, "名称不能为空")
		return
	}
	// 渠道限定集合 = channelIds ∪ 旧 channelId；校验归属
	filter := req.ChannelIDs
	if req.ChannelID != nil {
		exists := false
		for _, id := range filter {
			if id == *req.ChannelID {
				exists = true
			}
		}
		if !exists {
			filter = append(filter, *req.ChannelID)
		}
	}
	if len(filter) > 20 {
		s.fail(c, http.StatusBadRequest, "限定渠道数量过多（≤20）")
		return
	}
	if len(filter) > 0 {
		var count int64
		s.Store.DB().Model(&store.Channel{}).
			Where("user_id = ? AND id IN ?", currentUser(c).ID, filter).Count(&count)
		if count != int64(len(filter)) {
			s.fail(c, http.StatusBadRequest, "包含不存在或不属于你的渠道")
			return
		}
	}
	plaintext, err := crypto.GenerateGatewayToken()
	if err != nil {
		s.fail(c, http.StatusInternalServerError, "生成令牌失败")
		return
	}
	enc, err := crypto.Encrypt(s.Secret, "token", []byte(plaintext))
	if err != nil {
		s.fail(c, http.StatusInternalServerError, "加密失败")
		return
	}
	// 创建时显式选择渠道 = 限定；留空 = 不限（面板首次调整时固化为限定）
	restricted := 0
	if len(filter) > 0 {
		restricted = 1
	}
	t := store.Token{
		UserID: currentUser(c).ID, Name: trimOrEmpty(req.Name),
		KeyEnc: enc, KeyPrefix: plaintext[:16], KeyHash: crypto.HashToken(plaintext),
		ChannelIDsJSON: string(mustJSONStr(filter)), ChannelOrderJSON: string(mustJSONStr(filter)),
		Restricted: restricted, CreatedAt: time.Now().Unix(),
	}
	if req.ModelScope != "" {
		t.ModelScope = &req.ModelScope
	}
	t.ExpiresAt = req.ExpiresAt
	if err := s.Store.DB().Create(&t).Error; err != nil {
		s.fail(c, http.StatusInternalServerError, "创建失败")
		return
	}
	s.ok(c, gin.H{"token": tokenDTO(&t), "plaintext": plaintext})
}

// handleRevokeToken 吊销令牌（保留记录可回看，立即失效）
func (s *Server) handleRevokeToken(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	res := s.Store.DB().Model(&store.Token{}).
		Where("id = ? AND user_id = ?", id, currentUser(c).ID).
		Update("revoked", 1)
	if res.Error != nil {
		s.fail(c, http.StatusInternalServerError, "吊销失败")
		return
	}
	if res.RowsAffected == 0 {
		s.fail(c, http.StatusNotFound, "令牌不存在")
		return
	}
	s.ok(c, gin.H{})
}

// handleDeleteToken 删除令牌记录（吊销后清理；记录删除后令牌自然失效）
func (s *Server) handleDeleteToken(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	res := s.Store.DB().Where("id = ? AND user_id = ?", id, currentUser(c).ID).Delete(&store.Token{})
	if res.Error != nil {
		s.fail(c, http.StatusInternalServerError, "删除失败")
		return
	}
	if res.RowsAffected == 0 {
		s.fail(c, http.StatusNotFound, "令牌不存在")
		return
	}
	s.ok(c, gin.H{})
}

// handleUpdateToken 更新令牌（名称 / 限定渠道集合；channelIds 为启用集合（顺序即路由
// 优先级），channelOrder 为面板配置顺序（含已关闭渠道，纯 UI）——二者分离，开关渠道
// 不再改变顺序）
func (s *Server) handleUpdateToken(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	var t store.Token
	if err := s.Store.DB().Where("id = ? AND user_id = ?", id, currentUser(c).ID).First(&t).Error; err != nil {
		s.fail(c, http.StatusNotFound, "令牌不存在")
		return
	}
	var req struct {
		Name         *string  `json:"name"`
		ChannelIDs   *[]int64 `json:"channelIds"`
		ChannelOrder *[]int64 `json:"channelOrder"`
		Restricted   *bool    `json:"restricted"`
	}
	if err := c.BindJSON(&req); err != nil {
		s.fail(c, http.StatusBadRequest, "非法请求体")
		return
	}
	uniqInt64 := func(filter []int64) []int64 {
		seen := map[int64]bool{}
		uniq := make([]int64, 0, len(filter))
		for _, cid := range filter {
			if cid > 0 && !seen[cid] {
				seen[cid] = true
				uniq = append(uniq, cid)
			}
		}
		return uniq
	}
	ownsAll := func(uniq []int64) bool {
		if len(uniq) == 0 {
			return true
		}
		var count int64
		s.Store.DB().Model(&store.Channel{}).
			Where("user_id = ? AND id IN ?", currentUser(c).ID, uniq).Count(&count)
		return count == int64(len(uniq))
	}
	updates := map[string]any{}
	if req.Name != nil {
		name := trimOrEmpty(*req.Name)
		if name == "" {
			s.fail(c, http.StatusBadRequest, "名称不能为空")
			return
		}
		updates["name"] = name
	}
	if req.ChannelIDs != nil {
		filter := *req.ChannelIDs
		if filter == nil {
			filter = []int64{}
		}
		uniq := uniqInt64(filter)
		if len(uniq) > 20 {
			s.fail(c, http.StatusBadRequest, "限定渠道数量过多（≤20）")
			return
		}
		if !ownsAll(uniq) {
			s.fail(c, http.StatusBadRequest, "包含不存在或不属于你的渠道")
			return
		}
		updates["channel_ids_json"] = string(mustJSONStr(uniq))
		// 更新集合时清除旧单渠道字段，避免两者合并产生歧义
		updates["channel_id"] = nil
	}
	if req.ChannelOrder != nil {
		order := *req.ChannelOrder
		if order == nil {
			order = []int64{}
		}
		uniq := uniqInt64(order)
		if len(uniq) > 20 {
			s.fail(c, http.StatusBadRequest, "限定渠道数量过多（≤20）")
			return
		}
		if !ownsAll(uniq) {
			s.fail(c, http.StatusBadRequest, "包含不存在或不属于你的渠道")
			return
		}
		updates["channel_order_json"] = string(mustJSONStr(uniq))
	}
	if req.Restricted != nil {
		// 限定标志与启用集合分离：restricted=1 + 空集合 = 限定范围内全部停用
		// （路由零候选）；restricted=0 = 不限（路由所有启用渠道）
		updates["restricted"] = *req.Restricted
	}
	if len(updates) > 0 {
		if err := s.Store.DB().Model(&t).Updates(updates).Error; err != nil {
			s.fail(c, http.StatusInternalServerError, "更新失败")
			return
		}
		if err := s.Store.DB().Where("id = ?", t.ID).First(&t).Error; err != nil {
			s.fail(c, http.StatusInternalServerError, "读取更新结果失败")
			return
		}
	}
	s.ok(c, gin.H{"token": tokenDTO(&t)})
}

// handleRevealToken 返回令牌所有者保存的完整令牌。
func (s *Server) handleRevealToken(c *gin.Context) {
	id, _ := strconv.ParseInt(c.Param("id"), 10, 64)
	var t store.Token
	if err := s.Store.DB().Where("id = ? AND user_id = ?", id, currentUser(c).ID).First(&t).Error; err != nil {
		s.fail(c, http.StatusNotFound, "令牌不存在")
		return
	}
	plaintext, err := crypto.Decrypt(s.Secret, "token", t.KeyEnc)
	if err != nil {
		s.fail(c, http.StatusInternalServerError, "令牌解密失败")
		return
	}
	s.ok(c, gin.H{"plaintext": string(plaintext)})
}

// ---------- 辅助 ----------

// keyKinds 查密钥类型（id → kind）；调用方已校验归属
func (s *Server) keyKinds(keyIDs []int64) map[int64]string {
	kinds := map[int64]string{}
	if len(keyIDs) == 0 {
		return kinds
	}
	var keys []store.Key
	s.Store.DB().Select("id, kind").Where("id IN ?", keyIDs).Find(&keys)
	for _, k := range keys {
		kinds[k.ID] = k.Kind
	}
	return kinds
}

// validateKeyBinding 渠道密钥绑定校验：OAuth 账号令牌（chatgpt / claude）可操作整个账号，
// 绑到第三方上游即外泄——含 OAuth 密钥的渠道全部线路必须指向对应官方后端；且不得与常规 API 密钥
// 或其他类型 OAuth 密钥混绑（端点与鉴权头互不兼容）
func validateKeyBinding(kinds map[int64]string, baseURLs []string) string {
	chatgptN, claudeN := 0, 0
	for _, kind := range kinds {
		switch kind {
		case store.KeyKindChatGPT:
			chatgptN++
		case store.KeyKindClaude:
			claudeN++
		}
	}
	if chatgptN > 0 {
		if chatgptN != len(kinds) {
			return "ChatGPT 账号密钥不能与常规 API 密钥绑定在同一渠道（亦不可与其他类型密钥混绑）"
		}
		for _, u := range baseURLs {
			if !chatgpt.IsBackendURL(u) {
				return "绑定 ChatGPT 账号密钥的渠道，线路只能是 ChatGPT 后端（https://chatgpt.com/backend-api/codex），当前含：" + u
			}
		}
	}
	if claudeN > 0 {
		if claudeN != len(kinds) {
			return "Claude 账号密钥不能与常规 API 密钥绑定在同一渠道（亦不可与其他类型密钥混绑）"
		}
		for _, u := range baseURLs {
			if !claude.IsBackendURL(u) {
				return "绑定 Claude 账号密钥的渠道，线路只能是 Anthropic 官方后端（https://api.anthropic.com），当前含：" + u
			}
		}
	}
	return ""
}

func (s *Server) ownsKeys(userID int64, keyIDs []int64) bool {
	if len(keyIDs) == 0 {
		return false
	}
	var count int64
	s.Store.DB().Model(&store.Key{}).Where("user_id = ? AND id IN ?", userID, keyIDs).Count(&count)
	return count == int64(len(keyIDs))
}

// validateProxyOnly 仅代理策略要求渠道至少有一条代理路径（个人代理或公共代理），
// 否则 proxyman.Paths 返回空集合、渠道零可用路径
func validateProxyOnly(policy string, hasPersonalProxy, allowPublic bool) string {
	if proxyman.NormalizeProxyPolicy(policy) != proxyman.ProxyPolicyProxyOnly {
		return ""
	}
	if !hasPersonalProxy && !allowPublic {
		return "仅代理策略要求先配置个人代理或开启公共代理"
	}
	return ""
}

func validatePersonalProxy(raw string) string {
	raw = trimOrEmpty(raw)
	if raw == "" {
		return ""
	}
	if _, err := httpx.ParseProxyURL(raw); err != nil {
		return "个人代理地址无效: " + err.Error()
	}
	return ""
}

func (s *Server) clearOtherDefaults(userID, keepID int64) {
	s.Store.DB().Model(&store.Channel{}).
		Where("user_id = ? AND id != ? AND is_default = 1", userID, keepID).
		Update("is_default", 0)
}

func channelDTO(ch *store.Channel) gin.H {
	var urls, models []string
	var keyIDs []int64
	json.Unmarshal([]byte(ch.BaseURLsJSON), &urls)
	json.Unmarshal([]byte(ch.ModelsJSON), &models)
	json.Unmarshal([]byte(ch.KeyIDsJSON), &keyIDs)
	var mapping map[string]string
	json.Unmarshal([]byte(ch.ModelMappingJSON), &mapping)
	// 历史空配置可能存为 null；接口始终返回可遍历的集合。
	if urls == nil {
		urls = []string{}
	}
	if models == nil {
		models = []string{}
	}
	if keyIDs == nil {
		keyIDs = []int64{}
	}
	if mapping == nil {
		mapping = map[string]string{}
	}
	dto := gin.H{
		"id": ch.ID, "name": ch.Name, "type": ch.Type,
		"baseUrls": urls, "keyIds": keyIDs,
		"keyStrategy": ch.KeyStrategy, "lineStrategy": ch.LineStrategy,
		"hasPersonalProxy": ch.ProxyURLEnc != nil,
		"allowPublicProxy": ch.AllowPublicProxy == 1,
		"proxyPolicy":      proxyman.NormalizeProxyPolicy(ch.ProxyPolicy),
		"models":           models, "modelMapping": mapping,
		"forwardMode": ch.ForwardMode,
		"priority":    ch.Priority, "priceMultiplier": ch.PriceMultiplier,
		"pricingMode": ch.PricingMode, "cnyRatio": ch.CNYRatio,
		"isDefault": ch.IsDefault == 1,
		"enabled":   ch.Enabled == 1, "createdAt": ch.CreatedAt,
	}
	if ch.CopiedFromTemplateID != nil {
		dto["copiedFromTemplateId"] = *ch.CopiedFromTemplateID
	}
	if ch.LastError != nil {
		dto["lastError"] = *ch.LastError
	}
	return dto
}

func mustJSONStr(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func nonEmpty(list []string) []string {
	out := make([]string, 0, len(list))
	for _, s := range list {
		if trimOrEmpty(s) != "" {
			out = append(out, trimOrEmpty(s))
		}
	}
	return out
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
