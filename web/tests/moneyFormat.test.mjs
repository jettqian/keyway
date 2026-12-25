import assert from 'node:assert/strict'
import test from 'node:test'
import { resolveCostParts } from '../src/moneyFormat.ts'

test('USD 直通：恒为 $ 符号、固定 4 位小数分层', () => {
  assert.deepEqual(resolveCostParts(1.2345, 'usd', 7.2), { sym: '$', int: '1', dec: '2345' })
  assert.deepEqual(resolveCostParts(0, 'usd', 7.2), { sym: '$', int: '0', dec: '0000' })
})

test('CNY 按汇率折算：数值乘汇率、符号 ¥', () => {
  assert.deepEqual(resolveCostParts(1, 'cny', 7.2), { sym: '¥', int: '7', dec: '2000' })
  assert.deepEqual(resolveCostParts(0.5, 'cny', 7.25), { sym: '¥', int: '3', dec: '6250' })
})

test('CNY 汇率未就绪或非法时回退 USD 展示', () => {
  assert.deepEqual(resolveCostParts(1.2345, 'cny', null).sym, '$')
  assert.deepEqual(resolveCostParts(1.2345, 'cny', 0).sym, '$')
  assert.deepEqual(resolveCostParts(1.2345, 'cny', -1).sym, '$')
})

test('非法数值归一为 null（展示层渲染占位符）', () => {
  assert.equal(resolveCostParts(null, 'usd', 7.2), null)
  assert.equal(resolveCostParts(undefined, 'cny', 7.2), null)
  assert.equal(resolveCostParts(NaN, 'usd', 7.2), null)
  assert.equal(resolveCostParts(Infinity, 'usd', 7.2), null)
})

test('非零但低于显示下限时用 <符号 前缀，避免被 toFixed(4) 抹成 0', () => {
  assert.deepEqual(resolveCostParts(0.00005, 'usd', 7.2), { sym: '<$', int: '0.0001', dec: null })
  // 0.00001 × 7.2 = 0.000072，仍低于下限
  assert.deepEqual(resolveCostParts(0.00001, 'cny', 7.2), { sym: '<¥', int: '0.0001', dec: null })
})
