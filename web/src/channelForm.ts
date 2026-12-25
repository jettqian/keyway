// 渠道字段↔表单↔入参的纯映射模块（零 React/antd 依赖，node:test 可直接单测）。
// 新建 / 编辑装载 / 套用模板 / 提交折叠 / 启停切换等所有字段流转统一收敛于此，
// 杜绝静默丢字段（proxyPolicy、pricingMode、cnyRatio、priceMultiplier、modelMapping 等）；
// 管理端模板表单（TemplatesTab）的装载与折叠同口径复用
import type { Channel, ChannelInput, ChannelTemplate, ProxyPolicy, TemplateInput } from './api/types'

// 渠道表单态：Channel 的可编辑镜像。modelMapping 展开为行数组（Form.List 渲染
// 口径），提交时折叠回 Record；proxyUrl 编辑装载时置空（约定留空 = 保持原代理）
export interface ChannelFormState {
  name: string
  type: '' | 'openai' | 'anthropic'
  baseUrls: string[]
  keyIds: number[]
  keyStrategy: 'ordered' | 'round_robin'
  lineStrategy: 'auto' | 'manual'
  proxyUrl?: string
  allowPublicProxy: boolean
  proxyPolicy: ProxyPolicy
  models: string[]
  modelMapping: Array<{ from: string; to: string }>
  forwardMode: 'passthrough' | 'convert'
  priority: number
  priceMultiplier: number
  pricingMode: 'usd' | 'cny_ratio'
  cnyRatio: number
  isDefault: boolean
  enabled: boolean
  /** 新建时可选：来源模板标记（编辑表单不含该字段，提交时忽略） */
  fromTemplateId?: number
}

// 新建空白表单默认值
export function emptyChannelForm(): ChannelFormState {
  return {
    name: '',
    type: '',
    baseUrls: [''],
    keyIds: [],
    keyStrategy: 'ordered',
    lineStrategy: 'auto',
    allowPublicProxy: false,
    proxyPolicy: 'auto',
    models: [],
    modelMapping: [],
    forwardMode: 'passthrough',
    priority: 0,
    priceMultiplier: 1,
    pricingMode: 'usd',
    cnyRatio: 0,
    isDefault: false,
    enabled: true,
  }
}

// modelMapping Record → Form.List 行数组
function mappingToRows(mapping: Record<string, string> | undefined): Array<{ from: string; to: string }> {
  return Object.entries(mapping ?? {}).map(([from, to]) => ({ from, to }))
}

// Form.List 行数组 → modelMapping Record：半填行（from/to 缺一）静默丢弃（历史口径）
function foldMappingRows(rows: Array<{ from: string; to: string }> | undefined): Record<string, string> {
  const mapping: Record<string, string> = {}
  for (const { from, to } of rows || []) {
    if (from && to) mapping[from] = to
  }
  return mapping
}

// 编辑装载：渠道 → 表单值。可选字段缺失时回填默认（proxyPolicy→auto、
// pricingMode→usd、cnyRatio→0、priceMultiplier→1），代理值置空保持原值
export function channelToForm(c: Channel): ChannelFormState {
  return {
    name: c.name,
    type: c.type,
    baseUrls: c.baseUrls,
    keyIds: c.keyIds,
    keyStrategy: c.keyStrategy,
    lineStrategy: c.lineStrategy,
    proxyUrl: '',
    allowPublicProxy: c.allowPublicProxy,
    proxyPolicy: c.proxyPolicy ?? 'auto',
    models: c.models,
    modelMapping: mappingToRows(c.modelMapping),
    forwardMode: c.forwardMode ?? 'passthrough',
    priority: c.priority,
    priceMultiplier: c.priceMultiplier ?? 1,
    pricingMode: c.pricingMode ?? 'usd',
    cnyRatio: c.cnyRatio ?? 0,
    isDefault: c.isDefault,
    enabled: c.enabled,
  }
}

// 从模板开始：预填模板配置（密钥留空、保存后与模板解耦），其余走新建默认值
export function templateToChannelForm(tpl: ChannelTemplate): ChannelFormState {
  return {
    ...emptyChannelForm(),
    fromTemplateId: tpl.id,
    name: tpl.name,
    baseUrls: tpl.baseUrls.length ? tpl.baseUrls : [''],
    lineStrategy: tpl.lineStrategy,
    allowPublicProxy: tpl.allowPublicProxyDefault,
    models: tpl.models,
    modelMapping: mappingToRows(tpl.modelMapping),
    priority: tpl.priorityDefault,
  }
}

// 提交折叠：表单值 → 后端入参。透明转发不需要协议类型，仅跨协议转换时提交所选
// 目标协议；空行 baseUrls 剔除；fromTemplateId 仅新建有效
export function formToChannelInput(v: ChannelFormState, editing: boolean): ChannelInput {
  return {
    name: v.name,
    type: v.forwardMode === 'convert' ? v.type : '',
    baseUrls: (v.baseUrls as string[]).filter(Boolean),
    keyIds: v.keyIds || [],
    keyStrategy: v.keyStrategy,
    lineStrategy: v.lineStrategy,
    proxyUrl: v.proxyUrl || undefined,
    allowPublicProxy: v.allowPublicProxy,
    proxyPolicy: v.proxyPolicy || 'auto',
    models: v.models || [],
    modelMapping: foldMappingRows(v.modelMapping),
    forwardMode: v.forwardMode ?? 'passthrough',
    priority: v.priority,
    priceMultiplier: v.priceMultiplier || 1,
    pricingMode: v.pricingMode,
    cnyRatio: v.cnyRatio || 0,
    isDefault: v.isDefault,
    enabled: v.enabled,
    fromTemplateId: editing ? undefined : v.fromTemplateId || undefined,
  }
}

// 渠道对象 → 更新入参（启停等快捷切换用；不传 proxyUrl，后端保持原代理不变）；
// overrides 覆盖翻转的字段
export function channelToInput(c: Channel, overrides: Partial<ChannelInput> = {}): ChannelInput {
  return {
    name: c.name,
    type: c.forwardMode === 'convert' ? c.type : '',
    baseUrls: c.baseUrls,
    keyIds: c.keyIds,
    keyStrategy: c.keyStrategy,
    lineStrategy: c.lineStrategy,
    allowPublicProxy: c.allowPublicProxy,
    proxyPolicy: c.proxyPolicy ?? 'auto',
    models: Array.isArray(c.models) ? c.models : [],
    modelMapping: c.modelMapping ?? {},
    forwardMode: c.forwardMode,
    priority: c.priority,
    priceMultiplier: c.priceMultiplier ?? 1,
    pricingMode: c.pricingMode ?? 'usd',
    cnyRatio: c.cnyRatio ?? 0,
    isDefault: c.isDefault,
    enabled: c.enabled,
    ...overrides,
  }
}

// ---------- 管理端模板表单（TemplatesTab） ----------

export interface TemplateFormState {
  name: string
  baseUrls: string[]
  lineStrategy: 'auto' | 'manual'
  models: string[]
  modelMapping: Array<{ from: string; to: string }>
  priorityDefault: number
  allowPublicProxyDefault: boolean
  note: string
  enabled: boolean
}

export function emptyTemplateForm(): TemplateFormState {
  return {
    name: '',
    baseUrls: [''],
    lineStrategy: 'auto',
    models: [],
    modelMapping: [],
    priorityDefault: 0,
    allowPublicProxyDefault: false,
    note: '',
    enabled: true,
  }
}

// 模板装载：modelMapping 展开为行数组供 Form.List 渲染
export function templateToForm(tpl: ChannelTemplate): TemplateFormState {
  return {
    name: tpl.name,
    baseUrls: tpl.baseUrls,
    lineStrategy: tpl.lineStrategy,
    models: tpl.models,
    modelMapping: mappingToRows(tpl.modelMapping),
    priorityDefault: tpl.priorityDefault,
    allowPublicProxyDefault: tpl.allowPublicProxyDefault,
    note: tpl.note,
    enabled: tpl.enabled,
  }
}

export function formToTemplateInput(v: TemplateFormState): TemplateInput {
  return {
    name: v.name,
    baseUrls: (v.baseUrls as string[]).filter(Boolean),
    lineStrategy: v.lineStrategy,
    models: v.models || [],
    modelMapping: foldMappingRows(v.modelMapping),
    priorityDefault: v.priorityDefault,
    allowPublicProxyDefault: v.allowPublicProxyDefault,
    note: v.note,
    enabled: v.enabled,
  }
}
