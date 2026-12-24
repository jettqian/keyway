package api

// ---------- 渠道写校验与应用深模块（创建 / 编辑 / 导入三入口统一序列） ----------

import (
	"keyway/internal/crypto"
	"keyway/internal/httpx"
	"keyway/internal/proxyman"
	"keyway/internal/store"
)

// validatePersonalProxy 个人代理地址校验（空 = 未填，不校验）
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

// channelWriteMode 渠道写入口模式：三入口共用同一校验与应用序列，入口差异点
// （个人代理判定口径、密钥归属与类型来源）集中在此声明，调用方不再各自拼装
type channelWriteMode int

const (
	channelWriteCreate channelWriteMode = iota + 1 // 创建：个人代理仅看新地址
	channelWriteUpdate                             // 编辑：地址留空沿用现有个人代理（不变更）
	channelWriteImport                             // 导入：密钥按名称重映射自本人集合（含事务内
	//                                              新建），归属天然成立；类型用注入映射（未提交
	//                                              不可查库）
)

// channelWriteOptions 写入口差异参数
type channelWriteOptions struct {
	mode channelWriteMode
	// copyFrom 创建时从预制模板开始的来源标记（applyChannelInput 记录
	// copied_from_template_id，不干预字段值；模板有效性校验仍由创建入口负责）
	copyFrom *int64
	// keyKinds 仅导入：事务内密钥 id → 类型映射（导入新建的密钥尚未提交，
	// 不能像创建/编辑那样按库查类型）
	keyKinds map[int64]string
}

// validateAndApplyChannelWrite 渠道写校验与应用的统一深模块，创建/编辑/导入
// 三个入口走完全相同的 6 步序列（语义一致，差异仅在 mode 声明的口径）：
//
//	① validateChannel 基础字段校验（名称/转发模式/目标协议/线路数/密钥数/
//	   策略与计价模式/倍率/换算比，含缺省值规范化）
//	② validatePersonalProxy 个人代理地址校验
//	③ validateProxyOnly 仅代理策略校验——hasPersonalProxy 口径按模式统一：
//	   创建/导入 = 新地址非空；编辑 = 新地址非空或已有个人代理
//	④ 密钥归属与类型校验（创建/编辑合并为租户 OwnKeyKinds 一次完成：任一
//	   密钥不属于本人即拒绝并返回 id → kind 映射；导入按名称重映射自本人
//	   密钥集合，天然归属成立，跳过查库）
//	⑤ validateKeyBinding 密钥绑定校验（OAuth 账号密钥线路限制与混绑禁止；
//	   创建/编辑按库查类型，导入注入事务内类型映射）
//	⑥ applyChannelInput 字段规范化与 JSON 序列化应用（含个人代理加密）
//
// 返回校验错误消息（"" = 通过，调用方按入口语义回 400 或记 warning 跳过）；
// 应用阶段的加密失败以 error 返回（调用方按 500 / 硬错误处理）
func (s *Server) validateAndApplyChannelWrite(ch *store.Channel, in *channelInput, opt channelWriteOptions) (string, error) {
	if msg := s.validateChannel(in); msg != "" {
		return msg, nil
	}
	if msg := validatePersonalProxy(in.ProxyURL); msg != "" {
		return msg, nil
	}
	hasPersonalProxy := trimOrEmpty(in.ProxyURL) != ""
	if opt.mode == channelWriteUpdate && ch.ProxyURLEnc != nil {
		hasPersonalProxy = true // 地址留空 = 不变更，现有个人代理继续生效
	}
	if msg := validateProxyOnly(in.ProxyPolicy, hasPersonalProxy, in.AllowPublicProxy); msg != "" {
		return msg, nil
	}
	kinds := opt.keyKinds
	if opt.mode != channelWriteImport {
		// 创建/编辑：归属校验与类型查询合并为租户内一次完成
		owned, err := s.Store.ForUser(ch.UserID).OwnKeyKinds(in.KeyIDs)
		if err != nil {
			return "包含不属于你的密钥", nil
		}
		kinds = owned
	}
	if msg := s.validateKeyBinding(kinds, nonEmpty(in.BaseURLs)); msg != "" {
		return msg, nil
	}
	return "", s.applyChannelInput(ch, in, opt.copyFrom)
}

// validateChannel 基础字段校验（含缺省值规范化：转发/密钥/线路策略、出站
// 策略与计价模式）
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

// applyChannelInput 字段规范化与 JSON 序列化应用（个人代理加密落 ProxyURLEnc；
// 留空表示不变更——编辑入口由持久化层 Omit proxy_url_enc 保留现值）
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
