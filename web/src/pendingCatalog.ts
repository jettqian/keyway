import type { CatalogModel } from './api/types'

// 计算目录中「尚未添加到用户任何渠道」的待添模型列表（纯函数，无 DOM/antd 依赖）。
// 供通知中心红点与模型管理页横幅共同消费，消除两处各自过滤产生的口径分叉：
// 1. 渠道已用模型：容错非数组/空值，统一 trim 并忽略空串；
// 2. 目录模型：统一 trim，忽略空串、已出现在任一渠道的模型与同名重复项；
// 3. 保留条目其余字段（如 updatedAt），并按规范化后的 name 稳定字典序排序，
//    确保通知 id 与页面提示展示顺序完全一致。
export function pendingCatalogModels<T extends Pick<CatalogModel, 'name'>>(
  catalog: readonly T[],
  channels: ReadonlyArray<{ models?: readonly string[] | null }>,
): T[] {
  const used = new Set<string>()
  for (const ch of channels) {
    if (!Array.isArray(ch?.models)) continue
    for (const raw of ch.models) {
      if (typeof raw !== 'string') continue
      const name = raw.trim()
      if (name) used.add(name)
    }
  }

  const seen = new Set<string>()
  const pending: T[] = []
  for (const item of catalog) {
    if (typeof item?.name !== 'string') continue
    const name = item.name.trim()
    if (!name || used.has(name) || seen.has(name)) continue
    seen.add(name)
    pending.push(name === item.name ? item : { ...item, name })
  }
  pending.sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0))
  return pending
}
