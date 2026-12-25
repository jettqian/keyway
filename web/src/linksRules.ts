// 渠道×模型链路状态表的纯业务规则（零 React/antd/i18n 依赖，node:test 可直接
// 单测）：质量分级、分组与组内排序、延迟基准与最优标记、错误率/延迟展示判定。
// 展示层（LinksTable）只做级别 → 文案/颜色的翻译与渲染
import type { LinkStat } from './api/types'

// 评级最低样本量：低于此值不参与质量分级与"最优"标记（避免 1~2 次请求的偶然结果误导）
export const MIN_SAMPLES = 5

export type LinkGrade = 'broken' | 'insufficient' | 'good' | 'fair' | 'poor'

// 质量分级只看错误率（可靠性）：优 <5%、良 <20%、差 ≥20%；样本不足不评级，
// 熔断单独分级——0% 错误率的渠道不会因延迟高而被降到 1% 错误率的渠道之下
export function gradeLink(r: LinkStat): LinkGrade {
  if (r.breaker) return 'broken'
  if (r.attempts < MIN_SAMPLES) return 'insufficient'
  if (r.errorRate < 5) return 'good'
  if (r.errorRate < 20) return 'fair'
  return 'poor'
}

// 延迟相对基准的展示色（绿 ≤1.5×，橙 ≤3×，红 >3×）
export function latencyColor(rel: number): string {
  return rel <= 1.5 ? 'var(--kw-success)' : rel <= 3 ? 'var(--kw-warning)' : 'var(--kw-danger)'
}

// 错误率标签色：≥50 红、≥20 火山、其余橙（0% 走绿色文本分支，由展示层处理）
export function errorRateTagColor(errorRate: number): 'red' | 'volcano' | 'orange' {
  return errorRate >= 50 ? 'red' : errorRate >= 20 ? 'volcano' : 'orange'
}

export type GroupHeaderRow = {
  kind: 'header'
  key: string
  model: string
  channels: number
  attempts: number
  errorRate: number | null
}
export type LinkRow = LinkStat & { kind: 'link'; key: string; best: boolean }
export type LinkTableRow = GroupHeaderRow | LinkRow

export interface LinkRowsResult {
  rows: LinkTableRow[]
  /** 各模型延迟基准（ms）：样本充足且错误率 ≤10% 的组合中的最小平均延迟（全组
   * 不合格时退化为样本充足组合的最小值；无样本充足组合为 null） */
  refs: Map<string, number | null>
}

// 分组与排序：按模型分组（组间按总尝试数降序）；组内按 熔断沉底 → 错误率升序
// → 延迟升序，并计算延迟基准与"最优"标记（首个样本充足且未熔断的组合；组内
// 仅一行时不标）
export function buildLinkRows(links: LinkStat[]): LinkRowsResult {
  const byModel = new Map<string, LinkStat[]>()
  for (const l of links) {
    byModel.set(l.model, [...(byModel.get(l.model) ?? []), l])
  }
  const refs = new Map<string, number | null>()
  const rows: LinkTableRow[] = []
  const models = [...byModel.entries()].sort((a, b) => {
    const sum = (ls: LinkStat[]) => ls.reduce((n, l) => n + l.attempts, 0)
    return sum(b[1]) - sum(a[1])
  })
  for (const [model, ls] of models) {
    const sorted = [...ls].sort((a, b) => {
      if ((a.breaker ? 1 : 0) !== (b.breaker ? 1 : 0)) return (a.breaker ? 1 : 0) - (b.breaker ? 1 : 0)
      if (a.errorRate !== b.errorRate) return a.errorRate - b.errorRate
      return a.avgMs - b.avgMs
    })
    // 快速失败的渠道错误率高，不会成为基准
    const qualified = sorted.filter((r) => !r.breaker && r.attempts >= MIN_SAMPLES)
    const good = qualified.filter((r) => r.errorRate <= 10)
    const pool = good.length ? good : qualified
    refs.set(model, pool.length ? Math.min(...pool.map((r) => r.avgMs || Infinity)) : null)
    const attempts = sorted.reduce((n, r) => n + r.attempts, 0)
    const ok = sorted.reduce((n, r) => n + r.ok, 0)
    rows.push({
      kind: 'header',
      key: `h-${model}`,
      model,
      channels: sorted.length,
      attempts,
      errorRate: attempts > 0 ? ((attempts - ok) * 100) / attempts : null,
    })
    const bestIdx = sorted.findIndex((r) => !r.breaker && r.attempts >= MIN_SAMPLES)
    sorted.forEach((r, i) => {
      rows.push({ ...r, kind: 'link', key: `${r.channelId}-${r.model}`, best: i === bestIdx && sorted.length > 1 })
    })
  }
  return { rows, refs }
}
