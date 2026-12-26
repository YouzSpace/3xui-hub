/**
 * 订阅地址拼接（前端唯一入口）。
 *
 * 背景：面板挂到前置机 / CF 后面之后，用户该用的订阅域名（站点配置
 * `sub_public_url`）和当前访问面板的域名（location.origin）不是同一个。
 * 三处页面原来各自写死 `` `${location.origin}/api/sub/${token}` ``，
 * 加一个前置机就要改三遍，还容易漏。统一走这里。
 *
 * 口径（`sub_public_url` 空串 = 未配置，与后端 /api/site-config 一致）：
 * - 未配置：回退 `origin`，输出与改造前逐字符一致（老面板升级不改变任何已发出的链接）
 * - 配置了：去掉尾部 `/`；没写 scheme（不含 `://`）按 `https://` 处理
 * - 路径固定 `/api/sub/<token>`（后端路由，不在这里改）
 * - query 用 URLSearchParams 拼；空对象 / 不传时不带 `?`
 * - token 原样拼接，不做 encodeURIComponent：旧行为就是字符串拼接，
 *   订阅 token 由后端签发，前端编码会改变实际请求的 token
 */

/**
 * 订阅域名基址。
 *
 * @param {string} publicUrl 站点配置 sub_public_url（空串 = 未配置）
 * @param {string} origin    未配置时的回退值，页面传 location.origin
 * @returns {string} 不含尾部 `/` 的基址，形如 `https://sub.example.com`
 */
export function subBaseUrl(publicUrl, origin) {
  const raw = String(publicUrl ?? '').trim()
  if (!raw) return origin
  // 去尾部斜杠：有人会填 https://sub.example.com/ 或 ...//，都要归一
  const base = raw.replace(/\/+$/, '') || raw
  if (base.includes('://')) return base
  return `https://${base}`
}

/**
 * 单个用户的订阅地址。
 *
 * @param {string} publicUrl 站点配置 sub_public_url（空串 = 未配置）
 * @param {string} origin    未配置时的回退值，页面传 location.origin
 * @param {string} token     订阅 token（原样拼接，不编码）
 * @param {object} [query]   查询参数，如 `{ clash: 1 }`；空对象 / 不传则不带 `?`
 * @returns {string} 形如 `https://sub.example.com/api/sub/<token>?clash=1`
 */
export function subUrl(publicUrl, origin, token, query) {
  const url = `${subBaseUrl(publicUrl, origin)}/api/sub/${token}`
  const qs = query ? new URLSearchParams(query).toString() : ''
  return qs ? `${url}?${qs}` : url
}
