import client from './client'

/**
 * Admin API（/admin/*，session cookie 鉴权）。
 */
export const adminApi = {
  login: (username, password, otp, turnstileToken) =>
    client.post('/admin-api/login', {
      username,
      password,
      otp,
      turnstile_token: turnstileToken || '',
    }),
  // 登录页未鉴权时读：要不要渲染人机验证、site_key 是多少
  loginConfig: () => client.get('/admin-api/login-config'),
  logout: () => client.post('/admin-api/logout'),

  // 用户
  // 列表接口（纯展示层分页，每页 50 条）：params 传 { page } 翻页；config 可带 { signal } 取消上一请求。
  // 响应 data 是当前页数组，分页元信息在数组的 .pagination（{current_page,last_page,total,per_page}）。
  listUsers: (params, config) => client.get('/admin-api/users', { params, ...config }),
  getUser: (id) => client.get(`/admin-api/users/${id}`),
  // 设备标识统计（只读，不做封禁）：订阅请求上报过的 HWID 列表。
  getUserHwids: (id) => client.get(`/admin-api/users/${id}/hwids`),
  createUser: (data) => client.post('/admin-api/users', data),
  updateUser: (id, data) => client.put(`/admin-api/users/${id}`, data),
  deleteUser: (id) => client.delete(`/admin-api/users/${id}`),
  resetUserTraffic: (id) => client.post(`/admin-api/users/${id}/reset-traffic`),
  resetUserPassword: (id, password) => client.post(`/admin-api/users/${id}/reset-password`, { password }),
  // 重置订阅：换 token + uuid，旧订阅链接与旧节点凭据立即作废；账号/套餐/流量不动。
  // 响应 data:{id, token, uuid, sub_path}
  resetUserSubscription: (id) => client.post(`/admin-api/users/${id}/reset-subscription`),
  renewUser: (id) => client.post(`/admin-api/users/${id}/renew`),
  // 绑定节点（#地区功能-26）
  // 节点下拉候选：[{ id, name, region_name }]（用户列表筛选 + 改绑弹窗共用，一次给全）
  listUserNodeOptions: () => client.get('/admin-api/users/nodes-options'),
  // 单用户改绑：{ from_node_id, to_node_id }；from_node_id 传 null = 只加不减（可绑多节点）
  changeUserNodes: (id, data) => client.put(`/admin-api/users/${id}/nodes`, data),

  // 仪表盘统计：成交额（今日 / 累计，只算已支付订单）
  getRevenueStats: () => client.get('/admin-api/stats/revenue'),

  // 节点
  // 分页同 listUsers；params 传 { all: 1 } 时后端显式返回全量（倍率页/仪表盘用）。
  listNodes: (params, config) => client.get('/admin-api/nodes', { params, ...config }),
  getNode: (id) => client.get(`/admin-api/nodes/${id}`),
  createNode: (data) => client.post('/admin-api/nodes', data),
  updateNode: (id, data) => client.put(`/admin-api/nodes/${id}`, data),
  deleteNode: (id) => client.delete(`/admin-api/nodes/${id}`),
  // 测试点是同步等节点回执的接口，最坏耗时可能超过 client.js 的全局 15s，
  // 会误报 timeout，故单独放宽到 30s（同 :84 备份导入的写法，只放宽这一个）。
  testNode: (id) => client.post(`/admin-api/nodes/${id}/test`, {}, { timeout: 30000 }),
  // agent 自升级：只入队指令，节点取走后自己下载/校验/替换/重启（秒级返回，不等节点）
  upgradeNodeAgent: (id) => client.post(`/admin-api/nodes/${id}/upgrade-agent`),
  // 流量倍率：改原始倍率（只影响继承中的节点）/ 开关用户端是否展示倍率。
  // 单节点改倍率走上面的 updateNode，不另开端点。
  setOriginalNodeMultiplier: (multiplier) => client.put('/admin-api/nodes/multiplier/original', { multiplier }),
  setNodeMultiplierDisplay: (showMultiplier) => client.put('/admin-api/nodes/multiplier/display', { show_multiplier: showMultiplier }),

  // 地区与调度（地区 = 一组节点；用户建号时只在「绑定节点」里分配）
  // 后端尚未合入时这些端点会 404，页面一律降级：字段缺失显示「—」/「不限」，地区下拉只剩「不设置」。
  // 列表 data = [{ id, name, sort, node_count, user_count, capacity_total, capacity_used }]
  listRegions: () => client.get('/admin-api/regions'),
  createRegion: (data) => client.post('/admin-api/regions', data),
  updateRegion: (id, data) => client.put(`/admin-api/regions/${id}`, data),
  deleteRegion: (id) => client.delete(`/admin-api/regions/${id}`),
  // 地区内节点 data = [{ id, name, host, driver_type, status, capacity, bound_users, agree_ratio }]
  // agree_ratio = bound_users / capacity（capacity 为 null 时后端返回 null）
  listRegionNodes: (id) => client.get(`/admin-api/regions/${id}/nodes`),
  // 该组里「直接归属的单个端口」（入站）——套餐按端口勾选用；不要求机器本身在该组
  listRegionPorts: (id) => client.get(`/admin-api/regions/${id}/inbounds`),
  // 调度总览 data = { node_total, capacity_total, capacity_used, regions: [...], counts?: {warn, critical} }
  regionOverview: () => client.get('/admin-api/regions/overview'),
  // 容量告警（实时算，不落库）：data = { alerts: [{Level, Scope, ID, Name, Used, Capacity, Ratio, Message}],
  //   counts: { warn, critical } }；>=85% 记 warn、>=95% 记 critical。
  // 后端未合入时 404 —— 页面按「没有告警」处理，不编造。
  regionsAlerts: () => client.get('/admin-api/regions/alerts'),
  // 老用户批量入组（升级出地区后 user_nodes 为空的老用户，按地区各补一条绑定）：
  //   入参 { dry?, limit? }，dry 缺省 true（只预览不写库），limit 默认 500、上限 5000。
  //   data = { dry, candidates, assigned, users_done, users_skipped, remaining,
  //            by_node: [{node_id, count}], skipped: [{region_id, region_name, reason, count}] }
  //   remaining > 0 说明还有存量用户没轮到，前端按批继续调用直到 0。
  backfillRegions: (data) => client.post('/admin-api/regions/backfill', data),
  // 节点归属（region_id 传 null = 移出地区 = 裸机全量下发）/ 容量上限（null = 不限）。
  // 组级下发模型下节点不再单独选分发模式：下发方式由「组」决定（默认组组内跟随 / 严格组按套餐勾选）。
  setNodeRegion: (id, regionId) => client.put(`/admin-api/nodes/${id}/region`, { region_id: regionId }),
  setNodeCapacity: (id, capacity) => client.put(`/admin-api/nodes/${id}/capacity`, { capacity }),
  // 分组严格模式（regions.strict）：开 = 该组变成「隔离组」，默认不下发、要套餐勾选才给。
  setRegionStrict: (id, strict) => client.post(`/admin-api/regions/${id}/strict`, { strict: !!strict }),
  // 单节点容量推荐（按最近 7 天内存样本反推）：
  //   data = { NodeID, Suggest, PerUserKB, Basis, Confidence: high|medium|low, Samples, Reason }
  // 后端未合入 / 节点没有样本时 404 或空：页面不显示建议值（不兜底编数字）。
  capacityRecommend: (id) => client.get(`/admin-api/nodes/${id}/capacity-recommend`),
  // 故障迁移 / 地区均衡：都是后台任务，立即返回 { job_id }，进度查 migrationJob
  // 迁移入参 { to_node_id, count }（count<=0 = 全部）；均衡入参 { dry, limit }
  // （dry=true 同步返回计划不写库，dry=false 才走后台任务）
  migrateNode: (id, data) => client.post(`/admin-api/nodes/${id}/migrate`, data),
  balanceRegion: (id, data) => client.post(`/admin-api/regions/${id}/balance`, data),
  // 后台任务进度 data = { status, total, done, failed, started_at, finished_at, error }
  migrationJob: (jobId) => client.get(`/admin-api/migrations/jobs/${jobId}`),
  // 迁移历史 data = { items, total, page, per_page }
  listMigrations: (params) => client.get('/admin-api/migrations', { params }),
  // 同上，但把 axios 的 config（含 abort signal）一并透传：历史页走 usePagedList 翻页，
  // 需要在切页 / 离开时取消上一个未完成请求。
  listMigrationsPage: (params, config) => client.get('/admin-api/migrations', { params, ...config }),
  // 撤销迁移批次（只允许 24 小时内；data = { batch_id, undone, rebound, unbound }）
  undoMigration: (batchId) => client.post(`/admin-api/migrations/${batchId}/undo`),

  // 第三方订阅（外部机场线路；链接含机场 token，仅管理端）
  // 列表返回 { items, enabled(总开关) }；新增/编辑会触发一次拉取（失败不阻塞保存），放宽超时
  listThirdParty: () => client.get('/admin-api/nodes/third-party'),
  createThirdParty: (data) => client.post('/admin-api/nodes/third-party', data, { timeout: 60000 }),
  updateThirdParty: (id, data) => client.put(`/admin-api/nodes/third-party/${id}`, data, { timeout: 60000 }),
  deleteThirdParty: (id) => client.delete(`/admin-api/nodes/third-party/${id}`),
  refreshThirdParty: (id) => client.post(`/admin-api/nodes/third-party/${id}/refresh`, {}, { timeout: 60000 }),
  setThirdPartyEnabled: (enabled) => client.put('/admin-api/nodes/third-party/switch', { enabled }),

  // 套餐
  // 分页同 listUsers；params 传 { all: 1 } 时后端显式返回全量（套餐选择器用）。
  listPlans: (params, config) => client.get('/admin-api/plans', { params, ...config }),
  getPlan: (id) => client.get(`/admin-api/plans/${id}`),
  createPlan: (data) => client.post('/admin-api/plans', data),
  updatePlan: (id, data) => client.put(`/admin-api/plans/${id}`, data),
  deactivatePlan: (id) => client.post(`/admin-api/plans/${id}/deactivate`),
  activatePlan: (id) => client.post(`/admin-api/plans/${id}/activate`),
  deletePlan: (id) => client.delete(`/admin-api/plans/${id}`),

  // 设置
  getSettings: () => client.get('/admin-api/settings'),
  changePassword: (data) => client.post('/admin-api/change-password', data),
  updateUsername: (data) => client.post('/admin-api/update-username', data),

  // Google 2FA
  // enable 必须带 secret：后端要靠它算出 TOTP 并与 otp 比对，再落库。
  // 只传 otp 会被后端判「请先生成密钥」——这是曾经的真 bug（见 PR 说明）。
  google2faGenerate: () => client.post('/admin-api/google2fa/generate'),
  google2faEnable: (secret, otp) => client.post('/admin-api/google2fa/enable', { secret, otp }),
  google2faDisable: (password) => client.post('/admin-api/google2fa/disable', { password }),

  // 支付配置
  listPayments: () => client.get('/admin-api/payments'),
  listPaymentProtocols: () => client.get('/admin-api/payments/protocols'),
  // 支付域全局设置（当前只有「订单支付有效期」，单位分钟；一个值管所有渠道）
  getPaymentSettings: () => client.get('/admin-api/payments/settings'),
  updatePaymentSettings: (data) => client.put('/admin-api/payments/settings', data),
  getPayment: (id) => client.get(`/admin-api/payments/${id}`),
  createPayment: (data) => client.post('/admin-api/payments', data),
  updatePayment: (id, data) => client.put(`/admin-api/payments/${id}`, data),
  deletePayment: (id) => client.delete(`/admin-api/payments/${id}`),

  // 订单
  listOrders: (params, config) => client.get('/admin-api/orders', { params, ...config }),

  // 流量同步

  // 异步任务
  listAsyncTasks: () => client.get('/admin-api/async-tasks'),
  retryAsyncTask: (id) => client.post(`/admin-api/async-tasks/${id}/retry`),

  // 站点信息
  getSiteSettings: () => client.get('/admin-api/site-settings'),
  updateSiteSettings: (data) => client.put('/admin-api/site-settings', data),

  // 订阅格式配置
  getSubscriptionSettings: () => client.get('/admin-api/subscription-settings'),
  updateSubscriptionSettings: (data) => client.put('/admin-api/subscription-settings', data),
  getDefaultClashTemplate: () => client.get('/admin-api/subscription-settings/clash-template'),
  getDefaultSingboxTemplate: () => client.get('/admin-api/subscription-settings/singbox-template'),

  // App 版本分发（升级规则 + 版本分布）
  getAppVersionSettings: () => client.get('/admin-api/app-version-settings'),
  updateAppVersionSettings: (data) => client.put('/admin-api/app-version-settings', data),
  getAppVersions: () => client.get('/admin-api/app-versions'),

  // 备份
  backupExport: () => client.get('/admin-api/backup/export', { responseType: 'blob' }),
  // 自动备份开关（关掉 = 定时备份停跑 + 备份功能整体停用）
  getBackupSettings: () => client.get('/admin-api/backup/settings'),
  updateBackupSettings: (data) => client.post('/admin-api/backup/settings', data),
  backupPreview: (formData) => client.post('/admin-api/backup/preview', formData),
  // 导入 = 导库 + 补跑迁移 + 重启队列 worker，几十秒到几分钟都正常，单独放宽到 10 分钟
  // （只放宽这一个请求，client.js 的全局 15 秒是给普通接口的，别动）。
  //
  // siteUrl：留空 = 本机 APP_URL 一个字都不动。只有用户真填了才提交该字段 ——
  // 备份里的旧域名永远不会被后端自动写入，改域名必须走这个显式入口。
  backupImport: (mode, restoreEnv = true, siteUrl = '') => {
    const payload = { mode, restore_env: restoreEnv }
    if (siteUrl) payload.site_url = siteUrl
    return client.post('/admin-api/backup/import', payload, { timeout: 600000 })
  },

  // 教程
  listTutorials: () => client.get('/admin-api/tutorials'),
  createTutorial: (data) => client.post('/admin-api/tutorials', data),
  updateTutorial: (id, data) => client.put(`/admin-api/tutorials/${id}`, data),
  deleteTutorial: (id) => client.delete(`/admin-api/tutorials/${id}`),

  // 优惠码 / 邀请机制
  // 列表：不传 folder 只出未归档码（folder_id=null），folder=id 只出该文件夹内的码；
  // 响应 data.folders 始终是全部文件夹 [{id,name,code_count,matched}]。
  listDiscountCodes: (params) => client.get('/admin-api/discount-codes', { params }),
  createDiscountCodes: (data) => client.post('/admin-api/discount-codes', data),
  updateDiscountCode: (id, data) => client.put(`/admin-api/discount-codes/${id}`, data),
  deleteDiscountCode: (id) => client.delete(`/admin-api/discount-codes/${id}`),
  // 批量删除优惠码：一次请求删多个，按 id 回报成功/失败
  batchDeleteDiscountCodes: (ids) => client.post('/admin-api/discount-codes/batch-delete', { ids }),
  // 文件夹（分组展示用；删除只把码退回未归档，不删码）
  createDiscountCodeFolder: (data) => client.post('/admin-api/discount-code-folders', data),
  updateDiscountCodeFolder: (id, data) => client.put(`/admin-api/discount-code-folders/${id}`, data),
  deleteDiscountCodeFolder: (id, withCodes = false) =>
    client.delete(`/admin-api/discount-code-folders/${id}`, {
      params: withCodes ? { with_codes: 1 } : {},
    }),
  getInviteSettings: () => client.get('/admin-api/invite-settings'),
  updateInviteSettings: (data) => client.put('/admin-api/invite-settings', data),
  // 邀请返佣流水（只读，返佣域）：params { page, per_page }（默认 20/页，上限 100）
  // data = { list:[{ id, inviter_id, inviter_email, invitee_id, invitee_email, order_id, order_no,
  //                 amount(分), rate(0~1), created_at }], total, page, per_page }
  listAffiliateRebates: (params, config) => client.get('/admin-api/affiliate/rebates', { params, ...config }),
  // 流量归档（只读）：删节点前搬进归档表的按天/按小时流量流水，供「流量对不上」时取证。
  // params { user_id?, node_id?, date_from?, date_to?, page?, per_page? }（默认 1/50，上限 200）
  // data = { items:[{ id, user_id, user_name, node_id, node_name, date, up_delta, down_delta,
  //                   weighted_delta, archived_at }], total, page, per_page }（字节为原始字节数）
  trafficArchive: (params, config) => client.get('/admin-api/traffic-archive', { params, ...config }),
  // 30 天流量记录（只读）：user_traffic_daily_history 里最近 30 个北京时间自然日的用户/节点日流量。
  // params { user_id?, node_id?, date_from?, date_to?, page?, per_page? }（默认 1/50，上限 200）
  // data = { items:[{ id, user_id, user_name, node_id, node_name, date, up_delta, down_delta,
  //                   weighted_delta, updated_at }], total, page, per_page }（字节为原始字节数）
  trafficHistory: (params, config) => client.get('/admin-api/traffic-history', { params, ...config }),

  // 余额兑换码（余额域，金额一律「分」）
  // 列表：params { status?, folder?, value_order?, page?, per_page? }
  //   status ∈ active|used|disabled；不传 folder 只出未归档码，folder=id 只出该文件夹的码；
  //   value_order ∈ asc|desc（面值排序，不传=按 id 倒序）
  //   data = { list:[{id,code,name,value,status,used_by,used_at,expires_at,created_by,note,folder_id,created_at}],
  //            total, page, per_page, folders:[{id,name,code_count}] }
  listGiftcards: (params) => client.get('/admin-api/giftcards', { params }),
  // 批量生成：{ count(1-100), value(分), name?, note?, expires_at?, folder_id? | folder_name? }
  // 响应 data = { count, codes:[…] }（codes 是本次真正落库的码）
  createGiftcards: (data) => client.post('/admin-api/giftcards', data),
  // 删除：物理删除（任意状态，含已使用/已作废的码）
  deleteGiftcard: (id) => client.delete(`/admin-api/giftcards/${id}/delete`),
  // 批量删除：{ ids:[…] } → data = { deleted:[…], failed:[{id,reason}] }
  batchDeleteGiftcards: (ids) => client.post('/admin-api/giftcards/batch-delete', { ids }),
  // 兑换码文件夹（分组展示用；删除默认只把码退回未归档，不删码）
  createGiftcardFolder: (data) => client.post('/admin-api/giftcard-folders', data),
  updateGiftcardFolder: (id, data) => client.put(`/admin-api/giftcard-folders/${id}`, data),
  deleteGiftcardFolder: (id, withCodes = false) =>
    client.delete(`/admin-api/giftcard-folders/${id}`, {
      params: withCodes ? { with_codes: 1 } : {},
    }),

  // 用户余额（管理端）：金额一律「分」
  // GET  data = { user_id, balance, logs:[…], total, page, per_page }
  // POST { amount(分，正=加/负=扣，不能为 0), note? } → data = { user_id, amount, balance, log }
  getUserBalance: (id, params) => client.get(`/admin-api/users/${id}/balance`, { params }),
  adjustUserBalance: (id, data) => client.post(`/admin-api/users/${id}/balance`, data),

  // 机器流量监控（采样表只读查询；window 非法后端回退 24h）
  // summary → data:{totals:{up,down,total}, window:{key,start,end}, nodes:[{id,name,up,down,total,cpu_avg,cpu_max,mem_avg,mem_max}]}
  // series  → data:[{node_id,name,points:[{t,up,down}]}, …, {node_id:null,name:'合计',aggregate:true,points:[{t,up,down}]}]
  //           末尾一条是**全机汇总**（同一桶内所有启用节点增量之和，后端算，见 MonitorService::series）
  // 无采样数据的字段是 null（不是 0），前端一律显示占位符。
  monitorSummary: (window) => client.get('/admin-api/monitor/summary', { params: { window } }),
  monitorSeries: (window) => client.get('/admin-api/monitor/series', { params: { window } }),

  // 用户×机器 流量（只读；window 非法后端回退 24h，24h 查小时表 / 7d·30d 查天表）
  // 每个返回 data:{window,start,end,data_start,rows:[…]}
  //   用户榜 rows:[{user_id,email,plan_type,plan_name,plan_months,weighted,up,down}]
  //     weighted = 乘倍率后的字节（套餐口径，与 users.traffic_used 同源；默认排序）
  //     up/down  = 面板侧原始字节（未乘倍率）
  //     plan_type= period / total / null
  //   机器榜 rows:[{node_id,name,weighted,up,down,user_raw,multiplier,nic_up,nic_down,nic_total}]
  //     user_raw = up + down（用户腿原始字节，不乘倍率）
  //     nic_*    = MonitorService::summary 的网卡口径（仅 enabled 节点；窗口内无采样是 null）
  //                —— 与用户腿不同源，只并排对照，不互相换算
  //     multiplier = TrafficSyncService::multiplierFor()（节点倍率，唯一入口）
  //   明细 rows:[{node_id,name,weighted,up,down,multiplier,share}]
  //     share = 占该用户窗口内加权合计的百分比（0–100；分母为 0 时 null）
  //   data_start = 新表最早有数据的那天（业务时区 Y-m-d），没数据时 null
  // 没有数据的用户不会出现在 rows 里；机器榜会列出「只有网卡流量」的机器（用户腿列为 null，缺数据 ≠ 0）。
  userTrafficRanking: (window, limit) =>
    client.get('/admin-api/traffic/user-ranking', { params: { window, limit } }),
  nodeTrafficRanking: (window) => client.get('/admin-api/traffic/node-ranking', { params: { window } }),
  userTrafficNodes: (userId, window) =>
    client.get(`/admin-api/traffic/users/${userId}/nodes`, { params: { window } }),

  // 系统状态（操作日志 + 定时任务 + worker）
  getSystemStatus: () => client.get('/admin-api/system/status'),
  // 操作审计（独立分页，不跟监控轮询一起刷）
  auditLogs: (params, config) => client.get('/admin-api/audit-logs', { params, ...config }),

  // 邮箱
  // 人机验证配置（独立域，和邮件设置无关）
  // 对外 API（供货接口）
  apiPlatforms: () => client.get('/admin-api/api/platforms'),
  apiClients: (platform) =>
    client.get('/admin-api/api/clients' + (platform ? `?platform=${encodeURIComponent(platform)}` : '')),
  apiCreateClient: (data) => client.post('/admin-api/api/clients', data),
  apiUpdateClient: (id, data) => client.put(`/admin-api/api/clients/${id}`, data),
  apiDeleteClient: (id) => client.delete(`/admin-api/api/clients/${id}`),
  apiGetSecret: (id) => client.get(`/admin-api/api/clients/${id}/secret`),
  apiResetSecret: (id) => client.post(`/admin-api/api/clients/${id}/secret`),
  apiAdjustBalance: (id, data) => client.post(`/admin-api/api/clients/${id}/balance`, data),
  apiClientLogs: (id) => client.get(`/admin-api/api/clients/${id}/logs`),
  apiOrders: (clientId) => client.get(`/admin-api/api/orders?client_id=${clientId || 0}`),
  apiDocs: (platform) => client.get('/admin-api/api/docs' + (platform ? `?platform=${encodeURIComponent(platform)}` : '')),
  getCaptcha: () => client.get('/admin-api/captcha'),
  saveCaptcha: (data) => client.put('/admin-api/captcha', data),
  getEmail: () => client.get('/admin-api/email'),
  saveEmail: (data) => client.put('/admin-api/email', data),
  // account 可选：传池号 id 就用该号发（不传 = 站点默认账号）
  testEmail: (to, account) =>
    client.post('/admin-api/email/test', account ? { to, account } : { to }),
  // SMTP 账号池（多号轮换发信；密码只进不出，列表只回 has_password）
  listSmtpAccounts: () => client.get('/admin-api/email/smtp-accounts'),
  createSmtpAccount: (data) => client.post('/admin-api/email/smtp-accounts', data),
  updateSmtpAccount: (id, data) => client.put(`/admin-api/email/smtp-accounts/${id}`, data),
  deleteSmtpAccount: (id) => client.delete(`/admin-api/email/smtp-accounts/${id}`),
  setSmtpAccountStatus: (id, status) =>
    client.put(`/admin-api/email/smtp-accounts/${id}/status`, { status }),
  resetSmtpAccountToday: (id) => client.put(`/admin-api/email/smtp-accounts/${id}/reset-today`),
  // 设为默认账号（挑号时优先用它）；id=0 = 清除默认
  setSmtpAccountDefault: (id) => client.put(`/admin-api/email/smtp-accounts/${id}/default`),
  // 自动通知（开关全部默认关闭，管理员自行开启）
  getEmailNotify: () => client.get('/admin-api/email/notify'),
  saveEmailNotify: (data) => client.put('/admin-api/email/notify', data),
  // 批量发信：群发/单发，限速默认关闭
  batchSendEmail: (data) => client.post('/admin-api/email/batch-send', data),
  // 批次进度（前端每 5 秒轮询一次；queued/sending 只统计本批，不含别的批次和定时通知邮件）
  mailBatchProgress: (batchId) =>
    client.get('/admin-api/email/batch-progress', { params: { batch_id: batchId } }),
  // 最近的发信任务（持久化进度，刷新后仍然能看）
  mailBatchList: (limit) => client.get('/admin-api/email/batches', { params: { limit } }),
  getEmailSchedule: () => client.get('/admin-api/email/schedule-mail'),
  saveEmailSchedule: (data) => client.put('/admin-api/email/schedule-mail', data),
  // 发信日志
  getEmailLogs: (params) => client.get('/admin-api/email/logs', { params }),

  // Telegram 机器人（通知渠道）
  getTelegram: () => client.get('/admin-api/telegram'),
  saveTelegram: (data) => client.put('/admin-api/telegram', data),
  testTelegram: () => client.post('/admin-api/telegram/test'),

  // 自定义公开首页（HTML + CSS）
  getHomeCustom: () => client.get('/admin-api/home-custom'),
  saveHomeCustom: (data) => client.put('/admin-api/home-custom', data),
  resetHomeCustom: () => client.post('/admin-api/home-custom/reset'),

  // 管理后台配色（自定义管理端核心颜色，亮/暗两套）
  getPanelColors: () => client.get('/admin-api/panel-colors'),
  savePanelColors: (data) => client.put('/admin-api/panel-colors', data),
  resetPanelColors: () => client.post('/admin-api/panel-colors/reset'),

  // 域名管理
  listDomains: () => client.get('/admin-api/domains'),
  addDomain: (domain) => client.post('/admin-api/domains', { domain }),
  setDomainPrimary: (id) => client.post(`/admin-api/domains/${id}/primary`),
  applyDomain: (id) => client.post(`/admin-api/domains/${id}/apply`),
  renewDomain: (id) => client.post(`/admin-api/domains/${id}/renew`),
  deleteDomain: (id) => client.delete(`/admin-api/domains/${id}`),

  // 订阅分发（前置入口）：面板域名被墙后，用户仍能从自己买的前置机拉订阅。
  // settings 9 个键：sub_relay_enabled / sub_panel_enabled / sub_public_url /
  // sub_relay_key / sub_relay_listen / sub_relay_tunnel_port /
  // sub_relay_tunnel_connect_host / sub_relay_tunnel_connect_port /
  // sub_relay_tunnel_origin_host（CNIX 清单回源目标覆盖，可空）。
  // GET 还返回只读 sub_relay_panel_host（回源目标未填时的回退值）；列表每行带 cert_mode（acme | selfsigned）。
  // command 返回 {install_command, install_token}；probe 返回 {status, config_version, latency_ms, error}。
  getSubRelaySettings: () => client.get('/admin-api/sub-relay-settings'),
  updateSubRelaySettings: (data) => client.put('/admin-api/sub-relay-settings', data),
  listSubRelays: () => client.get('/admin-api/sub-relays'),
  createSubRelay: (data) => client.post('/admin-api/sub-relays', data),
  updateSubRelay: (id, data) => client.put(`/admin-api/sub-relays/${id}`, data),
  subRelayCommand: (id) => client.get(`/admin-api/sub-relays/${id}/command`),
  probeSubRelay: (id) => client.post(`/admin-api/sub-relays/${id}/probe`),
  deleteSubRelay: (id) => client.delete(`/admin-api/sub-relays/${id}`),

  // xray 节点配置：入站
  listXrayInbounds: (nodeId) => client.get(`/admin-api/nodes/${nodeId}/xray-inbounds`),
  // 跨服务器扁平入站分页（issue #160）：「全部服务器」模式走这一条，不再逐台并发拉。
  // data 是当前页数组（每条带 node_id / node_name / node_online / relayed），分页信息在 .pagination。
  // params 除 { page, per_page } 外还支持筛选（都可选，不传 = 不筛选；后端同条件算 total）：
  //   q        关键词（tag / remark / 端口 / 协议展示名 / 节点名）
  //   protocol 协议精确值
  //   status   running | issue | disabled（与前端 statusOf() 同口径）
  //   region   地区名（地区下拉的 value）或数字 id
  listAllXrayInbounds: (params, config) => client.get('/admin-api/xray-inbounds', { params, ...config }),
  createXrayInbound: (nodeId, data) => client.post(`/admin-api/nodes/${nodeId}/xray-inbounds`, data),
  updateXrayInbound: (nodeId, id, data) => client.put(`/admin-api/nodes/${nodeId}/xray-inbounds/${id}`, data),
  deleteXrayInbound: (nodeId, id) => client.delete(`/admin-api/nodes/${nodeId}/xray-inbounds/${id}`),
  // 批量删除入站：一次请求删多个，按 id 回报成功/失败（对齐 3x-ui 入站列表的多选删除）
  batchDeleteXrayInbounds: (nodeId, ids) => client.post(`/admin-api/nodes/${nodeId}/xray-inbounds/batch-delete`, { ids }),
  generateRealityKeypair: (nodeId) => client.post(`/admin-api/nodes/${nodeId}/xray-inbounds/reality-keypair`),
  generateVlessEncryption: (nodeId) => client.post(`/admin-api/nodes/${nodeId}/xray-inbounds/vless-encryption`),
  // Reality 目标探测：在节点侧跑真实 TLS 握手，同步等回执（≤18s）
  scanRealityTargets: (nodeId, targets) => client.post(
    `/admin-api/nodes/${nodeId}/xray-inbounds/reality-scan`,
    { targets },
    { timeout: 30000 },
  ),
  // HY2 端口跳跃（issue #94）：都是转发给节点 agent 的指令，同步等回执。
  // apply 首次可能要先装 iptables，等待上限比探测长。
  hopProbe: (nodeId, data) => client.post(`/admin-api/nodes/${nodeId}/hop/probe`, data, { timeout: 60000 }),
  hopApply: (nodeId, data) => client.post(`/admin-api/nodes/${nodeId}/hop/apply`, data, { timeout: 60000 }),
  hopRemove: (nodeId, data) => client.post(`/admin-api/nodes/${nodeId}/hop/remove`, data, { timeout: 60000 }),
  hopStatus: (nodeId) => client.post(`/admin-api/nodes/${nodeId}/hop/status`, {}, { timeout: 60000 }),
  // 系统调优 / BBR（issue #94 R4）：转发成 sysctl_apply 指令并同步等回执。
  // 回执里的 applied 是 agent 读 /proc/sys 的实际生效值。
  sysctlApply: (nodeId, data) => client.post(`/admin-api/nodes/${nodeId}/sysctl`, data, { timeout: 40000 }),
  // TLS 证书库（hysteria 的 TLS 证书引用源）：入站只存证书 id，私钥留库里
  listXrayCertificates: () => client.get('/admin-api/xray-certificates'),
  createXrayCertificate: (data) => client.post('/admin-api/xray-certificates', data),
  deleteXrayCertificate: (id) => client.delete(`/admin-api/xray-certificates/${id}`),
  // 证书库回填 TLS 入站 PEM：单张取回解密后的 cert_pem + key_pem（admin 鉴权）。
  // 列表接口永不回 PEM/私钥，所以回填必须单独请求，且只在用户点按钮时发生。
  // 响应 data 形如 { cert_pem, key_pem }。
  getXrayCertificatePem: (id) => client.get(`/admin-api/xray-certificates/${id}/pem`),
  // 自动续期（证书管理页）：dry_run=true 只出计划 { window_days, plan, checked, due, skipped, reasons }；
  // false 真跑，回 { checked, due, renewed, failed, skipped, bumped_nodes, reasons }。
  // 真跑时每张证书最多等节点 ACME 回执 120s（CertIssueWait），批量时远超全局 30s，放宽到 10 分钟。
  renewXrayCertificates: (dryRun = false) =>
    client.post('/admin-api/xray-certificates/renew', { dry_run: !!dryRun }, { timeout: 600000 }),
  // 扫描面板机证书目录并入库：{ dir, scanned, created, updated, skipped, reasons }
  syncLocalXrayCertificates: () => client.post('/admin-api/xray-certificates/sync-local'),
  // 远程签发：面板给裸内核节点下发 cert_issue（域名取节点 host），成功后写入证书库。
  // 入参 { node_id, domain, method: 'http-01' }；响应 data 形如
  // { certificate: { id, name, domain, not_after } }（缺 certificate 时前端按域名从刷新后的库里兜底挑）。
  // 节点侧要真跑 acme.sh（HTTP-01），秒级等不到，放宽到 3 分钟。
  issueXrayCertificate: (data) => client.post('/admin-api/xray-certificates/issue', data, { timeout: 180000 }),

  // xray 节点配置：出站
  listXrayOutbounds: (nodeId) => client.get(`/admin-api/nodes/${nodeId}/xray-outbounds`),
  createXrayOutbound: (nodeId, data) => client.post(`/admin-api/nodes/${nodeId}/xray-outbounds`, data),
  updateXrayOutbound: (nodeId, id, data) => client.put(`/admin-api/nodes/${nodeId}/xray-outbounds/${id}`, data),
  deleteXrayOutbound: (nodeId, id) => client.delete(`/admin-api/nodes/${nodeId}/xray-outbounds/${id}`),
  importXrayOutbound: (nodeId, link) => client.post(`/admin-api/nodes/${nodeId}/xray-outbounds/import`, { link }),
  // 出站 → 客户端分享链接（只读；wireguard 等无标准格式时后端返回 code!=0）
  shareXrayOutboundLink: (nodeId, id) => client.get(`/admin-api/nodes/${nodeId}/xray-outbounds/${id}/link`),
  testXrayOutbound: (nodeId, id) => client.post(`/admin-api/nodes/${nodeId}/xray-outbounds/${id}/test`, {}, { timeout: 15000 }),
  // socks 出站 UDP 能力探测（面板侧发 SOCKS5 握手 + UDP ASSOCIATE + DNS 往返）。
  // 最多约 8s 握手 + 3s 往返，留足余量。
  probeXrayOutboundUDP: (nodeId, id) =>
    client.post(`/admin-api/nodes/${nodeId}/xray-outbounds/${id}/udp-probe`, {}, { timeout: 30000 }),

  // xray 节点配置：出站订阅（服务器池）
  listXrayOutboundSubscriptions: (nodeId) => client.get(`/admin-api/nodes/${nodeId}/xray-outbound-subscriptions`),
  createXrayOutboundSubscription: (nodeId, data) => client.post(`/admin-api/nodes/${nodeId}/xray-outbound-subscriptions`, data, { timeout: 40000 }),
  updateXrayOutboundSubscription: (nodeId, id, data) => client.put(`/admin-api/nodes/${nodeId}/xray-outbound-subscriptions/${id}`, data, { timeout: 40000 }),
  deleteXrayOutboundSubscription: (nodeId, id) => client.delete(`/admin-api/nodes/${nodeId}/xray-outbound-subscriptions/${id}`),
  refreshXrayOutboundSubscription: (nodeId, id) => client.post(`/admin-api/nodes/${nodeId}/xray-outbound-subscriptions/${id}/refresh`, {}, { timeout: 40000 }),

  // xray 节点配置：路由
  listXrayRouting: (nodeId) => client.get(`/admin-api/nodes/${nodeId}/xray-routing`),
  createXrayRoutingRule: (nodeId, data) => client.post(`/admin-api/nodes/${nodeId}/xray-routing`, data),
  updateXrayRoutingRule: (nodeId, id, data) => client.put(`/admin-api/nodes/${nodeId}/xray-routing/${id}`, data),
  deleteXrayRoutingRule: (nodeId, id) => client.delete(`/admin-api/nodes/${nodeId}/xray-routing/${id}`),
  testXrayRouting: (nodeId, data) => client.post(`/admin-api/nodes/${nodeId}/xray-routing/test`, data),
  // 路由规则表「延时」列：下发 outbound_test 指令给节点做真实 TCP 握手，面板同步等回执。
  // 节点侧最坏要等满后端 8s 才回「pending」，放宽到 20s 免得被全局 30s 之外的抖动误判。
  testXrayRoutingOutbounds: (nodeId, data) =>
    client.post(`/admin-api/nodes/${nodeId}/xray-routing/outbound-test`, data, { timeout: 20000 }),
  // 路由基础设置
  updateXrayRoutingSettings: (nodeId, data) => client.put(`/admin-api/nodes/${nodeId}/xray-routing/settings`, data),

  // xray 节点配置：WARP
  getXrayWarp: (nodeId) => client.get(`/admin-api/nodes/${nodeId}/warp`),
  registerXrayWarp: (nodeId) => client.post(`/admin-api/nodes/${nodeId}/warp/register`, {}, { timeout: 40000 }),
  applyXrayWarp: (nodeId) => client.post(`/admin-api/nodes/${nodeId}/warp/apply`),
  rotateXrayWarp: (nodeId) => client.post(`/admin-api/nodes/${nodeId}/warp/rotate`, {}, { timeout: 40000 }),
  updateXrayWarp: (nodeId, data) => client.put(`/admin-api/nodes/${nodeId}/warp`, data),
  deleteXrayWarp: (nodeId) => client.delete(`/admin-api/nodes/${nodeId}/warp`),

  // 配置模板（#地区功能-20）：与具体节点无关的标准入站/出站/路由片段，
  // 一次可套用到多台节点；单独改过配置的节点默认跳过（结果里给原因）。
  // kind = inbound / outbound / routing
  listXrayTemplates: () => client.get('/admin-api/xray-templates'),
  createXrayTemplate: (kind, data) => client.post(`/admin-api/xray-templates/${kind}`, data),
  updateXrayTemplate: (kind, id, data) => client.put(`/admin-api/xray-templates/${kind}/${id}`, data),
  deleteXrayTemplate: (kind, id) => client.delete(`/admin-api/xray-templates/${kind}/${id}`),
  // 套用：{ node_ids: [], overwrite_custom: bool } → { results, applied, skipped, failed }
  // results 逐节点：[{ node_id, node_name, status: applied|skipped|failed, message, inbound_count, outbound_count, routing_count }]
  applyXrayTemplates: (data) => client.post('/admin-api/xray-templates/apply', data, { timeout: 120000 }),

  // Geo 数据（geoip.dat / geosite.dat 更新与分发，issue #40）
  // 更新要同步从上游下载两个文件，弱网可能 1~2 分钟，单独放宽超时
  getGeodata: () => client.get('/admin-api/geodata'),
  updateGeodata: () => client.post('/admin-api/geodata/update', {}, { timeout: 600000 }),
  dispatchGeodata: () => client.post('/admin-api/geodata/dispatch'),

  // 安全 · 限流规则与管理员路径（契约见 prompts/security-contract-20261201.md）
  // 路径故意写 /admin-api/...：client.js 的拦截器会按当前自定义前缀重写；
  // getRateLimits → {key: value}（字符串，含全部 rate_* 键）；saveRateLimits 提交同形对象。
  getRateLimits: () => client.get('/admin-api/rate-limits'),
  saveRateLimits: (data) => client.put('/admin-api/rate-limits', data),
  // 管理员路径：GET → {path}；PUT {path} → {path}
  getAdminPath: () => client.get('/admin-api/admin-path'),
  saveAdminPath: (path) => client.put('/admin-api/admin-path', { path }),
}
