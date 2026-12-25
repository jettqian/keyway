import React from 'react'
import { Card, DatePicker, Empty, Statistic, Table, Tooltip } from 'antd'
import type { Dayjs } from 'dayjs'
import dayjs from 'dayjs'
import type { LinkStat, StatsGroup, StatsResponse, StatsSummary } from '../api/types'
import type { StatsRange } from '../api'
import LinksTable from './LinksTable'
import Money from './Money'
import { fmtInt, fmtTokens } from '../format'
import { buildRangePresets, rangeQuery, useStatsRange } from '../statsRange'
import { reportError } from '../reportError'
import { useI18n } from '../i18n'
import type { DictKey } from '../i18n/zh'

// 统计共享视图（用户统计页 Stats 与管理端 Admin StatsTab 的深模块）：数据查询、
// 汇总指标带、分组明细表与链路状态卡在此一次成型，两端仅以 mode 选择文案与
// 差异行为（令牌筛选 / 所有者列 / 分页），保证字段顺序、格式化与交互完全一致

export interface StatsQueryResult {
  stats: StatsResponse
  links: LinkStat[]
}

// 统一数据查询：时间区间（useStatsRange 持久化）、序列化（rangeQuery）、
// 汇总 + 链路双接口并发、loading 与错误上报。fetcher 由调用方注入（用户端
// myStats/myStatsLinks，管理端 adminStats/adminStatsLinks）；extraDeps 声明
// 额外筛选依赖（如用户端令牌下拉 tokenId），变化即重查
export function useStatsQuery(
  fetcher: (q: StatsRange) => Promise<StatsQueryResult>,
  extraDeps: React.DependencyList = [],
) {
  const [range, setRange] = useStatsRange()
  const [data, setData] = React.useState<StatsResponse | null>(null)
  const [links, setLinks] = React.useState<LinkStat[]>([])
  const [loading, setLoading] = React.useState(true)

  // fetcher 走 ref：内联箭头函数每渲染重建不触发重查，重查只由查询参数与 extraDeps 驱动
  const fetcherRef = React.useRef(fetcher)
  fetcherRef.current = fetcher

  const query = React.useMemo(() => rangeQuery(range), [range])

  const refresh = React.useCallback(() => {
    setLoading(true)
    fetcherRef.current(query)
      .then((r) => {
        setData(r.stats)
        setLinks(r.links)
      })
      .catch(reportError)
      .finally(() => setLoading(false))
    // extraDeps 由调用方声明（如 tokenId），展开进依赖以触发重查
  }, [query, ...extraDeps])

  React.useEffect(refresh, [refresh])

  return { range, setRange, loading, data, links, refresh, query }
}

// 快捷时间项 label：随语言切换渲染，供用户统计页与管理端共用
const LocaleText: React.FC<{ k: DictKey }> = ({ k }) => {
  const { t } = useI18n()
  return <>{t(k)}</>
}

// 快捷时间项（自然日口径）
const rangePresets = buildRangePresets((k) => <LocaleText k={k} />)

// 统计时间范围选择器：两端工具栏共用（快捷项 + 禁选未来日期 + 不可清空）
export const StatsRangePicker: React.FC<{ value: [Dayjs, Dayjs]; onChange: (v: [Dayjs, Dayjs]) => void }> = ({
  value,
  onChange,
}) => (
  <DatePicker.RangePicker
    value={value}
    onChange={(v) => {
      if (v && v[0] && v[1]) onChange([v[0], v[1]])
    }}
    disabledDate={(d) => d.isAfter(dayjs(), 'day')}
    presets={rangePresets}
    allowClear={false}
  />
)

// 用户页（stats.*）与管理端（admin.*）两套文案 key：共享视图按 mode 选择
const summaryKeys = {
  user: {
    requests: 'stats.requests',
    errorRate: 'stats.errorRate',
    tokensInOut: 'stats.tokensInOut',
    estCost: 'stats.estCost',
    unpriced: 'stats.partiallyUnpriced',
  },
  admin: {
    requests: 'admin.requestCount',
    errorRate: 'admin.errorRate',
    tokensInOut: 'admin.tokensInOut',
    estCost: 'admin.costEstimate',
    unpriced: 'admin.partiallyUnpriced',
  },
} as const

const groupKeys = {
  user: { requests: 'stats.requests', inputTokens: 'stats.inputTokens', outputTokens: 'stats.outputTokens', cost: 'stats.estCost' },
  admin: { requests: 'admin.requestCount', inputTokens: 'admin.inputTokens', outputTokens: 'admin.outputTokens', cost: 'admin.costEstimate' },
} as const

export type StatsViewMode = 'user' | 'admin'

// 汇总指标带：请求数 / 错误率 / tokens（入/出）/ 费用估算 + 部分未定价提示
const StatsSummaryCard: React.FC<{ mode: StatsViewMode; summary: StatsSummary | undefined; loading: boolean }> = ({
  mode,
  summary,
  loading,
}) => {
  const { t } = useI18n()
  const k = summaryKeys[mode]
  const inTok = fmtInt(summary?.promptTokens ?? 0)
  const outTok = fmtInt(summary?.completionTokens ?? 0)
  const tooltip =
    mode === 'admin' ? t('admin.tokensSummary', { in: inTok, out: outTok }) : t('stats.tokensTooltip', { input: inTok, output: outTok })
  return (
    <Card loading={loading} style={{ marginBottom: 16 }}>
      <div className="stat-strip">
        <div className="stat-cell">
          <Statistic title={t(k.requests)} value={fmtInt(summary?.requests ?? 0)} />
        </div>
        <div className="stat-cell">
          <Statistic title={t(k.errorRate)} value={summary?.errorRate ?? 0} suffix="%" precision={2} />
        </div>
        <div className="stat-cell">
          <Tooltip title={tooltip}>
            <Statistic title={t(k.tokensInOut)} value={`${fmtTokens(summary?.promptTokens ?? 0)} / ${fmtTokens(summary?.completionTokens ?? 0)}`} />
          </Tooltip>
        </div>
        <div className="stat-cell">
          <Statistic title={t(k.estCost)} value={summary?.cost ?? 0} formatter={(v) => <Money value={v as number} mode="cost" big />} />
          {summary?.unpriced ? <span className="stat-note">{t(k.unpriced)}</span> : null}
        </div>
      </div>
    </Card>
  )
}

// 分组明细表（按渠道/模型/密钥/用户）：列序与两端一致；paginated 用于管理端
// 行数较多的分组（用户 / 渠道），用户端与 byModel 不分页
const StatsGroupTable: React.FC<{ mode: StatsViewMode; dimName: string; groups: StatsGroup[]; paginated?: boolean }> = ({
  mode,
  dimName,
  groups,
  paginated = false,
}) => {
  const { t } = useI18n()
  const k = groupKeys[mode]
  const columns = [
    { title: dimName, dataIndex: 'dim' },
    {
      title: t(k.requests),
      dataIndex: 'requests',
      align: 'right' as const,
      render: (v: number) => fmtInt(v),
      sorter: (a: StatsGroup, b: StatsGroup) => a.requests - b.requests,
    },
    {
      title: t(k.inputTokens),
      dataIndex: 'promptTokens',
      align: 'right' as const,
      render: (v: number) => fmtInt(v),
      sorter: (a: StatsGroup, b: StatsGroup) => a.promptTokens - b.promptTokens,
    },
    {
      title: t(k.outputTokens),
      dataIndex: 'completionTokens',
      align: 'right' as const,
      render: (v: number) => fmtInt(v),
      sorter: (a: StatsGroup, b: StatsGroup) => a.completionTokens - b.completionTokens,
    },
    {
      title: t(k.cost),
      dataIndex: 'cost',
      render: (v: number) => <Money value={v} mode="cost" />,
      align: 'right' as const,
      sorter: (a: StatsGroup, b: StatsGroup) => a.cost - b.cost,
    },
  ]
  return (
    <Table<StatsGroup>
      rowKey="dim"
      size="small"
      pagination={paginated ? { pageSize: 20, hideOnSinglePage: true } : false}
      scroll={{ x: 'max-content' }}
      dataSource={groups}
      columns={columns}
    />
  )
}

// 链路状态卡：管理端全员视角（行含所有者）恒展示；用户端无链路时显示空态
const StatsLinksCard: React.FC<{ mode: StatsViewMode; links: LinkStat[]; loading: boolean }> = ({ mode, links, loading }) => {
  const { t } = useI18n()
  return (
    <Card title={t('stats.links')} loading={loading} style={{ marginBottom: 16 }}>
      {mode === 'admin' ? (
        <LinksTable links={links} showOwner />
      ) : links.length ? (
        <LinksTable links={links} />
      ) : (
        <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('stats.emptyLinks')} />
      )}
    </Card>
  )
}

export { StatsSummaryCard, StatsGroupTable, StatsLinksCard }
