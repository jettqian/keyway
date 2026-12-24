// Package relay —— 统一转发编排核心（deep module，v1.92）。
//
// 三条代理管线（chat/anthropic/gemini 核心管线、OpenAI Responses、completions/
// embeddings/images 透传）此前各自维护一份「过滤 → 熔断旁路 → 密钥冷却切换 →
// 失败分类 → 状态结算」的失败切换骨架，历次修复（HTML 拦截、流式首帧窥探、
// 过期 lastStatus 清理、来源标注）只落在其中一两条上，行为持续分叉。
// 本文件把骨架收拢为唯一一处：管线只提供协议特定构造器（端点/请求体/响应
// 写出）与策略参数（relayPipe），失败分类（failKind）、错误归因（lastSrc）、
// 状态结算（Mark* / Record* / Submit*）与熔断分段记账统一由 runRelay 执行。
//
// 编排核心不依赖 *gin.Context（A12）：调用侧请求身份与溯源信息经 relayCall
// 快照传入，响应写出经 relayRespondError / relayRespondRaw 薄封装完成
// （非 HTTP 调用时 no-op），可脱离 gin 直接表驱动单测。
package relay

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"keyway/internal/breaker"
	"keyway/internal/convert"
	"keyway/internal/routing"
	"keyway/internal/store"
)

// relayFinal 已提交最终响应的日志素材（usage/耗时由协议写出器回报）
type relayFinal struct {
	usage convert.Usage
	ttft  int64
	total int64
}

// upstreamRequest 一次上游尝试的协议构造结果
type upstreamRequest struct {
	url        string   // 上游端点（线路拼接后）
	body       []byte   // 出站请求体（含模型映射/协议转换）
	dropped    []string // 需向客户端标注的被丢弃请求字段（X-Keyway-Dropped）
	crossProto bool     // 出站协议与入站不同（耗尽时错误体需转换）
}

// relayPipe 单条代理管线的协议 adapter：只提供协议特定构造器与策略参数，
// 失败切换骨架统一由 runRelay 承担。实现不得依赖调用方之外的 gin（响应写出
// 经所属 Server 的既有 writer 方法完成）
type relayPipe interface {
	// Inbound 入站协议标识（openai|anthropic|gemini，日志与错误响应整形用）
	Inbound() string
	// StreamWanted 入站请求是否要求流式（请求级意图，与单次响应无关）
	StreamWanted() bool
	// BuildRequest 构造一次尝试的上游请求（端点拼接/请求体转换/模型映射）。
	// 返回错误视为请求非法（400），整条管线终止
	BuildRequest(a *attempt, upstreamModel string) (*upstreamRequest, error)
	// WantsStream 本次响应是否走流式写出（含协议特定的 4xx 旁路规则，
	// 如 gemini 的 4xx 需回落非流式）
	WantsStream(a *attempt, resp *http.Response) bool
	// StreamDialect 流式方言（终止标记与错误帧判定，见 streamguard）
	StreamDialect(a *attempt) streamDialect
	// PromptEst 入站请求的 prompt 侧本地 token 估算（usage 兜底，无则 0）
	PromptEst() int
	// WriteBodyFinal 非流式最终写出（协议转换/隐私还原/原样透传）
	WriteBodyFinal(a *attempt, pre *upstreamRequest, resp *http.Response, reqStart time.Time) relayFinal
	// WriteStreamFinal 流式写出（含首帧窥探 FR-SG2）：committed=false 表示
	// 未向客户端写出任何字节、按失败切换，携带失败摘要
	WriteStreamFinal(a *attempt, pre *upstreamRequest, resp *http.Response, reqStart time.Time) (relayFinal, streamFate, string, bool)
	// ExhaustedPassthrough 全部组合耗尽且存在上游错误体时是否透传给客户端
	// （透传型端点如 images/embeddings 返回 false：固定文案收尾）
	ExhaustedPassthrough() bool
	// ExhaustedMessage 全部组合耗尽且无上游错误体可透传时的兜底文案
	ExhaustedMessage() string
}

// failKind 一次上游尝试的失败分类（决定结算与下一跳）
type failKind int

const (
	failNone     failKind = iota // 非失败：走流式/非流式最终写出
	failNetwork                  // 网络错误（连接/TLS/拨号超时，含 errKeyUnavailable 凭据不可用）
	failHTML                     // 上游返回 HTML（2xx SPA 回退 / 边缘拦截质询页）
	failKeyLevel                 // 密钥级错误（401/402/403/429：换 key，429/402 设冷却）
	failServer                   // 5xx（换下一组合）
	failStream                   // 流式首帧前失败（FR-SG2：未写出字节，可无损切换）
)

// relayExhaustion 全部尝试耗尽时的末次失败快照（透传与归因标注用，FR-R10）
type relayExhaustion struct {
	status     int    // 末次上游状态码（0 = 无 HTTP 响应）
	body       []byte // 末次上游错误体
	err        string // 末次失败摘要
	retryAfter string // 末次 429/503 的 Retry-After
	src        string // 末次失败来源（渠道名·线路 host）
	fused      bool   // 末次失败时该渠道是否熔断中（旁路/试探）
	crossProto bool   // 末次失败是否跨协议（错误体需转换）
}

// relayOutcome 编排结论：done=已写出响应（或非 HTTP 调用下结束）；
// exhausted 非 nil = 全部组合耗尽（末次失败快照，供调用方/测试归因）
type relayOutcome struct {
	done      bool
	exhausted *relayExhaustion
}

// runRelay 统一转发编排（v1.92 收拢，DESIGN §5.2/§5.3）：
// 候选过滤后的组合序列 → 熔断视图与空计划旁路（FR-B3）→ 半开认领（FR-B2）
// → 逐组合发送与失败分类（网络/HTML/密钥级/5xx/流式首帧前）→ 状态结算
// （渠道状态、密钥冷却与错误、熔断分段记账、逐次尝试落日志）→ 最终写出
// 或耗尽透传（末次错误 + 来源标注 + Retry-After）。
// candidates 为协议过滤后的全部候选（matched+defaults 可重复，内部去重）。
func (s *Server) runRelay(call *relayCall, pipe relayPipe, candidates []*routing.ResolvedChannel, model string) relayOutcome {
	reqStart := time.Now()
	stream := pipe.StreamWanted()
	view := s.breakerView(candidates, model)
	attempts := s.plan(candidates, nil, model, view)
	if len(attempts) == 0 && view != nil {
		// 过滤后无任何尝试（熔断渠道 + 其余渠道无密钥等）→ 旁路重试，可用性优先
		attempts = s.plan(candidates, nil, model, nil)
	}

	last := relayExhaustion{}
	var lastErr string // 末次失败摘要（耗尽兜底文案后缀）
	// 熔断分段记账（FR-B1）：渠道内全部组合耗尽（无最终响应）→ 记一次「渠道×模型」失败
	var (
		segCh    int64
		segTried bool
		segErr   string
	)
	closeSeg := func() {
		if segCh != 0 && segTried {
			s.Breaker.RecordFailure(segCh, model, segErr)
		}
	}
	fail := func(a *attempt, kind failKind, logStatus int, summary string, status int, body []byte, retryAfter string, upErr error, crossProto bool) {
		s.settleFailure(call, pipe, a, model, &last, kind, logStatus, summary, status, body, retryAfter, upErr, crossProto, view, reqStart)
		lastErr, segErr = summary, summary
	}
	for i := range attempts {
		a := &attempts[i]
		if a.rc.Channel.ID != segCh {
			closeSeg()
			segCh, segTried, segErr = a.rc.Channel.ID, false, ""
		}
		if a.trial && !s.Breaker.ClaimHalfOpen(a.rc.Channel.ID, model) {
			continue // 半开试探已被并发请求认领，跳过该渠道
		}
		segTried = true
		pre, err := pipe.BuildRequest(a, mapModel(a.rc.Channel, model))
		if err != nil {
			// 请求构造失败属协议非法（非法 JSON / 不支持的参数），客户端侧问题
			s.relayRespondError(call, pipe, http.StatusBadRequest, err.Error())
			return relayOutcome{done: true}
		}

		resp, _, err := s.sendUpstream(*a, "POST", pre.url, pre.body, stream)
		if err != nil {
			fail(a, failNetwork, http.StatusBadGateway, err.Error(), 0, nil, "", err, pre.crossProto)
			continue // 网络错误 → 下一组合
		}

		kind, status, body, retryAfter := classifyUpstreamFailure(resp, a, pipe)
		if kind != failNone {
			summary := failureSummary(kind, status, body, resp, a)
			fail(a, kind, status, summary, status, body, retryAfter, nil, pre.crossProto)
			continue
		}

		// 流式：先窥探首帧再提交（FR-SG2）——首帧错误/超时/零数据终止按上游
		// 失败换下一组合，未向客户端写出任何字节（无损切换）；提交后按流
		// 结局记账（FR-SG1）并结束
		if pipe.WantsStream(a, resp) {
			final, fate, summary, committed := pipe.WriteStreamFinal(a, pre, resp, reqStart)
			if !committed {
				fail(a, failStream, http.StatusBadGateway, summary, 0, nil, "", nil, pre.crossProto)
				continue
			}
			s.settleStreamFinal(a, model, &segTried, fate, summary, final, resp.StatusCode, call, pipe, reqStart)
			return relayOutcome{done: true}
		}

		// 非流式最终响应（2xx/3xx 成功与其他 4xx 透传）：按最终状态维护熔断
		//（2xx/3xx 关闭；404 与密钥级错误计模型维度失败；其余 4xx 客户端侧不计）
		s.recordUpstreamOutcome(a.rc.Channel.ID, model, resp.StatusCode)
		segTried = false // 已有最终响应：该渠道段落不再计熔断失败
		segErr = ""
		s.Routing.MarkChannelStatus(a.rc.Channel.ID, resp.StatusCode < 400, "")
		final := pipe.WriteBodyFinal(a, pre, resp, reqStart)
		s.submitAttemptLog(call, a, pipe.Inbound(), model, mapModel(a.rc.Channel, model), resp.StatusCode, final.usage, final.ttft, final.total, "")
		return relayOutcome{done: true}
	}
	closeSeg()

	// 全部组合耗尽：每次失败尝试已逐条落日志，这里透传最后一次上游错误
	// （v1.5.78 起附来源标注与 Retry-After，FR-R10）
	ex := last
	out := relayOutcome{done: true, exhausted: &ex}
	if ex.status > 0 && pipe.ExhaustedPassthrough() {
		s.relayRespondRaw(call, pipe, &ex)
		return out
	}
	msg := pipe.ExhaustedMessage()
	if ex.src != "" {
		msg = srcTag(ex.src, ex.fused) + msg
	}
	if lastErr != "" {
		msg += "：" + lastErr
	}
	s.relayRespondError(call, pipe, http.StatusBadGateway, msg)
	return out
}

// classifyUpstreamFailure 分类一次已收到响应的上游失败：
//   - failKeyLevel：密钥级错误（401/402/403/429）→ 换 key（429/402 设冷却）
//   - failServer：5xx → 换下一组合
//   - failHTML：上游返回 HTML（2xx SPA 回退 = 线路无此端点；401/402/403/429 +
//     text/html = 边缘防护拦截质询页，与密钥无关）→ 按线路问题换组合
//   - failNone：非失败，由调用方走流式/非流式最终写出
//
// 返回状态码/错误体/Retry-After 供结算与末次快照使用
func classifyUpstreamFailure(resp *http.Response, a *attempt, pipe relayPipe) (kind failKind, status int, body []byte, retryAfter string) {
	if isHTMLResponse(resp) || isHTMLBlock(resp) {
		// HTML 需在判定密钥级/5xx 之前消费 body（拦截页与 SPA 回退都不再读取）
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return failHTML, 0, nil, ""
	}
	if keyLevelStatus(resp.StatusCode) {
		body, _ = io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if resp.StatusCode == http.StatusTooManyRequests {
			retryAfter = resp.Header.Get("Retry-After")
		}
		return failKeyLevel, resp.StatusCode, body, retryAfter
	}
	if resp.StatusCode >= 500 {
		body, _ = io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if resp.StatusCode == http.StatusServiceUnavailable {
			retryAfter = resp.Header.Get("Retry-After")
		}
		return failServer, resp.StatusCode, body, retryAfter
	}
	return failNone, resp.StatusCode, nil, ""
}

// failureSummary 各失败类的日志/错误摘要（与熔断 last_error 同源）
func failureSummary(kind failKind, status int, body []byte, resp *http.Response, a *attempt) string {
	switch kind {
	case failHTML:
		return htmlErrorSummary(resp, "")
	case failKeyLevel, failServer:
		return upstreamStatusError(status, body)
	default:
		return ""
	}
}

// settleFailure 统一失败结算（A8 收拢）：维护末次快照（含过期 lastStatus/
// lastBody/lastRetryAfter 清空，v1.5.78）、密钥级冷却与错误记录、渠道状态、
// 熔断段落记账素材与逐次尝试失败日志（FR-L1）
func (s *Server) settleFailure(call *relayCall, pipe relayPipe, a *attempt, model string, last *relayExhaustion, kind failKind, logStatus int, summary string, status int, body []byte, retryAfter string, upErr error, crossProto bool, view breaker.View, reqStart time.Time) {
	upstreamModel := mapModel(a.rc.Channel, model)
	switch kind {
	case failNetwork:
		// 网络失败无 HTTP 响应：清空过期快照（v1.5.78 修复点，避免残留前次错误体）
		last.status, last.body, last.retryAfter = 0, nil, ""
		if !errors.Is(upErr, errKeyUnavailable) { // 凭据问题已记在密钥上，不污染渠道状态
			s.Routing.MarkChannelStatus(a.rc.Channel.ID, false, summary)
		}
	case failHTML:
		last.status, last.body, last.retryAfter = 0, nil, ""
		s.Routing.MarkChannelStatus(a.rc.Channel.ID, false, summary)
	case failKeyLevel:
		last.status = status
		last.body = body
		if cool := s.keyErrorCooldownFor(status, retryAfter, body, a.key); cool > 0 {
			s.Routing.UpdateKeyCooldown(a.key.ID, cool)
		}
		s.Routing.MarkKeyError(a.key.ID, fmt.Sprintf("上游 %d", status))
	case failServer:
		last.status = status
		last.body = body
		s.Routing.MarkChannelStatus(a.rc.Channel.ID, false, fmt.Sprintf("上游 %d", status))
	case failStream:
		// 首帧前失败未写出任何字节：等同网络失败清空快照
		last.status, last.body, last.retryAfter = 0, nil, ""
		s.Routing.MarkChannelStatus(a.rc.Channel.ID, false, summary)
	}
	last.err = summary
	last.retryAfter = retryAfter
	last.src, last.fused = attemptSrc(*a), view != nil && view.Open(a.rc.Channel.ID)
	last.crossProto = crossProto
	s.submitFailureLog(call, a, pipe.Inbound(), model, upstreamModel, logStatus, summary, reqStart)
}

// settleStreamFinal 已提交流式的结局结算（FR-SG1）：正常结束关闭熔断，
// 流内错误/异常终止计「渠道×模型」失败；渠道状态与逐次日志同步落账
func (s *Server) settleStreamFinal(a *attempt, model string, segTried *bool, fate streamFate, summary string, final relayFinal, status int, call *relayCall, pipe relayPipe, reqStart time.Time) {
	*segTried = false // 已提交最终响应：该渠道段落不再计熔断失败
	mark := ""
	if fate == fateErrFrame || fate == fateAborted {
		mark = summary
	}
	s.Routing.MarkChannelStatus(a.rc.Channel.ID, mark == "", mark)
	s.recordStreamOutcome(a.rc.Channel.ID, model, fate, summary)
	s.submitAttemptLog(call, a, pipe.Inbound(), model, mapModel(a.rc.Channel, model), status, final.usage, final.ttft, final.total, mark)
}

// keyErrorCooldownFor 密钥级错误冷却（classifyUpstreamFailure 已消费 body，
// 这里按已读快照判定；429 优先 Retry-After，OAuth 订阅限额按供应商声明的重置时间，
// 如 chatgpt 的 usage_limit_reached）
func (s *Server) keyErrorCooldownFor(status int, retryAfter string, body []byte, k *store.Key) int64 {
	if status == http.StatusPaymentRequired {
		return s.quotaCooldown()
	}
	if status != http.StatusTooManyRequests {
		return 0
	}
	if k != nil && retryAfter == "" {
		if p, ok := s.OAuth.Lookup(k.Kind); ok {
			if sec, hit := p.UsageLimitReset(body); hit {
				if sec > 0 {
					return sec
				}
				return s.quotaCooldown()
			}
		}
	}
	return int64(parseRetryAfter(retryAfter))
}
