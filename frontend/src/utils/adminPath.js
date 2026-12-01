/**
 * 管理端路径前缀（安全改造 · 任务 C）。
 *
 * 后端在 index.html 注入 window.__ADMIN_PATH__（保存后台路径后刷新即变）；
 * 前端所有后台页面与接口前缀都从这里派生，不再硬编码 /admin、/admin-api。
 *
 * 原则：
 *   - 每次调用现读 window：换路径后整页跳转会重新加载 index.html 注入新值，
 *     这里不做模块级缓存，避免「改了路径但工具函数还返回旧值」。
 *   - 兜底 'admin'：注入脚本缺失（老缓存、异常 dist）时退回出厂路径，
 *     不能因为读不到就让整站后台地址变成 undefined。
 */

/** 当前后台路径前缀（不含斜杠），默认 'admin'。 */
export const adminBase = () => (typeof window !== 'undefined' && window.__ADMIN_PATH__) || 'admin'

/**
 * 后台页面地址：adminUrl('') → '/mypanel'，adminUrl('/users') → '/mypanel/users'。
 * @param {string} [sub] 以 / 开头的子路径
 * @returns {string}
 */
export const adminUrl = (sub = '') => `/${adminBase()}${sub}`

/** 后台接口前缀（不含结尾斜杠）：'/mypanel-api'。 */
export const adminApiBase = () => `/${adminBase()}-api`
