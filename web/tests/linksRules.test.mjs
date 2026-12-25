import assert from 'node:assert/strict'
import test from 'node:test'
import {
  MIN_SAMPLES,
  buildLinkRows,
  errorRateTagColor,
  gradeLink,
  latencyColor,
} from '../src/linksRules.ts'

const link = (over) => ({
  channelId: 1,
  model: 'm',
  attempts: 10,
  ok: 10,
  errorRate: 0,
  avgMs: 100,
  lastAt: 0,
  ...over,
})

test('质量分级：熔断 > 样本不足 > 优(<5%) > 良(<20%) > 差(≥20%)，边界值归属', () => {
  assert.equal(gradeLink(link({ breaker: { failCount: 3, cooldownUntil: 1, lastError: 'e' } })), 'broken')
  assert.equal(gradeLink(link({ attempts: MIN_SAMPLES - 1 })), 'insufficient')
  assert.equal(gradeLink(link({ attempts: MIN_SAMPLES, errorRate: 0 })), 'good')
  assert.equal(gradeLink(link({ errorRate: 4.99 })), 'good')
  assert.equal(gradeLink(link({ errorRate: 5 })), 'fair')
  assert.equal(gradeLink(link({ errorRate: 19.99 })), 'fair')
  assert.equal(gradeLink(link({ errorRate: 20 })), 'poor')
  // 熔断优先于样本不足
  assert.equal(gradeLink(link({ attempts: 0, breaker: { failCount: 1, cooldownUntil: 1, lastError: 'e' } })), 'broken')
})

test('延迟相对倍数着色阈值：≤1.5 绿、≤3 橙、>3 红', () => {
  assert.equal(latencyColor(1), 'var(--kw-success)')
  assert.equal(latencyColor(1.5), 'var(--kw-success)')
  assert.equal(latencyColor(1.51), 'var(--kw-warning)')
  assert.equal(latencyColor(3), 'var(--kw-warning)')
  assert.equal(latencyColor(3.01), 'var(--kw-danger)')
})

test('错误率标签色阈值：≥50 红、≥20 火山、<20 橙', () => {
  assert.equal(errorRateTagColor(19.99), 'orange')
  assert.equal(errorRateTagColor(20), 'volcano')
  assert.equal(errorRateTagColor(49.99), 'volcano')
  assert.equal(errorRateTagColor(50), 'red')
})

test('buildLinkRows：模型分组按总尝试数降序，组内熔断沉底、错误率升序、延迟升序', () => {
  const { rows } = buildLinkRows([
    link({ model: 'a', channelId: 3, errorRate: 10, avgMs: 50 }),
    link({ model: 'a', channelId: 1, errorRate: 1, avgMs: 300 }),
    link({ model: 'a', channelId: 2, breaker: { failCount: 2, cooldownUntil: 1, lastError: 'e' } }),
    link({ model: 'b', channelId: 4, attempts: 100, ok: 100 }),
  ])
  assert.deepEqual(
    rows.map((r) => (r.kind === 'header' ? `h:${r.model}` : r.channelId)),
    ['h:b', 4, 'h:a', 1, 3, 2],
  )
})

test('buildLinkRows：延迟基准取样本充足且错误率 ≤10% 组合的最小 avgMs', () => {
  const { refs } = buildLinkRows([
    link({ channelId: 1, avgMs: 80, errorRate: 9 }),
    link({ channelId: 2, avgMs: 30, errorRate: 30 }), // 错误率高，不进基准池
    link({ channelId: 3, avgMs: 10, attempts: MIN_SAMPLES - 1 }), // 样本不足
  ])
  assert.equal(refs.get('m'), 80)
})

test('buildLinkRows：全组错误率 >10% 时基准退化为样本充足池，无样本充足组合为 null', () => {
  assert.equal(buildLinkRows([link({ channelId: 1, avgMs: 50, errorRate: 50 })]).refs.get('m'), 50)
  assert.equal(buildLinkRows([link({ channelId: 1, avgMs: 50, attempts: MIN_SAMPLES - 1 })]).refs.get('m'), null)
  assert.equal(buildLinkRows([]).refs.size, 0)
})

test('buildLinkRows：best 标记首个样本充足且未熔断的组合，单行组不标', () => {
  const { rows } = buildLinkRows([
    link({ channelId: 2, breaker: { failCount: 1, cooldownUntil: 1, lastError: 'e' } }),
    link({ channelId: 1, avgMs: 100 }),
    link({ channelId: 3, avgMs: 200 }),
  ])
  const linkRows = rows.filter((r) => r.kind === 'link')
  // 组内排序熔断沉底：1 → 3 → 2；best 落在首个样本充足且未熔断的组合
  assert.deepEqual(linkRows.map((r) => [r.channelId, r.best]), [[1, true], [3, false], [2, false]])

  const single = buildLinkRows([link({ channelId: 1 })]).rows.filter((r) => r.kind === 'link')
  assert.equal(single[0].best, false)
})

test('buildLinkRows：分组头汇总渠道数/尝试数/组内错误率，零尝试错误率为 null', () => {
  const { rows } = buildLinkRows([
    link({ channelId: 1, attempts: 10, ok: 8, errorRate: 20 }),
    link({ channelId: 2, attempts: 10, ok: 10, errorRate: 0 }),
    link({ model: 'zero', channelId: 3, attempts: 0, ok: 0 }),
  ])
  const [h1, , , h2] = rows
  assert.equal(h1.kind, 'header')
  assert.deepEqual(
    [h1.model, h1.channels, h1.attempts, h1.errorRate],
    ['m', 2, 20, 10], // (20 - 18) * 100 / 20 = 10%
  )
  assert.equal(h2.kind, 'header')
  assert.equal(h2.errorRate, null)
})
