import assert from 'node:assert/strict'
import test from 'node:test'
import { liveTokenChannels } from '../src/pages/tokenChannels.ts'

const channels = new Map([[15, 'oct-yescode'], [22, 'OneAgent-CN'], [33, 'OneAgent']])

test('过滤历史失效引用并保留已关闭渠道的位置', () => {
  const token = { channelIds: [15, 26, 22], channelOrder: [15, 30, 31, 26, 14, 22, 13] }
  assert.deepEqual(liveTokenChannels(token, channels), { channelIds: [15, 22], channelOrder: [15, 22] })
  assert.deepEqual(liveTokenChannels({ ...token, channelIds: [22] }, channels).channelOrder, [15, 22])
})

test('兼容旧版单渠道且不补入其他渠道', () => {
  assert.deepEqual(liveTokenChannels({ channelId: 15 }, channels).channelIds, [15])
  assert.deepEqual(liveTokenChannels({ channelId: 26 }, channels).channelIds, [])
})
