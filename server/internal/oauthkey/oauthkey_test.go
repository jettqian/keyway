package oauthkey

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"keyway/internal/store"
)

func setupStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(store.Options{DataDir: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// fakeRefresher 记录刷新调用的测试桩
type fakeRefresher struct {
	mu    sync.Mutex
	calls int
	dead  bool // true = 返回 4xx 死令牌错误
	fail  bool // true = 返回 5xx 暂时错误
}

func (f *fakeRefresher) RefreshToken(ctx context.Context, client *http.Client, b *Bundle) error {
	f.mu.Lock()
	f.calls++
	dead, fail := f.dead, f.fail
	f.mu.Unlock()
	if dead {
		return &TokenEndpointError{Status: http.StatusBadRequest, Code: "invalid_grant"}
	}
	if fail {
		return &TokenEndpointError{Status: http.StatusBadGateway}
	}
	b.AccessToken = "new-access"
	b.ExpiresAt = time.Now().Add(time.Hour).Unix()
	b.RefreshedAt = time.Now().Unix()
	return nil
}

func (f *fakeRefresher) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// refresherFunc 函数式 Refresher 适配
type refresherFunc func(ctx context.Context, client *http.Client, b *Bundle) error

func (f refresherFunc) RefreshToken(ctx context.Context, client *http.Client, b *Bundle) error {
	return f(ctx, client, b)
}

var seedSeq int64

func seedKey(t *testing.T, st *store.Store, secret string, b Bundle) *store.Key {
	t.Helper()
	enc, err := EncryptBundle(secret, &b)
	if err != nil {
		t.Fatal(err)
	}
	name := "oauth-test-" + strconv.FormatInt(atomic.AddInt64(&seedSeq, 1), 10)
	k := &store.Key{UserID: 1, Name: name, ValueEnc: enc, Kind: "fake", Status: 1}
	if err := st.DB().Create(k).Error; err != nil {
		t.Fatal(err)
	}
	return k
}

func newTestLifecycle(t *testing.T) (*store.Store, *Lifecycle, string) {
	t.Helper()
	st := setupStore(t)
	secret := strings.Repeat("s", 32)
	return st, NewLifecycle(st, secret, "Fake", nil), secret
}

// ---------- Lifecycle：Bundle 存取 ----------

func TestBundleRoundTripAndCreateKey(t *testing.T) {
	st, lc, secret := newTestLifecycle(t)
	b := Bundle{AccessToken: "a", RefreshToken: "r", AccountID: "acct", Plan: "max", Email: "u@x.com", ExpiresAt: 42, RefreshedAt: 7}
	enc, err := EncryptBundle(secret, &b)
	if err != nil {
		t.Fatal(err)
	}
	got, err := DecryptBundle(secret, enc)
	if err != nil {
		t.Fatal(err)
	}
	if *got != b {
		t.Fatalf("Bundle 往返不一致: %+v vs %+v", got, b)
	}
	k, err := lc.CreateKey(5, "", "fake", func(b *Bundle) string { return "auto-" + b.AccountID }, b)
	if err != nil {
		t.Fatal(err)
	}
	if k.Kind != "fake" || k.Name != "auto-acct" || k.UserID != 5 {
		t.Fatalf("CreateKey 元数据异常: %+v", k)
	}
	if _, err := DecryptBundle(secret, k.ValueEnc); err != nil {
		t.Fatalf("落库密钥解密失败: %v", err)
	}
	// 显式命名撞名如实报错；自动命名撞名加随机后缀重试一次
	if _, err := lc.CreateKey(5, "", "fake", func(b *Bundle) string { return "auto-" + b.AccountID }, b); err != nil {
		t.Fatalf("自动命名撞名应加后缀重试: %v", err)
	}
	if _, err := lc.CreateKey(5, "auto-acct", "fake", nil, b); err == nil || !strings.Contains(err.Error(), "同名密钥已存在") {
		t.Fatalf("显式命名撞名应如实报错，实际 %v", err)
	}
	_ = st
}

// ---------- Lifecycle：EnsureFresh / singleflight / 软过期 ----------

func TestEnsureFreshNoRefreshWhenFresh(t *testing.T) {
	_, lc, secret := newTestLifecycle(t)
	r := &fakeRefresher{}
	k := seedKey(t, lc.store, secret, Bundle{
		AccessToken: "live", RefreshToken: "rt",
		ExpiresAt: time.Now().Add(time.Hour).Unix(), RefreshedAt: time.Now().Unix(),
	})
	b, err := lc.EnsureFresh(context.Background(), k, nil, r)
	if err != nil || b.AccessToken != "live" {
		t.Fatalf("余量充足不应刷新: %+v %v", b, err)
	}
	if r.count() != 0 {
		t.Fatalf("不应请求令牌端点，实际 %d 次", r.count())
	}
}

func TestSingleflightMergesConcurrentRefresh(t *testing.T) {
	_, lc, secret := newTestLifecycle(t)
	k := seedKey(t, lc.store, secret, Bundle{
		AccessToken: "expiring", RefreshToken: "rt",
		ExpiresAt: time.Now().Add(-time.Minute).Unix(),
	})
	r := &fakeRefresher{}

	var wg sync.WaitGroup
	toks := make([]string, 5)
	errs := make([]error, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			b, err := lc.EnsureFresh(context.Background(), k, nil, r)
			toks[i], errs[i] = b.AccessToken, err
		}(i)
	}
	wg.Wait()
	for i := range errs {
		if errs[i] != nil || toks[i] != "new-access" {
			t.Fatalf("EnsureFresh[%d] 异常: tok=%q err=%v", i, toks[i], errs[i])
		}
	}
	if n := r.count(); n != 1 {
		t.Fatalf("并发下应只刷新一次，实际 %d 次", n)
	}
}

func TestSoftExpiredForcesRefresh(t *testing.T) {
	_, lc, secret := newTestLifecycle(t)
	r := &fakeRefresher{}
	// JWT exp 还有 72h，但获取时刻在 8h 前（超过 accessLifetime）→ 软过期强制刷新
	k := seedKey(t, lc.store, secret, Bundle{
		AccessToken: "stale", RefreshToken: "rt",
		ExpiresAt:   time.Now().Add(72 * time.Hour).Unix(),
		RefreshedAt: time.Now().Add(-8 * time.Hour).Unix(),
	})
	b, err := lc.EnsureFresh(context.Background(), k, nil, r)
	if err != nil || b.AccessToken != "new-access" {
		t.Fatalf("软过期应触发刷新: %+v %v", b, err)
	}
	// 刷新后 RefreshedAt 重置，不再触发
	r2 := &fakeRefresher{}
	if _, err := lc.EnsureFresh(context.Background(), k, nil, r2); err != nil {
		t.Fatal(err)
	}
	if r2.count() != 0 {
		t.Fatalf("软过期刷新后不应再次触发，实际 %d 次", r2.count())
	}
	// RefreshedAt 缺省（存量 bundle）回退密钥创建时刻
	r3 := &fakeRefresher{}
	k2 := seedKey(t, lc.store, secret, Bundle{
		AccessToken: "legacy", RefreshToken: "rt",
		ExpiresAt: time.Now().Add(72 * time.Hour).Unix(),
	})
	if err := lc.store.DB().Model(&store.Key{}).Where("id = ?", k2.ID).
		Update("created_at", time.Now().Add(-8*time.Hour).Unix()).Error; err != nil {
		t.Fatal(err)
	}
	// 从库中重读（软过期锚点回退用密钥行 created_at）
	if err := lc.store.DB().First(k2, k2.ID).Error; err != nil {
		t.Fatal(err)
	}
	b2, err := lc.EnsureFresh(context.Background(), k2, nil, r3)
	if err != nil || b2.AccessToken != "new-access" {
		t.Fatalf("存量 bundle 应按创建时刻软过期刷新: %+v %v", b2, err)
	}
}

func TestRefreshReadsLatestStoredBundle(t *testing.T) {
	_, lc, secret := newTestLifecycle(t)
	r := &fakeRefresher{}
	k := seedKey(t, lc.store, secret, Bundle{
		AccessToken: "stale", RefreshToken: "rt-gone",
		ExpiresAt: time.Now().Add(-time.Minute).Unix(),
	})
	if err := lc.Persist(k.ID, Bundle{
		AccessToken: "latest", RefreshToken: "rt-latest",
		ExpiresAt: time.Now().Add(time.Hour).Unix(), RefreshedAt: time.Now().Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	b, err := lc.EnsureFresh(context.Background(), k, nil, r)
	if err != nil || b.AccessToken != "latest" {
		t.Fatalf("应返回库中最新令牌: %+v %v", b, err)
	}
	if n := r.count(); n != 0 {
		t.Fatalf("库中令牌已新鲜，不应再请求令牌端点，实际 %d 次", n)
	}
}

// ---------- Lifecycle：失败退避与密钥冷却 ----------

func TestRefreshFailureBackoffAndCooldown(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		backoff  time.Duration
		wantHint bool // last_error 是否提示重新登录
	}{
		{"5xx 暂时失败短退避", http.StatusBadGateway, RetryBackoff, false},
		{"4xx 死令牌长退避", http.StatusBadRequest, DeadBackoff, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, lc, secret := newTestLifecycle(t)
			k := seedKey(t, lc.store, secret, Bundle{AccessToken: "a", RefreshToken: "rt", ExpiresAt: time.Now().Add(-time.Minute).Unix()})
			r := &fakeRefresher{}
			r.mu.Lock()
			r.dead = tc.status == http.StatusBadRequest
			r.fail = tc.status == http.StatusBadGateway
			r.mu.Unlock()

			// 三次尝试全部失败：退避期内只有第一次会打令牌端点
			for i := 0; i < 3; i++ {
				if _, err := lc.EnsureFresh(context.Background(), k, nil, r); err == nil {
					t.Fatal("刷新失败应报错")
				}
			}
			if n := r.count(); n != 1 {
				t.Fatalf("退避期内不应重复请求令牌端点，实际 %d 次", n)
			}
			var row store.Key
			if err := lc.store.DB().First(&row, k.ID).Error; err != nil {
				t.Fatal(err)
			}
			want := time.Now().Add(tc.backoff).Unix()
			if row.CooldownUntil < want-5 || row.CooldownUntil > want+5 {
				t.Fatalf("密钥冷却应约为 %v，实际 cooldown_until=%d", tc.backoff, row.CooldownUntil)
			}
			if row.LastError == nil || strings.Contains(*row.LastError, "重新登录") != tc.wantHint {
				t.Fatalf("last_error 重新登录提示不符: %v", row.LastError)
			}

			// 手动 RefreshNow 可突破退避；成功后撤销冷却与错误
			r.mu.Lock()
			r.dead, r.fail = false, false
			r.mu.Unlock()
			if err := lc.RefreshNow(context.Background(), k, nil, r); err != nil {
				t.Fatalf("手动刷新应无视退避并成功: %v", err)
			}
			if n := r.count(); n != 2 {
				t.Fatalf("手动刷新应请求令牌端点，实际累计 %d 次", n)
			}
			var fresh store.Key
			lc.store.DB().First(&fresh, k.ID)
			if fresh.CooldownUntil != 0 || fresh.LastError != nil {
				t.Fatalf("刷新成功后应清除冷却与错误: cooldown=%d err=%v", fresh.CooldownUntil, fresh.LastError)
			}
		})
	}
}

// 刷新成功只撤销刷新失败设下的冷却，更晚到期的 429/402 冷却保留
func TestRefreshSuccessKeepsQuotaCooldown(t *testing.T) {
	_, lc, secret := newTestLifecycle(t)
	r := &fakeRefresher{fail: true}
	k := seedKey(t, lc.store, secret, Bundle{AccessToken: "a", RefreshToken: "rt", ExpiresAt: 1})
	if _, err := lc.EnsureFresh(context.Background(), k, nil, r); err == nil {
		t.Fatal("刷新失败应报错")
	}
	quota := time.Now().Add(5 * time.Hour).Unix()
	if err := lc.store.DB().Model(&store.Key{}).Where("id = ?", k.ID).Update("cooldown_until", quota).Error; err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	r.fail = false
	r.mu.Unlock()
	if err := lc.RefreshNow(context.Background(), k, nil, r); err != nil {
		t.Fatal(err)
	}
	var row store.Key
	lc.store.DB().First(&row, k.ID)
	if row.CooldownUntil != quota {
		t.Fatalf("额度冷却不应被刷新成功清除: %d", row.CooldownUntil)
	}
}

// 401 强制刷新自愈：ForceRefresh 尊重死令牌退避，仅手动 RefreshNow 可突破；
// 退避清除后自愈路径恢复可用
func TestForceRefreshSelfHealRespectsBackoff(t *testing.T) {
	_, lc, secret := newTestLifecycle(t)
	k := seedKey(t, lc.store, secret, Bundle{
		AccessToken: "revoked", RefreshToken: "rt-dead",
		ExpiresAt: time.Now().Add(24 * time.Hour).Unix(), RefreshedAt: time.Now().Unix(),
	})
	r := &fakeRefresher{dead: true}

	if _, err := lc.ForceRefresh(context.Background(), k, nil, r); err == nil {
		t.Fatal("第一次 ForceRefresh 应失败")
	}
	if _, err := lc.ForceRefresh(context.Background(), k, nil, r); err == nil {
		t.Fatal("退避期内 ForceRefresh 应报错")
	}
	if _, err := lc.EnsureFresh(context.Background(), k, nil, r); err == nil {
		t.Fatal("死令牌退避期内 EnsureFresh 应短路报错")
	}
	if n := r.count(); n != 1 {
		t.Fatalf("退避期内不应重复打令牌端点，实际 %d 次", n)
	}
	r.mu.Lock()
	r.dead = false
	r.mu.Unlock()
	if err := lc.RefreshNow(context.Background(), k, nil, r); err != nil {
		t.Fatalf("手动刷新应突破退避: %v", err)
	}
	if _, err := lc.ForceRefresh(context.Background(), k, nil, r); err != nil {
		t.Fatalf("退避清除后 ForceRefresh 应可用: %v", err)
	}
}

// 调用方取消只放弃等待：刷新在后台跑完并落库
func TestRefreshSurvivesCallerCancel(t *testing.T) {
	_, lc, secret := newTestLifecycle(t)
	k := seedKey(t, lc.store, secret, Bundle{AccessToken: "a", RefreshToken: "rt", ExpiresAt: 1})
	entered, release := make(chan struct{}), make(chan struct{})
	r := refresherFunc(func(ctx context.Context, client *http.Client, b *Bundle) error {
		close(entered)
		<-release
		b.AccessToken = "new-access"
		b.ExpiresAt = time.Now().Add(time.Hour).Unix()
		b.RefreshedAt = time.Now().Unix()
		return nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		_, err := lc.EnsureFresh(ctx, k, nil, r)
		errc <- err
	}()
	<-entered
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("取消后应立即返回 context.Canceled，实际 %v", err)
	}
	close(release)
	// 后台刷新完成后落库可查
	deadline := time.After(2 * time.Second)
	for {
		var row store.Key
		if err := lc.store.DB().First(&row, k.ID).Error; err != nil {
			t.Fatal(err)
		}
		b, err := DecryptBundle(secret, row.ValueEnc)
		if err == nil && b.AccessToken == "new-access" {
			return
		}
		select {
		case <-deadline:
			t.Fatal("调用方取消后刷新仍应落库")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// ---------- SessionStore ----------

type sessionPayload struct{ Verifier string }

func TestSessionStoreTTLAndGC(t *testing.T) {
	s := NewSessionStore[sessionPayload](SessionOptions{MaxPerUser: 5, MaxTotal: 500})
	s.Put("st-live", sessionPayload{"v-live"}, 1, time.Minute)
	s.Put("st-expired", sessionPayload{"v-old"}, 1, -time.Minute)

	if _, _, _, ok := s.Peek("st-expired"); ok {
		t.Fatal("过期会话应视同不存在")
	}
	if _, ok := s.Snapshot()["st-expired"]; ok {
		t.Fatal("过期会话应被 Peek 顺手清理")
	}
	if p, owner, _, ok := s.Peek("st-live"); !ok || owner != 1 || p.Verifier != "v-live" {
		t.Fatalf("未过期会话应可见: %v", ok)
	}
	// Peek 不消费；Remove 一次性删除
	s.Remove("st-live")
	if _, _, _, ok := s.Peek("st-live"); ok {
		t.Fatal("Remove 后会话应不存在")
	}
}

func TestSessionStoreCapsPerUserAndTotal(t *testing.T) {
	// 单用户上限：超出淘汰最早过期的，不影响其他用户
	s := NewSessionStore[sessionPayload](SessionOptions{MaxPerUser: 2, MaxTotal: 100})
	for i := 0; i < 5; i++ {
		s.Put("u1-"+string(rune('a'+i)), sessionPayload{}, 1, time.Minute)
	}
	s.Put("u2-x", sessionPayload{}, 2, time.Minute)
	counts := map[int64]int{}
	for _, e := range s.Snapshot() {
		counts[e.UserID]++
	}
	if counts[1] != 2 {
		t.Fatalf("单用户会话应被淘汰到 2，实际 %d", counts[1])
	}
	if counts[2] != 1 {
		t.Fatalf("其他用户不受影响，实际 %d", counts[2])
	}
	// 全局上限：达上限即淘汰最早过期的（插入后恰好压在上限）
	s2 := NewSessionStore[sessionPayload](SessionOptions{MaxPerUser: 100, MaxTotal: 3})
	for i := 0; i < 5; i++ {
		s2.Put("g-"+string(rune('a'+i)), sessionPayload{}, 1, time.Minute)
	}
	if n := len(s2.Snapshot()); n != 3 {
		t.Fatalf("全局上限应保留 %d 条，实际 %d", 3, n)
	}
}

func TestSessionStoreMatchUniqueAndMutate(t *testing.T) {
	s := NewSessionStore[sessionPayload](SessionOptions{MaxPerUser: 5, MaxTotal: 500})
	if _, ok := s.MatchUnique(1); ok {
		t.Fatal("无会话时不应匹配")
	}
	s.Put("s1", sessionPayload{"v1"}, 1, time.Minute)
	if st, ok := s.MatchUnique(1); !ok || st != "s1" {
		t.Fatalf("唯一会话应匹配: %q %v", st, ok)
	}
	s.Put("s2", sessionPayload{"v2"}, 1, time.Minute)
	if _, ok := s.MatchUnique(1); ok {
		t.Fatal("多条会话不应自动匹配")
	}
	if !s.Mutate("s1", func(p *sessionPayload) { p.Verifier = "mutated" }) {
		t.Fatal("Mutate 应命中存在的会话")
	}
	if p, _, _, _ := s.Peek("s1"); p.Verifier != "mutated" {
		t.Fatalf("Mutate 未生效: %+v", p)
	}
	if s.UpdateIf("s1", func(p *sessionPayload) bool { return false }, func(p *sessionPayload) { p.Verifier = "no" }) {
		t.Fatal("cond 为假时 UpdateIf 不应执行")
	}
	if p, _, _, _ := s.Peek("s1"); p.Verifier != "mutated" {
		t.Fatalf("cond 为假时负载不应被修改: %+v", p)
	}
	if !s.UpdateIf("s1", func(p *sessionPayload) bool { return p.Verifier == "mutated" }, func(p *sessionPayload) { p.Verifier = "updated" }) {
		t.Fatal("cond 为真时 UpdateIf 应执行")
	}
	if s.Mutate("missing", func(p *sessionPayload) {}) {
		t.Fatal("不存在的会话 Mutate 应返回 false")
	}
}

// ---------- Registry ----------

// fakeProvider 最小 Provider 实现（Registry 分发测试用）
type fakeProvider struct {
	kind   string
	protos map[string]bool
}

func (f *fakeProvider) Kind() string               { return f.kind }
func (f *fakeProvider) DisplayName() string        { return "Fake-" + f.kind }
func (f *fakeProvider) IsBackendURL(u string) bool { return true }
func (f *fakeProvider) BackendHint() string        { return "fake-backend" }
func (f *fakeProvider) ErrNotBackendURL() error    { return errors.New("fake: 非后端") }
func (f *fakeProvider) SupportsProtocol(proto string) bool {
	return f.protos[proto]
}
func (f *fakeProvider) ProbeShapes() []string { return []string{ProtoOpenAI} }
func (f *fakeProvider) EnsureFresh(ctx context.Context, k *store.Key, c *http.Client) (Credential, error) {
	return Credential{AccessToken: "tok-" + f.kind, AccountID: "acct"}, nil
}
func (f *fakeProvider) ForceRefresh(ctx context.Context, k *store.Key, c *http.Client) (Credential, error) {
	return Credential{AccessToken: "forced-" + f.kind}, nil
}
func (f *fakeProvider) RefreshNowWithClient(ctx context.Context, k *store.Key, c *http.Client) error {
	return nil
}
func (f *fakeProvider) ApplyHeaders(h http.Header, cred Credential) {
	h.Set("Authorization", "Bearer "+cred.AccessToken)
}
func (f *fakeProvider) PrepareRequest(body map[string]any)         {}
func (f *fakeProvider) AdjustEndpoint(baseURL, path string) string { return baseURL + path }
func (f *fakeProvider) UsageLimitReset(body []byte) (int64, bool)  { return 0, false }
func (f *fakeProvider) InspectMeta(secret string, enc []byte) *AccountMeta {
	return &AccountMeta{AccountID: "acct", Plan: "pro"}
}

func TestRegistryDispatch(t *testing.T) {
	gpt := &fakeProvider{kind: "chatgpt", protos: map[string]bool{ProtoOpenAIResponses: true}}
	cla := &fakeProvider{kind: "claude", protos: map[string]bool{ProtoAnthropic: true}}
	r := NewRegistry(gpt, cla)

	// 未注册 kind：Lookup / IsOAuthKind / Supports 均 false
	if _, ok := r.Lookup("api"); ok {
		t.Fatal("常规 api kind 不应命中供应商")
	}
	if r.IsOAuthKind("api") {
		t.Fatal("常规 api kind 不应是 OAuth kind")
	}
	if r.Supports("api", ProtoOpenAI) {
		t.Fatal("未注册 kind Supports 应为 false")
	}
	// 已注册 kind：分发到位
	if p, ok := r.Lookup("chatgpt"); !ok || p != gpt {
		t.Fatal("chatgpt 应分发到对应供应商")
	}
	if !r.IsOAuthKind("claude") {
		t.Fatal("claude 应为 OAuth kind")
	}
	// 协议兼容性分发（替代散落的 withoutChatGPTKeys / withoutClaudeKeys 分支）
	cases := []struct {
		kind  string
		proto string
		want  bool
	}{
		{"chatgpt", ProtoOpenAIResponses, true},
		{"chatgpt", ProtoOpenAI, false},
		{"chatgpt", ProtoOpenAIPassthrough, false},
		{"claude", ProtoAnthropic, true},
		{"claude", ProtoOpenAI, false},
		{"claude", ProtoGemini, false},
		{"api", ProtoOpenAI, false},
	}
	for _, tc := range cases {
		if got := r.Supports(tc.kind, tc.proto); got != tc.want {
			t.Errorf("Supports(%s, %s) = %v，期望 %v", tc.kind, tc.proto, got, tc.want)
		}
	}
	// 展示名（注册顺序）
	if names := r.DisplayNames(); len(names) != 2 || names[0] != "Fake-chatgpt" || names[1] != "Fake-claude" {
		t.Fatalf("DisplayNames 异常: %v", names)
	}
	// EnsureFresh 经注册的分发路径拿到对应凭据
	p, _ := r.Lookup("claude")
	cred, err := p.EnsureFresh(context.Background(), &store.Key{}, nil)
	if err != nil || cred.AccessToken != "tok-claude" {
		t.Fatalf("分发取凭据异常: %+v %v", cred, err)
	}
}

// Provider 接口由真实 Manager 满足的静态断言在 chatgpt / claude 包各自的
// 适配层测试中覆盖；此处以 fakeProvider 验证 Registry 的分发与默认行为
var _ Provider = (*fakeProvider)(nil)
