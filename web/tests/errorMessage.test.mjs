import assert from 'node:assert/strict'
import test from 'node:test'
import { ApiError } from '../src/api/client.ts'
import { extractErrorMessage } from '../src/errorMessage.ts'

test('优先提取 ApiError 与普通 Error 的非空文案', () => {
  assert.equal(extractErrorMessage(new ApiError('渠道名称重复', 409), '兜底'), '渠道名称重复')
  assert.equal(extractErrorMessage(new Error('  network timeout  '), '兜底'), 'network timeout')
})

test('空或纯空白 Error 文案回退到 fallback', () => {
  assert.equal(extractErrorMessage(new ApiError('', 500), '导出失败'), '导出失败')
  assert.equal(extractErrorMessage(new Error('   '), '操作失败'), '操作失败')
  assert.equal(extractErrorMessage(new Error('')), '')
})

test('兼容字符串与带 message 字段的对象，并忽略非法结构', () => {
  assert.equal(extractErrorMessage('  服务端繁忙  ', '兜底'), '服务端繁忙')
  assert.equal(extractErrorMessage('   ', '兜底'), '兜底')
  assert.equal(extractErrorMessage({ message: '上游鉴权失败' }, '兜底'), '上游鉴权失败')
  assert.equal(extractErrorMessage({ message: '   ' }, '兜底'), '兜底')
  assert.equal(extractErrorMessage({ message: 404 }, '兜底'), '兜底')
  assert.equal(extractErrorMessage({ errorFields: [] }, '兜底'), '兜底')
})

test('null、undefined 与原始类型一律落到 fallback 或空串', () => {
  assert.equal(extractErrorMessage(null, '未知错误'), '未知错误')
  assert.equal(extractErrorMessage(undefined, '未知错误'), '未知错误')
  assert.equal(extractErrorMessage(502, '未知错误'), '未知错误')
  assert.equal(extractErrorMessage(undefined), '')
})
