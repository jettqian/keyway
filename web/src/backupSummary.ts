// 配置导入结果摘要的纯映射（BackupModal 消费；零 React/antd 依赖，node:test
// 可直接单测）：ConfigImportResult → 结构化行列表，null 表示该类别无此状态
// （展示层渲染 —）；类别文案以 key 传递，由展示层随语言翻译
import type { ConfigImportResult } from './api/types'
import type { DictKey } from './i18n/zh'

export interface ImportSummaryRow {
  key: string
  /** 类别文案 key（backup.rowKeys / backup.rowChannels / backup.rowTokens） */
  category: DictKey
  created: number | null
  reused: number | null
  draft: number | null
  skipped: number | null
}

export function buildImportSummaryRows(result: ConfigImportResult): ImportSummaryRow[] {
  return [
    {
      key: 'keys',
      category: 'backup.rowKeys',
      created: result.keysCreated,
      reused: result.keysReused,
      draft: null,
      skipped: result.keysMissing,
    },
    {
      key: 'channels',
      category: 'backup.rowChannels',
      created: result.channelsCreated,
      reused: result.channelsReused,
      draft: result.channelsDrafted,
      skipped: result.channelsSkipped,
    },
    {
      key: 'tokens',
      category: 'backup.rowTokens',
      created: result.tokensCreated,
      reused: null,
      draft: null,
      skipped: result.tokensSkipped,
    },
  ]
}
