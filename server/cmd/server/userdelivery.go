package main

// 用户节点下发的异步任务（UserDeliveryJob）。
//
// 为什么要有：后台改套餐、支付完成都要「把新套餐推到所有节点」。线上 7 台节点、
// 每台 2–3 次串行往返，一轮 3–5 秒；前端有几十秒超时、支付平台回调也有自己的超时，
// 同步做等于把这段时间押在「节点是否健康」上。
//
// 所以拆成两步：
//  1. 接口只改库，立刻返回（admin 改套餐 / 支付回调都适用）；
//  2. 下发丢给队列，worker 里跑 ProvisionUser + SetClientEnabled。
//
// 失败可见：任务与子项状态落 async_tasks / async_task_items，「异步任务」页能直接看到
// 「用户节点下发失败」和具体原因（task.FailItem 写 error 列）；同时写服务器日志。
//
// 与既有 ProvisionClientJob 的分工：那个是建号专用、单节点粒度、无任务记录；
// 这个是「整用户一次下发」，带任务记录、失败可追溯。

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"sync"

	"controlhub-server/internal/handler/admin"
	"controlhub-server/internal/task"
	"controlhub-server/internal/uservisibility"
)

// userDeliveryItemKey 是整条任务唯一的子项键（一个用户一次下发 = 一个 item）。
const userDeliveryItemKey = "deliver"

// userDeliveryMaxAttempts 给手工重试留足任务级次数；队列内部重试本身不消耗它。
const userDeliveryMaxAttempts = 5

type userDeliveryMeta struct {
	Change uservisibility.Change `json:"change"`
}

// userDelivery 把「用户下发」派进 task.Queue，并实现 admin.UserDelivery。
type userDelivery struct {
	queue  *task.Queue
	svc    *task.Service
	users  admin.AdminUserStore
	ops    admin.UserPanelOps
	logger *log.Logger

	lockMu    sync.Mutex
	userLocks map[uint64]*userDeliveryLock
}

type userDeliveryLock struct {
	mu   sync.Mutex
	refs int
}

// NewUserDelivery 构造用户下发派发器。
func NewUserDelivery(queue *task.Queue, svc *task.Service, users admin.AdminUserStore, ops admin.UserPanelOps, logger *log.Logger) *userDelivery {
	if logger == nil {
		logger = log.Default()
	}
	return &userDelivery{
		queue: queue, svc: svc, users: users, ops: ops, logger: logger,
		userLocks: map[uint64]*userDeliveryLock{},
	}
}

// lockUser 串行化同一用户的下发；后执行的任务仍会重新读取最新套餐目标。
func (u *userDelivery) lockUser(userID uint64) func() {
	u.lockMu.Lock()
	lock := u.userLocks[userID]
	if lock == nil {
		lock = &userDeliveryLock{}
		u.userLocks[userID] = lock
	}
	lock.refs++
	u.lockMu.Unlock()

	lock.mu.Lock()
	return func() {
		lock.mu.Unlock()
		u.lockMu.Lock()
		lock.refs--
		if lock.refs == 0 {
			delete(u.userLocks, userID)
		}
		u.lockMu.Unlock()
	}
}

// Dispatch 实现 admin.UserDelivery：建一条 user_delivery 任务并入队，立即返回。
func (u *userDelivery) Dispatch(ctx context.Context, userID uint64) error {
	return u.DispatchChange(ctx, userID, uservisibility.Change{SyncRetained: true, EnsureEnabled: true})
}

// DispatchChange 实现 admin.UserChangeDelivery：把旧可见快照随任务持久化。
func (u *userDelivery) DispatchChange(ctx context.Context, userID uint64, change uservisibility.Change) error {
	if u.queue == nil || u.svc == nil {
		return fmt.Errorf("异步队列未就绪")
	}
	meta, err := json.Marshal(userDeliveryMeta{Change: change})
	if err != nil {
		return fmt.Errorf("编码用户下发快照失败: %w", err)
	}
	subject := "user"
	id := int64(userID)
	t, err := u.svc.Create(ctx, task.CreateInput{
		Type:        task.TypeUserDelivery,
		SubjectType: &subject,
		SubjectID:   &id,
		Total:       1,
		MaxAttempts: userDeliveryMaxAttempts,
		Meta:        meta,
		ItemKeys:    []string{userDeliveryItemKey},
	})
	if err != nil {
		return err
	}
	return u.svc.Dispatch(ctx, t, nil)
}

// registerUserDelivery 注册 UserDeliveryJob 的执行体。
func registerUserDelivery(q *task.Queue, u *userDelivery) {
	q.Register(task.JobUserDelivery, func(ctx context.Context, job task.JobPayload) error {
		return u.handle(ctx, job)
	})
}

// handle 执行一次用户下发：按旧/新可见差集回收和同步 → 开 client。
//
// 返回 error 交给队列按退避重试；重试耗尽后队列统一落失败项。
func (u *userDelivery) handle(ctx context.Context, job task.JobPayload) error {
	if job.UserID == nil {
		return fmt.Errorf("用户下发任务缺少 user_id")
	}
	userID := *job.UserID

	claimed, err := u.svc.ClaimItem(ctx, job.TaskID, job.ItemKey)
	if err != nil || !claimed {
		return err
	}
	unlock := u.lockUser(uint64(userID))
	defer unlock()

	change := uservisibility.Change{SyncRetained: true, EnsureEnabled: true}
	if len(job.Meta) > 0 {
		var meta userDeliveryMeta
		if err := json.Unmarshal(job.Meta, &meta); err != nil {
			reason := "解析用户下发快照失败：" + err.Error()
			_, _ = u.svc.FailItem(ctx, job.TaskID, job.ItemKey, reason)
			return nil
		}
		change = meta.Change
	}

	user, err := u.users.UserByID(ctx, uint64(userID))
	if err != nil {
		return fmt.Errorf("读取用户失败: %w", err)
	}
	if user == nil {
		// 用户已被删：任务直接算完成，不必报错。
		_, err := u.svc.CompleteItem(ctx, job.TaskID, job.ItemKey)
		return err
	}

	// 1) 差集回收 + 建/更新 client（支持旧快照的操作器走统一协调器）。
	if reconciler, ok := u.ops.(admin.UserVisibilityOps); ok {
		if err := reconciler.ReconcileUserVisibility(ctx, user, change); err != nil {
			u.logger.Printf("[delivery] 用户可见性同步失败 user=%d: %v", userID, err)
			return fmt.Errorf("同步用户可见性失败: %w", err)
		}
	} else if err := u.ops.ProvisionUser(ctx, user); err != nil {
		u.logger.Printf("[delivery] 兼容下发失败 user=%d: %v", userID, err)
		return fmt.Errorf("下发节点失败: %w", err)
	}
	// 2) 打开 client（含「全部节点确认后才清 traffic_disabled_at」的记账）
	if change.EnsureEnabled && user.Enabled && user.PlanID != nil {
		if err := u.ops.SetClientEnabled(ctx, user, true); err != nil {
			u.logger.Printf("[delivery] 开启 client 失败 user=%d: %v", userID, err)
			return fmt.Errorf("开启 client 失败: %w", err)
		}
	}

	if _, err := u.svc.CompleteItem(ctx, job.TaskID, job.ItemKey); err != nil {
		u.logger.Printf("[delivery] 写完成终态出错 user=%d: %v", userID, err)
		return err
	}
	return nil
}

var (
	_ admin.UserDelivery       = (*userDelivery)(nil)
	_ admin.UserChangeDelivery = (*userDelivery)(nil)
)
