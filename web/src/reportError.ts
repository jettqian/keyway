// 统一错误提示出口：全站失败提示走 reportError 单点，口径由
// extractErrorMessage（纯函数，无 DOM/antd 依赖，可单测）提供。
// 后续要改呈现策略（如全局上报、toast 样式）只动这里，各页面无需再变。
import { message } from 'antd'
import { extractErrorMessage } from './errorMessage'

export { extractErrorMessage }

// UI 出口：解析后经 antd message.error 呈现；解析结果为空时跳过，避免弹出空白提示
export function reportError(err: unknown, fallback?: string): void {
  const text = extractErrorMessage(err, fallback)
  if (text) {
    message.error(text)
  }
}
