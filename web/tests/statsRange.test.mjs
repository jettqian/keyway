import assert from 'node:assert/strict'
import test from 'node:test'
import dayjs from 'dayjs'
import { buildRangePresets, parseSavedRange, rangePresetDefs, rangeQuery } from '../src/statsRange.ts'

const today = dayjs()

test('rangeQuery 序列化为 YYYY-MM-DD，同日区间即单日口径', () => {
  assert.deepEqual(rangeQuery([dayjs('2026-12-01'), dayjs('2026-12-07')]), { start: '2026-12-01', end: '2026-12-07' })
  assert.deepEqual(rangeQuery([dayjs('2026-12-25'), dayjs('2026-12-25')]), { start: '2026-12-25', end: '2026-12-25' })
})

test('parseSavedRange 还原合法持久化记录', () => {
  const [start, end] = parseSavedRange({ start: '2026-11-01', end: '2026-11-07' })
  assert.equal(start.format('YYYY-MM-DD'), '2026-11-01')
  assert.equal(end.format('YYYY-MM-DD'), '2026-11-07')
})

test('parseSavedRange 非法记录一律回退默认近 7 天（含今天）', () => {
  const fallbacks = [
    123,
    'bad-string',
    null,
    {},
    { start: '2026-11-01' },
    { start: 1, end: 2 },
    { start: 'not-a-date', end: '2026-11-07' },
    { start: '2026-11-08', end: '2026-11-07' }, // 起止倒置
  ]
  for (const raw of fallbacks) {
    const [start, end] = parseSavedRange(raw)
    assert.equal(end.format('YYYY-MM-DD'), today.format('YYYY-MM-DD'))
    assert.equal(start.format('YYYY-MM-DD'), today.subtract(6, 'day').format('YYYY-MM-DD'))
    assert.ok(!start.isAfter(end))
  }
})

test('快捷预设为 4 个自然日区间：今天 / 昨天 / 近 7 天 / 近 30 天', () => {
  assert.deepEqual(rangePresetDefs.map((p) => p.k), [
    'stats.today',
    'stats.yesterday',
    'stats.last7Days',
    'stats.last30Days',
  ])
  const fmt = ([s, e]) => [s.format('YYYY-MM-DD'), e.format('YYYY-MM-DD')]
  assert.deepEqual(fmt(rangePresetDefs[0].value), [today.format('YYYY-MM-DD'), today.format('YYYY-MM-DD')])
  assert.deepEqual(fmt(rangePresetDefs[1].value), [
    today.subtract(1, 'day').format('YYYY-MM-DD'),
    today.subtract(1, 'day').format('YYYY-MM-DD'),
  ])
  assert.deepEqual(fmt(rangePresetDefs[2].value), [today.subtract(6, 'day').format('YYYY-MM-DD'), today.format('YYYY-MM-DD')])
  assert.deepEqual(fmt(rangePresetDefs[3].value), [today.subtract(29, 'day').format('YYYY-MM-DD'), today.format('YYYY-MM-DD')])
})

test('buildRangePresets 注入 label 工厂并保留区间值', () => {
  const presets = buildRangePresets((k) => `[${k}]`)
  assert.equal(presets.length, 4)
  presets.forEach((p, i) => {
    assert.equal(p.label, `[${rangePresetDefs[i].k}]`)
    assert.deepEqual(p.value, rangePresetDefs[i].value)
  })
})
