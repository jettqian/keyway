import type { GatewayToken } from '../api/types'

// 历史令牌可能仍引用已删除渠道，摘要和面板共用同一份有效配置。
export function liveTokenChannels(token: GatewayToken, names: ReadonlyMap<number, string>) {
  const ids = token.channelIds ?? (token.channelId ? [token.channelId] : [])
  const exists = (id: number) => names.has(id)
  return {
    channelIds: ids.filter(exists),
    channelOrder: (token.channelOrder ?? []).filter(exists),
  }
}
