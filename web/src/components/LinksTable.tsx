import React from 'react'
import { Table, Tag, Tooltip } from 'antd'
import dayjs from 'dayjs'
import type { LinkStat } from '../api/types'
import { fmtInt, fmtMs, formatDateTime } from '../format'
import { buildLinkRows, errorRateTagColor, gradeLink, latencyColor, MIN_SAMPLES, type LinkGrade, type LinkTableRow } from '../linksRules'
import { useI18n } from '../i18n'
import type { DictKey } from '../i18n/zh'

// 质量分级 → 文案与颜色的展示映射（分级判定本身是纯规则，见 linksRules.gradeLink）
const gradeMeta: Record<LinkGrade, { labelKey: DictKey; color: string }> = {
  broken: { labelKey: 'stats.gradeBroken', color: 'volcano' },
  insufficient: { labelKey: 'stats.insufficient', color: 'default' },
  good: { labelKey: 'stats.gradeGood', color: 'green' },
  fair: { labelKey: 'stats.gradeFair', color: 'gold' },
  poor: { labelKey: 'stats.gradePoor', color: 'red' },
}

// 渠道×模型链路状态表（统计页「链路状态」与管理端全局视角共用）。
// 按**模型分组**做同模型横向对比，每组一个带背景的分组头行（模型名 + 渠道数/
// 尝试数/组内错误率）；分组、排序、延迟基准与"最优"标记的规则在 linksRules，
// 本组件只负责列渲染。**质量分级只看错误率**（可靠性），速度对比放在延迟列：
// 显示相对模型内最优的倍数并着色
const LinksTable: React.FC<{ links: LinkStat[]; showOwner?: boolean }> = ({ links, showOwner }) => {
  const { t } = useI18n()

  const { rows, refs } = buildLinkRows(links)

  const latencyRender = (r: LinkStat & { kind: 'link' }) => {
    if (r.attempts <= 0) return <span className="text-tertiary">—</span>
    const ref = refs.get(r.model)
    if (!ref || r.attempts < MIN_SAMPLES) return fmtMs(r.avgMs)
    const rel = r.avgMs / ref
    return (
      <span style={{ color: latencyColor(rel) }}>
        {fmtMs(r.avgMs)}
        <span className="text-tertiary" style={{ fontSize: 12 }}> ×{rel.toFixed(1)}</span>
      </span>
    )
  }

  const columns = [
    {
      title: t('stats.channel'),
      key: 'channel',
      width: 190,
      ellipsis: true,
      render: (_: unknown, r: LinkTableRow) =>
        r.kind === 'header' ? (
          <span>
            <b>{r.model}</b>
            <span className="text-tertiary" style={{ marginLeft: 10, fontSize: 12, fontWeight: 400 }}>
              {r.attempts > 0
                ? t('stats.groupMeta', { channels: r.channels, attempts: fmtInt(r.attempts), rate: (r.errorRate ?? 0).toFixed(1) })
                : t('stats.groupMetaNoRate', { channels: r.channels })}
            </span>
          </span>
        ) : (
          <span>
            {r.channelName || `#${r.channelId}`}
            {r.best ? (
              <Tag color="gold" style={{ marginLeft: 6 }}>
                {t('stats.best')}
              </Tag>
            ) : null}
          </span>
        ),
    },
    ...(showOwner
      ? [
          {
            title: t('stats.owner'),
            key: 'owner',
            width: 110,
            ellipsis: true,
            render: (_: unknown, r: LinkTableRow) =>
              r.kind === 'link' ? <span className="text-tertiary">{r.owner || '—'}</span> : null,
          },
        ]
      : []),
    {
      title: t('stats.quality'),
      key: 'quality',
      width: 110,
      render: (_: unknown, r: LinkTableRow) => {
        if (r.kind !== 'link') return null
        const g = gradeMeta[gradeLink(r)]
        const tag = <Tag color={g.color}>{t(g.labelKey)}</Tag>
        if (!r.breaker) return tag
        return (
          <Tooltip
            title={
              <div style={{ maxWidth: 360 }}>
                <div>{t('stats.breakerFailCount', { count: r.breaker.failCount })}</div>
                <div>{t('stats.breakerNextTrial', { time: dayjs.unix(r.breaker.cooldownUntil).format('MM-DD HH:mm') })}</div>
                {r.breaker.lastError ? <div style={{ wordBreak: 'break-all' }}>{r.breaker.lastError}</div> : null}
              </div>
            }
          >
            {tag}
          </Tooltip>
        )
      },
    },
    {
      title: t('stats.requests'),
      key: 'attempts',
      align: 'right' as const,
      render: (_: unknown, r: LinkTableRow) => (r.kind === 'link' ? fmtInt(r.attempts) : null),
    },
    {
      title: t('stats.errorRate'),
      key: 'errorRate',
      align: 'right' as const,
      render: (_: unknown, r: LinkTableRow) => {
        if (r.kind !== 'link') return null
        if (r.attempts <= 0) return <span className="text-tertiary">—</span>
        if (r.errorRate <= 0) return <span style={{ color: 'var(--kw-success)' }}>0%</span>
        return <Tag color={errorRateTagColor(r.errorRate)}>{r.errorRate}%</Tag>
      },
    },
    {
      title: t('stats.avgLatency'),
      key: 'avgMs',
      align: 'right' as const,
      render: (_: unknown, r: LinkTableRow) => (r.kind === 'link' ? latencyRender(r) : null),
    },
    {
      title: t('stats.lastAt'),
      key: 'lastAt',
      width: 170,
      render: (_: unknown, r: LinkTableRow) =>
        r.kind === 'link' && r.lastAt > 0 ? <span className="text-tertiary">{formatDateTime(r.lastAt)}</span> : null,
    },
  ]
  // 分组头行：首列横跨整行，其余列 colSpan=0 隐藏
  const total = columns.length
  columns.forEach((c, i) => {
    ;(c as { onCell?: unknown }).onCell = (r: LinkTableRow) => (r.kind === 'header' ? { colSpan: i === 0 ? total : 0 } : {})
  })

  // 排序与分级说明放在表格上方（原在卡片标题 extra 中，过长会把标题挤成「链路状态（渠…」）
  return (
    <>
      <div className="tab-note">{t('stats.linksHint')}</div>
      <Table<LinkTableRow>
        rowKey={(r) => r.key}
        size="small"
        pagination={false}
        scroll={{ x: 'max-content' }}
        dataSource={rows}
        rowClassName={(r) => (r.kind === 'header' ? 'links-group-header' : '')}
        columns={columns}
      />
    </>
  )
}

export default LinksTable
