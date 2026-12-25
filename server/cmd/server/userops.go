package main

// userPanelOps 实现 admin.UserPanelOps：管理端用户操作（建号/开关/删号/重建凭据）
// 遍历启用节点下发 —— xray 落 node_api_commands 指令（agent 消费）。
//
// 对齐 PHP UserAdminService 的同步 provision/toggle：数据库侧行为与 PHP 一致，
// 节点侧单节点失败只记日志不影响接口成功。

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"

	"controlhub-server/internal/collector"
	"controlhub-server/internal/driver/xray"
	"controlhub-server/internal/handler/admin"
	"controlhub-server/internal/uservisibility"
)

// userOpsConcurrency 是用户域名下发的节点级并发上限（节点数量级是「台」，6 足够）。
const userOpsConcurrency = 6

type userPanelOps struct {
	col              *collector.Collector
	logger           *log.Logger
	targetInboundIDs func(context.Context, uint64) (uservisibility.Scope, error)
	nodeDriversForIDs func(context.Context, []int64) ([]collector.NodeDriver, error)
}

// NewUserPanelOps 构造用户域的节点下发实现。
func NewUserPanelOps(col *collector.Collector, logger *log.Logger) admin.UserPanelOps {
	if logger == nil {
		logger = log.Default()
	}
	ops := &userPanelOps{col: col, logger: logger}
	if col != nil {
		ops.targetInboundIDs = col.TargetInboundIDs
		ops.nodeDriversForIDs = col.NodeDriversForIDs
	}
	return ops
}

// ProvisionUser 遍历启用节点给用户建 xray client（adu 指令，agent 消费）。
//
// 节点级并发：xray 节点走指令入队，离线也照常入队，不跳过。
func (o *userPanelOps) ProvisionUser(ctx context.Context, user *admin.UserRow) error {
	drivers, err := o.col.NodeDrivers(ctx)
	if err != nil {
		return err
	}
	return o.provisionDrivers(ctx, user, drivers)
}

// ReconcileUserVisibility 按旧/新可见快照做入站级回收与同步。
//
// 旧范围减去当前目标范围才发 rmu；UpdateNodes 指定节点迁移只同步目标节点，
// 其余节点不会收到任何指令。任何查询/入队失败都返回错误供任务重试。
func (o *userPanelOps) ReconcileUserVisibility(ctx context.Context, user *admin.UserRow, change uservisibility.Change) error {
	if o.targetInboundIDs == nil || o.nodeDriversForIDs == nil {
		return fmt.Errorf("用户可见性查询器未就绪")
	}
	next, err := o.targetInboundIDs(ctx, user.ID)
	if err != nil {
		return err
	}
	operations := uservisibility.BuildOperations(change.OldScope, next, change)
	if len(operations) == 0 {
		return nil
	}

	nodeIDs := make([]int64, 0, len(operations))
	for nodeID := range operations {
		nodeIDs = append(nodeIDs, nodeID)
	}
	drivers, err := o.nodeDriversForIDs(ctx, nodeIDs)
	if err != nil {
		return err
	}
	byNode := make(map[int64]collector.NodeDriver, len(drivers))
	for _, driver := range drivers {
		byNode[driver.NodeID] = driver
	}
	for nodeID, op := range operations {
		if len(op.Update) > 0 {
			if _, ok := byNode[nodeID]; !ok {
				return fmt.Errorf("目标节点 %d 不存在，无法同步用户 %d", nodeID, user.ID)
			}
		}
	}

	email := user.ClientEmail()
	var errs []error
	// 先撤旧入站，再同步新增/保留项；两阶段都只在有对应操作的节点执行。
	basePhase := visibilityPhase{drivers: byNode, operations: operations, email: email}
	removePhase := basePhase
	if phaseErrs := o.runVisibilityPhase(ctx, removePhase); len(phaseErrs) > 0 {
		errs = append(errs, phaseErrs...)
	}
	updatePhase := basePhase
	updatePhase.update = true
	if phaseErrs := o.runVisibilityPhase(ctx, updatePhase); len(phaseErrs) > 0 {
		errs = append(errs, phaseErrs...)
	}
	return errors.Join(errs...)
}

type visibilityPhase struct {
	drivers    map[int64]collector.NodeDriver
	operations map[int64]uservisibility.NodeOperation
	email      string
	update     bool
}

func (o *userPanelOps) runVisibilityPhase(ctx context.Context, phase visibilityPhase) []error {
	var (
		wg   sync.WaitGroup
		sem  = make(chan struct{}, userOpsConcurrency)
		mu   sync.Mutex
		errs []error
	)
	for nodeID, op := range phase.operations {
		inboundIDs := op.Remove
		if phase.update {
			inboundIDs = op.Update
		}
		if len(inboundIDs) == 0 {
			continue
		}
		driver, ok := phase.drivers[nodeID]
		if !ok || driver.Xray == nil {
			// 源节点已删时无需回收；目标节点缺失已在上层报错。
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(nodeID int64, d *xray.Driver, ids []int64) {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				if recovered := recover(); recovered != nil {
					mu.Lock()
					errs = append(errs, fmt.Errorf("节点 %d 下发 panic: %v", nodeID, recovered))
					mu.Unlock()
				}
			}()
			if err := d.ToggleClientInbounds(ctx, phase.email, phase.update, ids); err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("节点 %d 下发失败: %w", nodeID, err))
				mu.Unlock()
			}
		}(nodeID, driver.Xray, inboundIDs)
	}
	wg.Wait()
	return errs
}

// provisionOnNodeFn 是单节点下发的接缝（默认为 3x-ui / xray 两条分支；
// 测试可注入 panic）。单独抽出只为验证「单节点 panic 不带走进程、不影响其它节点」。
type provisionOnNodeFn func(ctx context.Context, nd collector.NodeDriver, user *admin.UserRow, email string, inboundIDs []int64)

// provisionDrivers 遍历 drivers 并发下发（节点级并发 + 离线跳过 + 单节点 panic 兜底）。
func (o *userPanelOps) provisionDrivers(ctx context.Context, user *admin.UserRow, drivers []collector.NodeDriver) error {
	return o.provisionDriversWith(ctx, user, drivers, o.provisionOneNode)
}

// provisionDriversWith 是 provisionDrivers 的可注入版本：provision 为单节点下发实现。
func (o *userPanelOps) provisionDriversWith(ctx context.Context, user *admin.UserRow,
	drivers []collector.NodeDriver, provision provisionOnNodeFn) error {

	// 组级过滤：只给「该用户按套餐可见」的**入站**下发（逐入站口径，不是按节点）。
	// 默认组是「每人 1 台（组内跟随）」—— 用户绑到 A 之后，可见集合只剩 A；
	// 若不过滤，ProvisionUser 会遍历全部启用节点把 client/adu 推到同组其它机器，
	// 表现就是「新建一个用户，整组都被下发了一遍」（线上问题）。
	// 逐入站同样必要：US11 只对勾了 家宽 的人给 3 条家宽入站，同机另 2 条普通入站
	// 属于美国精品均衡组（只该给绑了 US11 的人）—— 按节点放行会全部下发（越权）。
	// 查不到可见范围时退回旧行为（全节点下发），宁可多推一次，也不能让人一个节点都连不上。
	visibleInbounds, verr := o.col.VisibleInboundIDs(ctx, user.ID)
	if verr != nil {
		return fmt.Errorf("查询可见入站失败 user=%d: %w", user.ID, verr)
	}

	email := user.ClientEmail()

	var wg sync.WaitGroup
	sem := make(chan struct{}, userOpsConcurrency)
	for _, nd := range drivers {
		var inboundIDs []int64
		if visibleInbounds != nil {
			set := visibleInbounds[nd.NodeID]
			if len(set) == 0 {
				continue
			}
			inboundIDs = make([]int64, 0, len(set))
			for id := range set {
				inboundIDs = append(inboundIDs, id)
			}
		}
		if nd.Xray == nil {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(nd collector.NodeDriver) {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				if r := recover(); r != nil {
					o.logger.Printf("[userops] provision panic user=%d node=%d: %v", user.ID, nd.NodeID, r)
				}
			}()
			provision(ctx, nd, user, email, inboundIDs)
		}(nd)
	}
	wg.Wait()
	return nil
}

// provisionOneNode 是单节点下发的默认实现（面板兼容层已下线，只剩裸内核分支）。
func (o *userPanelOps) provisionOneNode(ctx context.Context, nd collector.NodeDriver, user *admin.UserRow, email string, inboundIDs []int64) {
	if nd.Xray != nil {
		if err := o.provisionXray(ctx, nd.Xray, user, email, inboundIDs); err != nil {
			o.logger.Printf("[userops] provision xray 失败 user=%d node=%d: %v", user.ID, nd.NodeID, err)
		}
	}
}

// SetClientEnabled 是**账号级**开关（后台 users.enabled，封号/解封用）。
//
// 账号级与流量级是两件事，别混（用户定稿）：
//   - 封禁（enable=false）= 全部关闭、连套餐一起停 → 只把各节点 client 关到位，
//     **不碰** users.traffic_disabled_at（那是「流量用尽/到期」的记账，账号开关无权替
//     一个超量用户施加或解除它）；
//   - 解封（enable=true）→ 交给 collector.EnableAccount：**流量能否用由套餐判据定论**
//     （到期 / 周期额度用尽 / 总量用尽 → 仍按流量级关闭并写标记；无套餐 → 只关不记；
//     判据干净 → 打开并在全部节点确认后清标记）。
func (o *userPanelOps) SetClientEnabled(ctx context.Context, user *admin.UserRow, enable bool) error {
	if enable {
		_, err := o.col.EnableAccount(ctx, int64(user.ID))
		return err
	}
	_, err := o.col.SetNodesEnabled(ctx, int64(user.ID), false)
	return err
}

// DeleteUserClients 遍历节点删除用户的 xray client（rmu 指令）。
func (o *userPanelOps) DeleteUserClients(ctx context.Context, user *admin.UserRow) error {
	drivers, err := o.col.NodeDrivers(ctx)
	if err != nil {
		return err
	}
	email := user.ClientEmail()
	for _, nd := range drivers {
		if nd.Xray == nil {
			continue
		}
		if err := nd.Xray.DeleteClient(ctx, email, false); err != nil {
			o.logger.Printf("[userops] delete xray 失败 user=%d node=%d: %v", user.ID, nd.NodeID, err)
		}
	}
	return nil
}

// RebuildUserCredentials 在凭据（uuid）换新后重建该用户在各节点的 client。
//
// 用户定稿：**先删旧的、再加新的**，不做原地 update —— 这样节点上不会残留任何旧凭据，
// 订阅链接泄露后导入出去的旧配置当场失效。
//
// xray（裸内核）：DeleteClient 投 rmu，随后 ProvisionUser 走 adu 按**新 uuid**重建；
// agent 重新拉配置时 users.uuid 已是新值，所以这里只需保证调用顺序。
//
// 单节点失败只记日志，不影响接口成功。
func (o *userPanelOps) RebuildUserCredentials(ctx context.Context, user *admin.UserRow) error {
	drivers, err := o.col.NodeDrivers(ctx)
	if err != nil {
		return err
	}
	// 逐入站可见性：只对该用户可见的入站重建 client（同 ProvisionUser）。
	visibleInbounds, verr := o.col.VisibleInboundIDs(ctx, user.ID)
	if verr != nil {
		return fmt.Errorf("rebuild 查询可见入站失败 user=%d: %w", user.ID, verr)
	}
	email := user.ClientEmail()
	for _, nd := range drivers {
		if nd.Xray == nil {
			continue
		}
		if err := nd.Xray.DeleteClient(ctx, email, false); err != nil {
			o.logger.Printf("[userops] rebuild 删除旧 xray client 失败 user=%d node=%d: %v", user.ID, nd.NodeID, err)
		}
		var inboundIDs []int64
		if visibleInbounds != nil {
			set := visibleInbounds[nd.NodeID]
			if len(set) == 0 {
				continue
			}
			inboundIDs = make([]int64, 0, len(set))
			for id := range set {
				inboundIDs = append(inboundIDs, id)
			}
		}
		if err := o.provisionXray(ctx, nd.Xray, user, email, inboundIDs); err != nil {
			o.logger.Printf("[userops] rebuild 新建 xray client 失败 user=%d node=%d: %v", user.ID, nd.NodeID, err)
		}
	}
	return nil
}

// provisionXray 给 xray 节点下发 adu 指令（对齐 XrayDriver::createClient）。
// inboundIDs 非 nil → 只对这些入站下发（逐入站可见性过滤后的子集）。
func (o *userPanelOps) provisionXray(ctx context.Context, d *xray.Driver, user *admin.UserRow, email string, inboundIDs []int64) error {
	// xray CreateClient 只需 email + uuid；Source 会从 users 表补齐其余字段
	_, err := d.CreateClient(ctx, map[string]any{"email": email, "uuid": user.UUID}, inboundIDs)
	return err
}
