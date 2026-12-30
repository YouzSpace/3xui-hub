/**
 * 流量详情页的纯计算/格式化工具（字节一律按 1024 换算，展示统一为 GB）。
 * 后端返回的是原始字节与 weighted_delta（已乘节点倍率），页面只做展示换算。
 */

const GIB = 1024 ** 3

export function toGBAmount(bytes) {
  const value = Number(bytes || 0)
  if (!Number.isFinite(value) || value <= 0) return 0
  return value / GIB
}

/** 统一一位小数的 GB 数值（柱顶不带单位时使用）。 */
export function formatGB(bytes, digits = 1) {
  return toGBAmount(bytes).toFixed(digits)
}

/** 带单位的 GB 文案，如 23.3 GB。 */
export function formatGBUnit(bytes, digits = 1) {
  return `${formatGB(bytes, digits)} GB`
}

/** Y 轴刻度：整数优先，小流量保留最多两位小数。 */
export function formatAxisGB(gb) {
  const value = Number(gb)
  if (!Number.isFinite(value) || value <= 0) return '0'
  if (value >= 10) return String(Math.round(value))
  if (value >= 1) return value.toFixed(1).replace(/\.0$/, '')
  return value.toFixed(2).replace(/0+$/, '').replace(/\.$/, '')
}

/**
 * 让柱图上限比最大值略高（给柱顶数字留空间），并落在 1/2/2.5/4/5/8/10 × 10^n。
 * 例：最高 29 GB → 40 GB；最高 14.9 GB → 20 GB。
 */
export function niceCeilingGB(maxBytes) {
  const max = toGBAmount(maxBytes)
  if (max <= 0) return 10
  const target = max * 1.1
  const power = 10 ** Math.floor(Math.log10(target))
  const normalized = target / power
  let step = 10
  if (normalized <= 1) step = 1
  else if (normalized <= 2) step = 2
  else if (normalized <= 2.5) step = 2.5
  else if (normalized <= 4) step = 4
  else if (normalized <= 5) step = 5
  else if (normalized <= 8) step = 8
  return step * power
}

/** 2026-12-02 / 2026-12-02T... → 12/2（用于自然日字段，不跨时区换算）。 */
export function shortDate(value) {
  const match = /^(\d{4})-(\d{2})-(\d{2})/.exec(String(value || ''))
  if (!match) return ''
  return `${Number(match[2])}/${Number(match[3])}`
}

/** 任意 UTC 时间戳 → 北京时间 12/31（用于 next_traffic_reset_at / reset_at）。 */
export function beijingShortDate(value) {
  if (!value) return '—'
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return shortDate(value) || '—'
  const parts = new Intl.DateTimeFormat('zh-CN', {
    timeZone: 'Asia/Shanghai',
    month: 'numeric',
    day: 'numeric',
  }).formatToParts(date)
  const month = Number(parts.find((part) => part.type === 'month')?.value || 0)
  const day = Number(parts.find((part) => part.type === 'day')?.value || 0)
  return month && day ? `${month}/${day}` : '—'
}

/** 完整日均：只平均已经结束的日期（窗口最后一天是今天，属于部分数据）。 */
export function completedAverageBytes(daily) {
  if (!Array.isArray(daily) || daily.length <= 1) return 0
  const completed = daily.slice(0, -1)
  const total = completed.reduce((sum, day) => sum + Math.max(0, Number(day?.weighted_bytes || 0)), 0)
  return total / completed.length
}

/** 单日最高（并列取更早出现的那天；等于 0 也返回第一天）。 */
export function peakDay(daily) {
  if (!Array.isArray(daily) || !daily.length) return null
  return daily.reduce((best, day) => (
    Number(day?.weighted_bytes || 0) > Number(best?.weighted_bytes || 0) ? day : best
  ), daily[0])
}

export function formatPercent(share) {
  const value = Number(share || 0)
  const percent = Number.isFinite(value) ? Math.min(100, Math.max(0, value * 100)) : 0
  return `${percent.toFixed(1)}%`
}
