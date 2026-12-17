package scheduler

import (
	"context"
	"errors"
	"testing"
)

// Balance dry=true：只产出计划，库里数据一条都不动。
func TestBalanceDryRunKeepsDataIntact(t *testing.T) {
	s, db := newTestScheduler(t, nil)

	addRegion(t, db, 41, "均衡地区", 1)
	addNode(t, db, 401, 41, 2, true, "online")  // 超容量：绑 4 > 容量 2
	addNode(t, db, 402, 41, 10, true, "online") // 余量 10
	addNode(t, db, 403, 41, 10, true, "online") // 余量 10
	addNode(t, db, 404, 41, -1, true, "online") // capacity NULL：不参与均衡
	bindUsers(t, db, 401, 1, 4)
	addUsers(t, db, 1, 4, "2020-01-01 00:00:00")

	moved, plan, err := s.Balance(context.Background(), 41, true, 0)
	if err != nil {
		t.Fatalf("均衡失败: %v", err)
	}
	if moved != 2 || len(plan) != 2 {
		t.Fatalf("应有 2 条搬运计划，实际 moved=%d len(plan)=%d %+v", moved, len(plan), plan)
	}
	for i, mv := range plan {
		if mv.FromNodeID != 401 {
			t.Fatalf("第 %d 条计划的源节点应是 401，实际 %d", i, mv.FromNodeID)
		}
		if mv.ToNodeID == 404 {
			t.Fatalf("capacity 为 NULL 的 404 不该被当成均衡目标")
		}
		if mv.ToNodeID != 402 {
			t.Fatalf("第 %d 条计划应搬往剩余容量最大的 402，实际 %d", i, mv.ToNodeID)
		}
	}

	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 401"); n != 4 {
		t.Fatalf("dry=true 不该改库：401 仍应有 4 条绑定，实际 %d", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 402"); n != 0 {
		t.Fatalf("dry=true 不该改库：402 应仍是 0 条绑定，实际 %d", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_node_migrations"); n != 0 {
		t.Fatalf("dry=true 不该写迁移历史，实际 %d 行", n)
	}
}

// Balance dry=false：真的搬，limit 生效，写迁移历史，并同步 users.updated_at。
func TestBalanceMovesOverCapacityUsers(t *testing.T) {
	s, db := newTestScheduler(t, nil)

	addRegion(t, db, 51, "均衡地区", 1)
	addNode(t, db, 501, 51, 2, true, "online") // 绑 4，超 2
	addNode(t, db, 502, 51, 10, true, "online")
	addUsers(t, db, 1, 4, "2020-01-01 00:00:00")
	bindUsers(t, db, 501, 1, 4)
	seedDriverConfig(t, db, 501, `{"config_version":5}`)
	seedDriverConfig(t, db, 502, `{"config_version":5}`)

	// limit=1：只搬 1 个
	moved, plan, err := s.Balance(context.Background(), 51, false, 1)
	if err != nil {
		t.Fatalf("均衡失败: %v", err)
	}
	if moved != 1 || len(plan) != 1 {
		t.Fatalf("limit=1 应只搬 1 个，实际 moved=%d plan=%+v", moved, plan)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 501"); n != 3 {
		t.Fatalf("501 应剩 3 条绑定，实际 %d", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 502"); n != 1 {
		t.Fatalf("502 应收到 1 条绑定，实际 %d", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_node_migrations WHERE reason = 'balance'"); n != 1 {
		t.Fatalf("应写 1 条 balance 迁移历史，实际 %d", n)
	}
	// 真的搬了人 → 源 / 目标都要立刻 bump，让节点重拉配置（与 Migrate 同款）。
	for _, nodeID := range []int64{501, 502} {
		if got := driverConfigVersion(t, db, nodeID); got != 6 {
			t.Fatalf("节点 %d 的 config_version 应为 6（5+1），实际 %d", nodeID, got)
		}
	}

	// limit=0：把剩下的超容量用户也搬完
	moved, _, err = s.Balance(context.Background(), 51, false, 0)
	if err != nil {
		t.Fatalf("第二次均衡失败: %v", err)
	}
	if moved != 1 {
		t.Fatalf("第二次应再搬 1 个，实际 %d", moved)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 501"); n != 2 {
		t.Fatalf("501 应降到容量 2 条绑定，实际 %d", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_node_migrations WHERE reason = 'balance'"); n != 2 {
		t.Fatalf("应有 2 条 balance 迁移历史，实际 %d", n)
	}
	for _, nodeID := range []int64{501, 502} {
		if got := driverConfigVersion(t, db, nodeID); got != 7 {
			t.Fatalf("第二次搬人后节点 %d 的 config_version 应为 7，实际 %d", nodeID, got)
		}
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM users WHERE updated_at > '2021-01-01 00:00:00'"); n != 2 {
		t.Fatalf("搬过的 2 个用户 updated_at 都必须变，实际变了 %d 个", n)
	}

	// 已经不再超容量，再跑一次应无事可做
	moved, plan, err = s.Balance(context.Background(), 51, false, 0)
	if err != nil || moved != 0 || len(plan) != 0 {
		t.Fatalf("已均衡后再跑应为空操作，实际 moved=%d plan=%+v err=%v", moved, plan, err)
	}
	for _, nodeID := range []int64{501, 502} {
		if got := driverConfigVersion(t, db, nodeID); got != 7 {
			t.Fatalf("空操作不应 bump：节点 %d 的 config_version 应仍为 7，实际 %d", nodeID, got)
		}
	}
}

// 容量只数「有效套餐用户」：过期用户不算容量、也不会被搬走；
// 超容量时先搬走的必须是有效套餐用户，否则反复均衡也收敛不了。
func TestBalanceOnlyCountsAndMovesUsableUsers(t *testing.T) {
	s, db := newTestScheduler(t, nil)

	addRegion(t, db, 81, "均衡地区", 1)
	addNode(t, db, 801, 81, 1, true, "online") // 容量 1
	addNode(t, db, 802, 81, 10, true, "online")
	bindUsers(t, db, 801, 1, 3) // 用户 1..3 绑定 801
	// 1 号过期：不算容量，也不该被搬。
	mustExec(t, db, "UPDATE users SET expired_at = '2020-01-01 00:00:00' WHERE id = 1")

	moved, plan, err := s.Balance(context.Background(), 81, false, 0)
	if err != nil {
		t.Fatalf("均衡失败: %v", err)
	}
	// 有效用户 2、3 共 2 个 > 容量 1 → 搬走 1 个，且只能是最小的有效用户 2。
	if moved != 1 || len(plan) != 1 || plan[0].UserID != 2 {
		t.Fatalf("应只搬 1 个有效用户（user_id=2），实际 moved=%d plan=%+v", moved, plan)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 801 AND user_id = 1"); n != 1 {
		t.Fatalf("过期用户 1 不该被搬走，实际绑定数 %d", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM user_nodes WHERE node_id = 802 AND user_id = 2"); n != 1 {
		t.Fatalf("有效用户 2 应被搬到 802，实际 %d", n)
	}
	// 搬完后 801 的有效绑定 = 1（user 3）= 容量，不再超。
	if moved, plan, err = s.Balance(context.Background(), 81, false, 0); err != nil || moved != 0 || len(plan) != 0 {
		t.Fatalf("已收敛后再均衡应为空操作，实际 moved=%d plan=%+v err=%v", moved, plan, err)
	}
}

// capacity 为 NULL 的节点既不搬出也不接收；离线 / 禁用节点不当目标。
func TestBalanceSkipsUnlimitedAndUnavailableNodes(t *testing.T) {
	s, db := newTestScheduler(t, nil)

	addRegion(t, db, 61, "边界地区", 1)
	addNode(t, db, 601, 61, -1, true, "online") // capacity NULL，绑 10 也不搬
	addNode(t, db, 602, 61, 2, true, "online")  // 绑 4，超 2
	addNode(t, db, 603, 61, 10, false, "online")
	addNode(t, db, 604, 61, 10, true, "offline")
	addNode(t, db, 605, 61, 10, true, "online") // 唯一可用目标
	bindUsers(t, db, 601, 100, 10)
	bindUsers(t, db, 602, 200, 4)

	moved, plan, err := s.Balance(context.Background(), 61, true, 0)
	if err != nil {
		t.Fatalf("均衡失败: %v", err)
	}
	if moved != 2 || len(plan) != 2 {
		t.Fatalf("应只搬 602 超出的 2 个，实际 moved=%d plan=%+v", moved, plan)
	}
	for _, mv := range plan {
		if mv.FromNodeID != 602 || mv.ToNodeID != 605 {
			t.Fatalf("计划应该是 602 → 605，实际 %+v", mv)
		}
	}
}

func TestBalanceHookDispatchesInsteadOfBumping(t *testing.T) {
	s, db := newTestScheduler(t, nil)

	addRegion(t, db, 71, "定向均衡", 1)
	addNode(t, db, 711, 71, 1, true, "online")
	addNode(t, db, 712, 71, 10, true, "online")
	addUsers(t, db, 1, 2, "2020-01-01 00:00:00")
	bindUsers(t, db, 711, 1, 2)
	mustExec(t, db, "INSERT INTO node_group_legacy (node_id, user_id) VALUES (711, 1), (711, 2)")
	seedDriverConfig(t, db, 711, `{"config_version":5}`)
	seedDriverConfig(t, db, 712, `{"config_version":5}`)

	hook := &recordingMoveHook{}
	s.SetMoveHook(hook)
	moved, _, err := s.Balance(context.Background(), 71, false, 1)
	if err != nil {
		t.Fatalf("均衡失败: %v", err)
	}
	if moved != 1 {
		t.Fatalf("应搬 1 人，实际 %d", moved)
	}
	want := []moveHookCall{{UserID: 1, From: 711, To: 712}}
	if len(hook.calls) != 1 || hook.calls[0] != want[0] {
		t.Fatalf("hook 调用错误: got=%+v want=%+v", hook.calls, want)
	}
	for _, nodeID := range []int64{711, 712} {
		if got := driverConfigVersion(t, db, nodeID); got != 5 {
			t.Fatalf("定向下发成功不应 bump 节点 %d，实际 version=%d", nodeID, got)
		}
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM node_group_legacy WHERE node_id = 711 AND user_id = 1"); n != 0 {
		t.Fatalf("已迁用户必须清掉源节点存量名单，实际 %d 行", n)
	}
	if n := scalarInt(t, db, "SELECT COUNT(*) FROM node_group_legacy WHERE node_id = 711 AND user_id = 2"); n != 1 {
		t.Fatalf("未迁用户源节点存量名单必须保留，实际 %d 行", n)
	}
}

func TestBalanceHookFailureFallsBackToBump(t *testing.T) {
	s, db := newTestScheduler(t, nil)

	addRegion(t, db, 72, "失败兜底", 1)
	addNode(t, db, 721, 72, 1, true, "online")
	addNode(t, db, 722, 72, 10, true, "online")
	addUsers(t, db, 1, 2, "2020-01-01 00:00:00")
	bindUsers(t, db, 721, 1, 2)
	seedDriverConfig(t, db, 721, `{"config_version":5}`)
	seedDriverConfig(t, db, 722, `{"config_version":5}`)

	hookErr := errors.New("queue unavailable")
	s.SetMoveHook(&recordingMoveHook{err: hookErr})
	moved, _, err := s.Balance(context.Background(), 72, false, 1)
	if moved != 1 || !errors.Is(err, hookErr) {
		t.Fatalf("hook 失败应保留迁移并返回错误，实际 moved=%d err=%v", moved, err)
	}
	for _, nodeID := range []int64{721, 722} {
		if got := driverConfigVersion(t, db, nodeID); got != 6 {
			t.Fatalf("hook 失败后节点 %d 应 bump 到 6，实际 %d", nodeID, got)
		}
	}
}
