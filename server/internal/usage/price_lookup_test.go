package usage

import (
	"testing"

	"gorm.io/gorm"

	"keyway/internal/store"
)

// seedCatalog 构建价目/目录种子：关联名带前缀、裸名人工条目、同 bare 后缀
// 冲突（字典序 "other/b" < "provider/b"）、非 USD 行、停用目录、关联未定价、
// 自指关联与无关联目录
func seedCatalog(t *testing.T, db *gorm.DB) {
	t.Helper()
	rows := []any{
		&store.ModelPricing{Model: "provider/flashx", InputPerM: 0.37, OutputPerM: 1.25},
		&store.ModelPricing{Model: "provider/bare", InputPerM: 5, OutputPerM: 5},
		&store.ModelPricing{Model: "bare", InputPerM: 9, OutputPerM: 9},
		&store.ModelPricing{Model: "upstream-x", InputPerM: 1, OutputPerM: 1},
		&store.ModelPricing{Model: "other/b", InputPerM: 2, OutputPerM: 2},
		&store.ModelPricing{Model: "provider/b", InputPerM: 4, OutputPerM: 4},
		&store.ModelPricing{Model: "cny-only", InputPerM: 1, OutputPerM: 1, Currency: "CNY"},
		&store.CatalogModel{Name: "flashx", PricingModel: "provider/flashx", Enabled: 1},
		&store.CatalogModel{Name: "bare", PricingModel: "provider/bare", Enabled: 1},
		&store.CatalogModel{Name: "orphan", PricingModel: "provider/none", Enabled: 1},
		&store.CatalogModel{Name: "selfref", PricingModel: "selfref", Enabled: 1},
		&store.CatalogModel{Name: "alias-x", PricingModel: "provider/flashx", Enabled: 1},
		&store.CatalogModel{Name: "plain", PricingModel: "", Enabled: 1},
		&store.CatalogModel{Name: "off-x", PricingModel: "provider/bare", Enabled: 1},
	}
	for _, row := range rows {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	// 显式停用（GORM 对零值 Enabled 会应用 default:1，不能直接建为 0）
	if err := db.Model(&store.CatalogModel{}).Where("name = ?", "off-x").Update("enabled", 0).Error; err != nil {
		t.Fatal(err)
	}
}

// 表驱动覆盖唯一价目解析链（PriceCatalog）：目录关联价优先 → 上游模型名 →
// 入站模型名；候选名精确匹配（计费/目录展示口径）与 Loose 回退
// （bare/同 bare 后缀，公开汇总口径）；以及缺失价目返回
func TestPriceCatalogLookupChain(t *testing.T) {
	for _, tc := range []struct {
		name     string
		opts     PriceCatalogOptions
		model    string
		upstream string
		want     string // 期望命中的价目名，"" = 未定价
	}{
		// ---- 目录关联价优先（计费与公开汇总同链） ----
		{"关联价优先于同名裸名条目", PriceCatalogOptions{}, "bare", "", "provider/bare"},
		{"关联价优先于上游名直查", PriceCatalogOptions{}, "alias-x", "upstream-x", "provider/flashx"},
		{"关联价优先于入站名直查", PriceCatalogOptions{Loose: true}, "bare", "", "provider/bare"},
		{"自指关联按名称直查", PriceCatalogOptions{}, "selfref", "", ""},
		{"关联未定价回退名称直查", PriceCatalogOptions{Loose: true}, "orphan", "", ""},
		{"无关联空回退自身名", PriceCatalogOptions{}, "plain", "", ""},
		// ---- 上游模型名 → 入站模型名回退（计费口径） ----
		{"上游名直查", PriceCatalogOptions{}, "plain", "upstream-x", "upstream-x"},
		{"上游名未定价回退入站名", PriceCatalogOptions{}, "upstream-x", "no-such-upstream", "upstream-x"},
		{"入站名直查（无上游）", PriceCatalogOptions{}, "upstream-x", "", "upstream-x"},
		{"未定价返回空", PriceCatalogOptions{}, "no-such-model", "", ""},
		// ---- Loose 回退：精确 → bare → 同 bare 后缀（公开汇总口径） ----
		{"宽松模式命中 bare 精确", PriceCatalogOptions{Loose: true}, "zz/bare", "", "bare"},
		{"宽松模式裸名命中同 bare 后缀", PriceCatalogOptions{Loose: true}, "b", "", "other/b"},
		{"宽松模式精确优先于后缀", PriceCatalogOptions{Loose: true}, "c", "provider/b", "provider/b"},
		{"宽松模式 bare 精确优先于同后缀", PriceCatalogOptions{Loose: true}, "x/bare", "", "bare"},
		{"宽松模式未命中后缀", PriceCatalogOptions{Loose: true}, "no-such", "", ""},
		{"非宽松不做后缀回退", PriceCatalogOptions{}, "b", "", ""},
		{"非宽松不做 bare 回退", PriceCatalogOptions{}, "zz/bare", "", ""},
		// ---- 收录过滤（公开汇总：仅 USD + 脱敏） ----
		{"KeepPrice 过滤非 USD 行", PriceCatalogOptions{KeepPrice: func(p store.ModelPricing) bool { return p.Currency == "USD" }}, "cny-only", "", ""},
		{"KeepPrice 放行 USD 行", PriceCatalogOptions{KeepPrice: func(p store.ModelPricing) bool { return p.Currency == "USD" }}, "upstream-x", "", "upstream-x"},
		// ---- 目录启停（AliasEnabledOnly）----
		{"启用目录关联价生效", PriceCatalogOptions{AliasEnabledOnly: true}, "bare", "", "provider/bare"},
		{"停用目录关联价不生效", PriceCatalogOptions{AliasEnabledOnly: true}, "off-x", "", ""},
		{"计费不受目录启停影响", PriceCatalogOptions{}, "off-x", "", "provider/bare"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := store.Open(store.Options{DataDir: ":memory:"})
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			seedCatalog(t, st.DB())
			p, ok := BuildPriceCatalog(st.DB(), tc.opts).Lookup(tc.model, tc.upstream)
			if tc.want == "" {
				if ok {
					t.Fatalf("期望未定价，实际命中 %+v", p)
				}
				return
			}
			if !ok {
				t.Fatalf("期望命中价目 %q，实际未定价", tc.want)
			}
			if p.Model != tc.want {
				t.Fatalf("期望命中价目 %q，实际 %q", tc.want, p.Model)
			}
		})
	}
}

// 三处消费方口径一致性：同一份种子数据下，计费（ComputeCost 快照）、目录
// 展示（LookupPrice）与公开汇总（Loose 链）均目录关联价优先，同名裸名条目
// 仅作未关联/关联未定价时的兜底
func TestPriceCatalogConsumerConsistency(t *testing.T) {
	st, err := store.Open(store.Options{DataDir: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	db := st.DB()
	for _, row := range []any{
		&store.ModelPricing{Model: "provider/flashx", InputPerM: 1, OutputPerM: 2},
		&store.ModelPricing{Model: "flashx", InputPerM: 100, OutputPerM: 100},
		&store.CatalogModel{Name: "flashx", PricingModel: "provider/flashx", Enabled: 1},
	} {
		if err := db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	// 计费与目录展示同快照同口径：均取目录关联价 provider/flashx（而非同名 100）
	for _, got := range []*store.ModelPricing{
		LookupPrice(db, "flashx", ""),
		func() *store.ModelPricing {
			p, ok := pricingSnapshot(db).catalog.Lookup("flashx", "")
			if !ok {
				return nil
			}
			return &p
		}(),
	} {
		if got == nil || got.Model != "provider/flashx" || got.InputPerM != 1 {
			t.Fatalf("计费与目录展示应同口径命中 provider/flashx，实际 %+v", got)
		}
	}
	// 公开汇总（Loose）同样关联价优先，不因回退规则改变优先级
	if p, ok := BuildPriceCatalog(db, PriceCatalogOptions{Loose: true}).Lookup("flashx", ""); !ok || p.Model != "provider/flashx" || p.InputPerM != 1 {
		t.Fatalf("公开汇总应命中关联价 provider/flashx，实际 %+v ok=%v", p, ok)
	}
}

// LookupPrice 未定价返回 nil（目录展示：未命中时该模型费用记未定价）
func TestLookupPriceUnpriced(t *testing.T) {
	st, err := store.Open(store.Options{DataDir: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if p := LookupPrice(st.DB(), "ghost", ""); p != nil {
		t.Fatalf("未定价模型应返回 nil，实际 %+v", p)
	}
}
