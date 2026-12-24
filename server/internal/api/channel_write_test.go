package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"keyway/internal/oauthkey"
	"keyway/internal/store"
)

// testServer 构建带内存库的 Server（注册表空 = 无 OAuth 供应商；个别用例
// 按需注册假供应商覆盖密钥绑定校验）
func testServer(t *testing.T) *Server {
	t.Helper()
	st, err := store.Open(store.Options{DataDir: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return New(st, strings.Repeat("a", 32), nil, nil, nil, nil, nil, "", oauthkey.NewRegistry(), nil)
}

// fakeProvider 测试用 OAuth 供应商（只实现绑定校验用到的方法）
type fakeProvider struct{ kind string }

func (f *fakeProvider) Kind() string        { return f.kind }
func (f *fakeProvider) DisplayName() string { return strings.ToUpper(f.kind[:1]) + f.kind[1:] }
func (f *fakeProvider) IsBackendURL(u string) bool {
	return strings.HasPrefix(u, "https://"+f.kind+".example.com")
}
func (f *fakeProvider) BackendHint() string          { return "https://" + f.kind + ".example.com" }
func (f *fakeProvider) ErrNotBackendURL() error      { return nil }
func (f *fakeProvider) SupportsProtocol(string) bool { return true }
func (f *fakeProvider) ProbeShapes() []string        { return nil }
func (f *fakeProvider) EnsureFresh(context.Context, *store.Key, *http.Client) (oauthkey.Credential, error) {
	return oauthkey.Credential{}, nil
}
func (f *fakeProvider) ForceRefresh(context.Context, *store.Key, *http.Client) (oauthkey.Credential, error) {
	return oauthkey.Credential{}, nil
}
func (f *fakeProvider) RefreshNowWithClient(context.Context, *store.Key, *http.Client) error {
	return nil
}
func (f *fakeProvider) ApplyHeaders(http.Header, oauthkey.Credential)    {}
func (f *fakeProvider) PrepareRequest(map[string]any)                    {}
func (f *fakeProvider) AdjustEndpoint(baseURL, path string) string       { return baseURL + path }
func (f *fakeProvider) UsageLimitReset([]byte) (int64, bool)             { return 0, false }
func (f *fakeProvider) InspectMeta(string, []byte) *oauthkey.AccountMeta { return nil }

// keySpec 测试库密钥种子（owned = 是否入库为本用户密钥；未入库即不存在/他人）
type keySpec struct {
	id    int64
	kind  string
	owned bool
}

// 必备字段基线（名称 / 线路 / 转发模式 / 启用 + 已入库的 100 号 API 密钥），
// 各用例在其上覆写差异字段
func baseInput() channelInput {
	return channelInput{
		Name: "ch", Type: "openai", ForwardMode: "convert", Enabled: true,
		BaseURLs: []string{"https://api.openai.com"}, KeyIDs: []int64{100},
	}
}

// 表驱动覆盖三入口（创建/编辑/导入）统一校验序列与字段应用：
// 基础字段、个人代理、仅代理策略边界、密钥归属、OAuth/API 密钥绑定与
// 计价模式应用
func TestValidateAndApplyChannelWrite(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode channelWriteMode
		// ch 已有个人代理（编辑模式口径：地址留空沿用）
		hasExistingProxy bool
		mutate           func(*channelInput)
		// 测试库密钥种子（owned 才入库；创建/编辑按库查类型与归属）
		keys []keySpec
		// 导入模式注入的类型映射（默认 = keys 的 kind，未列出的按 api 兜底）
		importKinds map[int64]string
		wantMsg     string
		check       func(t *testing.T, ch *store.Channel)
	}{
		// ---- ① 基础字段校验（三入口同链） ----
		{"名称为空", channelWriteCreate, false,
			func(in *channelInput) { in.Name = " " }, nil, nil, "名称不能为空", nil},
		{"转发模式非法", channelWriteUpdate, false,
			func(in *channelInput) { in.ForwardMode = "both" }, nil, nil, "转发模式必须为 passthrough 或 convert", nil},
		{"转换模式未指定协议", channelWriteImport, false,
			func(in *channelInput) { in.Type = "" }, nil, nil, "跨协议转换模式必须指定目标协议", nil},
		{"线路数量为零", channelWriteCreate, false,
			func(in *channelInput) { in.BaseURLs = nil }, nil, nil, "线路数量须为 1~5", nil},
		{"启用未绑密钥", channelWriteUpdate, false,
			func(in *channelInput) { in.KeyIDs = nil }, nil, nil, "启用中的渠道须绑定 1~5 把密钥", nil},
		{"停用零密钥作为草稿", channelWriteImport, false,
			func(in *channelInput) { in.Enabled = false; in.KeyIDs = nil }, nil, nil, "", nil},
		{"计价模式非法", channelWriteCreate, false,
			func(in *channelInput) { in.PricingMode = "eur" }, nil, nil, "计价模式须为 usd 或 cny_ratio", nil},
		{"人民币渠道缺换算比", channelWriteImport, false,
			func(in *channelInput) { in.PricingMode = "cny_ratio" }, nil, nil, "人民币渠道须填写换算比", nil},
		{"倍率为负", channelWriteCreate, false,
			func(in *channelInput) { in.PriceMultiplier = -1 }, nil, nil, "价格倍率不能为负", nil},
		// ---- ② 个人代理地址校验 ----
		{"个人代理地址非法", channelWriteCreate, false,
			func(in *channelInput) { in.ProxyURL = "://bad" }, nil, nil, "个人代理地址无效", nil},
		// ---- ③ 仅代理策略边界（三入口口径：创建/导入看新地址，编辑另计已有代理） ----
		{"创建仅代理且无任何代理", channelWriteCreate, false,
			func(in *channelInput) { in.ProxyPolicy = "proxy_only" }, nil, nil, "仅代理策略要求先配置个人代理或开启公共代理", nil},
		{"导入仅代理且无任何代理", channelWriteImport, false,
			func(in *channelInput) { in.ProxyPolicy = "proxy_only" }, nil, nil, "仅代理策略要求先配置个人代理或开启公共代理", nil},
		{"编辑仅代理沿用已有个人代理", channelWriteUpdate, true,
			func(in *channelInput) { in.ProxyPolicy = "proxy_only" }, nil, nil, "", nil},
		{"编辑仅代理无已有代理", channelWriteUpdate, false,
			func(in *channelInput) { in.ProxyPolicy = "proxy_only" }, nil, nil, "仅代理策略要求先配置个人代理或开启公共代理", nil},
		{"仅代理开启公共代理放行", channelWriteCreate, false,
			func(in *channelInput) { in.ProxyPolicy = "proxy_only"; in.AllowPublicProxy = true }, nil, nil, "", nil},
		{"仅代理配置个人代理放行", channelWriteImport, false,
			func(in *channelInput) { in.ProxyPolicy = "proxy_only"; in.ProxyURL = "socks5://127.0.0.1:1080" }, nil, nil, "", nil},
		// ---- ④ 密钥归属（导入按名称重映射天然成立，跳过查库） ----
		{"创建绑定不存在密钥", channelWriteCreate, false,
			func(in *channelInput) { in.KeyIDs = []int64{999} }, nil, nil, "包含不属于你的密钥", nil},
		{"导入跳过归属查库", channelWriteImport, false,
			func(in *channelInput) { in.KeyIDs = []int64{77} }, nil, nil, "", nil},
		// ---- ⑤ 密钥绑定校验（OAuth 账号密钥线路限制与混绑禁止） ----
		{"OAuth 密钥线路须指向官方后端", channelWriteCreate, false,
			func(in *channelInput) { in.KeyIDs = []int64{1} },
			[]keySpec{{id: 1, kind: "fake", owned: true}}, nil, "线路只能是", nil},
		{"OAuth 密钥指向官方后端放行", channelWriteUpdate, false,
			func(in *channelInput) {
				in.KeyIDs = []int64{1}
				in.BaseURLs = []string{"https://fake.example.com/v1"}
			},
			[]keySpec{{id: 1, kind: "fake", owned: true}}, nil, "", nil},
		{"OAuth 与 API 密钥混绑", channelWriteCreate, false,
			func(in *channelInput) { in.KeyIDs = []int64{1, 2} },
			[]keySpec{{id: 1, kind: "fake", owned: true}, {id: 2, kind: "api", owned: true}}, nil,
			"不能与常规 API 密钥绑定", nil},
		{"导入注入类型映射校验混绑", channelWriteImport, false,
			func(in *channelInput) { in.KeyIDs = []int64{9, 10} }, nil,
			map[int64]string{9: "fake", 10: "api"}, "不能与常规 API 密钥绑定", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testServer(t)
			// 注册假 OAuth 供应商（kind=fake），驱动 IsOAuthKind / IsBackendURL 分支
			s.OAuth.Register(&fakeProvider{kind: "fake"})
			// 基线密钥：100 号 API 密钥（baseInput 默认绑定，归属本用户）
			seeds := append([]keySpec{{id: 100, kind: store.KeyKindAPI, owned: true}}, tc.keys...)
			for _, ks := range seeds {
				if !ks.owned {
					continue
				}
				k := store.Key{ID: ks.id, UserID: 1, Name: "k" + string(rune('0'+ks.id)), Kind: ks.kind, ValueEnc: []byte("enc")}
				if err := s.Store.DB().Create(&k).Error; err != nil {
					t.Fatal(err)
				}
			}
			in := baseInput()
			if tc.mutate != nil {
				tc.mutate(&in)
			}
			ch := &store.Channel{UserID: 1}
			if tc.hasExistingProxy {
				ch.ProxyURLEnc = []byte("existing")
			}
			opt := channelWriteOptions{mode: tc.mode}
			if tc.mode == channelWriteImport {
				// 导入注入事务内类型映射：显式给出优先，未列出的按 api 兜底
				//（模拟名称重映射产物）
				opt.keyKinds = map[int64]string{}
				for _, ks := range tc.keys {
					opt.keyKinds[ks.id] = ks.kind
				}
				for id, kind := range tc.importKinds {
					opt.keyKinds[id] = kind
				}
				for _, id := range in.KeyIDs {
					if _, ok := opt.keyKinds[id]; !ok {
						opt.keyKinds[id] = store.KeyKindAPI
					}
				}
			}
			msg, err := s.validateAndApplyChannelWrite(ch, &in, opt)
			if err != nil {
				t.Fatalf("应用失败: %v", err)
			}
			if tc.wantMsg == "" {
				if msg != "" {
					t.Fatalf("期望通过校验，实际错误: %s", msg)
				}
				if tc.check != nil {
					tc.check(t, ch)
				}
				return
			}
			if msg == "" || !strings.Contains(msg, tc.wantMsg) {
				t.Fatalf("期望错误包含 %q，实际 %q", tc.wantMsg, msg)
			}
		})
	}
}

// 字段规范化与应用断言：缺省值（策略/计价/倍率）、密钥空集契约、个人代理
// 加密、cny_ratio 应用与模板来源标记
func TestValidateAndApplyChannelWriteApply(t *testing.T) {
	s := testServer(t)
	uid := int64(1)
	k := store.Key{UserID: uid, Name: "k1", Kind: store.KeyKindAPI, ValueEnc: []byte("enc")}
	if err := s.Store.DB().Create(&k).Error; err != nil {
		t.Fatal(err)
	}

	in := channelInput{
		Name: "  名称含空白  ", Type: "anthropic",
		BaseURLs: []string{" https://a.example.com ", "", "https://b.example.com"},
		KeyIDs:   []int64{k.ID}, ProxyURL: "socks5://127.0.0.1:1080",
		ProxyPolicy: "bogus", PricingMode: "cny_ratio", CNYRatio: 0.5,
		PriceMultiplier: 0.8, IsDefault: true, Enabled: true,
		ModelMapping: map[string]string{"a": "b"}, Models: []string{"m"},
	}
	ch := &store.Channel{UserID: uid}
	msg, err := s.validateAndApplyChannelWrite(ch, &in, channelWriteOptions{
		mode:     channelWriteCreate,
		copyFrom: int64p(7),
	})
	if msg != "" || err != nil {
		t.Fatalf("期望通过校验并应用，实际 msg=%q err=%v", msg, err)
	}
	if ch.Name != "名称含空白" {
		t.Errorf("名称应去除首尾空白，实际 %q", ch.Name)
	}
	if ch.BaseURLsJSON != `["https://a.example.com","https://b.example.com"]` {
		t.Errorf("线路应过滤空白项，实际 %s", ch.BaseURLsJSON)
	}
	if ch.KeyStrategy != "ordered" || ch.LineStrategy != "auto" || ch.ProxyPolicy != "auto" {
		t.Errorf("缺省策略应规范化（ordered/auto/auto），实际 %s/%s/%s", ch.KeyStrategy, ch.LineStrategy, ch.ProxyPolicy)
	}
	if ch.PricingMode != "cny_ratio" || ch.CNYRatio != 0.5 || ch.PriceMultiplier != 0.8 {
		t.Errorf("计价字段应用错误: %s/%v/%v", ch.PricingMode, ch.CNYRatio, ch.PriceMultiplier)
	}
	if ch.ProxyURLEnc == nil {
		t.Error("个人代理应加密落库")
	}
	if ch.CopiedFromTemplateID == nil || *ch.CopiedFromTemplateID != 7 {
		t.Errorf("模板来源标记应记录，实际 %v", ch.CopiedFromTemplateID)
	}
	if ch.IsDefault != 1 || ch.Enabled != 1 {
		t.Errorf("布尔字段应用错误: %d/%d", ch.IsDefault, ch.Enabled)
	}

	// 停用草稿 + KeyIDs 空集契约（null → []）+ usd 归零换算比
	in2 := channelInput{Name: "草稿", BaseURLs: []string{"https://x.example.com"}, Enabled: false}
	ch2 := &store.Channel{UserID: uid}
	if msg, err := s.validateAndApplyChannelWrite(ch2, &in2, channelWriteOptions{mode: channelWriteCreate}); msg != "" || err != nil {
		t.Fatalf("草稿应通过，实际 msg=%q err=%v", msg, err)
	}
	if ch2.KeyIDsJSON != "[]" || ch2.PricingMode != "usd" || ch2.CNYRatio != 0 || ch2.PriceMultiplier != 1 {
		t.Errorf("缺省应用错误: keyIds=%s pricing=%s ratio=%v mult=%v", ch2.KeyIDsJSON, ch2.PricingMode, ch2.CNYRatio, ch2.PriceMultiplier)
	}
	if ch2.ProxyURLEnc != nil {
		t.Error("未填个人代理不应生成密文")
	}
}

func int64p(v int64) *int64 { return &v }
