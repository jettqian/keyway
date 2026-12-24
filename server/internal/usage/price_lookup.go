package usage

import (
	"sort"
	"strings"

	"gorm.io/gorm"

	"keyway/internal/store"
)

// PriceCatalogOptions 价目解析链构建选项：计费（usage.ComputeCost）、公开汇总
// （summary）与目录展示（api/model_catalog）三处共享同一条「模型名 → 价目」
// 解析链，各消费方的口径差异集中在此声明，不再各自手写查找逻辑
type PriceCatalogOptions struct {
	// Loose 宽松匹配回退：精确 → bare(末段) → 同 bare 后缀。公开汇总口径需要
	//（目录模型 "b" 可命中价目 "provider/b"）；计费与目录展示仅精确匹配，
	// 避免改变既有计费口径
	Loose bool
	// AliasEnabledOnly 目录关联价仅取启用目录（公开汇总只公开启用目录）；
	// 计费历来不区分目录启停，保持不变
	AliasEnabledOnly bool
	// KeepPrice 价目行收录过滤（nil = 全收）。公开汇总用其过滤非 USD 行与
	// 不可公开的价目名（脱敏）
	KeepPrice func(store.ModelPricing) bool
}

// PriceCatalog 「模型名 → 价目」唯一解析链快照（DESIGN §8.2），三处消费方
// 共同消费。候选名优先级（从高到低，高优先级命中即返回）：
//  1. 目录关联价目（catalog_models.pricing_model，v1.5.64 起关联计价优先）
//  2. 上游模型名（协议转换后的映射名，计费场景）
//  3. 入站模型名
//
// 关联名未定价时依次回退后续候选（上游名/裸名条目仅作未关联或关联未定价时
// 的兜底）。单个候选名的匹配规则：精确 → bare(末段) → 同 bare 后缀（仅 Loose）
type PriceCatalog struct {
	table  map[string]store.ModelPricing // 精确索引：价目名 → 价目
	alias  map[string]string             // 目录名 → 关联价目名（空或自指不入）
	suffix map[string]string             // bare 名 → 价目名（同 bare 冲突取字典序最前；仅 Loose）
	loose  bool
}

// bare 取价目名末段（"provider/b" → "b"；无斜线原样返回）
func bare(name string) string {
	return name[strings.LastIndexByte(name, '/')+1:]
}

// catalogAliases 目录「关联价目」映射（目录名 → 关联价目名）；关联名为空或等于
// 自身名的不产生别名（按名称直查）。enabledOnly 时仅取启用目录（公开汇总口径）
func catalogAliases(db *gorm.DB, enabledOnly bool) map[string]string {
	q := db.Select("name, pricing_model")
	if enabledOnly {
		q = q.Where("enabled = 1")
	}
	var catalogs []store.CatalogModel
	q.Find(&catalogs)
	alias := make(map[string]string, len(catalogs))
	for i := range catalogs {
		c := &catalogs[i]
		if c.PricingModel == "" || c.PricingModel == c.Name {
			continue
		}
		alias[c.Name] = c.PricingModel
	}
	return alias
}

// BuildPriceCatalog 从数据库构建价目解析链快照。计费走 pricingSnapshot 内存
// 缓存（TTL + 写路径失效）；公开汇总在事务内构建，保证与渠道/日志读取一致
func BuildPriceCatalog(db *gorm.DB, opts PriceCatalogOptions) *PriceCatalog {
	var list []store.ModelPricing
	db.Find(&list)
	if opts.Loose {
		// 同 bare 后缀冲突取字典序最前的价目名（与公开汇总既有口径一致）
		sort.Slice(list, func(i, j int) bool { return list[i].Model < list[j].Model })
	}
	table := make(map[string]store.ModelPricing, len(list))
	suffix := map[string]string{}
	for i := range list {
		p := list[i]
		if opts.KeepPrice != nil && !opts.KeepPrice(p) {
			continue
		}
		table[p.Model] = p
		if opts.Loose {
			if b := bare(p.Model); b != "" {
				if _, ok := suffix[b]; !ok {
					suffix[b] = p.Model
				}
			}
		}
	}
	c := &PriceCatalog{table: table, alias: catalogAliases(db, opts.AliasEnabledOnly), loose: opts.Loose}
	if opts.Loose {
		c.suffix = suffix
	}
	return c
}

// Lookup 按唯一解析链取价：目录关联价优先 → 上游模型名 → 入站模型名，
// 高优先级命中即返回；全部未命中返回 false
func (c *PriceCatalog) Lookup(model, upstreamModel string) (store.ModelPricing, bool) {
	if a := c.alias[model]; a != "" {
		if p, ok := c.match(a); ok {
			return p, true
		}
	}
	if upstreamModel != "" {
		if p, ok := c.match(upstreamModel); ok {
			return p, true
		}
	}
	return c.match(model)
}

// match 单个候选名匹配：精确 → bare(末段) → 同 bare 后缀（仅 Loose）
func (c *PriceCatalog) match(name string) (store.ModelPricing, bool) {
	if p, ok := c.table[name]; ok {
		return p, true
	}
	if !c.loose {
		return store.ModelPricing{}, false
	}
	b := bare(name)
	if p, ok := c.table[b]; ok {
		return p, true
	}
	if full, ok := c.suffix[b]; ok {
		return c.table[full], true
	}
	return store.ModelPricing{}, false
}

// LookupPrice 计费口径查价（目录展示等消费方使用：与计费同快照同口径——
// 目录关联价优先，回退价目名精确匹配；未定价返回 nil，费用记未定价）
func LookupPrice(db *gorm.DB, model, upstreamModel string) *store.ModelPricing {
	if p, ok := pricingSnapshot(db).catalog.Lookup(model, upstreamModel); ok {
		return &p
	}
	return nil
}
