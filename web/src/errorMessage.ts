// 纯错误文案提取模块（无 DOM/antd 依赖，供 reportError 与 node:test 直接复用）。
// 统一收敛未知异常到可展示文本的口径：Error（含 ApiError）→ 非空字符串
// → 带 message 字符串字段的对象 → fallback 兜底；纯空白文案一律落到 fallback，避免空 toast。
export function extractErrorMessage(err: unknown, fallback = ''): string {
  if (err instanceof Error) {
    const msg = err.message.trim()
    if (msg) return msg
  }
  if (typeof err === 'string') {
    const msg = err.trim()
    if (msg) return msg
  }
  if (
    err &&
    typeof err === 'object' &&
    'message' in err &&
    typeof (err as { message?: unknown }).message === 'string'
  ) {
    const msg = (err as { message: string }).message.trim()
    if (msg) return msg
  }
  return fallback
}
