import React from 'react'
import { Button, Card, Col, Empty, Row, Select, Table, Tag } from 'antd'
import { ReloadOutlined } from '@ant-design/icons'
import { listTokens, myStats, myStatsLinks } from '../api'
import type { GatewayToken, LatestUsage } from '../api/types'
import LineUrl from '../components/LineUrl'
import { CurrencyToggle } from '../currency'
import { formatDateTime } from '../format'
import { useI18n } from '../i18n'
import { StatsGroupTable, StatsLinksCard, StatsRangePicker, StatsSummaryCard, useStatsQuery } from '../components/StatsView'

// 我的统计：查询、汇总指标带、分组明细与链路状态均复用 StatsView 共享视图，
// 本页仅保留用户侧独有部分——令牌下拉筛选与「最近请求」明细
const StatsPage: React.FC = () => {
  const { t } = useI18n()
  const [tokenId, setTokenId] = React.useState<number | undefined>(undefined)
  const [tokens, setTokens] = React.useState<GatewayToken[]>([])

  const { range, setRange, loading, data, links, refresh } = useStatsQuery(
    (q) =>
      Promise.all([myStats({ ...q, tokenId }), myStatsLinks({ ...q, tokenId })]).then(([stats, lk]) => ({
        stats,
        links: lk.links,
      })),
    [tokenId],
  )

  // 令牌下拉数据源（含已吊销令牌——吊销前可能已有历史用量）
  React.useEffect(() => {
    listTokens()
      .then((r) => setTokens(r.tokens))
      .catch(() => {})
  }, [])

  return (
    <div>
      <div className="page-heading">
        <div><h2>{t('stats.title')}</h2><p>{t('stats.subtitle')}</p></div>
        <div className="page-actions">
          <CurrencyToggle />
          <Select
            allowClear
            placeholder={t('stats.token')}
            style={{ width: 180 }}
            options={tokens.map((tk) => ({
              value: tk.id,
              label: tk.revoked ? `${tk.name}（${t('tokens.revoked')}）` : tk.name,
            }))}
            onChange={(v) => setTokenId(v)}
          />
          <StatsRangePicker value={range} onChange={setRange} />
          <Button icon={<ReloadOutlined />} onClick={refresh} loading={loading}>{t('stats.refresh')}</Button>
        </div>
      </div>
      <StatsSummaryCard mode="user" summary={data?.summary} loading={loading} />
      <Card title={t('stats.recent')} loading={loading} style={{ marginBottom: 16 }}>
        {data?.recent?.length ? (
          <Table<LatestUsage>
            rowKey="id"
            size="small"
            pagination={false}
            dataSource={data.recent}
            scroll={{ x: 'max-content' }}
            columns={[
              {
                title: t('common.time'),
                dataIndex: 'createdAt',
                width: 180,
                render: (v: number) => <span className="text-tertiary">{formatDateTime(v)}</span>,
              },
              {
                title: t('stats.channel'),
                dataIndex: 'channelName',
                width: 130,
                ellipsis: true,
                render: (v: string, r: LatestUsage) => v || `#${r.channelId}`,
              },
              {
                title: t('stats.line'),
                dataIndex: 'lineUrl',
                width: 260,
                ellipsis: { showTitle: false },
                render: (v: string, r: LatestUsage) => <LineUrl url={v} via={r.via} />,
              },
              {
                title: t('common.model'),
                dataIndex: 'model',
                render: (_, r: LatestUsage) => (
                  <span>
                    <b>{r.model}</b>
                    {r.reasoningEffort ? <Tag color="purple" style={{ marginInlineStart: 6, fontSize: 12, lineHeight: '16px', padding: '0 4px' }}>{r.reasoningEffort}</Tag> : null}
                    {r.upstreamModel && r.upstreamModel !== r.model ? (
                      <span className="text-tertiary">{t('stats.upstreamSuffix', { model: r.upstreamModel })}</span>
                    ) : null}
                  </span>
                ),
              },
              {
                title: t('common.status'),
                dataIndex: 'statusCode',
                width: 90,
                render: (v: number) => <Tag color={v < 400 ? 'green' : 'red'}>{v}</Tag>,
              },
            ]}
          />
        ) : (
          <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={t('stats.emptyRecent')} />
        )}
      </Card>
      <StatsLinksCard mode="user" links={links} loading={loading} />
      <Row gutter={16}>
        <Col xs={24} span={12}>
          <Card title={t('stats.byChannel')} loading={loading}>
            <StatsGroupTable mode="user" dimName={t('stats.channel')} groups={data?.byChannel ?? []} />
          </Card>
        </Col>
        <Col xs={24} span={12}>
          <Card title={t('stats.byModel')} loading={loading}>
            <StatsGroupTable mode="user" dimName={t('common.model')} groups={data?.byModel ?? []} />
          </Card>
        </Col>
      </Row>
      <Card title={t('stats.byKey')} loading={loading} style={{ marginTop: 16 }}>
        <StatsGroupTable mode="user" dimName={t('stats.key')} groups={data?.byKey ?? []} />
      </Card>
    </div>
  )
}

export default StatsPage
