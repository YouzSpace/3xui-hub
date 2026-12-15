package admin

// 管理端用户（/admin-api/users…）：CRUD + reset-traffic/reset-password/protocol/renew。
//
// 逐条对齐 backend/app/Http/Controllers/Admin/UserController.php 与
// backend/app/Services/UserAdminService.php。
//
// 面板动作（3x-ui / xray）走 UserPanelOps 接缝：未注入时用 NoopUserPanelOps，
// 数据库侧行为与 PHP 一致（PHP 对面板失败也只 report()，不影响接口成功）。

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// ---- present ----

// presentUser 对齐 UserController::present。
//
// token/uuid 只在 full=true（详情与写响应）时输出。
func presentUser(u *UserRow, full bool) *jsObj {
	token := any(nil)
	uuid := any(nil)
	if full {
		token = u.Token
		uuid = u.UUID
	}
	return jo(
		"id", u.ID,
		"email", nullableStr(u.Email),
		"token", token,
		"uuid", uuid,
		"protocol", u.Protocol,
		"plan_id", nullableUint(u.PlanID),
		"plan_type", nullableStr(u.PlanType),
		"plan_name", nullableStr(u.PlanName),
		"plan_months", nullableInt(u.PlanMonths),
		"traffic_limit", u.TrafficLimit,
		"traffic_used", u.TrafficUsed,
		"monthly_traffic_used", u.MonthlyTrafficUsed,
		"monthly_traffic_limit", u.MonthlyTrafficLimit,
		"next_traffic_reset_at", nullableISO(u.NextTrafficResetAt),
		"expired_at", nullableISO(u.ExpiredAt),
		"enabled", u.Enabled,
		// 全节点下发调试开关（后台用户编辑）：前端据此渲染勾选框。
		"dispatch_all", u.DispatchAll,
		"created_at", nullableISO(u.CreatedAt),
		// 绑定节点（#地区功能-26）：列表与详情填充，其余写响应为空数组。恒为数组，前端不必判 null。
		"node_ids", nodeIDsJSON(u.NodeIDs),
		"node_names", u.NodeNames,
	)
}

// nodeIDsJSON 把 []int64 转成 PHP json_encode 口径的数组（phpEncode 不认 []int64，
// 直接塞会输出 null）。空列表输出 []，与「没绑定节点」区分于 null。
func nodeIDsJSON(ids []int64) jsArr {
	out := make(jsArr, 0, len(ids))
	for _, id := range ids {
		out = append(out, id)
	}
	return out
}

// ---- 校验 ----

// validateUser 对齐 UserController::validateUser。
//
// email 走 Laravel `email` 规则（共享 validate.go 未实现该规则，这里单独校验并按
// 声明顺序排在最前，保证 summary 的第一条文案与 PHP 一致）。
func (d *UserDomain) validateUser(c *gin.Context) (map[string]any, string, bool) {
	data := jsonInput(c)
	errs := []string{}

	if raw, ok := data["email"]; ok && raw != nil {
		if s, ok2 := inputString(raw); ok2 && !emailValid(s) {
			errs = append(errs, "The email must be a valid email address.")
		}
	}

	v := newValidator(ctxOf(c), data).existsChecker(d.userExistsChecker())
	v.field("email", "nullable") // 占位：email 语义在上面单独校验
	v.field("protocol", "sometimes", "in:vless,vmess,trojan,shadowsocks,hysteria")
	v.field("plan_id", "nullable", "integer", "exists:plans,id")
	v.field("traffic_limit", "sometimes", "integer", "min:0")
	v.field("traffic_used", "sometimes", "integer", "min:0")
	v.field("monthly_traffic_used", "sometimes", "integer", "min:0")
	v.field("monthly_traffic_limit", "sometimes", "integer", "min:0")
	v.field("expired_at", "sometimes", "nullable", "date")
	v.field("enabled", "sometimes", "boolean")

	if !v.passes() {
		if err := v.storeFailure(); err != nil {
			d.logger.Printf("admin 用户校验时查库失败: %v", err)
			return nil, "服务器错误", false
		}
		errs = append(errs, v.summarySplit()...)
	}
	if len(errs) > 0 {
		return nil, validateSummary(errs), false
	}
	return data, "", true
}

// summarySplit 把 validator 的合并文案拆回逐条（便于与 email 错误合并后重新 summarize）。
func (v *validator) summarySplit() []string {
	out := make([]string, 0, len(v.errs))
	for _, e := range v.errs {
		out = append(out, e.Msg)
	}
	return out
}

// userExistsChecker 给校验器用。
func (d *UserDomain) userExistsChecker() func(table, column string, value any) (bool, error) {
	return func(table, column string, value any) (bool, error) {
		if table != "plans" {
			return false, nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return d.users.PlanExists(ctx, uint64(inputInt(value)))
	}
}

// ---- handlers ----

// userIndex 对齐 UserController::index：50/页 + 全表搜索（ID / 邮箱 / Token）。
// 支持 ?cursor=<id> 游标翻页：命中时按主键定位，不查总数（pagination.total=-1、
// last_page=0），深页耗时与页码无关；未传 cursor 走原页码 offset 路径，兼容旧行为。
func (d *UserDomain) userIndex(c *gin.Context) {
	search := ""
	if s := queryString(c, "search"); s != nil {
		search = phpTrimSpaceOnly(*s)
	}
	page := pageParam(c)
	cursor := queryInt(c, "cursor", 0)
	// balance_order：余额列点按排序（asc / desc；空=默认 id 倒序）。
	// 只允许白名单值，非法值直接 400，绝不拼进 SQL。
	balanceOrder := ""
	if raw := queryString(c, "balance_order"); raw != nil {
		v := strings.ToLower(phpTrimSpaceOnly(*raw))
		if v != "" && v != "asc" && v != "desc" {
			d.fail(c, "余额排序不合法", 400)
			return
		}
		balanceOrder = v
	}
	// node_id：只看绑定了这台节点的用户（0/缺省 = 不筛选）
	nodeID := queryInt(c, "node_id", 0)
	rows, total, err := d.users.UserPage(ctxOf(c), search, page, userPagePerPage, cursor, nodeID, d.now(), balanceOrder)
	if err != nil {
		d.failServer(c, "查询用户", err)
		return
	}
	// 游标模式 total=-1（未统计），跳过越界夹回
	if total >= 0 {
		lastPage := (total + userPagePerPage - 1) / userPagePerPage
		if lastPage < 1 {
			lastPage = 1
		}
		if page > lastPage {
			page = lastPage
			rows, total, err = d.users.UserPage(ctxOf(c), search, page, userPagePerPage, 0, nodeID, d.now(), balanceOrder)
			if err != nil {
				d.failServer(c, "查询用户", err)
				return
			}
		}
	}
	d.fillUserNodes(ctxOf(c), rows)
	items := make([]any, 0, len(rows))
	for i := range rows {
		item := presentUser(&rows[i], false)
		// 余额只在按余额排序时回传：默认列表契约保持不变（不强塞新字段），
		// 而余额页拿到后可直接显示，不必再逐行发 50 个余额请求。
		if balanceOrder != "" {
			item.put("balance", rows[i].Balance)
		}
		items = append(items, item)
	}
	var nextCursor int64
	// 只有满页才给游标：不满页说明到底了，前端据此停用「下一页」
	if int64(len(rows)) == userPagePerPage {
		nextCursor = int64(rows[len(rows)-1].ID)
	}
	d.successPageCursor(c, items, page, userPagePerPage, total, nextCursor)
}

// userShow 对齐 UserController::show（full=true，带 proxies 明细）。
func (d *UserDomain) userShow(c *gin.Context) {
	u, ok := d.loadUser(c)
	if !ok {
		return
	}
	// 详情也带「绑定节点」（一次单用户查询）：列表点进来的弹窗要能核对绑在哪台机器上。
	rows := []UserRow{*u}
	d.fillUserNodes(ctxOf(c), rows)
	u = &rows[0]
	d.success(c, presentUser(u, true))
}

// userHwids 返回该用户上报过的设备标识（只读统计，不用来封禁）。
// store 不实现可选能力时返回空列表（不是 500）—— fake store / 老扩展不受影响。
func (d *UserDomain) userHwids(c *gin.Context) {
	userID, ok := parseUint(c.Param("user"))
	if !ok {
		d.notFound(c)
		return
	}
	reader, ok := d.users.(userHwidReader)
	if !ok {
		d.success(c, jsArr{})
		return
	}
	rows, err := reader.UserHwids(ctxOf(c), userID)
	if err != nil {
		d.failServer(c, "查询设备标识", err)
		return
	}
	items := make(jsArr, 0, len(rows))
	for _, r := range rows {
		items = append(items, jo(
			"hwid", r.Hwid,
			"os", r.OS,
			"device_model", r.DeviceModel,
			"first_seen_at", r.FirstSeenAt,
			"last_seen_at", r.LastSeenAt,
			"request_count", r.RequestCount,
		))
	}
	d.success(c, items)
}

// userStore 对齐 UserController::store + UserAdminService::create。
func (d *UserDomain) userStore(c *gin.Context) {
	data, summary, ok := d.validateUser(c)
	if !ok {
		d.failValidation(c, summary)
		return
	}
	now := d.now()

	in := UserCreateInput{
		Enabled: true,
		Now:     now,
	}
	if raw, has := data["email"]; has && raw != nil {
		if s, ok2 := inputString(raw); ok2 {
			in.Email = &s
		}
	}
	in.Token = "sub_" + randomToken(32)
	in.UUID = randomUUID()
	in.Protocol = "vless"
	if raw, has := data["protocol"]; has && raw != nil {
		if s, ok2 := inputString(raw); ok2 {
			in.Protocol = s
		}
	}
	if raw, has := data["plan_id"]; has && raw != nil {
		id := uint64(inputInt(raw))
		in.PlanID = &id
	}
	if raw, has := data["enabled"]; has && raw != nil {
		in.Enabled = inputBool(raw)
	}
	if raw, has := data["dispatch_all"]; has && raw != nil {
		in.DispatchAll = inputBool(raw)
	}

	// 套餐联动：自动填充流量和到期时间（UserAdminService::create 的口径）。
	// 注意：PHP 侧 plan 分支会**覆盖**前面从 $data 取的 traffic_limit / expired_at，
	// 所以这里先写显式值，再在 plan 命中时整体替换。
	if raw, has := data["traffic_limit"]; has && raw != nil {
		in.TrafficLimit = inputInt(raw)
	}
	if raw, has := data["monthly_traffic_limit"]; has && raw != nil {
		in.MonthlyTrafficLimit = inputInt(raw)
	}
	if raw, has := data["expired_at"]; has {
		if raw == nil {
			in.ExpiredAt = nil
		} else if s, ok2 := inputString(raw); ok2 {
			in.ExpiredAt = parseDateTimeLenient(s)
		}
	}
	if in.PlanID != nil {
		plan, err := d.users.UserPlanByID(ctxOf(c), *in.PlanID)
		if err == nil && plan != nil {
			if plan.Deleted {
				d.failValidation(c, "所选套餐已删除")
				return
			}
			if plan.Type == "period" {
				in.TrafficLimit = derefInt64(plan.PeriodTraffic)
				in.MonthlyTrafficLimit = derefInt64(plan.MonthlyTraffic)
				exp := now.AddDate(0, int(derefInt64(plan.Months)), 0)
				if parsed := parseDateOnly(dateOnly(exp)); parsed != nil {
					in.ExpiredAt = parsed
				}
				next := now.AddDate(0, 0, 30)
				in.NextTrafficResetAt = &next
			} else {
				in.TrafficLimit = derefInt64(plan.TotalTraffic)
				in.MonthlyTrafficLimit = 0
				in.ExpiredAt = nil
			}
		}
	}

	// 默认组口径：存量老用户不补绑定、订阅不变；新用户建号 / 换套餐时才由调度器
	// 绑定 1 台（管理员建号链路的具体分配接缝见 fix/admin-user-group-dispatch / PR #193）。
	created, err := d.users.CreateUser(ctxOf(c), in)
	if err != nil {
		d.failServer(c, "创建用户", err)
		return
	}
	// 建号后**先按地区分配 1 台节点**，再下发。
	// 默认组是「每人 1 台（组内跟随）」：没有 user_nodes 绑定 → 整组可见 →
	// 下发会把这个新用户推到组内每一台机器（线上「新建用户整组全下发」的根因）。
	// 有套餐才分配（无套餐 = 停用状态，不占容量）；分配失败只记日志，不影响建号，
	// 与支付链路一致（付了钱不能因分配失败回滚）。
	if created.PlanID != nil {
		d.assignUserNodes(ctxOf(c), created.ID)
	}
	// 建号后异步 provision（PHP 的 dispatchProvisionClient 失败只记日志）。
	if err := d.ops.ProvisionUser(ctxOf(c), created); err != nil {
		d.logger.Printf("admin 创建用户后 provision 失败（不影响建号）: %v", err)
	}
	full, err := d.users.UserByID(ctxOf(c), created.ID)
	if err != nil {
		full = created
	}
	d.success(c, presentUser(full, true), "创建成功")
}

// userUpdate 对齐 UserController::update（含套餐切换的 applyPlan + 面板开关）。
func (d *UserDomain) userUpdate(c *gin.Context) {
	u, ok := d.loadUser(c)
	if !ok {
		return
	}
	data, summary, ok := d.validateUser(c)
	if !ok {
		d.failValidation(c, summary)
		return
	}
	now := d.now()

	oldPlanID := u.PlanID
	newPlanID := oldPlanID
	if raw, has := data["plan_id"]; has {
		if raw == nil {
			newPlanID = nil
		} else {
			id := uint64(inputInt(raw))
			newPlanID = &id
		}
	}
	// 已软删除的套餐不能再分配给用户；用户原本就绑着这个套餐（改邮箱等其它字段）则放行。
	if newPlanID != nil && !samePlanID(oldPlanID, newPlanID) {
		plan, err := d.users.UserPlanByID(ctxOf(c), *newPlanID)
		if err != nil {
			d.failServer(c, "读取套餐", err)
			return
		}
		if plan.Deleted {
			d.failValidation(c, "所选套餐已删除")
			return
		}
	}

	patch := UserPatch{Now: now}
	if raw, has := data["email"]; has {
		if raw == nil {
			// PHP `$data['email'] ?? $user->email`：显式 null 也回落旧值。
			patch.Email = u.Email
			patch.EmailSet = true
		} else if s, ok2 := inputString(raw); ok2 {
			patch.Email = &s
			patch.EmailSet = true
		}
	}
	if raw, has := data["protocol"]; has {
		if raw == nil {
			p := u.Protocol
			patch.Protocol = &p
			patch.ProtocolSet = true
		} else if s, ok2 := inputString(raw); ok2 {
			patch.Protocol = &s
			patch.ProtocolSet = true
		}
	}
	patch.PlanID = newPlanID
	patch.PlanIDSet = true

	if raw, has := data["traffic_limit"]; has && raw != nil {
		n := inputInt(raw)
		patch.TrafficLimit = &n
		patch.TrafficLimitSet = true
	}
	if raw, has := data["traffic_used"]; has && raw != nil {
		n := inputInt(raw)
		patch.TrafficUsed = &n
		patch.TrafficUsedSet = true
	}
	if raw, has := data["monthly_traffic_used"]; has && raw != nil {
		n := inputInt(raw)
		patch.MonthlyTrafficUsed = &n
		patch.MonthlyUsedSet = true
	}
	if raw, has := data["monthly_traffic_limit"]; has && raw != nil {
		n := inputInt(raw)
		patch.MonthlyTrafficLimit = &n
		patch.MonthlyLimitSet = true
	}
	if raw, has := data["expired_at"]; has {
		if raw == nil {
			patch.ExpiredAt = nil
			patch.ExpiredAtSet = true
		} else if s, ok2 := inputString(raw); ok2 {
			patch.ExpiredAt = parseDateTimeLenient(s)
			patch.ExpiredAtSet = true
		}
	}
	enabledTouched := false
	if raw, has := data["enabled"]; has && raw != nil {
		b := inputBool(raw)
		patch.Enabled = &b
		patch.EnabledSet = true
		enabledTouched = true
	}
	// 全节点下发调试开关：变了要重下发（打开＝推到所有节点；关闭＝回到正常组级判定）。
	dispatchAllChanged := false
	if raw, has := data["dispatch_all"]; has && raw != nil {
		b := inputBool(raw)
		patch.DispatchAll = &b
		patch.DispatchAllSet = true
		dispatchAllChanged = b != u.DispatchAll
	}

	if err := d.users.UpdateUser(ctxOf(c), u.ID, patch); err != nil {
		if d.noRowsToNotFound(c, err) {
			return
		}
		d.failServer(c, "更新用户", err)
		return
	}

	full, err := d.users.UserByID(ctxOf(c), u.ID)
	if err != nil {
		d.failServer(c, "读取用户", err)
		return
	}

	planChanged := !samePlanID(oldPlanID, newPlanID)
	if planChanged {
		// 用户已经离开旧套餐：若旧套餐已软删除且这是最后一个引用者，顺手物理清理。
		d.purgePlanIfUnused(ctxOf(c), oldPlanID)
		// 切换套餐：重算流量/到期（同步），节点侧 client 交给后台异步任务。
		//
		// 为什么异步：一次下发要走两轮全节点（provision + 开关），线上 3–5 秒；
		// 前端请求有几十秒超时，节点一慢就把一次「改套餐」卡成转圈。改成
		// 「接口只改库、立刻返回」后，下发结果在「异步任务」页可见（失败有原因）。
		if err := d.applyPlan(c, u.ID, d.delivery == nil); err != nil {
			d.failServer(c, "切换套餐", err)
			return
		}
		// 换套餐：先清掉「新套餐不允许地区」的旧绑定，再按新套餐补分配（每人 1 台）。
		// 不做这步 = 新套餐下用户要么仍绑在旧地区、要么一条绑定都没有 →
		// 默认组「整组可见」→ 下发到组内每台机器。
		if d.pruneNodes != nil {
			if n, perr := d.pruneNodes(ctxOf(c), u.ID); perr != nil {
				d.logger.Printf("admin 换套餐清理旧绑定失败 user=%d: %v", u.ID, perr)
			} else if n > 0 {
				d.logger.Printf("admin 换套餐解除 %d 条旧地区绑定 user=%d", n, u.ID)
			}
		}
		d.assignUserNodes(ctxOf(c), u.ID)
		after, err := d.users.UserByID(ctxOf(c), u.ID)
		if err == nil && after != nil {
			full = after
		}
		if d.delivery != nil {
			if err := d.delivery.Dispatch(ctxOf(c), u.ID); err != nil {
				// 入队失败（队列未就绪 / DB 异常）：退回同步下发，宁可慢也不能不生效。
				d.logger.Printf("admin 切换套餐：后台下发入队失败，回退同步 user=%d: %v", u.ID, err)
				d.deliverPlanChangeSync(c, full)
			}
		} else {
			d.deliverPlanChangeSync(c, full)
		}
	}
	// 仅「全节点下发」调试开关变化（没换套餐）：重下发一遍——打开时推到所有节点，
	// 关闭时按正常可见范围收敛。
	if dispatchAllChanged && !planChanged {
		if d.delivery != nil {
			if err := d.delivery.Dispatch(ctxOf(c), u.ID); err != nil {
				d.logger.Printf("admin 切换全节点下发：后台下发入队失败，回退同步 user=%d: %v", u.ID, err)
				d.deliverPlanChangeSync(c, full)
			}
		} else {
			d.deliverPlanChangeSync(c, full)
		}
	}
	if enabledTouched && u.Enabled != *patch.Enabled {
		// 只有**真的变了**才下发。后台编辑表单每次都会带 enabled 字段，原样回传也
		// 触发一次全节点开关（每台一次 HTTP 往返，线上约 1 秒）—— 这就是「保存后
		// 还在转圈」的最后一截：改个套餐顺带把所有人的 client 又拨了一遍。
		_ = d.ops.SetClientEnabled(ctxOf(c), full, *patch.Enabled)
	}

	d.success(c, presentUser(full, true), "更新成功")
}

// deliverPlanChangeSync 是「后台队列不可用」时的同步兜底，行为与异步化之前一致：
// 清节点流量 → 下发 client → 开 client（含清 traffic_disabled_at 的记账）。
func (d *UserDomain) deliverPlanChangeSync(c *gin.Context, full *UserRow) {
	// 清 3x-ui 上的已用流量（applyPlan 在异步模式下不做这一步，见其注释）。
	if err := d.ops.ResetClientTraffic(ctxOf(c), full); err != nil {
		d.logger.Printf("admin 切换套餐后 resetClient 失败: %v", err)
	}
	// ⚠️ 必须下发「重读出来的完整行」。这里以前手搓 UserRow{ID,Email,UUID,Protocol}，
	// PlanID=nil、Enabled=false、TrafficLimit=0 全是零值，provision 于是把每台
	// 3x-ui 节点上的 client 写成 enable=false + totalGB=0 —— 后台给人换套餐，
	// 反而把已经连不上的人写得更死（线上 ch_user_84 在 JP1/US1/US3/MYKL1 四台全中）。
	if err := d.ops.ProvisionUser(ctxOf(c), full); err != nil {
		d.logger.Printf("admin 切换套餐后 provision 失败: %v", err)
	}
	// 兜底：换套餐本身就是「让这个人重新可用」的明确动作，顺手按面板意图开一次。
	// collector 语义会做 3x-ui 整条替换前的归一化，并在全部节点确认后清掉
	// users.traffic_disabled_at —— 标记不清，xray 节点的配置渲染和对账任务
	// 都还把他当「已因流量关闭」，等于白开。
	if full.Enabled && full.PlanID != nil {
		_ = d.ops.SetClientEnabled(ctxOf(c), full, true)
	}
}

// userDestroy 对齐 UserController::destroy：先按 clientEmail 全量删面板 client，再删行。
func (d *UserDomain) userDestroy(c *gin.Context) {
	u, ok := d.loadUser(c)
	if !ok {
		return
	}
	// 3x-ui 按 email 全量删除 client（包含所有入站挂载）；节点离线忽略。
	if err := d.ops.DeleteUserClients(ctxOf(c), u); err != nil {
		d.logger.Printf("admin 删除用户 %d 的面板 client 失败（忽略）: %v", u.ID, err)
	}
	if err := d.users.DeleteUser(ctxOf(c), u.ID); err != nil {
		if d.noRowsToNotFound(c, err) {
			return
		}
		d.failServer(c, "删除用户", err)
		return
	}
	d.purgePlanIfUnused(ctxOf(c), u.PlanID)
	d.success(c, nil, "已删除")
}

// userResetTraffic 对齐 UserController::resetTraffic + UserAdminService::resetTraffic。
//
// 铁律（behavior-contract §3）：只清零已用流量，不动 next_traffic_reset_at 和套餐时长。
func (d *UserDomain) userResetTraffic(c *gin.Context) {
	u, ok := d.loadUser(c)
	if !ok {
		return
	}
	if err := d.resetTraffic(c, u); err != nil {
		d.failServer(c, "重置流量", err)
		return
	}
	full, err := d.users.UserByID(ctxOf(c), u.ID)
	if err != nil {
		d.failServer(c, "读取用户", err)
		return
	}
	d.success(c, presentUser(full, true), "流量已重置")
}

// userResetPassword 对齐 UserController::resetPassword：改密 + 作废全部登录态。
func (d *UserDomain) userResetPassword(c *gin.Context) {
	u, ok := d.loadUser(c)
	if !ok {
		return
	}
	data := jsonInput(c)
	errs := []string{}
	pass, hasPass := inputString(data["password"])
	if !hasPass || data["password"] == nil || pass == "" {
		errs = append(errs, "The password field is required.")
	} else if phpMbStrlen(pass) < 6 {
		errs = append(errs, "The password field must be at least 6 characters.")
	}
	if len(errs) > 0 {
		d.failValidation(c, validateSummary(errs))
		return
	}

	hash, err := bcryptHash(pass, d.cfg.BcryptRounds)
	if err != nil {
		d.failServer(c, "生成密码哈希", err)
		return
	}
	patch := UserPatch{Password: &hash, PasswordSet: true, Now: d.now()}
	if err := d.users.UpdateUser(ctxOf(c), u.ID, patch); err != nil {
		d.failServer(c, "重置密码", err)
		return
	}
	if err := d.users.DeleteAccessTokens(ctxOf(c), u.ID); err != nil {
		d.failServer(c, "作废登录态", err)
		return
	}
	d.success(c, nil, "密码已重置")
}

// userResetSubscription 重置订阅：换 token + 换 uuid，旧订阅链接与旧节点凭据全部作废。
//
// 用户定稿的行为（别自行改）：
//   - **全换**：token、uuid 都换新；账号密码、套餐、流量、到期时间一概不动；
//   - **不掉登录态**：不动 access_tokens，当前会话继续可用，下次登录用新 token；
//   - **节点立刻生效**：3x-ui 先删旧 client 再加新 client，xray 投 rmu+adu，各机按新
//     uuid 重建，旧配置导入出去的客户端再也连不上；
//   - 返回新 token / uuid / 订阅地址，供前端即时展示（前端另有 WebSocket 通知）。
func (d *UserDomain) userResetSubscription(c *gin.Context) {
	u, ok := d.loadUser(c)
	if !ok {
		return
	}

	newToken := "sub_" + randomToken(32)
	newUUID := randomUUID()
	patch := UserPatch{
		Token: &newToken, TokenSet: true,
		UUID: &newUUID, UUIDSet: true,
		Now: d.now(),
	}
	if err := d.users.UpdateUser(ctxOf(c), u.ID, patch); err != nil {
		d.failServer(c, "重置订阅", err)
		return
	}

	// 节点侧按新凭据重建。失败只记日志、不影响接口成功（面板错误不阻断本地改动，
	// 与 PHP 对面板错误 report() 后继续的口径一致）。
	if d.ops != nil {
		updated := *u
		updated.Token = newToken
		updated.UUID = newUUID
		if err := d.ops.RebuildUserCredentials(ctxOf(c), &updated); err != nil {
			d.logger.Printf("admin 重置订阅 %d 后重建节点 client 失败（忽略）: %v", u.ID, err)
		}
	}

	// 通知该用户的在线前端立即换新链接（不要求用户刷新页面）。
	// 推送失败不影响接口结果：前端下次轮询 /api/me 照样能拿到新 token。
	if d.notifier != nil {
		subPath := "/api/sub/" + newToken
		if err := d.notifier.NotifySubscriptionReset(ctxOf(c), u.ID, newToken, subPath); err != nil {
			d.logger.Printf("admin 重置订阅 %d 后推送通知失败（忽略）: %v", u.ID, err)
		}
	}

	d.success(c, jo(
		"id", u.ID,
		"token", newToken,
		"uuid", newUUID,
		"sub_path", "/api/sub/"+newToken,
	), "订阅已重置，旧链接立即失效")
}

// userRenew 对齐 UserController::renew + UserAdminService::renew（仅总量套餐）。
func (d *UserDomain) userRenew(c *gin.Context) {
	u, ok := d.loadUser(c)
	if !ok {
		return
	}
	if !u.IsTotalPlan() {
		d.fail(c, "仅总量套餐支持续费", 400)
		return
	}
	if err := d.renew(c, u); err != nil {
		d.failServer(c, "续费", err)
		return
	}
	full, err := d.users.UserByID(ctxOf(c), u.ID)
	if err != nil {
		d.failServer(c, "读取用户", err)
		return
	}
	d.success(c, presentUser(full, true), "续费成功")
}

// userSwitcherProtocols 是「用户可切换到的协议」白名单，与 validateUser 的 in: 规则同源。
//
// 五协议对齐 3x-ui（vless/vmess/trojan/shadowsocks/hysteria）；两处顺序与取值必须一字不差，
// 否则会出现「建号能选、切协议被拒」或者反过来的一半状态。
//
// hysteria 只影响 xray 节点（协议在 users 表，渲染时按协议注入 client），
// 3x-ui 节点没有 hysteria 入站时 SwitchProtocol 会整台跳过，不会把用户挂空。
var userSwitcherProtocols = []string{"vless", "vmess", "trojan", "shadowsocks", "hysteria"}

// userSwitchProtocol 对齐 UserController::switchProtocol。
func (d *UserDomain) userSwitchProtocol(c *gin.Context) {
	u, ok := d.loadUser(c)
	if !ok {
		return
	}
	data := jsonInput(c)
	proto, has := inputString(data["protocol"])
	if !has || data["protocol"] == nil || !phpInArray(proto, userSwitcherProtocols) {
		if data["protocol"] == nil || proto == "" {
			d.failValidation(c, "The protocol field is required.")
			return
		}
		d.failValidation(c, "The selected protocol is invalid.")
		return
	}

	if err := d.ops.SwitchProtocol(ctxOf(c), u, proto); err != nil {
		var dom *userDomainError
		if asUserDomainError(err, &dom) {
			d.fail(c, dom.msg, 400)
			return
		}
		d.logger.Printf("admin 切换协议失败: %v", err)
		d.fail(c, "协议切换失败："+err.Error(), 500)
		return
	}
	// protocol 列由调用方在成功后落库（与 P2 PanelSwitcher 的分工一致）。
	p := proto
	patch := UserPatch{Protocol: &p, ProtocolSet: true, Now: d.now()}
	if err := d.users.UpdateUser(ctxOf(c), u.ID, patch); err != nil {
		d.failServer(c, "落库协议", err)
		return
	}
	full, err := d.users.UserByID(ctxOf(c), u.ID)
	if err != nil {
		d.failServer(c, "读取用户", err)
		return
	}
	d.success(c, presentUser(full, true), "切换成功")
}

// ---- 业务（UserAdminService）----

// applyPlan 对齐 UserAdminService::applyPlan：重算流量限额与到期时间。
// 无套餐 → 清零限额、永不过期；周期套餐 → 30 天后重置；总量套餐 → 只给总量。
// applyPlan 重算套餐字段并持久化（对齐 UserAdminService::applyPlan）。
//
// syncNodes=false 时**不做节点侧动作**：调用方会把「重置 client 流量 + 下发 + 开 client」
// 一起交给后台异步任务（user_delivery）。留这个开关而不是删掉，是因为队列不可用时
// 还要能退回同步路径（宁可慢也不能不生效）。
func (d *UserDomain) applyPlan(c *gin.Context, userID uint64, syncNodes bool) error {
	// 购买/续费/管理员改套餐 → 恢复该用户全部自动通知（PHP applyPlan 第一行同款）。
	// 不解除防重标记，该用户同一场景一辈子只会收到第一封提醒。
	d.restoreAlerts(ctxOf(c), userID)

	u, err := d.users.UserByID(ctxOf(c), userID)
	if err != nil {
		return err
	}
	now := d.now()
	patch := UserPatch{Now: now}

	if u.PlanID == nil {
		zero := int64(0)
		patch.TrafficLimit = &zero
		patch.TrafficLimitSet = true
		patch.TrafficUsed = &zero
		patch.TrafficUsedSet = true
		patch.MonthlyTrafficUsed = &zero
		patch.MonthlyUsedSet = true
		patch.MonthlyTrafficLimit = &zero
		patch.MonthlyLimitSet = true
		patch.NextTrafficResetAt = nil
		patch.NextResetSet = true
		patch.ExpiredAt = nil
		patch.ExpiredAtSet = true
		if err := d.users.UpdateUser(ctxOf(c), userID, patch); err != nil {
			return err
		}
		if !syncNodes {
			return nil
		}
		return d.ops.ResetClientTraffic(ctxOf(c), u)
	}

	plan, err := d.users.UserPlanByID(ctxOf(c), *u.PlanID)
	if err != nil {
		return err
	}
	if plan.Type == "period" {
		traffic := derefInt64(plan.PeriodTraffic)
		monthly := derefInt64(plan.MonthlyTraffic)
		months := derefInt64(plan.Months)
		exp := now.AddDate(0, int(months), 0)
		expStr := dateOnly(exp)
		next := now.AddDate(0, 0, 30)
		patch.TrafficLimit = &traffic
		patch.TrafficLimitSet = true
		zero := int64(0)
		patch.TrafficUsed = &zero
		patch.TrafficUsedSet = true
		patch.MonthlyTrafficUsed = &zero
		patch.MonthlyUsedSet = true
		patch.MonthlyTrafficLimit = &monthly
		patch.MonthlyLimitSet = true
		if parsed := parseDateOnly(expStr); parsed != nil {
			patch.ExpiredAt = parsed
			patch.ExpiredAtSet = true
		}
		patch.NextTrafficResetAt = &next
		patch.NextResetSet = true
	} else {
		traffic := derefInt64(plan.TotalTraffic)
		zero := int64(0)
		patch.TrafficLimit = &traffic
		patch.TrafficLimitSet = true
		patch.TrafficUsed = &zero
		patch.TrafficUsedSet = true
		patch.MonthlyTrafficUsed = &zero
		patch.MonthlyUsedSet = true
		patch.MonthlyTrafficLimit = &zero
		patch.MonthlyLimitSet = true
		patch.ExpiredAt = nil
		patch.ExpiredAtSet = true
	}
	if err := d.users.UpdateUser(ctxOf(c), userID, patch); err != nil {
		return err
	}
	// 重置 3x-ui 流量统计
	_ = u
	fresh, _ := d.users.UserByID(ctxOf(c), userID)
	if fresh == nil {
		fresh = u
	}
	if !syncNodes {
		return nil
	}
	return d.ops.ResetClientTraffic(ctxOf(c), fresh)
}

// resetTraffic 对齐 UserAdminService::resetTraffic：只清零已用流量。
// 周期套餐：monthly_traffic_used 清零 + traffic_limit 加月流量额度；总量套餐：traffic_used 清零。
func (d *UserDomain) resetTraffic(c *gin.Context, u *UserRow) error {
	// 重置流量 → 恢复该用户全部自动通知（PHP resetTraffic 第一行同款）。
	d.restoreAlerts(ctxOf(c), u.ID)
	now := d.now()
	patch := UserPatch{Now: now}
	if u.IsPeriodPlan() {
		zero := int64(0)
		add := u.MonthlyTrafficLimit
		limit := u.TrafficLimit + add
		patch.MonthlyTrafficUsed = &zero
		patch.MonthlyUsedSet = true
		patch.TrafficLimit = &limit
		patch.TrafficLimitSet = true
	} else {
		zero := int64(0)
		patch.TrafficUsed = &zero
		patch.TrafficUsedSet = true
	}
	if err := d.users.UpdateUser(ctxOf(c), u.ID, patch); err != nil {
		return err
	}
	fresh, err := d.users.UserByID(ctxOf(c), u.ID)
	if err != nil {
		return err
	}
	// 同步新的流量限制到面板 + 重置流量计数 + 打开连接
	if err := d.ops.ProvisionUser(ctxOf(c), fresh); err != nil {
		d.logger.Printf("admin 重置流量 provision 失败: %v", err)
	}
	if err := d.ops.ResetClientTraffic(ctxOf(c), fresh); err != nil {
		d.logger.Printf("admin 重置流量 resetClient 失败: %v", err)
	}
	_ = d.ops.SetClientEnabled(ctxOf(c), fresh, true)
	return nil
}

// renew 对齐 UserAdminService::renew：重置总流量 + 重新启用。
func (d *UserDomain) renew(c *gin.Context, u *UserRow) error {
	// 续费 → 恢复该用户全部自动通知（PHP renew 第一行同款）。
	d.restoreAlerts(ctxOf(c), u.ID)
	now := d.now()
	zero := int64(0)
	en := true
	patch := UserPatch{
		TrafficUsed:        &zero,
		TrafficUsedSet:     true,
		MonthlyTrafficUsed: &zero,
		MonthlyUsedSet:     true,
		Enabled:            &en,
		EnabledSet:         true,
		Now:                now,
	}
	if err := d.users.UpdateUser(ctxOf(c), u.ID, patch); err != nil {
		return err
	}
	fresh, err := d.users.UserByID(ctxOf(c), u.ID)
	if err != nil {
		return err
	}
	if err := d.ops.ResetClientTraffic(ctxOf(c), fresh); err != nil {
		d.logger.Printf("admin 续费 resetClient 失败: %v", err)
	}
	// 重置计数不等于重新启用：统一再走一次开关（issue #51）。
	_ = d.ops.SetClientEnabled(ctxOf(c), fresh, true)
	return nil
}

// restoreAlerts 解锁该用户的自动通知防重标记（对齐 MailNotifyService::restoreReminders）。
//
// 购买 / 续费 / 重置流量 / 管理员改套餐后调用：标记不解除的话，同一场景（流量用尽、
// 即将用尽、即将到期、已到期）的提醒该用户永远只会收到第一次。
func (d *UserDomain) restoreAlerts(ctx context.Context, userID uint64) {
	if d.alerts == nil || userID == 0 {
		return
	}
	if err := d.alerts.Restore(ctx, userID); err != nil {
		// 清标记失败不影响主流程（PHP 侧同样只是清缓存键）。
		d.logger.Printf("admin 解锁邮件提醒标记失败 user=%d: %v", userID, err)
	}
}

// ---- 小工具 ----

// assignUserNodes 给用户按地区分配默认组绑定（每人 1 台）。
//
// 失败只记日志、不阻断建号/改套餐：与支付链路同口径（钱已收，分配失败可事后在
// 「改绑」里补）。未注入 assignNodes（老接线/测试）则跳过。
func (d *UserDomain) assignUserNodes(ctx context.Context, userID uint64) {
	if d.assignNodes == nil || userID == 0 {
		return
	}
	if err := d.assignNodes(ctx, userID); err != nil {
		d.logger.Printf("admin 地区节点分配失败 user=%d（可在改绑里补）: %v", userID, err)
	}
}

// purgePlanIfUnused 尝试物理清理用户刚离开的旧套餐（仅对已软删除且无人引用的套餐生效）。
// 清理失败只记日志：不影响用户本次操作，后续再有用户离开该套餐时会再次触发。
func (d *UserDomain) purgePlanIfUnused(ctx context.Context, planID *uint64) {
	if d.purgePlan == nil || planID == nil {
		return
	}
	if err := d.purgePlan(ctx, *planID); err != nil {
		d.logger.Printf("admin 清理旧套餐失败 plan=%d: %v", *planID, err)
	}
}

func derefInt64(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

func samePlanID(a, b *uint64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func asUserDomainError(err error, target **userDomainError) bool {
	if err == nil {
		return false
	}
	return errors.As(err, target)
}
