import assert from 'node:assert/strict'
import test from 'node:test'
import { buildImportSummaryRows } from '../src/backupSummary.ts'

const result = {
  keysCreated: 3,
  keysReused: 2,
  keysMissing: 1,
  channelsCreated: 4,
  channelsReused: 5,
  channelsDrafted: 6,
  channelsSkipped: 7,
  tokensCreated: 8,
  tokensSkipped: 9,
  warnings: [],
}

test('导入结果映射为 keys/channels/tokens 三行，字段位置与类别文案 key 正确', () => {
  assert.deepEqual(buildImportSummaryRows(result), [
    { key: 'keys', category: 'backup.rowKeys', created: 3, reused: 2, draft: null, skipped: 1 },
    { key: 'channels', category: 'backup.rowChannels', created: 4, reused: 5, draft: 6, skipped: 7 },
    { key: 'tokens', category: 'backup.rowTokens', created: 8, reused: null, draft: null, skipped: 9 },
  ])
})

test('密钥无草稿态、令牌无复用/草稿态（展示层渲染 —）', () => {
  const [keys, , tokens] = buildImportSummaryRows(result)
  assert.equal(keys.draft, null)
  assert.equal(tokens.reused, null)
  assert.equal(tokens.draft, null)
})
