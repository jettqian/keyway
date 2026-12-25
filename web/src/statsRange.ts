// 统计时间范围唯一归口：持久化（localStorage，key 同主题约定的 kw- 前缀）、
// 区间序列化（rangeQuery）、持久化记录反解（parseSavedRange）与快捷预设
// （rangePresetDefs / buildRangePresets），供用户统计页与管理端全员统计页共享
import React from 'react'
import dayjs, { type Dayjs } from 'dayjs'
import type { DictKey } from './i18n/zh'

const STORAGE_KEY = 'kw-stats-range'

// 与 Stats 页初始值一致：近 7 天（含今天）
function defaultRange(): [Dayjs, Dayjs] {
  return [dayjs().subtract(6, 'day'), dayjs()]
}

// localStorage 原始记录（已 JSON.parse）→ 区间：结构或日期非法、起止倒置时
// 回退默认近 7 天
export function parseSavedRange(raw: unknown): [Dayjs, Dayjs] {
  if (typeof raw !== 'object' || raw === null) return defaultRange()
  const r = raw as { start?: unknown; end?: unknown }
  if (typeof r.start !== 'string' || typeof r.end !== 'string') return defaultRange()
  const start = dayjs(r.start)
  const end = dayjs(r.end)
  if (!start.isValid() || !end.isValid() || start.isAfter(end)) return defaultRange()
  return [start, end]
}

function readSavedRange(): [Dayjs, Dayjs] {
  try {
    return parseSavedRange(JSON.parse(localStorage.getItem(STORAGE_KEY) || ''))
  } catch {
    return defaultRange()
  }
}

// 区间 → 统计接口查询参数（YYYY-MM-DD；start/end 同一天即单日口径）
export function rangeQuery(range: [Dayjs, Dayjs]): { start: string; end: string } {
  return { start: range[0].format('YYYY-MM-DD'), end: range[1].format('YYYY-MM-DD') }
}

export function useStatsRange(): [[Dayjs, Dayjs], (v: [Dayjs, Dayjs]) => void] {
  const [range, setRange] = React.useState<[Dayjs, Dayjs]>(readSavedRange)

  const update = React.useCallback((v: [Dayjs, Dayjs]) => {
    setRange(v)
    localStorage.setItem(STORAGE_KEY, JSON.stringify(rangeQuery(v)))
  }, [])

  return [range, update]
}

// 快捷时间项（自然日口径）：label 为文案 key，渲染层随语言切换；
// label 工厂由 buildRangePresets 注入，构造 antd RangePicker 的 presets
export interface RangePresetDef {
  k: DictKey
  value: [Dayjs, Dayjs]
}

export const rangePresetDefs: RangePresetDef[] = [
  { k: 'stats.today', value: [dayjs(), dayjs()] },
  { k: 'stats.yesterday', value: [dayjs().subtract(1, 'day'), dayjs().subtract(1, 'day')] },
  { k: 'stats.last7Days', value: [dayjs().subtract(6, 'day'), dayjs()] },
  { k: 'stats.last30Days', value: [dayjs().subtract(29, 'day'), dayjs()] },
]

export function buildRangePresets(
  labelOf: (k: DictKey) => React.ReactNode,
): { label: React.ReactNode; value: [Dayjs, Dayjs] }[] {
  return rangePresetDefs.map(({ k, value }) => ({ label: labelOf(k), value }))
}
