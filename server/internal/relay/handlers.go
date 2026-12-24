package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"keyway/internal/chatgpt"
	"keyway/internal/claude"
	"keyway/internal/convert"
	"keyway/internal/httpx"
	"keyway/internal/jsonx"
	"keyway/internal/privacy"
	"keyway/internal/probe"
	"keyway/internal/routing"
	"keyway/internal/store"
	"keyway/internal/usage"
)

// ---------- OpenAI 入站 ----------

// HandleOpenAIChat POST /v1/chat/completions
func (s *Server) HandleOpenAIChat(c *gin.Context) {
	body := readBody(c, s.Cfg.BodyLimitMB)
	if body == nil {
		return
	}
	var req convert.OpenAIChatRequest
	if err := json.Unmarshal(body, &req); err != nil {
		respondOpenAIError(c, http.StatusBadRequest, "请求体不是合法的 OpenAI JSON："+err.Error())
		return
	}
	s.relay(c, "openai", req.Model, body, geminiEndpoint{})
}

// HandleOpenAIPassthrough POST /v1/completions、/v1/embeddings、/v1/images/generations（仅 openai 型渠道）
func (s *Server) HandleOpenAIPassthrough(path string) gin.HandlerFunc {
	return func(c *gin.Context) {
		body := readBody(c, s.Cfg.BodyLimitMB)
		if body == nil {
			return
		}
		var probe struct {
			Model string `json:"model"`
		}
		json.Unmarshal(body, &probe)
		if probe.Model == "" {
			respondOpenAIError(c, http.StatusBadRequest, "缺少 model 字段")
			return
		}
		call := relayCallFrom(c)
		// 三层隐私保护（L2 元数据/环境/图片 + L3 内容脱敏）
		body, privSess, forward, ok := s.applyPrivacyRequest(c, "openai", probe.Model, body)
		if !ok {
			return
		}
		matched, defaults, err := s.Routing.Resolve(call.user.ID, probe.Model, call.token.RouteFilter(), deref(call.token.ModelScope))
		if err != nil {
			respondOpenAIError(c, http.StatusInternalServerError, err.Error())
			return
		}
		// chatgpt / claude 后端均无本端点：只用常规 API 密钥；协议不兼容的渠道
		// 必然不会尝试，先剔除再算熔断视图（否则「唯一可用渠道熔断 + 其余渠道
		// 不兼容」会被误判为存在可用候选）
		var viable []*routing.ResolvedChannel
		for _, rc := range withoutOAuthKeys(append(matched, defaults...)) {
			if rc.Channel.ForwardMode == "convert" && rc.Channel.Type != "openai" {
				continue
			}
			viable = append(viable, rc)
		}
		pipe := &passthroughPipe{s: s, c: c, path: path, body: body, forward: forward, privSess: privSess, sendBody: map[int64][]byte{}}
		s.runRelay(call, pipe, viable, probe.Model)
	}
}

// passthroughPipe completions/embeddings/images 透传管线 adapter：非流式、
// 耗尽不透传上游错误体（固定文案收尾）；失败切换与熔断记账由 runRelay 统一承担
type passthroughPipe struct {
	s        *Server
	c        *gin.Context
	path     string
	body     []byte
	forward  *http.Request
	privSess *privacy.Session
	sendBody map[int64][]byte // 渠道 → 模型映射后的请求体缓存（同渠道密钥复用）
}

func (p *passthroughPipe) Inbound() string                           { return "openai" }
func (p *passthroughPipe) StreamWanted() bool                        { return false }
func (p *passthroughPipe) WantsStream(*attempt, *http.Response) bool { return false }
func (p *passthroughPipe) StreamDialect(*attempt) streamDialect      { return dialectChat }
func (p *passthroughPipe) PromptEst() int                            { return 0 }
func (p *passthroughPipe) ExhaustedPassthrough() bool                { return false }
func (p *passthroughPipe) ExhaustedMessage() string {
	return "无可用上游（completions/embeddings/images 仅支持 openai 型渠道）"
}

func (p *passthroughPipe) BuildRequest(a *attempt, upstreamModel string) (*upstreamRequest, error) {
	sendBody, ok := p.sendBody[a.rc.Channel.ID]
	if !ok {
		m := map[string]any{}
		if err := jsonx.Decode(p.body, &m); err != nil {
			return nil, fmt.Errorf("非法 JSON: %w", err)
		}
		m["model"] = upstreamModel
		sendBody, _ = json.Marshal(m)
		p.sendBody[a.rc.Channel.ID] = sendBody
	}
	a.protocol = "openai"
	a.request = p.forward
	return &upstreamRequest{url: httpx.UpstreamEndpoint(a.lineURL, p.path), body: sendBody}, nil
}

func (p *passthroughPipe) WriteBodyFinal(_ *attempt, _ *upstreamRequest, resp *http.Response, _ time.Time) relayFinal {
	passthroughResponse(p.c, resp, p.privSess)
	return relayFinal{}
}

func (p *passthroughPipe) WriteStreamFinal(_ *attempt, _ *upstreamRequest, _ *http.Response, _ time.Time) (relayFinal, streamFate, string, bool) {
	// WantsStream 恒为 false，不会被调用
	return relayFinal{}, fateAborted, "透传管线不支持流式", false
}

// HandleOpenAIResponses POST /v1/responses（OpenAI Responses API，Codex 默认协议）
// 仅 openai 型渠道：模型名映射后透传到上游 /responses；流式逐块回写。
// 失败切换与熔断记账由 runRelay 统一承担：网络错误/5xx 换线路组合，
// 401/402/403/429 换 key（429/402 冷却）
func (s *Server) HandleOpenAIResponses(c *gin.Context) {
	body := readBody(c, s.Cfg.BodyLimitMB)
	if body == nil {
		return
	}
	var probe struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if err := json.Unmarshal(body, &probe); err != nil {
		respondOpenAIError(c, http.StatusBadRequest, "请求体不是合法的 OpenAI JSON："+err.Error())
		return
	}
	if probe.Model == "" {
		respondOpenAIError(c, http.StatusBadRequest, "缺少 model 字段")
		return
	}
	call := relayCallFrom(c)
	// 三层隐私保护（L2 元数据/环境/图片 + L3 内容脱敏）
	body, privSess, forward, ok := s.applyPrivacyRequest(c, "openai", probe.Model, body)
	if !ok {
		return
	}
	call.effort = reasoningEffortOf("openai", body)
	matched, defaults, err := s.Routing.Resolve(call.user.ID, probe.Model, call.token.RouteFilter(), deref(call.token.ModelScope))
	if err != nil {
		respondOpenAIError(c, http.StatusInternalServerError, err.Error())
		return
	}
	if len(matched) == 0 && len(defaults) == 0 {
		respondOpenAIError(c, http.StatusNotFound,
			fmt.Sprintf("model %s 未命中任何渠道，请到控制台配置或设置默认渠道", probe.Model))
		return
	}
	// 协议不兼容的渠道必然不会尝试，先剔除再算熔断视图（同 completions 管线）：
	// chatgpt 后端仅支持 /responses；claude 后端仅支持 Anthropic /messages，在此剔除
	var viable []*routing.ResolvedChannel
	for _, rc := range withoutClaudeKeys(append(matched, defaults...)) {
		if rc.Channel.ForwardMode == "convert" && rc.Channel.Type != "openai" {
			continue
		}
		viable = append(viable, rc)
	}
	pipe := &responsesPipe{s: s, c: c, body: body, forward: forward, stream: probe.Stream, privSess: privSess,
		decoded: map[int64]map[string]any{}, sendBody: map[int64][]byte{}, chatgptBody: map[int64][]byte{}}
	s.runRelay(call, pipe, viable, probe.Model)
}

// responsesPipe OpenAI Responses 管线 adapter（chatgpt 密钥的出站形态见
// BuildRequest，FR-K11）；失败切换与熔断记账由 runRelay 统一承担
type responsesPipe struct {
	s           *Server
	c           *gin.Context
	body        []byte
	forward     *http.Request
	stream      bool
	privSess    *privacy.Session
	decoded     map[int64]map[string]any // 渠道 → 解码后的请求体（含映射后的模型名）
	sendBody    map[int64][]byte         // 渠道 → 序列化请求体（常规密钥）
	chatgptBody map[int64][]byte         // 渠道 → chatgpt 规范化请求体（按需生成，同渠道复用）
}

func (p *responsesPipe) Inbound() string                           { return "openai" }
func (p *responsesPipe) StreamWanted() bool                        { return p.stream }
func (p *responsesPipe) WantsStream(*attempt, *http.Response) bool { return p.stream }
func (p *responsesPipe) StreamDialect(*attempt) streamDialect      { return dialectResponses }
func (p *responsesPipe) PromptEst() int                            { return 0 }
func (p *responsesPipe) ExhaustedPassthrough() bool                { return true }
func (p *responsesPipe) ExhaustedMessage() string {
	return "全部上游不可达（responses 仅支持 openai 型渠道）"
}

func (p *responsesPipe) BuildRequest(a *attempt, upstreamModel string) (*upstreamRequest, error) {
	a.protocol = "openai"
	a.request = p.forward
	chID := a.rc.Channel.ID
	m, ok := p.decoded[chID]
	if !ok {
		m = map[string]any{}
		if e := jsonx.Decode(p.body, &m); e != nil {
			return nil, fmt.Errorf("非法 JSON: %w", e)
		}
		m["model"] = upstreamModel
		p.decoded[chID] = m
	}
	sendBody, ok := p.sendBody[chID]
	if !ok {
		sendBody, _ = json.Marshal(m)
		p.sendBody[chID] = sendBody
	}
	// 按密钥决定出站形态：chatgpt 后端端点无 /v1 段（纯追加拼接 /codex/responses），
	// 请求体需规范化（store:false、input 数组，FR-K11）；常规密钥维持 /v1 拼接
	endpoint := httpx.UpstreamEndpoint(a.lineURL, "/responses")
	if a.key.Kind == store.KeyKindChatGPT {
		endpoint = httpx.UpstreamEndpointBare(a.lineURL, "/responses")
		if cb, ok := p.chatgptBody[chID]; ok {
			sendBody = cb
		} else {
			cm := maps.Clone(m)
			chatgpt.PrepareRequest(cm)
			sendBody, _ = json.Marshal(cm)
			p.chatgptBody[chID] = sendBody
		}
	}
	return &upstreamRequest{url: endpoint, body: sendBody}, nil
}

func (p *responsesPipe) WriteBodyFinal(a *attempt, _ *upstreamRequest, resp *http.Response, reqStart time.Time) relayFinal {
	u, ttft, total := p.s.bodyResponse(p.c, *a, "openai", resp, reqStart, 0, p.privSess)
	return relayFinal{usage: u, ttft: ttft, total: total}
}

func (p *responsesPipe) WriteStreamFinal(a *attempt, _ *upstreamRequest, resp *http.Response, reqStart time.Time) (relayFinal, streamFate, string, bool) {
	u, ttft, total, fate, summary, committed := p.s.streamResponse(p.c, *a, "openai", resp, reqStart, 0, dialectResponses, p.privSess)
	return relayFinal{usage: u, ttft: ttft, total: total}, fate, summary, committed
}

// passthroughResponse 原样回写上游响应（若开启内容保护则在响应侧换回占位符）
func passthroughResponse(c *gin.Context, resp *http.Response, privSess *privacy.Session) {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 100<<20))
	resp.Body.Close()
	ct := resp.Header.Get("Content-Type")
	if privSess != nil && privSess.Active() {
		body = privSess.RestoreBody(body, ct)
	}
	c.Data(resp.StatusCode, ct, body)
}

// isHTMLBlock 上游以密钥级状态码（401/402/403/429）返回 text/html：边缘防护
// 的拦截/质询页（如 Cloudflare managed challenge），与密钥无关——按线路问题
// 换组合，不记密钥错误（否则逐把密钥撞同一个质询，错误还会落到无辜的密钥上）
func isHTMLBlock(resp *http.Response) bool {
	return keyLevelStatus(resp.StatusCode) && strings.Contains(resp.Header.Get("Content-Type"), "text/html")
}

// htmlErrorSummary HTML 响应的失败摘要；endpoint 为日志中的端点标注（可空）
func htmlErrorSummary(resp *http.Response, endpoint string) string {
	if isHTMLBlock(resp) {
		return fmt.Sprintf("上游 %s返回 %d HTML（疑似边缘防护拦截/质询页）", endpoint, resp.StatusCode)
	}
	return fmt.Sprintf("上游 %s返回 HTML（端点不存在）", endpoint)
}

// isHTMLResponse 上游 2xx 却返回 text/html：多数为网关型上游的 SPA 回退
// （未知路径返回前端页面），说明请求的 API 端点在该线路不存在，应换组合重试
func isHTMLResponse(resp *http.Response) bool {
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false
	}
	return strings.Contains(resp.Header.Get("Content-Type"), "text/html")
}

// ---------- Anthropic 入站 ----------

// HandleAnthropicMessages POST /v1/messages
func (s *Server) HandleAnthropicMessages(c *gin.Context) {
	body := readBody(c, s.Cfg.BodyLimitMB)
	if body == nil {
		return
	}
	var req convert.AnthropicMessagesRequest
	if err := json.Unmarshal(body, &req); err != nil {
		respondAnthropicError(c, http.StatusBadRequest, "请求体不是合法的 Anthropic JSON："+err.Error())
		return
	}
	s.relay(c, "anthropic", req.Model, body, geminiEndpoint{})
}

// HandleAnthropicCountTokens POST /v1/messages/count_tokens（本地估算）
func (s *Server) HandleAnthropicCountTokens(c *gin.Context) {
	if _, _, ok := s.tokenUserOr401(c); !ok {
		return
	}
	body := readBody(c, s.Cfg.BodyLimitMB)
	if body == nil {
		return
	}
	var req convert.AnthropicMessagesRequest
	if err := json.Unmarshal(body, &req); err != nil {
		respondAnthropicError(c, http.StatusBadRequest, "非法 JSON："+err.Error())
		return
	}
	c.JSON(http.StatusOK, gin.H{"input_tokens": convert.EstimateTokens(&req)})
}

// HandleModels GET /v1/models（OpenAI / Anthropic 双格式）
func (s *Server) HandleModels(c *gin.Context) {
	token, user := ctxTokenUser(c)
	models, err := s.Routing.AllEnabledModels(user.ID, token.RouteFilter())
	if err != nil {
		respondOpenAIError(c, http.StatusInternalServerError, err.Error())
		return
	}
	if token.ModelScope != nil && *token.ModelScope != "" {
		models = filterByScope(models, *token.ModelScope)
	}
	if c.GetHeader("anthropic-version") != "" || strings.Contains(c.GetHeader("Accept"), "anthropic") {
		type anModel struct {
			ID          string `json:"id"`
			Type        string `json:"type"`
			DisplayName string `json:"display_name"`
		}
		data := make([]anModel, 0, len(models))
		for _, m := range models {
			data = append(data, anModel{ID: m, Type: "model", DisplayName: m})
		}
		c.JSON(http.StatusOK, gin.H{
			"data": data, "has_more": false,
			"first_id": firstOr(models, ""), "last_id": lastOr(models, ""),
		})
		return
	}
	type oiModel struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int64  `json:"created"`
		OwnedBy string `json:"owned_by"`
	}
	data := make([]oiModel, 0, len(models))
	for _, m := range models {
		data = append(data, oiModel{ID: m, Object: "model", Created: 1700000000, OwnedBy: "keyway"})
	}
	c.JSON(http.StatusOK, gin.H{"object": "list", "data": data})
}

// ---------- 核心管线 ----------

func (s *Server) relay(c *gin.Context, inbound, model string, rawBody []byte, gemini geminiEndpoint) {
	call := relayCallFrom(c)
	// 三层隐私保护（L2 元数据/环境/图片 + L3 内容脱敏；失败按 Fail-Closed 拦截返回 503）
	rawBody, privSess, forward, ok := s.applyPrivacyRequest(c, inbound, model, rawBody)
	if !ok {
		return
	}
	call.effort = reasoningEffortOf(inbound, rawBody)

	matched, defaults, err := s.Routing.Resolve(call.user.ID, model, call.token.RouteFilter(), deref(call.token.ModelScope))
	if err != nil {
		respondProtocolError(c, inbound, http.StatusInternalServerError, err.Error())
		return
	}
	// 剔除与当前出站协议不兼容的 OAuth 密钥：chatgpt 仅服务 /responses，claude 仅服务 anthropic 出站
	matched, defaults = filterForRelay(matched, inbound), filterForRelay(defaults, inbound)
	if inbound == "gemini" {
		matched, defaults = geminiChannels(matched), geminiChannels(defaults)
	}
	if len(matched) == 0 && len(defaults) == 0 {
		respondProtocolError(c, inbound, http.StatusNotFound,
			fmt.Sprintf("model %s 未命中任何渠道，请到控制台配置或设置默认渠道", model))
		return
	}

	pipe := &corePipe{s: s, c: c, inbound: inbound, rawBody: rawBody, forward: forward,
		gemini: gemini, stream: requestWantsStream(rawBody), privSess: privSess}
	if inbound == "gemini" {
		pipe.stream = gemini.stream()
	}
	s.runRelay(call, pipe, append(matched, defaults...), model)
}

// corePipe chat/anthropic/gemini 核心管线 adapter（协议转换见 BuildRequest →
// buildUpstreamRequest）；失败切换与熔断记账由 runRelay 统一承担
type corePipe struct {
	s        *Server
	c        *gin.Context
	inbound  string
	rawBody  []byte
	forward  *http.Request
	gemini   geminiEndpoint
	stream   bool
	privSess *privacy.Session
}

func (p *corePipe) Inbound() string            { return p.inbound }
func (p *corePipe) StreamWanted() bool         { return p.stream }
func (p *corePipe) ExhaustedPassthrough() bool { return true }
func (p *corePipe) ExhaustedMessage() string   { return "全部上游不可达" }

func (p *corePipe) BuildRequest(a *attempt, upstreamModel string) (*upstreamRequest, error) {
	a.protocol = p.inbound
	if a.rc.Channel.ForwardMode == "convert" {
		a.protocol = a.rc.Channel.Type
	}
	a.request = p.forward
	sendBody, targetURL, dropped, cross, err := p.s.buildUpstreamRequest(p.inbound, a.protocol, p.rawBody, *a, upstreamModel, p.gemini)
	if err != nil {
		return nil, err
	}
	return &upstreamRequest{url: targetURL, body: sendBody, dropped: dropped, crossProto: cross}, nil
}

// WantsStream gemini 入站 4xx 回落非流式（错误体以 JSON 形态透传）
func (p *corePipe) WantsStream(_ *attempt, resp *http.Response) bool {
	return p.stream && (p.inbound != "gemini" || resp.StatusCode < 400)
}

func (p *corePipe) StreamDialect(a *attempt) streamDialect {
	switch a.protocol {
	case "anthropic":
		return dialectAnthropic
	case "gemini":
		return dialectGemini
	default:
		return dialectChat
	}
}

func (p *corePipe) PromptEst() int { return estimateRequestTokens(p.inbound, p.rawBody) }

func (p *corePipe) WriteBodyFinal(a *attempt, pre *upstreamRequest, resp *http.Response, reqStart time.Time) relayFinal {
	if len(pre.dropped) > 0 {
		p.c.Header("X-Keyway-Dropped", strings.Join(pre.dropped, ","))
	}
	u, ttft, total := p.s.bodyResponse(p.c, *a, p.inbound, resp, reqStart, p.PromptEst(), p.privSess)
	return relayFinal{usage: u, ttft: ttft, total: total}
}

func (p *corePipe) WriteStreamFinal(a *attempt, pre *upstreamRequest, resp *http.Response, reqStart time.Time) (relayFinal, streamFate, string, bool) {
	if len(pre.dropped) > 0 {
		p.c.Header("X-Keyway-Dropped", strings.Join(pre.dropped, ","))
	}
	u, ttft, total, fate, summary, committed := p.s.streamResponse(p.c, *a, p.inbound, resp, reqStart, p.PromptEst(), p.StreamDialect(a), p.privSess)
	return relayFinal{usage: u, ttft: ttft, total: total}, fate, summary, committed
}

// ---------- relayCall：调用侧快照与编排核心的写出薄封装（A12） ----------

// relayCall 一次入站请求的调用侧快照（令牌/用户/日志溯源），从 gin.Context
// 提取一次后向编排核心传递（runRelay），使核心脱离 gin、可表驱动单测
type relayCall struct {
	token     *store.Token
	user      *store.User
	effort    string       // 请求解析出的推理强度（落库列 reasoning_effort）
	clientIP  string       // 入站来源 IP 快照
	userAgent string       // 入站 User-Agent 快照
	ginCtx    *gin.Context // 调用侧 gin 上下文（写出用；非 HTTP 调用时为 nil，写出 no-op）
}

// relayCallFrom 从 gin 请求上下文提取调用侧快照（token/用户/来源 IP/UA）；
// 来源信息由 tokenAuth 在隐私头清洗之前采集
func relayCallFrom(c *gin.Context) *relayCall {
	token, user := ctxTokenUser(c)
	call := &relayCall{token: token, user: user, ginCtx: c}
	if v, ok := c.Get(ctxClientIPKey); ok {
		if ip, ok := v.(string); ok {
			call.clientIP = ip
		}
	}
	if v, ok := c.Get(ctxUserAgentKey); ok {
		if ua, ok := v.(string); ok {
			call.userAgent = ua
		}
	}
	return call
}

// relayRespondError 协议错误响应（编排核心版：非 HTTP 调用时 no-op）
func (s *Server) relayRespondError(call *relayCall, pipe relayPipe, status int, msg string) {
	if call != nil && call.ginCtx != nil {
		respondProtocolError(call.ginCtx, pipe.Inbound(), status, msg)
	}
}

// relayRespondRaw 上游错误透传（编排核心版：末次失败快照，非 HTTP 调用时 no-op）
func (s *Server) relayRespondRaw(call *relayCall, pipe relayPipe, ex *relayExhaustion) {
	if call != nil && call.ginCtx != nil {
		respondRawOrConverted(call.ginCtx, pipe.Inbound(), ex.status, ex.body, ex.crossProto, ex.retryAfter, ex.src, ex.fused)
	}
}

// buildUpstreamRequest 按入站协议与渠道类型组装上游请求体
func (s *Server) buildUpstreamRequest(inbound, channelType string, rawBody []byte, a attempt, upstreamModel string, gemini geminiEndpoint) (sendBody []byte, targetURL string, dropped []string, crossConvert bool, err error) {
	if inbound == "gemini" {
		target, err := gemini.url(a.lineURL, upstreamModel)
		return rawBody, target, nil, false, err
	}
	if inbound == "openai" {
		if channelType == "openai" {
			m := map[string]any{}
			if e := jsonx.Decode(rawBody, &m); e != nil {
				return nil, "", nil, false, fmt.Errorf("非法 JSON: %w", e)
			}
			m["model"] = upstreamModel
			ensureIncludeUsage(m)
			sendBody, _ = json.Marshal(m)
			return sendBody, httpx.UpstreamEndpoint(a.lineURL, "/chat/completions"), nil, false, nil
		}
		var req convert.OpenAIChatRequest
		if e := json.Unmarshal(rawBody, &req); e != nil {
			return nil, "", nil, false, fmt.Errorf("非法 JSON: %w", e)
		}
		if req.N > 1 {
			return nil, "", nil, false, convert.ErrNNotSupported
		}
		an, dr, e := convert.OpenAIChatToAnthropic(&req)
		if e != nil {
			return nil, "", nil, false, e
		}
		an.Model = upstreamModel
		sendBody, _ = json.Marshal(an)
		return sendBody, httpx.UpstreamEndpoint(a.lineURL, "/messages"), dr, true, nil
	}
	// anthropic 入站
	if channelType == "anthropic" {
		m := map[string]any{}
		if e := jsonx.Decode(rawBody, &m); e != nil {
			return nil, "", nil, false, fmt.Errorf("非法 JSON: %w", e)
		}
		m["model"] = upstreamModel
		sendBody, _ = json.Marshal(m)
		target := appendAnthropicMessagesQuery(httpx.UpstreamEndpoint(a.lineURL, "/messages"), a.request)
		return sendBody, target, nil, false, nil
	}
	var req convert.AnthropicMessagesRequest
	if e := json.Unmarshal(rawBody, &req); e != nil {
		return nil, "", nil, false, fmt.Errorf("非法 JSON: %w", e)
	}
	oi, dr := convert.AnthropicToOpenAIChat(&req)
	oi.Model = upstreamModel
	sendBody, _ = json.Marshal(oi)
	return sendBody, httpx.UpstreamEndpoint(a.lineURL, "/chat/completions"), dr, true, nil
}

// appendAnthropicMessagesQuery 透传客户端请求 /v1/messages 时携带的查询参数
// （如 Claude Code 发送的 ?beta=true），跳过潜在凭据查询参数（key/api_key）。
func appendAnthropicMessagesQuery(targetURL string, req *http.Request) string {
	if req == nil || req.URL == nil || req.URL.RawQuery == "" {
		return targetURL
	}
	q := req.URL.Query()
	q.Del("key")
	q.Del("api_key")
	encoded := q.Encode()
	if encoded == "" {
		return targetURL
	}
	u, err := url.Parse(targetURL)
	if err != nil {
		if strings.Contains(targetURL, "?") {
			return targetURL + "&" + encoded
		}
		return targetURL + "?" + encoded
	}
	if u.RawQuery == "" {
		u.RawQuery = encoded
	} else {
		existing := u.Query()
		for k, vals := range q {
			existing[k] = vals
		}
		u.RawQuery = existing.Encode()
	}
	return u.String()
}

// ensureIncludeUsage 流式请求且未显式拒绝 usage 回传时注入 stream_options.include_usage，
// 让上游在末帧回带 usage（统计兜底，DESIGN §7.3）；客户端显式传 false 时尊重原值
func ensureIncludeUsage(m map[string]any) {
	stream, _ := m["stream"].(bool)
	if !stream {
		return
	}
	if so, ok := m["stream_options"].(map[string]any); ok {
		if inc, ok := so["include_usage"].(bool); ok && !inc {
			return
		}
		so["include_usage"] = true
		return
	}
	m["stream_options"] = map[string]any{"include_usage": true}
}

// errKeyUnavailable 密钥凭据当前不可用（chatgpt 令牌刷新失败/退避中、令牌拒绝发往
// 非 ChatGPT 后端）：属密钥维度问题，调用方换下一组合但不记渠道错误
var errKeyUnavailable = errors.New("密钥凭据不可用")

// sendUpstream 发送上游请求（含鉴权头、代理客户端、超时）；
// kind=chatgpt 密钥：只允许发往 ChatGPT 后端（防令牌外泄到第三方上游），解析
// 当前有效 access_token（令牌刷新走本组合同一代理路径），附加 chatgpt-account-id
// 与 Codex 协议头（FR-K11）
func (s *Server) sendUpstream(a attempt, method, url string, sendBody []byte, stream bool) (*http.Response, string, error) {
	ctx := context.Background()
	if a.request != nil {
		ctx = a.request.Context()
	}
	var keyPlain, chatgptAccountID string
	var refreshClient *http.Client // OAuth 密钥的刷新客户端（直连 = 管理器默认）
	isChatGPTKey := a.key.Kind == store.KeyKindChatGPT
	isClaudeKey := a.key.Kind == store.KeyKindClaude
	if isChatGPTKey {
		if !chatgpt.IsBackendURL(url) {
			return nil, "", fmt.Errorf("%w：%v（拒绝发往 %s）", errKeyUnavailable, chatgpt.ErrNotBackendURL, shortURL(url))
		}
		if s.ChatGPT == nil {
			return nil, "", fmt.Errorf("%w：令牌管理器未初始化", errKeyUnavailable)
		}
		if a.proxyURL != "" {
			c, err := s.getClient(a.proxyURL)
			if err != nil {
				return nil, "", err
			}
			refreshClient = c
		}
		token, accountID, ferr := s.ChatGPT.EnsureFresh(ctx, a.key, refreshClient)
		if ferr != nil {
			return nil, "", fmt.Errorf("%w：获取 ChatGPT 有效令牌失败: %v", errKeyUnavailable, ferr)
		}
		keyPlain, chatgptAccountID = token, accountID
	} else if isClaudeKey {
		if !claude.IsBackendURL(url) {
			return nil, "", fmt.Errorf("%w：%v（拒绝发往 %s）", errKeyUnavailable, claude.ErrNotBackendURL, shortURL(url))
		}
		if s.Claude == nil {
			return nil, "", fmt.Errorf("%w：Claude 令牌管理器未初始化", errKeyUnavailable)
		}
		if a.proxyURL != "" {
			c, err := s.getClient(a.proxyURL)
			if err != nil {
				return nil, "", err
			}
			refreshClient = c
		}
		token, ferr := s.Claude.EnsureFresh(ctx, a.key, refreshClient)
		if ferr != nil {
			return nil, "", fmt.Errorf("%w：获取 Claude 有效令牌失败: %v", errKeyUnavailable, ferr)
		}
		keyPlain = token
	} else {
		plain, err := routing.DecodeKeyValue(s.Secret, a.key)
		if err != nil {
			return nil, "", err
		}
		keyPlain = plain
	}
	protocol := a.protocol
	if protocol == "" {
		protocol = a.rc.Channel.Type
	}
	buildReq := func(token string) (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(sendBody))
		if err != nil {
			return nil, err
		}
		if a.request != nil {
			if s.Privacy != nil {
				req.Header = a.request.Header.Clone()
			} else {
				copyForwardHeaders(req.Header, a.request.Header)
			}
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Del("Authorization")
		req.Header.Del("x-api-key")
		if isClaudeKey {
			claude.ApplyHeaders(req.Header, token)
		} else if protocol == "gemini" {
			req.Header.Set("x-goog-api-key", token)
		} else if protocol == "anthropic" {
			req.Header.Set("x-api-key", token)
			if req.Header.Get("anthropic-version") == "" {
				req.Header.Set("anthropic-version", "2023-06-01")
			}
		} else {
			req.Header.Del("anthropic-version")
			req.Header.Del("anthropic-beta")
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if stream {
			req.Header.Set("Accept", "text/event-stream")
		}
		if chatgptAccountID != "" {
			chatgpt.ApplyHeaders(req.Header, chatgptAccountID)
		}
		return req, nil
	}
	req, err := buildReq(keyPlain)
	if err != nil {
		return nil, "", err
	}
	client, err := s.getClient(a.proxyURL)
	if err != nil {
		return nil, "", err
	}
	if a.proxyID != 0 && a.rc != nil && a.rc.Channel != nil {
		// 公共代理流量按请求体与响应体累计；请求失败时也计入已发出的请求体。
		s.PM.Record(a.rc.Channel.UserID, a.proxyID, int64(len(sendBody)))
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("上游连接失败（%s %s）: %w", a.via, shortURL(a.lineURL), err)
	}
	// OAuth 密钥 401 自愈：access_token 可能早于软过期被上游提前吊销——就地强刷一次
	// （遵守退避保护，防失效账号反复打令牌端点）并原样重发；仍 401 则交由管线按密钥级错误换组合
	if isChatGPTKey && resp.StatusCode == http.StatusUnauthorized && s.ChatGPT != nil {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		token2, _, ferr := s.ChatGPT.ForceRefresh(ctx, a.key, refreshClient)
		if ferr != nil {
			return nil, "", fmt.Errorf("%w：401 强制刷新失败: %v", errKeyUnavailable, ferr)
		}
		req2, berr := buildReq(token2)
		if berr != nil {
			return nil, "", berr
		}
		resp, err = client.Do(req2)
		if err != nil {
			return nil, "", fmt.Errorf("上游连接失败（%s %s）: %w", a.via, shortURL(a.lineURL), err)
		}
	} else if isClaudeKey && resp.StatusCode == http.StatusUnauthorized && s.Claude != nil {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		token2, ferr := s.Claude.ForceRefresh(ctx, a.key, refreshClient)
		if ferr != nil {
			return nil, "", fmt.Errorf("%w：401 强制刷新失败: %v", errKeyUnavailable, ferr)
		}
		req2, berr := buildReq(token2)
		if berr != nil {
			return nil, "", berr
		}
		resp, err = client.Do(req2)
		if err != nil {
			return nil, "", fmt.Errorf("上游连接失败（%s %s）: %w", a.via, shortURL(a.lineURL), err)
		}
	}
	return resp, keyPlain, nil
}

// copyForwardHeaders 保留透明转发所需的普通请求头，剥离认证头、hop-by-hop 头、
// 反代注入的客户端真实 IP/来源头以及浏览器会话头，避免向 OpenAI/Anthropic 等上游
// 泄露用户真实 IP、网关部署域名或 keyway_session Cookie。
func copyForwardHeaders(dst, src http.Header) {
	// 收集 Connection 头动态声明的 hop-by-hop 字段（RFC 7230 §6.1）
	var connDrop map[string]bool
	if conns := src.Values("Connection"); len(conns) > 0 {
		connDrop = map[string]bool{}
		for _, v := range conns {
			for _, field := range strings.Split(v, ",") {
				if f := strings.ToLower(strings.TrimSpace(field)); f != "" {
					connDrop[f] = true
				}
			}
		}
	}
	for name, values := range src {
		lower := strings.ToLower(name)
		if shouldStripForwardHeader(lower) || (connDrop != nil && connDrop[lower]) {
			continue
		}
		for _, value := range values {
			dst.Add(name, value)
		}
	}
}

func shouldStripForwardHeader(lower string) bool {
	switch lower {
	// 认证与传输基础头
	case "authorization", "x-api-key", "x-goog-api-key", "host", "content-length", "accept-encoding":
		return true
	// RFC 7230 hop-by-hop 头
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"te", "trailers", "transfer-encoding", "upgrade":
		return true
	// 代理/边缘注入的客户端真实 IP、链路与原始 Host 头（防透传用户真实 IP）
	case "x-forwarded-for", "x-real-ip", "forwarded", "via",
		"cf-connecting-ip", "true-client-ip", "cf-ipcountry", "cf-ray", "cf-visitor",
		"x-client-ip", "x-original-forwarded-for", "fastly-client-ip",
		"x-forwarded-host", "x-forwarded-proto", "x-forwarded-port", "x-forwarded-prefix":
		return true
	// 浏览器会话与来源头（防泄露 keyway_session Cookie 与控制台来源）
	case "cookie", "origin", "referer", "x-keyway-csrf":
		return true
	}
	if strings.HasPrefix(lower, "x-forwarded-") ||
		strings.HasPrefix(lower, "cf-") ||
		strings.HasPrefix(lower, "sec-fetch-") ||
		strings.HasPrefix(lower, "sec-ch-") {
		return true
	}
	return false
}

// streamResponse 流式回写：跨协议走转换器，同协议逐行透传（flush）；公共代理统计出站字节。
// v1.5.54 重构（FR-SG1/SG2）：先**窥探首帧**再向客户端提交——首帧是错误事件、
// 零数据终止或首帧超时（复用空闲超时配置）→ 不提交任何字节，返回
// committed=false 由调用方继续尝试下一组合（可无损切换）；提交后透传全程
// 由 streamTracker 追踪结局，正常结束/流内错误/异常终止分别回报调用方记账。
// 保活与止损（对齐 new-api 的 SSE 处理经验）：
//   - ping：除 Gemini 原生入站外，每 15s 向客户端写一行 SSE 注释（": ping"）保活
//   - 空闲超时：上游连续 IdleStreamTimeoutSec 无数据 → 关闭上游 body 唤醒读循环
//   - 客户端断开：立即关闭上游 body 止损（不等 transport 传播）
//   - usage 兜底：上游未回传 usage 时按入站请求与累计输出文本本地估算
//
// 返回 usage、首字节耗时、总耗时、流结局（fate）与失败摘要、是否已向客户端提交
func (s *Server) streamResponse(c *gin.Context, a attempt, inbound string, resp *http.Response, reqStart time.Time, promptEst int, dialect streamDialect, privSess *privacy.Session) (convert.Usage, int64, int64, streamFate, string, bool) {
	channelType := a.protocol
	if channelType == "" {
		channelType = inbound
	}
	idle := time.Duration(s.Cfg.IdleStreamTimeoutSec) * time.Second

	// 阶段一：首帧窥探（FR-SG2）——未提交任何字节前判定，失败可无损切换
	pk := peekFirstData(resp, dialect, idle, c.Request.Context())
	if !pk.committed {
		return convert.Usage{}, 0, 0, pk.fate, pk.summary, false
	}

	// 阶段二：提交响应头，进入透传
	tracker := newStreamTracker(dialect)
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")

	c.Writer.WriteHeader(resp.StatusCode)

	var conv interface {
		Feed([]byte) ([]byte, bool, error)
		Finish() ([]byte, error)
		Usage() convert.Usage
	}
	if inbound == "openai" && channelType == "anthropic" {
		conv = convert.NewAnthropicToOpenAIStream()
	} else if inbound == "anthropic" && channelType == "openai" {
		conv = convert.NewOpenAIToAnthropicStream()
	}

	// Antigravity CLI 会把 SSE 注释当作非法数据块，上游和网关生成的注释都要过滤。
	allowComments := inbound != "gemini"
	// 写互斥：读循环与保活协程都可能写客户端
	var writeMu sync.Mutex
	writeOut := func(b []byte) {
		writeMu.Lock()
		defer writeMu.Unlock()
		written, err := c.Writer.Write(b)
		if written > 0 {
			c.Writer.Flush()
		}
		_ = err
	}

	// 保活/止损协程（引用局部变量而非 gin.Context：其对象池会被后续请求复用）
	reqCtx := c.Request.Context()
	done := make(chan struct{})
	watchDone := make(chan struct{})
	var lastUpstream atomic.Int64
	lastUpstream.Store(time.Now().UnixMilli())
	var clientGone atomic.Bool
	go func() {
		defer close(watchDone)
		// 检查粒度 500ms：空闲超时（可低至秒级）与 ping（15s）共用同一循环
		const pingEvery = 15 * time.Second
		tick := 500 * time.Millisecond
		if idle > 0 && idle/4 < tick {
			tick = idle / 4
		}
		lastPing := time.Now()
		t := time.NewTicker(tick)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-reqCtx.Done():
				// 客户端断开：立即关闭上游止损
				clientGone.Store(true)
				resp.Body.Close()
				return
			case <-t.C:
				if idle > 0 && time.Since(time.UnixMilli(lastUpstream.Load())) > idle {
					if allowComments {
						writeOut([]byte(": keyway: upstream idle timeout\n\n"))
					}
					resp.Body.Close()
					return
				}
				if allowComments && time.Since(lastPing) >= pingEvery {
					lastPing = time.Now()
					writeOut([]byte(": ping\n\n"))
				}
			}
		}
	}()
	// 收尾顺序：先通知协程退出并等其完全退出，再返回（gin.Context/Writer 会被
	// 下一个请求复用，避免协程残留访问）
	defer func() {
		close(done)
		<-watchDone
	}()

	buf := make([]byte, 32*1024)
	var lineBuf []byte
	var u convert.Usage
	var tally streamTally
	var totalBytes int64
	ttft := int64(0)
	markTTFT := func() {
		if ttft == 0 {
			ttft = time.Since(reqStart).Milliseconds()
		}
	}
	// 流式隐私还原器（支持正文与工具调用参数跨 SSE 帧无损还原占位符）
	restorer := privacy.NewStreamRestorer(privSess)
	writeRestoredLine := func(line []byte) {
		if restorer == nil {
			writeOut(line)
			return
		}
		for _, outLine := range restorer.FeedLine(line) {
			if len(outLine) > 0 {
				writeOut(outLine)
			}
		}
	}

	// 行处理：窥探缓冲与后续读取统一喂入（含结局追踪与 usage 嗅探）
	var eventStarted bool
	forwardLine := func(line []byte) {
		if !allowComments {
			if line[0] == ':' {
				return
			}
			// 忽略纯注释事件留下的空行，保留数据事件的原始分隔符。
			blank := len(bytes.TrimRight(line, "\r\n")) == 0
			if blank && !eventStarted {
				return
			}
			eventStarted = !blank
		}
		tracker.feedLine(line)
		s.writeStreamLine(conv, line, &u, markTTFT, writeRestoredLine)
		tally.feed(line)
	}
	processChunk := func(chunk []byte) {
		if len(chunk) == 0 {
			return
		}
		lastUpstream.Store(time.Now().UnixMilli())
		totalBytes += int64(len(chunk))
		lineBuf = append(lineBuf, chunk...)
		for {
			idx := bytes.IndexByte(lineBuf, '\n')
			if idx < 0 {
				break
			}
			line := lineBuf[:idx+1]
			lineBuf = lineBuf[idx+1:]
			forwardLine(line)
		}
	}
	processChunk(pk.buf)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			processChunk(buf[:n])
		}
		if readErr != nil {
			if len(lineBuf) > 0 {
				forwardLine(lineBuf)
			}
			if conv != nil {
				if out, err := conv.Finish(); err == nil && len(out) > 0 {
					writeRestoredLine(out)
				}
				u = conv.Usage()
			}
			if restorer != nil {
				for _, outLine := range restorer.Flush() {
					if len(outLine) > 0 {
						writeOut(outLine)
					}
				}
			}
			break
		}
	}
	resp.Body.Close()
	writeMu.Lock()
	c.Writer.Flush()
	writeMu.Unlock()
	if a.proxyID != 0 {
		if _, user := ctxTokenUser(c); user != nil {
			s.PM.Record(user.ID, a.proxyID, totalBytes)
		}
	}
	// usage 兜底：上游未回传的字段用本地估算补齐（不覆盖真实值）
	if u.PromptTokens == 0 && promptEst > 0 {
		u.PromptTokens = promptEst
	}
	if u.CompletionTokens == 0 {
		if est := tally.tokens(); est > 0 {
			u.CompletionTokens = est
		}
	}
	if clientGone.Load() {
		tracker.markClientGone()
	}
	fate, summary := tracker.ended()
	total := time.Since(reqStart).Milliseconds()
	return u, ttft, total, fate, summary, true
}

func (s *Server) writeStreamLine(conv interface {
	Feed([]byte) ([]byte, bool, error)
	Finish() ([]byte, error)
	Usage() convert.Usage
}, line []byte, u *convert.Usage, markTTFT func(), writeOut func([]byte)) {
	if conv != nil {
		out, _, err := conv.Feed(line)
		if err == nil && len(out) > 0 {
			markTTFT()
			writeOut(out)
		}
		return
	}
	// 同协议透传，并嗅探 usage
	markTTFT()
	*u = sniffUsage(*u, line)
	writeOut(line)
}

// bodyResponse 非流式回写：跨协议转换响应体；公共代理统计出站字节。
// 上游未回传 usage 时按入站请求与响应文本本地估算兜底。
// 返回 usage、首字节耗时（自请求开始到开始写出）、总耗时
func (s *Server) bodyResponse(c *gin.Context, a attempt, inbound string, resp *http.Response, reqStart time.Time, promptEst int, privSess *privacy.Session) (convert.Usage, int64, int64) {
	channelType := a.protocol
	if channelType == "" {
		channelType = inbound
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 100<<20))
	resp.Body.Close()
	if a.proxyID != 0 {
		if _, user := ctxTokenUser(c); user != nil {
			s.PM.Record(user.ID, a.proxyID, int64(len(body)))
		}
	}
	ttft := time.Since(reqStart).Milliseconds()

	estimate := func(u convert.Usage) convert.Usage {
		if u.PromptTokens == 0 && promptEst > 0 {
			u.PromptTokens = promptEst
		}
		if u.CompletionTokens == 0 {
			if est := estimateResponseTokens(body); est > 0 {
				u.CompletionTokens = est
			}
		}
		return u
	}

	if inbound == "openai" && channelType == "anthropic" {
		var an convert.AnthropicMessagesResponse
		if err := json.Unmarshal(body, &an); err == nil {
			u := estimate(convert.NormalizeAnthropicUsage(&an.Usage))
			oi := convert.AnthropicToOpenAIResponse(&an)
			oi.Model = modelFromUpstream(body)
			out := mustJSON(oi)
			if privSess != nil && privSess.Active() {
				out = privSess.RestoreBody(out, "application/json")
			}
			c.Data(resp.StatusCode, "application/json", out)
			return u, ttft, time.Since(reqStart).Milliseconds()
		}
	} else if inbound == "anthropic" && channelType == "openai" {
		var oi convert.OpenAIChatResponse
		if err := json.Unmarshal(body, &oi); err == nil {
			u := estimate(convert.NormalizeOpenAIUsage(oi.Usage))
			an := convert.OpenAIToAnthropicResponse(&oi)
			out := mustJSON(an)
			if privSess != nil && privSess.Active() {
				out = privSess.RestoreBody(out, "application/json")
			}
			c.Data(resp.StatusCode, "application/json", out)
			return u, ttft, time.Since(reqStart).Milliseconds()
		}
	}
	// 同协议或转换失败：原样透传（若启用内容保护则还原占位符）
	u := estimate(sniffUsage(convert.Usage{}, body))
	ct := resp.Header.Get("Content-Type")
	if privSess != nil && privSess.Active() {
		body = privSess.RestoreBody(body, ct)
	}
	c.Data(resp.StatusCode, ct, body)
	return u, ttft, time.Since(reqStart).Milliseconds()
}

// applyPrivacyRequest 过滤请求头并执行 L2、L3 保护。
// 若引擎异常按 Fail-Closed 返回 503；若策略为 block 且命中返回 400；
// 返回脱敏请求体、响应还原会话与过滤后的转发请求。
func (s *Server) applyPrivacyRequest(c *gin.Context, inbound, model string, rawBody []byte) ([]byte, *privacy.Session, *http.Request, bool) {
	if s.Privacy == nil {
		return rawBody, nil, c.Request, true
	}
	_, user := ctxTokenUser(c)
	if user == nil {
		respondProtocolError(c, inbound, http.StatusUnauthorized, "缺少用户身份")
		return nil, nil, nil, false
	}
	// 在路由与重试之前过滤一次，所有尝试共用同一份请求头快照。
	forward := c.Request.WithContext(c.Request.Context())
	forward.Header = make(http.Header)
	stripped := s.Privacy.FilterHeaders(user.ID, forward.Header, c.Request.Header)
	res, err := s.Privacy.ProcessRequestBody(user.ID, inbound, model, rawBody, stripped)
	if err != nil {
		respondProtocolError(c, inbound, http.StatusServiceUnavailable, "隐私保护处理失败，已拦截请求避免明文外泄："+err.Error())
		return nil, nil, nil, false
	}
	if res.Blocked {
		respondProtocolError(c, inbound, http.StatusBadRequest, res.BlockReason)
		return nil, nil, nil, false
	}
	if res.TotalMatches > 0 || res.MetadataCount() > 0 || res.SystemEnvStripped > 0 || res.ImageMetaStripped > 0 {
		c.Header("X-Keyway-Privacy", fmt.Sprintf("action=%s;matches=%d;meta=%d;sysenv=%d;img=%d",
			res.Action, res.TotalMatches, res.MetadataCount(), res.SystemEnvStripped, res.ImageMetaStripped))
	}
	return res.Body, res.Session, forward, true
}

// ---------- 辅助 ----------

func (s *Server) tokenUserOr401(c *gin.Context) (*store.Token, *store.User, bool) {
	raw := strings.TrimPrefix(c.GetHeader("Authorization"), "Bearer ")
	if raw == "" {
		raw = c.GetHeader("x-api-key")
	}
	tok, user, err := s.Auth.AuthenticateGatewayToken(raw)
	if err != nil {
		respondOpenAIError(c, http.StatusUnauthorized, err.Error())
		return nil, nil, false
	}
	return tok, user, true
}

// recordUpstreamOutcome 以请求的最终上游结果维护熔断（FR-B1/FR-B4）：
// 2xx/3xx → 关闭熔断（流量切回）；404 与密钥级错误（401/402/403/429，仅出现在
// 透传型管线——chat/responses 管线中这些码会继续换 key、由段落耗尽统一记录）
// → 计一次失败；404 多为上游「模型/端点不存在」（如 new_api model_not_found、
// 网关 provider 不命中），正是模型维度熔断要捕获的形态；其余 4xx
// （400/413/422 等）是客户端侧问题，不计
func (s *Server) recordUpstreamOutcome(channelID int64, model string, statusCode int) {
	if s.Breaker == nil || model == "" {
		return
	}
	switch {
	case statusCode < 400:
		s.Breaker.RecordSuccess(channelID, model)
	case statusCode == http.StatusNotFound:
		s.Breaker.RecordFailure(channelID, model, "上游 404（模型或端点不存在）")
	case keyLevelStatus(statusCode):
		s.Breaker.RecordFailure(channelID, model, fmt.Sprintf("上游 %d", statusCode))
	}
}

// recordStreamOutcome 流式结局的熔断记账（FR-SG1，v1.5.54）：正常结束 →
// 关闭熔断（流量切回）；流内错误事件/异常终止 → 计一次「渠道×模型」失败
// （keyway 此前对流式一律按 HTTP 200 记成功，200+SSE 错误事件会清零熔断计数，
// oct-yescode 案例中限额渠道因此长期不被熔断）；客户端断开不计（不归上游）
func (s *Server) recordStreamOutcome(channelID int64, model string, fate streamFate, summary string) {
	if s.Breaker == nil || model == "" {
		return
	}
	switch fate {
	case fateOK:
		s.Breaker.RecordSuccess(channelID, model)
	case fateErrFrame, fateAborted:
		if summary == "" {
			summary = "流异常终止"
		}
		s.Breaker.RecordFailure(channelID, model, summary)
	}
}

// submitFailureLog 异步记录失败尝试日志（编排核心版）
func (s *Server) submitFailureLog(call *relayCall, a *attempt, inbound, model, upstreamModel string, statusCode int, message string, reqStart time.Time) {
	s.submitAttemptLog(call, a, inbound, model, upstreamModel, statusCode, convert.Usage{}, 0, time.Since(reqStart).Milliseconds(), message)
}

// upstreamStatusError 失败尝试的日志/错误摘要：状态码 + 上游错误体 message
// （与 probe 探测摘要同格式，复用同一解析）
func upstreamStatusError(status int, body []byte) string {
	if summary := probe.UpstreamErrorSummary(body); summary != "" {
		return fmt.Sprintf("上游 %d：%s", status, summary)
	}
	return fmt.Sprintf("上游 %d", status)
}

// submitAttemptLog 异步记录一次尝试的日志（含费用快照、耗时与调用侧溯源快照）
func (s *Server) submitAttemptLog(call *relayCall, a *attempt, inbound, model, upstreamModel string, statusCode int, u convert.Usage, ttftMs, totalMs int64, message string) {
	if call == nil || call.user == nil || call.token == nil || a.rc.Channel == nil {
		return
	}
	now := time.Now().Unix()
	multiplier := a.rc.Channel.PriceMultiplier
	if multiplier <= 0 {
		multiplier = 1
	}
	ic, oc := usage.ComputeCost(s.Store.DB(), model, upstreamModel,
		a.rc.Channel.PricingMode, multiplier, a.rc.Channel.CNYRatio, u)
	l := &store.Log{
		CreatedAt:        now,
		UserID:           call.user.ID,
		TokenID:          &call.token.ID,
		ChannelID:        &a.rc.Channel.ID,
		TemplateSourceID: a.rc.Channel.CopiedFromTemplateID,
		LineURL:          &a.lineURL,
		Via:              &a.via,
		KeyID:            &a.key.ID,
		Protocol:         &inbound,
		Model:            &model,
		UpstreamModel:    &upstreamModel,
		StatusCode:       &statusCode,
		TotalMs:          &totalMs,
		TtftMs:           &ttftMs,
		PromptTokens:     int64p(u.PromptTokens),
		CompletionTokens: int64p(u.CompletionTokens),
		CachedTokens:     int64p(u.CachedTokens),
		CacheWriteTokens: int64p(u.CacheWriteTokens),
		InputCost:        ic,
		OutputCost:       oc,
	}
	if message == "" && statusCode >= 400 {
		message = fmt.Sprintf("上游返回 %d", statusCode)
	}
	if message != "" {
		if len(message) > 512 {
			message = message[:512]
		}
		l.Error = &message
	}
	// 调用侧溯源快照（relayCallFrom 在隐私头清洗前采集；非 HTTP 调用时为空串）
	if call.effort != "" {
		l.ReasoningEffort = &call.effort
	}
	if call.clientIP != "" {
		l.ClientIP = call.clientIP
	}
	if call.userAgent != "" {
		l.UserAgent = call.userAgent
	}
	s.Logs.Submit(l)
}

// maxUserAgentBytes 入站 User-Agent 落库截断上限（与 error 摘要一致取 512B）
const maxUserAgentBytes = 512

// truncateUserAgent User-Agent 截断：超长头截到 512B 并回退到完整 UTF-8
// 字符边界（不撕裂多字节字符），防止超长头膨胀存储
func truncateUserAgent(ua string) string {
	if len(ua) <= maxUserAgentBytes {
		return ua
	}
	ua = ua[:maxUserAgentBytes]
	// 末尾残缺的多字节序列逐字节回退（UTF-8 最长 4B，至多回退 3 次）
	for i := 0; i < 3 && len(ua) > 0 && !utf8.ValidString(ua); i++ {
		ua = ua[:len(ua)-1]
	}
	return ua
}

func requestWantsStream(rawBody []byte) bool {
	var probe struct {
		Stream bool `json:"stream"`
	}
	json.Unmarshal(rawBody, &probe)
	return probe.Stream
}

// ctxClientIPKey / ctxUserAgentKey 入站来源快照暂存于 gin.Context
// （tokenAuth 在隐私头清洗前采集，relayCallFrom 提取进 relayCall 落库）
const (
	ctxClientIPKey  = "kw_client_ip"
	ctxUserAgentKey = "kw_user_agent"
)

// reasoningEffortOf 解析入站请求的推理强度（未开启返回空串）：
//   - openai（chat / responses）：顶层 reasoning_effort，或 reasoning.effort
//     （Responses API 嵌套结构），取原值（minimal/low/medium/high/…）
//   - anthropic：thinking.budget_tokens → 归一为 thinking:N
//
// 先做子串预检（O(n) 无分配扫描）再解析：正文可能恰好含这些词，误命中只是
// 多付一次解析，不损正确性；绝大多数未开启推理的请求免掉整包 JSON 解析
func reasoningEffortOf(inbound string, rawBody []byte) string {
	if inbound == "anthropic" {
		if !bytes.Contains(rawBody, []byte("thinking")) {
			return ""
		}
		var probe struct {
			Thinking *struct {
				BudgetTokens int64 `json:"budget_tokens"`
			} `json:"thinking"`
		}
		if err := json.Unmarshal(rawBody, &probe); err == nil &&
			probe.Thinking != nil && probe.Thinking.BudgetTokens > 0 {
			return "thinking:" + strconv.FormatInt(probe.Thinking.BudgetTokens, 10)
		}
		return ""
	}
	if !bytes.Contains(rawBody, []byte("reasoning")) {
		return ""
	}
	var probe struct {
		ReasoningEffort string `json:"reasoning_effort"`
		Reasoning       *struct {
			Effort string `json:"effort"`
		} `json:"reasoning"`
	}
	if err := json.Unmarshal(rawBody, &probe); err != nil {
		return ""
	}
	if probe.ReasoningEffort != "" {
		return probe.ReasoningEffort
	}
	if probe.Reasoning != nil && probe.Reasoning.Effort != "" {
		return probe.Reasoning.Effort
	}
	return ""
}

func readBody(c *gin.Context, limitMB int) []byte {
	return readProtocolBody(c, limitMB, "openai")
}

func readProtocolBody(c *gin.Context, limitMB int, protocol string) []byte {
	if limitMB <= 0 {
		limitMB = 50
	}
	limit := int64(limitMB) << 20
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, limit+1))
	if err != nil {
		respondProtocolError(c, protocol, http.StatusBadRequest, "读取请求体失败")
		return nil
	}
	if int64(len(body)) > limit {
		respondProtocolError(c, protocol, http.StatusRequestEntityTooLarge, "请求体超过大小限制")
		return nil
	}
	return body
}

func mapModel(ch *store.Channel, model string) string {
	return routing.ApplyModelMapping(ch, model)
}

// keyLevelStatus 是否密钥级错误：401/403 鉴权失败、429 限流、402 计费限额
// 耗尽（中转/聚合型网关以 402 表达余额或团队消费上限，如 OpenRouter
// insufficient credits、Team weekly spending limit；官方 API 的配额耗尽走 429）。
// 这类错误重试同一把 key 不会成功，应换 key 继续尝试
func keyLevelStatus(code int) bool {
	return code == 401 || code == 402 || code == 403 || code == 429
}

// quotaCooldown 额度耗尽类长冷却（KEYWAY_QUOTA_COOLDOWN_S，≤0 回落 3600）
func (s *Server) quotaCooldown() int64 {
	if s.Cfg.QuotaCooldownSec <= 0 {
		return 3600
	}
	return int64(s.Cfg.QuotaCooldownSec)
}

func parseRetryAfter(v string) int {
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return n
	}
	return 60
}

func respondOpenAIError(c *gin.Context, status int, msg string) {
	c.JSON(status, convert.OpenAIErrorBody{Error: convert.OpenAIErrorDetail{
		Message: msg, Type: "keyway_error",
	}})
}

func respondAnthropicError(c *gin.Context, status int, msg string) {
	c.JSON(status, convert.AnthropicErrorBody{
		Type:  "error",
		Error: convert.AnthropicErrorDetail{Type: "api_error", Message: msg},
	})
}

func respondProtocolError(c *gin.Context, inbound string, status int, msg string) {
	if inbound == "gemini" {
		respondGeminiError(c, status, msg)
		return
	}
	if inbound == "anthropic" {
		respondAnthropicError(c, status, msg)
		return
	}
	respondOpenAIError(c, status, msg)
}

// respondRawOrConverted 上游错误透传（跨协议失败时才转换错误结构，同协议保持原文）。
// v1.5.78 起错误可识别（FR-R10）：① 上游 429/503 的 Retry-After 头透传（此前
// 丢弃，客户端只能按默认策略盲退避）；② body 为 JSON 错误结构时 message 前缀
// [keyway·渠道·线路(·熔断中)] 标注来源（非 JSON 结构保持原文不动）
func respondRawOrConverted(c *gin.Context, inbound string, status int, body []byte, crossProto bool, retryAfter, src string, fused bool) {
	if len(body) == 0 {
		respondProtocolError(c, inbound, status, "上游错误（无响应体）")
		return
	}
	if retryAfter != "" {
		c.Header("Retry-After", retryAfter)
	}
	if crossProto {
		if inbound == "anthropic" {
			body = convert.OpenAIErrorToAnthropic(body)
		} else {
			body = convert.AnthropicErrorToOpenAI(body)
		}
	}
	c.Data(status, "application/json", annotateUpstreamError(body, src, fused))
}

// sniffUsage 从透传字节中嗅探 usage（尽力而为；兼容 SSE 行前缀）。
// 兼容结构：chat completions 顶层 usage、Responses response.completed 的
// response.usage、anthropic 非流式顶层 usage 与流式 message_start 的
// message.usage / message_delta 的顶层 usage（v1.5.66——此前 anthropic 形状
// 不识别，透传流量全部落到本地估算兜底，缓存读/写丢失导致费用按全价高估）。
// anthropic 流式分片按字段级非零合并（message_start 带 input+缓存，message_delta 带 output）
func sniffUsage(u convert.Usage, data []byte) convert.Usage {
	payload := data
	if s := strings.TrimSpace(string(data)); strings.HasPrefix(s, "data:") {
		payload = []byte(strings.TrimSpace(strings.TrimPrefix(s, "data:")))
	}
	if bytes.Contains(payload, []byte(`"usageMetadata"`)) {
		var gemini struct {
			Usage *geminiUsage `json:"usageMetadata"`
		}
		if json.Unmarshal(payload, &gemini) == nil && gemini.Usage != nil {
			return mergeUsage(u, gemini.Usage.normalized())
		}
	}
	if !bytes.Contains(payload, []byte(`"usage"`)) {
		return u
	}
	var probe struct {
		Response *struct {
			Usage *responsesUsage `json:"usage"`
		} `json:"response"`
		Message *struct {
			Usage *anthropicSniffUsage `json:"usage"`
		} `json:"message"`
	}
	if err := json.Unmarshal(payload, &probe); err != nil {
		return u
	}
	if probe.Response != nil && probe.Response.Usage != nil {
		return probe.Response.Usage.normalized()
	}
	if probe.Message != nil && probe.Message.Usage != nil {
		return mergeUsage(u, probe.Message.Usage.usage())
	}
	// 顶层 usage：anthropic 形状（非流式 / message_delta）优先按其字段解析，
	// 命中任一非零字段即合并；否则回退 OpenAI 形状
	var an struct {
		Usage *anthropicSniffUsage `json:"usage"`
	}
	if err := json.Unmarshal(payload, &an); err == nil && an.Usage != nil {
		au := an.Usage.usage()
		if au.PromptTokens > 0 || au.CompletionTokens > 0 || au.CachedTokens > 0 || au.CacheWriteTokens > 0 {
			return mergeUsage(u, au)
		}
	}
	var openai struct {
		Usage *convert.OpenAIUsage `json:"usage"`
	}
	if err := json.Unmarshal(payload, &openai); err == nil && openai.Usage != nil {
		return convert.NormalizeOpenAIUsage(openai.Usage)
	}
	return u
}

// anthropicSniffUsage anthropic usage 的嗅探形状（归一口径同 NormalizeAnthropicUsage：
// 总输入 = input + cache_read + cache_creation）
type anthropicSniffUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
}

func (a *anthropicSniffUsage) usage() convert.Usage {
	return convert.NormalizeAnthropicUsage(&convert.AnthropicUsage{
		InputTokens:              a.InputTokens,
		OutputTokens:             a.OutputTokens,
		CacheCreationInputTokens: a.CacheCreationInputTokens,
		CacheReadInputTokens:     a.CacheReadInputTokens,
	})
}

// mergeUsage 字段级非零合并（anthropic 流式 usage 分片到帧：message_start 带
// input+缓存，message_delta 带 output）
func mergeUsage(base, extra convert.Usage) convert.Usage {
	if extra.PromptTokens > 0 {
		base.PromptTokens = extra.PromptTokens
	}
	if extra.CompletionTokens > 0 {
		base.CompletionTokens = extra.CompletionTokens
	}
	if extra.CachedTokens > 0 {
		base.CachedTokens = extra.CachedTokens
	}
	if extra.CacheWriteTokens > 0 {
		base.CacheWriteTokens = extra.CacheWriteTokens
	}
	return base
}

// responsesUsage Responses API 的 usage 结构（input/output 命名）
type responsesUsage struct {
	InputTokens        int `json:"input_tokens"`
	OutputTokens       int `json:"output_tokens"`
	InputTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
}

func (r *responsesUsage) normalized() convert.Usage {
	cached := 0
	if r.InputTokensDetails != nil {
		cached = r.InputTokensDetails.CachedTokens
	}
	return convert.Usage{
		PromptTokens:     r.InputTokens,
		CompletionTokens: r.OutputTokens,
		CachedTokens:     cached,
	}
}

func ctxTokenUser(c *gin.Context) (*store.Token, *store.User) {
	t, _ := c.Get("token")
	u, _ := c.Get("user")
	tok, _ := t.(*store.Token)
	user, _ := u.(*store.User)
	return tok, user
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func int64p(v int) *int64 {
	n := int64(v)
	return &n
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func modelFromUpstream(body []byte) string {
	var probe struct {
		Model string `json:"model"`
	}
	json.Unmarshal(body, &probe)
	return probe.Model
}

func shortURL(u string) string {
	if len(u) > 48 {
		return u[:48] + "…"
	}
	return u
}

func filterByScope(models []string, scope string) []string {
	var out []string
	for _, m := range models {
		if matchScopeStr(scope, m) {
			out = append(out, m)
		}
	}
	return out
}

func matchScopeStr(scope, model string) bool {
	if strings.HasSuffix(scope, "*") {
		return strings.HasPrefix(model, strings.TrimSuffix(scope, "*"))
	}
	return scope == model
}

func firstOr(list []string, def string) string {
	if len(list) > 0 {
		return list[0]
	}
	return def
}

func lastOr(list []string, def string) string {
	if len(list) > 0 {
		return list[len(list)-1]
	}
	return def
}
