import assert from 'node:assert/strict'
import test from 'node:test'
import {
  channelToForm,
  channelToInput,
  emptyChannelForm,
  emptyTemplateForm,
  formToChannelInput,
  formToTemplateInput,
  templateToChannelForm,
  templateToForm,
} from '../src/channelForm.ts'

// 完整渠道样本：覆盖全部可选字段（proxyPolicy / pricingMode / cnyRatio /
// priceMultiplier / modelMapping / 跨协议转换），用于往返无丢字段验证
const fullChannel = {
  id: 9,
  name: 'oct-yescode',
  type: 'anthropic',
  baseUrls: ['https://a.example', 'https://b.example'],
  keyIds: [1, 2],
  keyStrategy: 'round_robin',
  lineStrategy: 'manual',
  proxyUrl: 'socks5://127.0.0.1:7890',
  allowPublicProxy: true,
  proxyPolicy: 'proxy_first',
  models: ['claude-sonnet-4', 'claude-opus-4'],
  modelMapping: { 'claude-3-5': 'claude-sonnet-4' },
  forwardMode: 'convert',
  priority: 5,
  priceMultiplier: 1.5,
  pricingMode: 'cny_ratio',
  cnyRatio: 7.25,
  isDefault: true,
  enabled: false,
  copiedFromTemplateId: 3,
  createdAt: '2026-01-01T00:00:00Z',
}

test('emptyChannelForm 新建默认值', () => {
  assert.deepEqual(emptyChannelForm(), {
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
  })
})

test('渠道 → 表单 → 入参 往返无字段丢失，代理置空保持原值', () => {
  const form = channelToForm(fullChannel)
  assert.deepEqual(form.modelMapping, [{ from: 'claude-3-5', to: 'claude-sonnet-4' }])
  assert.equal(form.proxyUrl, '')
  const input = formToChannelInput({ ...form, proxyUrl: '' }, true)
  assert.deepEqual(input, {
    name: 'oct-yescode',
    type: 'anthropic', // convert 模式保留目标协议
    baseUrls: ['https://a.example', 'https://b.example'],
    keyIds: [1, 2],
    keyStrategy: 'round_robin',
    lineStrategy: 'manual',
    proxyUrl: undefined, // 留空 = 不传，后端保持原代理
    allowPublicProxy: true,
    proxyPolicy: 'proxy_first',
    models: ['claude-sonnet-4', 'claude-opus-4'],
    modelMapping: { 'claude-3-5': 'claude-sonnet-4' },
    forwardMode: 'convert',
    priority: 5,
    priceMultiplier: 1.5,
    pricingMode: 'cny_ratio',
    cnyRatio: 7.25,
    isDefault: true,
    enabled: false,
    fromTemplateId: undefined, // 编辑时忽略来源模板标记
  })
})

test('透明转发提交时协议类型归零，映射半填行静默丢弃', () => {
  const input = formToChannelInput(
    {
      ...emptyChannelForm(),
      name: 'x',
      type: 'openai',
      baseUrls: ['https://a', '', 'https://b'],
      forwardMode: 'passthrough',
      modelMapping: [
        { from: 'a', to: 'b' },
        { from: '', to: 'c' }, // 缺 from
        { from: 'd', to: '' }, // 缺 to
      ],
    },
    false,
  )
  assert.equal(input.type, '')
  assert.deepEqual(input.baseUrls, ['https://a', 'https://b'])
  assert.deepEqual(input.modelMapping, { a: 'b' })
  assert.equal(input.fromTemplateId, undefined)
})

test('fromTemplateId 仅新建有效：新建保留、编辑丢弃', () => {
  const tpl = templateToChannelForm({ ...tplSample, id: 42 })
  assert.equal(formToChannelInput(tpl, false).fromTemplateId, 42)
  assert.equal(formToChannelInput({ ...tpl, fromTemplateId: 0 }, false).fromTemplateId, undefined) // 0 为假值
  assert.equal(formToChannelInput({ ...tpl }, true).fromTemplateId, undefined)
})

test('渠道可选字段缺失时表单装载回填默认值', () => {
  const form = channelToForm({ ...fullChannel, proxyPolicy: undefined, pricingMode: undefined, cnyRatio: undefined, priceMultiplier: undefined, modelMapping: undefined, forwardMode: 'passthrough' })
  assert.equal(form.proxyPolicy, 'auto')
  assert.equal(form.pricingMode, 'usd')
  assert.equal(form.cnyRatio, 0)
  assert.equal(form.priceMultiplier, 1)
  assert.deepEqual(form.modelMapping, [])
})

test('channelToInput 字段保全且 overrides 覆盖（启停切换）', () => {
  const input = channelToInput(fullChannel, { enabled: true })
  assert.equal(input.enabled, true)
  assert.equal(input.proxyPolicy, 'proxy_first')
  assert.equal(input.pricingMode, 'cny_ratio')
  assert.equal(input.cnyRatio, 7.25)
  assert.equal(input.priceMultiplier, 1.5)
  assert.deepEqual(input.modelMapping, { 'claude-3-5': 'claude-sonnet-4' })
  assert.equal('proxyUrl' in input, false) // 不传代理，后端保持原值
  // 可选字段缺失 + 透明转发
  const fallback = channelToInput({ ...fullChannel, proxyPolicy: undefined, pricingMode: undefined, cnyRatio: undefined, priceMultiplier: undefined, forwardMode: 'passthrough', models: ['m'] })
  assert.equal(fallback.proxyPolicy, 'auto')
  assert.equal(fallback.pricingMode, 'usd')
  assert.equal(fallback.cnyRatio, 0)
  assert.equal(fallback.priceMultiplier, 1)
  assert.equal(fallback.type, '')
})

const tplSample = {
  id: 7,
  name: 'tpl-main',
  type: '',
  baseUrls: ['https://tpl.example'],
  lineStrategy: 'manual',
  models: ['gpt-5'],
  modelMapping: { 'gpt-4o': 'gpt-5' },
  priorityDefault: 8,
  allowPublicProxyDefault: true,
  note: 'note',
  enabled: true,
  copyCount: 3,
  updatedAt: '2026-01-01T00:00:00Z',
}

test('templateToChannelForm：模板预填 + 其余走新建默认，密钥留空', () => {
  const form = templateToChannelForm(tplSample)
  assert.equal(form.fromTemplateId, 7)
  assert.equal(form.name, 'tpl-main')
  assert.deepEqual(form.baseUrls, ['https://tpl.example'])
  assert.equal(form.lineStrategy, 'manual')
  assert.equal(form.allowPublicProxy, true)
  assert.deepEqual(form.models, ['gpt-5'])
  assert.deepEqual(form.modelMapping, [{ from: 'gpt-4o', to: 'gpt-5' }])
  assert.equal(form.priority, 8)
  // 模板不携带的渠道字段保持新建默认
  assert.deepEqual(form.keyIds, [])
  assert.equal(form.keyStrategy, 'ordered')
  assert.equal(form.proxyPolicy, 'auto')
  assert.equal(form.forwardMode, 'passthrough')
  assert.equal(form.priceMultiplier, 1)
  assert.equal(form.pricingMode, 'usd')
  assert.equal(form.cnyRatio, 0)
  assert.equal(form.enabled, true)
})

test('模板无线路时兜底一行空 baseUrls，模板映射为空时表单行为空数组', () => {
  const form = templateToChannelForm({ ...tplSample, baseUrls: [], modelMapping: {} })
  assert.deepEqual(form.baseUrls, [''])
  assert.deepEqual(form.modelMapping, [])
})

test('管理端模板表单：装载展开映射、提交折叠并过滤空行 baseUrls', () => {
  assert.deepEqual(emptyTemplateForm(), {
    name: '',
    baseUrls: [''],
    lineStrategy: 'auto',
    models: [],
    modelMapping: [],
    priorityDefault: 0,
    allowPublicProxyDefault: false,
    note: '',
    enabled: true,
  })
  const form = templateToForm(tplSample)
  assert.deepEqual(form.modelMapping, [{ from: 'gpt-4o', to: 'gpt-5' }])
  assert.equal(form.priorityDefault, 8)
  const input = formToTemplateInput({ ...form, baseUrls: ['https://a', '', 'https://b'], modelMapping: [...form.modelMapping, { from: '', to: 'x' }] })
  assert.deepEqual(input, {
    name: 'tpl-main',
    baseUrls: ['https://a', 'https://b'],
    lineStrategy: 'manual',
    models: ['gpt-5'],
    modelMapping: { 'gpt-4o': 'gpt-5' },
    priorityDefault: 8,
    allowPublicProxyDefault: true,
    note: 'note',
    enabled: true,
  })
})
