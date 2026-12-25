import assert from 'node:assert/strict'
import test from 'node:test'
import { pendingCatalogModels } from '../src/pendingCatalog.ts'

test('过滤任意渠道已配置的模型并按名称稳定排序，保留原字段', () => {
  const catalog = [
    { id: 1, name: 'gpt-5', updatedAt: 200 },
    { id: 2, name: 'claude-sonnet-4', updatedAt: 100 },
    { id: 3, name: 'deepseek-r1', updatedAt: 300 },
  ]
  const channels = [
    { models: ['deepseek-r1'] },
    { models: ['o3-mini'] },
  ]
  assert.deepEqual(pendingCatalogModels(catalog, channels), [
    { id: 2, name: 'claude-sonnet-4', updatedAt: 100 },
    { id: 1, name: 'gpt-5', updatedAt: 200 },
  ])
})

test('统一 trim、去重并忽略空串，消除红点与页面分叉', () => {
  const catalog = [
    { id: 1, name: '  gpt-4o  ', updatedAt: 10 },
    { id: 2, name: '   ', updatedAt: 20 },
    { id: 3, name: '', updatedAt: 30 },
    { id: 4, name: ' claude-opus-4 ', updatedAt: 40 },
    { id: 5, name: 'claude-opus-4', updatedAt: 50 },
    { id: 6, name: 'gemini-2.5-pro', updatedAt: 60 },
  ]
  const channels = [
    { models: ['  gpt-4o', '', '   '] },
  ]
  assert.deepEqual(pendingCatalogModels(catalog, channels), [
    { id: 4, name: 'claude-opus-4', updatedAt: 40 },
    { id: 6, name: 'gemini-2.5-pro', updatedAt: 60 },
  ])
})

test('容错缺失或非数组渠道模型列表以及全已覆盖/空目录边界', () => {
  const catalog = [{ id: 1, name: 'gpt-5', updatedAt: 1 }]
  assert.deepEqual(
    pendingCatalogModels(catalog, [{ models: null }, { models: undefined }, {}]),
    [{ id: 1, name: 'gpt-5', updatedAt: 1 }],
  )
  assert.deepEqual(pendingCatalogModels(catalog, [{ models: ['gpt-5'] }]), [])
  assert.deepEqual(pendingCatalogModels([], [{ models: ['gpt-5'] }]), [])
})
