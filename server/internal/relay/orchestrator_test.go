// 统一转发编排核心的表驱动单测（A12）：脱离 gin.Context 直接驱动 runRelay，
// 覆盖候选过滤与熔断旁路、密钥级错误冷却切换、5xx/网络/HTML 失败切换与过期
// 快照清空、流式首帧前/后的切换决策、全部耗尽时的归因标注与记账。
package relay

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"keyway/internal/breaker"
	"keyway/internal/config"
	"keyway/internal/convert"
	"keyway/internal/crypto"
	"keyway/internal/proxyman"
	"keyway/internal/routing"
	"keyway/internal/store"
	"keyway/internal/usage"
)

// ---------- 测试基建 ----------

// orchEnv 一次编排单测的环境：内存库 + Server（无 gin、无隐私引擎）+ 假想调用方
type orchEnv struct {
	srv    *Server
	st     *store.Store
	secret string
	logs   *usage.Writer
	call   *relayCall // ginCtx 为 nil：写出 no-op，靠返回值断言
}

func orchSetup(t *testing.T, failThreshold int) *orchEnv {
	t.Helper()
	st, err := store.Open(store.Options{DataDir: ":memory:"})
	if err != nil {
		t.Fatalf("打开测试存储失败: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	secret := "unit-test-secret-0123456789abcde" // 32B 主密钥（AES-GCM 要求）
	cfg := config.Config{AttemptBudget: 10, IdleStreamTimeoutSec: 5}
	logs := usage.NewWriter(st.DB())
	srv := NewServer(st, secret, nil, routing.New(st, secret),
		logs, proxyman.New(st, secret), cfg,
		breaker.New(st.DB(), failThreshold, 600, 3600), nil, nil, nil, nil)
	return &orchEnv{srv: srv, st: st, secret: secret, logs: logs,
		call: &relayCall{token: &store.Token{ID: 7}, user: &store.User{ID: 1}}}
}

// orchChannel 建一行渠道 + 若干密钥并返回路由候选（密钥按传入顺序）
func orchChannel(t *testing.T, env *orchEnv, id int64, name, baseURL string, keyPlains ...string) *routing.ResolvedChannel {
	t.Helper()
	var keys []*store.Key
	var keyIDs []int64
	for i, plain := range keyPlains {
		enc, err := crypto.Encrypt(env.secret, "key", []byte(plain))
		if err != nil {
			t.Fatalf("加密测试密钥失败: %v", err)
		}
		k := &store.Key{ID: id*100 + int64(i) + 1, UserID: 1, Name: fmt.Sprintf("k%d-%d", id, i), ValueEnc: enc, Status: 1}
		if err := env.st.DB().Create(k).Error; err != nil {
			t.Fatalf("创建测试密钥失败: %v", err)
		}
		keys = append(keys, k)
		keyIDs = append(keyIDs, k.ID)
	}
	ch := &store.Channel{
		ID: id, UserID: 1, Name: name, Type: "openai", Enabled: 1,
		BaseURLsJSON: fmt.Sprintf(`[%q]`, baseURL), KeyIDsJSON: fmt.Sprint(keyIDs),
		ModelsJSON: `["m"]`, Priority: int(100 - id),
	}
	if err := env.st.DB().Create(ch).Error; err != nil {
		t.Fatalf("创建测试渠道失败: %v", err)
	}
	return &routing.ResolvedChannel{Channel: ch, Keys: keys, BaseURLs: []string{baseURL}}
}

// fuseChannel 预置一行未到期的熔断状态（模拟该渠道已开闸）
func fuseChannel(t *testing.T, env *orchEnv, channelID int64) {
	t.Helper()
	now := time.Now().Unix()
	row := store.BreakerState{ChannelID: channelID, Model: "m", FailCount: 3, OpenedAt: now - 60, CooldownUntil: now + 600}
	if err := env.st.DB().Create(&row).Error; err != nil {
		t.Fatalf("预置熔断状态失败: %v", err)
	}
}

// keyRow / channelRow 重新读取密钥与渠道行（断言冷却与状态结算）
func keyRow(t *testing.T, env *orchEnv, keyID int64) store.Key {
	t.Helper()
	var k store.Key
	if err := env.st.DB().First(&k, keyID).Error; err != nil {
		t.Fatalf("读取密钥 %d 失败: %v", keyID, err)
	}
	return k
}

func channelRow(t *testing.T, env *orchEnv, channelID int64) store.Channel {
	t.Helper()
	var ch store.Channel
	if err := env.st.DB().First(&ch, channelID).Error; err != nil {
		t.Fatalf("读取渠道 %d 失败: %v", channelID, err)
	}
	return ch
}

// ---------- 假想管线（不依赖 gin，只计数与回放） ----------

type fakeStreamResult struct {
	fate      streamFate
	summary   string
	committed bool
}

type fakePipe struct {
	inbound      string
	streamWanted bool
	exhaustPass  bool
	exhaustMsg   string
	streamSeq    []fakeStreamResult // 流式结果按次回放（缺省视为成功）

	builds       int
	bodyFinals   int
	streamFinals int
	builtURLs    []string
}

func (p *fakePipe) Inbound() string                           { return p.inbound }
func (p *fakePipe) StreamWanted() bool                        { return p.streamWanted }
func (p *fakePipe) WantsStream(*attempt, *http.Response) bool { return p.streamWanted }
func (p *fakePipe) StreamDialect(*attempt) streamDialect      { return dialectChat }
func (p *fakePipe) PromptEst() int                            { return 0 }
func (p *fakePipe) ExhaustedPassthrough() bool                { return p.exhaustPass }
func (p *fakePipe) ExhaustedMessage() string                  { return p.exhaustMsg }

func (p *fakePipe) BuildRequest(a *attempt, _ string) (*upstreamRequest, error) {
	p.builds++
	p.builtURLs = append(p.builtURLs, a.lineURL)
	return &upstreamRequest{url: a.lineURL, body: []byte(`{"model":"m"}`)}, nil
}

func (p *fakePipe) WriteBodyFinal(*attempt, *upstreamRequest, *http.Response, time.Time) relayFinal {
	p.bodyFinals++
	return relayFinal{usage: convert.Usage{PromptTokens: 3, CompletionTokens: 5}}
}

func (p *fakePipe) WriteStreamFinal(*attempt, *upstreamRequest, *http.Response, time.Time) (relayFinal, streamFate, string, bool) {
	i := p.streamFinals
	p.streamFinals++
	if i >= len(p.streamSeq) {
		return relayFinal{}, fateOK, "", true
	}
	r := p.streamSeq[i]
	return relayFinal{}, r.fate, r.summary, r.committed
}

// orchUpstream 启动测试上游（按 Authorization Bearer 分发响应）
func orchUpstream(t *testing.T, handle func(w http.ResponseWriter, auth string)) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handle(w, r.Header.Get("Authorization"))
	}))
	t.Cleanup(ts.Close)
	return ts
}

// ---------- 用例 ----------

// TestRunRelay候选过滤与熔断旁路（FR-B3）：部分熔断只跳过熔断渠道；全部熔断
// 旁路放行；「唯一可试渠道熔断 + 其余渠道无密钥」时空计划也旁路探测
func TestRunRelay候选过滤与熔断旁路(t *testing.T) {
	upA := orchUpstream(t, func(w http.ResponseWriter, auth string) { w.WriteHeader(200) })
	upB := orchUpstream(t, func(w http.ResponseWriter, auth string) { w.WriteHeader(200) })

	// 用例 1：仅渠道 A 熔断 → 熔断渠道整渠道跳过，尝试只落在 B
	t.Run("仅渠道A熔断：跳过A只走B", func(t *testing.T) {
		env := orchSetup(t, 3)
		chA := orchChannel(t, env, 1, "chA", upA.URL, "sk-a")
		chB := orchChannel(t, env, 2, "chB", upB.URL, "sk-b")
		fuseChannel(t, env, 1)
		pipe := &fakePipe{inbound: "openai", exhaustPass: true}
		out := env.srv.runRelay(env.call, pipe, []*routing.ResolvedChannel{chA, chB}, "m")
		if !out.done || out.exhausted != nil {
			t.Fatalf("应成功收尾：done=%v exhausted=%+v", out.done, out.exhausted)
		}
		if pipe.builds != 1 || len(pipe.builtURLs) != 1 || pipe.builtURLs[0] != upB.URL {
			t.Fatalf("熔断渠道应被跳过，只应尝试 B 一次，got builds=%d urls=%v", pipe.builds, pipe.builtURLs)
		}
		if pipe.bodyFinals != 1 {
			t.Fatalf("应有一次非流式成功写出，got %d", pipe.bodyFinals)
		}
	})

	// 用例 2：全部候选熔断 → 熔断视图旁路（nil），全部渠道放行探测
	t.Run("全部熔断：旁路放行探测", func(t *testing.T) {
		env := orchSetup(t, 3)
		chA := orchChannel(t, env, 1, "chA", upA.URL, "sk-a")
		chB := orchChannel(t, env, 2, "chB", upB.URL, "sk-b")
		fuseChannel(t, env, 1)
		fuseChannel(t, env, 2)
		pipe := &fakePipe{inbound: "openai", exhaustPass: true}
		out := env.srv.runRelay(env.call, pipe, []*routing.ResolvedChannel{chA, chB}, "m")
		if !out.done || out.exhausted != nil {
			t.Fatalf("旁路探测应成功：done=%v exhausted=%+v", out.done, out.exhausted)
		}
		if pipe.builds != 1 || pipe.builtURLs[0] != upA.URL {
			t.Fatalf("旁路应放行首选渠道 A，got builds=%d urls=%v", pipe.builds, pipe.builtURLs)
		}
	})

	// 用例 3：A 熔断 + B 无密钥 → 常规计划为空 → 旁路重试，A 仍被放行探测
	t.Run("空计划旁路：A熔断B无密钥仍探测A", func(t *testing.T) {
		env := orchSetup(t, 3)
		chA := orchChannel(t, env, 1, "chA", upA.URL, "sk-a")
		chB := orchChannel(t, env, 2, "chB", upB.URL) // 无密钥
		fuseChannel(t, env, 1)
		pipe := &fakePipe{inbound: "openai", exhaustPass: true}
		out := env.srv.runRelay(env.call, pipe, []*routing.ResolvedChannel{chA, chB}, "m")
		if !out.done || out.exhausted != nil {
			t.Fatalf("空计划旁路应成功探测 A：done=%v exhausted=%+v", out.done, out.exhausted)
		}
		if pipe.builds != 1 || pipe.builtURLs[0] != upA.URL {
			t.Fatalf("空计划应旁路放行 A，got builds=%d urls=%v", pipe.builds, pipe.builtURLs)
		}
	})
}

// TestRunRelay密钥级错误冷却与切换：401/403 不冷却换 key，429 设冷却并可跨渠道切换
func TestRunRelay密钥级错误冷却与切换(t *testing.T) {
	// 用例 1：同渠道两把 key，第一把 401 → 换第二把成功；401 不设冷却
	t.Run("401换下一把key不冷却", func(t *testing.T) {
		up := orchUpstream(t, func(w http.ResponseWriter, auth string) {
			if auth == "Bearer sk-a1" {
				w.WriteHeader(401)
				w.Write([]byte(`{"error":{"message":"bad key"}}`))
				return
			}
			w.WriteHeader(200)
			w.Write([]byte(`{"ok":true}`))
		})
		env := orchSetup(t, 3)
		ch := orchChannel(t, env, 1, "chA", up.URL, "sk-a1", "sk-a2")
		pipe := &fakePipe{inbound: "openai", exhaustPass: true}
		out := env.srv.runRelay(env.call, pipe, []*routing.ResolvedChannel{ch}, "m")
		if !out.done || out.exhausted != nil {
			t.Fatalf("应换 key 后成功：done=%v exhausted=%+v", out.done, out.exhausted)
		}
		if pipe.builds != 2 || pipe.bodyFinals != 1 {
			t.Fatalf("应先试 a1(401) 再 a2(200)，got builds=%d finals=%d", pipe.builds, pipe.bodyFinals)
		}
		k1 := keyRow(t, env, 101)
		if k1.CooldownUntil != 0 {
			t.Fatalf("401 不应设置冷却，got CooldownUntil=%d", k1.CooldownUntil)
		}
		if k1.LastError == nil || !strings.Contains(*k1.LastError, "上游 401") {
			t.Fatalf("401 应记密钥错误，got %v", k1.LastError)
		}
		k2 := keyRow(t, env, 102)
		if k2.LastError != nil {
			t.Fatalf("第二把 key 不应有错误，got %v", k2.LastError)
		}
	})

	// 用例 2：429（Retry-After: 120）→ 设冷却并换下一渠道
	t.Run("429按RetryAfter冷却并换渠道", func(t *testing.T) {
		up := orchUpstream(t, func(w http.ResponseWriter, auth string) {
			switch auth {
			case "Bearer sk-a1":
				w.Header().Set("Retry-After", "120")
				w.WriteHeader(429)
				w.Write([]byte(`{"error":{"message":"rate limited"}}`))
			default:
				w.WriteHeader(200)
				w.Write([]byte(`{"ok":true}`))
			}
		})
		env := orchSetup(t, 3)
		chA := orchChannel(t, env, 1, "chA", up.URL, "sk-a1")
		chB := orchChannel(t, env, 2, "chB", up.URL, "sk-b1")
		pipe := &fakePipe{inbound: "openai", exhaustPass: true}
		out := env.srv.runRelay(env.call, pipe, []*routing.ResolvedChannel{chA, chB}, "m")
		if !out.done || out.exhausted != nil {
			t.Fatalf("应换渠道后成功：done=%v exhausted=%+v", out.done, out.exhausted)
		}
		if pipe.builds != 2 || pipe.bodyFinals != 1 {
			t.Fatalf("应先试 A(429) 再 B(200)，got builds=%d finals=%d", pipe.builds, pipe.bodyFinals)
		}
		k := keyRow(t, env, 101)
		now := time.Now().Unix()
		if k.CooldownUntil < now+110 || k.CooldownUntil > now+130 {
			t.Fatalf("429 应按 Retry-After=120 冷却，got CooldownUntil=%d now=%d", k.CooldownUntil, now)
		}
	})
}

// TestRunRelay失败切换与过期快照清空：5xx/网络错误/HTML 拦截各自切换，
// 且失败切换清空上一轮残留的 lastStatus/lastBody/lastRetryAfter
func TestRunRelay失败切换与过期快照清空(t *testing.T) {
	// 用例 1：429 → 503：末次快照取 503 的状态/错误体/Retry-After
	t.Run("429后503取末次快照", func(t *testing.T) {
		up := orchUpstream(t, func(w http.ResponseWriter, auth string) {
			switch auth {
			case "Bearer sk-a1":
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(429)
				w.Write([]byte(`{"error":{"message":"rate limited"}}`))
			default:
				w.Header().Set("Retry-After", "30")
				w.WriteHeader(503)
				w.Write([]byte(`{"error":{"message":"overloaded"}}`))
			}
		})
		env := orchSetup(t, 3)
		chA := orchChannel(t, env, 1, "chA", up.URL, "sk-a1")
		chB := orchChannel(t, env, 2, "chB", up.URL, "sk-b1")
		pipe := &fakePipe{inbound: "openai", exhaustPass: true}
		out := env.srv.runRelay(env.call, pipe, []*routing.ResolvedChannel{chA, chB}, "m")
		if !out.done || out.exhausted == nil {
			t.Fatalf("应耗尽收尾：done=%v exhausted=%+v", out.done, out.exhausted)
		}
		if out.exhausted.status != 503 {
			t.Fatalf("末次快照应为 503，got %d", out.exhausted.status)
		}
		if !strings.Contains(string(out.exhausted.body), "overloaded") {
			t.Fatalf("末次快照应带 503 错误体，got %q", out.exhausted.body)
		}
		if out.exhausted.retryAfter != "30" {
			t.Fatalf("末次快照应带 503 的 Retry-After，got %q", out.exhausted.retryAfter)
		}
		if !strings.Contains(out.exhausted.src, "chB·") {
			t.Fatalf("末次来源应为渠道 B，got %q", out.exhausted.src)
		}
		if ch := channelRow(t, env, 2); ch.LastError == nil || !strings.Contains(*ch.LastError, "上游 503") {
			t.Fatalf("5xx 应记渠道错误，got %v", ch.LastError)
		}
	})

	// 用例 2：429 → HTML 拦截：无 HTTP 错误体可透传，快照清空并携带渠道来源
	t.Run("429后HTML拦截清空快照", func(t *testing.T) {
		up := orchUpstream(t, func(w http.ResponseWriter, auth string) {
			switch auth {
			case "Bearer sk-a1":
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(429)
				w.Write([]byte(`{"error":{"message":"rate limited"}}`))
			default:
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.WriteHeader(200)
				w.Write([]byte("<html><body>challenge</body></html>"))
			}
		})
		env := orchSetup(t, 3)
		chA := orchChannel(t, env, 1, "chA", up.URL, "sk-a1")
		chB := orchChannel(t, env, 2, "chB", up.URL, "sk-b1")
		pipe := &fakePipe{inbound: "openai", exhaustPass: true}
		out := env.srv.runRelay(env.call, pipe, []*routing.ResolvedChannel{chA, chB}, "m")
		if out.exhausted == nil {
			t.Fatalf("应耗尽收尾，got %+v", out)
		}
		if out.exhausted.status != 0 || out.exhausted.body != nil || out.exhausted.retryAfter != "" {
			t.Fatalf("HTML 失败应清空末次快照，got %+v", out.exhausted)
		}
		if !strings.Contains(out.exhausted.err, "HTML") {
			t.Fatalf("失败摘要应标注 HTML 拦截，got %q", out.exhausted.err)
		}
		if ch := channelRow(t, env, 2); ch.LastError == nil || !strings.Contains(*ch.LastError, "HTML") {
			t.Fatalf("HTML 拦截应记渠道错误（线路问题），got %v", ch.LastError)
		}
		if k := keyRow(t, env, 201); k.LastError != nil {
			t.Fatalf("HTML 拦截不属密钥问题，不应记密钥错误，got %v", k.LastError)
		}
	})

	// 用例 3：429 → 网络错误（死线路）：快照清空且不透传 429 错误体
	t.Run("429后网络错误清空快照", func(t *testing.T) {
		up := orchUpstream(t, func(w http.ResponseWriter, auth string) {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(429)
			w.Write([]byte(`{"error":{"message":"rate limited"}}`))
		})
		env := orchSetup(t, 3)
		chA := orchChannel(t, env, 1, "chA", up.URL, "sk-a1")
		chB := orchChannel(t, env, 2, "chB", "http://127.0.0.1:1", "sk-b1") // 不可达线路
		pipe := &fakePipe{inbound: "openai", exhaustPass: true}
		out := env.srv.runRelay(env.call, pipe, []*routing.ResolvedChannel{chA, chB}, "m")
		if out.exhausted == nil {
			t.Fatalf("应耗尽收尾，got %+v", out)
		}
		if out.exhausted.status != 0 || out.exhausted.body != nil || out.exhausted.retryAfter != "" {
			t.Fatalf("网络失败应清空末次快照，got %+v", out.exhausted)
		}
		if !strings.Contains(out.exhausted.err, "上游连接失败") {
			t.Fatalf("失败摘要应为网络错误，got %q", out.exhausted.err)
		}
		if ch := channelRow(t, env, 2); ch.LastError == nil || !strings.Contains(*ch.LastError, "上游连接失败") {
			t.Fatalf("网络失败应记渠道错误，got %v", ch.LastError)
		}
	})
}

// TestRunRelay流式首帧切换决策（FR-SG2）：首帧前失败（未写出字节）无损切换下一组合；
// 首帧已提交后即使流内错误也不切换，按流结局记账收尾
func TestRunRelay流式首帧切换决策(t *testing.T) {
	upA := orchUpstream(t, func(w http.ResponseWriter, auth string) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
	})
	upB := orchUpstream(t, func(w http.ResponseWriter, auth string) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
	})

	// 用例 1：A 首帧超时未提交 → 切换 B 成功
	t.Run("首帧前失败切换下一组合", func(t *testing.T) {
		env := orchSetup(t, 3)
		chA := orchChannel(t, env, 1, "chA", upA.URL, "sk-a")
		chB := orchChannel(t, env, 2, "chB", upB.URL, "sk-b")
		pipe := &fakePipe{inbound: "openai", streamWanted: true, exhaustPass: true,
			streamSeq: []fakeStreamResult{
				{fate: fateAborted, summary: "首帧窥探超时", committed: false},
				{fate: fateOK, committed: true},
			}}
		out := env.srv.runRelay(env.call, pipe, []*routing.ResolvedChannel{chA, chB}, "m")
		if !out.done || out.exhausted != nil {
			t.Fatalf("应切换后成功：done=%v exhausted=%+v", out.done, out.exhausted)
		}
		if pipe.builds != 2 || pipe.streamFinals != 2 {
			t.Fatalf("应先试 A（首帧失败）再试 B（成功），got builds=%d streamFinals=%d", pipe.builds, pipe.streamFinals)
		}
		if ch := channelRow(t, env, 1); ch.LastError == nil || !strings.Contains(*ch.LastError, "首帧窥探超时") {
			t.Fatalf("首帧前失败应记渠道错误，got %v", ch.LastError)
		}
	})

	// 用例 2：A 首帧已提交后流内错误 → 不切换，按结局记账收尾
	t.Run("首帧提交后不切换", func(t *testing.T) {
		env := orchSetup(t, 3)
		chA := orchChannel(t, env, 1, "chA", upA.URL, "sk-a")
		chB := orchChannel(t, env, 2, "chB", upB.URL, "sk-b")
		pipe := &fakePipe{inbound: "openai", streamWanted: true, exhaustPass: true,
			streamSeq: []fakeStreamResult{
				{fate: fateErrFrame, summary: "流内错误事件", committed: true},
			}}
		out := env.srv.runRelay(env.call, pipe, []*routing.ResolvedChannel{chA, chB}, "m")
		if !out.done || out.exhausted != nil {
			t.Fatalf("已提交的流应就地收尾：done=%v exhausted=%+v", out.done, out.exhausted)
		}
		if pipe.builds != 1 || pipe.streamFinals != 1 {
			t.Fatalf("首帧已写出后不应再切换，got builds=%d streamFinals=%d", pipe.builds, pipe.streamFinals)
		}
		if ch := channelRow(t, env, 1); ch.LastError == nil || !strings.Contains(*ch.LastError, "流内错误事件") {
			t.Fatalf("流内错误应记渠道错误，got %v", ch.LastError)
		}
	})
}

// TestRunRelay全部耗尽归因与记账：末次失败来源标注（lastSrc）、熔断分段记账
// （每渠道一次失败）、透传型与固定文案型两种耗尽收尾、失败尝试逐条落日志
func TestRunRelay全部耗尽归因与记账(t *testing.T) {
	up := orchUpstream(t, func(w http.ResponseWriter, auth string) {
		w.WriteHeader(500)
		w.Write([]byte(`{"error":{"message":"boom"}}`))
	})
	env := orchSetup(t, 1) // threshold=1：一次失败即写熔断行，便于断言
	chA := orchChannel(t, env, 1, "chA", up.URL, "sk-a")
	chB := orchChannel(t, env, 2, "chB", up.URL, "sk-b")

	// 逐次尝试失败落日志（FR-L1）：启动异步日志 Writer，flush 后断言行数与内容
	stop := make(chan struct{})
	go env.logs.Start(stop)
	t.Cleanup(func() { close(stop) })

	// 透传型管线：耗尽快照携带末次状态与来源标注
	t.Run("透传型耗尽带末次快照", func(t *testing.T) {
		pipe := &fakePipe{inbound: "openai", exhaustPass: true, exhaustMsg: "全部上游不可达"}
		out := env.srv.runRelay(env.call, pipe, []*routing.ResolvedChannel{chA, chB}, "m")
		if !out.done || out.exhausted == nil {
			t.Fatalf("应耗尽收尾：done=%v exhausted=%+v", out.done, out.exhausted)
		}
		if out.exhausted.status != 500 || !strings.Contains(string(out.exhausted.body), "boom") {
			t.Fatalf("末次快照应携带 500 错误体，got %+v", out.exhausted)
		}
		if !strings.Contains(out.exhausted.src, "chB·") {
			t.Fatalf("末次来源应为渠道 B，got %q", out.exhausted.src)
		}
	})

	// 固定文案型管线（如 images/embeddings）：不透传上游错误体，快照仍生成
	t.Run("固定文案型耗尽不透传", func(t *testing.T) {
		pipe := &fakePipe{inbound: "openai", exhaustPass: false, exhaustMsg: "无可用上游"}
		out := env.srv.runRelay(env.call, pipe, []*routing.ResolvedChannel{chA, chB}, "m")
		if !out.done || out.exhausted == nil {
			t.Fatalf("应耗尽收尾：done=%v exhausted=%+v", out.done, out.exhausted)
		}
		if out.exhausted.status != 500 {
			t.Fatalf("固定文案型仍应生成末次快照，got %+v", out.exhausted)
		}
	})

	// 熔断分段记账：每渠道段落耗尽各记一次失败（threshold=1 即写行）
	var rows []store.BreakerState
	if err := env.st.DB().Where("model = ?", "m").Find(&rows).Error; err != nil {
		t.Fatalf("查询熔断状态失败: %v", err)
	}
	got := map[int64]bool{}
	for _, r := range rows {
		got[r.ChannelID] = true
	}
	if !got[1] || !got[2] {
		t.Fatalf("两渠道段落耗尽应各记一次熔断失败，got rows=%v", rows)
	}

	// 逐次失败尝试逐条落日志（异步 flush，轮询至多 5s）
	var logRows []store.Log
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		env.st.DB().Where("model = ?", "m").Order("id").Find(&logRows)
		if len(logRows) >= 4 { // 两个子用例 × 各 2 次失败尝试
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(logRows) < 4 {
		t.Fatalf("失败尝试应逐条落日志（期望 ≥4 行），got %d", len(logRows))
	}
	for _, l := range logRows {
		if l.StatusCode == nil || *l.StatusCode != 500 {
			t.Fatalf("失败日志状态码应为 500，got %+v", l.StatusCode)
		}
		if l.Error == nil || !strings.Contains(*l.Error, "上游 500") {
			t.Fatalf("失败日志应带失败摘要，got %v", l.Error)
		}
		if l.UserID != 1 || l.TokenID == nil || *l.TokenID != 7 {
			t.Fatalf("日志应带调用方身份快照，got user=%d token=%v", l.UserID, l.TokenID)
		}
		if l.ChannelID == nil || *l.ChannelID == 0 {
			t.Fatalf("日志应带渠道归属，got %v", l.ChannelID)
		}
	}
}
