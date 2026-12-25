// 费用折算与分层展示纯规则（Money 组件消费；零 React/antd 依赖，node:test 可
// 直接单测）：USD 直通 / CNY 按当前生效汇率折算，仅展示层折算（存储、统计接口
// 与导出 CSV 恒为 USD），汇率未就绪或非法时回退 USD；分层格式化复用 fmtCostParts
import { fmtCostParts } from './format.ts'
import type { CostParts } from './format.ts'
import type { Currency } from './currency'

// 折算口径：仅 cny 且汇率有效（>0）时折算；value 非法（null/NaN/Inf）时保持
// 原值交给 fmtCostParts 归一为 null。rate 为 USD→CNY 数值（调用方从
// ExchangeRateInfo.rate 取出，汇率对象未就绪时传 null/undefined）
export function resolveCostParts(
  value: number | null | undefined,
  currency: Currency,
  rate: number | null | undefined,
): CostParts | null {
  const cny = currency === 'cny' && rate != null && rate > 0
  const converted = cny && value != null && Number.isFinite(value) ? value * rate : value
  return fmtCostParts(converted, cny ? '¥' : '$')
}
