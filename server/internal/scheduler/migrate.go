package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"

	"controlhub-server/internal/groupdispatch"
	"controlhub-server/internal/nodestore"
)

// 迁移分批：每批 1000 条、批间 sleep 10ms，避免一次搬几万人把库压住。
const (
	migrateBatchSize     = 1000
	migrateBatchInterval = 10 * time.Millisecond
)

// ErrTargetNodeFull 表示目标节点已经满容量（capacity>0 且已绑数 >= capacity）。
// 迁移直接拒绝、不写库；调用方用 errors.Is 判断，据此提示管理员换目标或调容量。
var ErrTargetNodeFull = errors.New("scheduler: 目标节点容量已满")

// Migrate 把 fromNodeID 上的一批用户迁到 toNodeID（节点故障时的迁移用）。
//
// 目标容量护栏：capacity 为 NULL 或 <=0 表示不限；capacity>0 时按
// 「capacity − 已绑数」算剩余容量 —— 剩余为 0 返回 ErrTargetNodeFull 且不写库，
// 剩余不足请求数量时按剩余截断（count<=0 的「全部迁移」同样受剩余容量约束），
// 避免把目标节点搬成超载（与 Balance 的目标筛选口径一致）。
//
// count<=0 表示全部迁移。分批执行：每批 1000 条、一个事务，批间 sleep 10ms；
// 每批结束写迁移历史（reason='failover'）。每条迁移都同步
// UPDATE users.updated_at —— 节点侧靠 MAX(updated_at) 判断配置是否变化，
// 不同步更新的话节点不会重拉配置，用户在新节点上永远不会被创建。
//
// 返回实际迁移的用户数（目标绑定已经存在、绑定被并发搬走等情况不计入）。
func (s *Scheduler) Migrate(ctx context.Context, fromNodeID, toNodeID int64, count int) (int, error) {
	if fromNodeID == toNodeID {
		return 0, fmt.Errorf("scheduler: 源节点与目标节点相同（%d）", fromNodeID)
	}
	if err := s.ensureNodesExist(ctx, fromNodeID, toNodeID); err != nil {
		return 0, err
	}
	// 同组校验（返工说明 3.2）：源 / 目标必须在同一个组（都裸机也算同组）。
	// 跨组迁移会让用户在订阅里直接丢失这台机器，且没有任何提示 —— 直接拒绝。
	if err := s.ensureSameGroup(ctx, fromNodeID, toNodeID); err != nil {
		return 0, err
	}
	limit, err := s.targetMigrateLimit(ctx, toNodeID, count)
	if err != nil {
		return 0, err
	}
	count = limit

	moved := 0
	needsBump := false
	var hookErrs []error
	var lastUserID uint64
	for {
		want := migrateBatchSize
		if count > 0 && count-moved < want {
			want = count - moved
		}
		if want <= 0 {
			break
		}
		userIDs, err := s.nodeUserIDsAfter(ctx, fromNodeID, lastUserID, want)
		if err != nil {
			if needsBump {
				err = errors.Join(err, s.bumpMigratedNodes(ctx, fromNodeID, toNodeID))
			}
			if len(hookErrs) > 0 {
				err = errors.Join(append(hookErrs, err)...)
			}
			return moved, err
		}
		if len(userIDs) == 0 {
			break // 源节点已经搬空
		}
		movedIDs, err := s.migrateBatch(ctx, userIDs, fromNodeID, toNodeID)
		if err != nil {
			if needsBump {
				err = errors.Join(err, s.bumpMigratedNodes(ctx, fromNodeID, toNodeID))
			}
			if len(hookErrs) > 0 {
				err = errors.Join(append(hookErrs, err)...)
			}
			return moved, err
		}
		n := len(movedIDs)
		moved += n
		lastUserID = userIDs[len(userIDs)-1]
		if s.onMigrateBatch != nil {
			s.onMigrateBatch(n)
		}
		if s.moveHook == nil {
			if n > 0 {
				needsBump = true
			}
		} else {
			for _, userID := range movedIDs {
				if herr := s.moveHook.UserMoved(ctx, userID, fromNodeID, toNodeID); herr != nil {
					hookErrs = append(hookErrs, fmt.Errorf("迁移定向下发 user=%d node=%d->%d 失败: %w",
						userID, fromNodeID, toNodeID, herr))
					needsBump = true
				}
			}
		}
		if len(userIDs) < want {
			break // 这一批没取满，说明后面没有用户了
		}
		if count > 0 && moved >= count {
			break
		}
		select {
		case <-ctx.Done():
			cerr := ctx.Err()
			if needsBump {
				cerr = errors.Join(cerr, s.bumpMigratedNodes(context.Background(), fromNodeID, toNodeID))
			}
			if len(hookErrs) > 0 {
				cerr = errors.Join(append(hookErrs, cerr)...)
			}
			return moved, cerr
		case <-time.After(migrateBatchInterval):
		}
	}
	// 老用户存量名单随迁（2026-12-14）：默认组节点整机退役（源节点绑定已全部搬空）时，
	// 把该机上的存量名单搬到目标机 —— 存量是老用户保护，不搬的话老用户换机后就看不到新机了。
	legacyMoved, legacyErr := s.moveLegacyWhenRetired(ctx, fromNodeID, toNodeID)
	if legacyMoved > 0 {
		needsBump = true
	}
	var bumpErr error
	if needsBump {
		if err := s.bumpMigratedNodes(ctx, fromNodeID, toNodeID); err != nil {
			bumpErr = err
		}
	}
	var errs []error
	errs = append(errs, hookErrs...)
	errs = append(errs, legacyErr, bumpErr)
	if err := errors.Join(errs...); err != nil {
		return moved, err
	}
	return moved, nil
}

// moveLegacyWhenRetired 在源节点上的 user_nodes 绑定已全部搬空（整机退役）时，
// 把该机在默认组的老用户存量名单搬到目标机。
//
// 为什么：node_group_legacy 是「老用户保护」的存量名单，维度是**单台机器**。
// 换服务器（源机不要了 → 同组迁到新机）时如果只搬 user_nodes、不搬存量，
// 老用户在订阅里本来就看得见这台机器，换机后会永远看不到新机（新机存量名单为空）。
//
// 只在两个条件同时满足时才搬：
//   - 源节点上没有任何 user_nodes 绑定：部分迁移时源机还要继续服务，不动存量；
//   - 源节点属于默认组（region 非 NULL 且 strict=0）：裸机全量下发、严格组靠套餐勾选，
//     都不使用存量名单。
//
// 已在本组绑过其它机器的用户不写存量（与 LegacyUserSet / SnapshotNodeViewers 同口径）；
// 目标机可能已有存量行（INSERT IGNORE 幂等）。返回新写入目标机的存量行数。
func (s *Scheduler) moveLegacyWhenRetired(ctx context.Context, fromNodeID, toNodeID int64) (int64, error) {
	var bound int64
	if err := s.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM user_nodes WHERE node_id = ?", fromNodeID).Scan(&bound); err != nil {
		return 0, fmt.Errorf("查询源节点残留绑定失败: %w", err)
	}
	if bound > 0 {
		return 0, nil
	}

	var (
		region sql.NullInt64
		strict bool
	)
	if err := s.db.QueryRowContext(ctx, `
		SELECT n.region_id, COALESCE(r.strict, 0)
		FROM nodes n LEFT JOIN regions r ON r.id = n.region_id
		WHERE n.id = ?`, fromNodeID).Scan(&region, &strict); err != nil {
		return 0, fmt.Errorf("查询源节点分组失败: %w", err)
	}
	if !region.Valid || strict {
		return 0, nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("开启存量名单迁移事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		INSERT IGNORE INTO node_group_legacy (node_id, user_id)
		SELECT ?, l.user_id
		FROM node_group_legacy l
		WHERE l.node_id = ?
		  AND NOT EXISTS (
			SELECT 1 FROM user_nodes un
			JOIN nodes n2 ON n2.id = un.node_id
			WHERE un.user_id = l.user_id AND n2.region_id = ?
		  )`, toNodeID, fromNodeID, region.Int64)
	if err != nil {
		return 0, fmt.Errorf("写目标节点存量名单失败: %w", err)
	}
	copied, _ := res.RowsAffected()
	if _, err := tx.ExecContext(ctx,
		"DELETE FROM node_group_legacy WHERE node_id = ?", fromNodeID); err != nil {
		return 0, fmt.Errorf("清源节点存量名单失败: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("提交存量名单迁移失败: %w", err)
	}
	return copied, nil
}

// ensureSameGroup 校验源 / 目标节点归属同一个组（region_id 相同；都 NULL 也算同组）。
//
// 严格组不参与分配/迁移，所以这里只按 region_id 比：0 台机器跨组迁移会让用户的
// 订阅里凭空少一台机器（他的绑定还挂在旧组），是必须拦住的操作。
func (s *Scheduler) ensureSameGroup(ctx context.Context, fromNodeID, toNodeID int64) error {
	fromRegion, fromNode, err := s.nodeRegion(ctx, fromNodeID)
	if err != nil {
		return err
	}
	toRegion, toNode, err := s.nodeRegion(ctx, toNodeID)
	if err != nil {
		return err
	}
	same := (fromRegion == nil && toRegion == nil) ||
		(fromRegion != nil && toRegion != nil && *fromRegion == *toRegion)
	if same {
		return nil
	}
	return fmt.Errorf("源与目标不在同一分组（%s → %s），迁移会导致用户订阅丢失；请先在「地区」页把目标机器归到同一组",
		nodeGroupLabel(fromNode, fromRegion), nodeGroupLabel(toNode, toRegion))
}

// nodeRegion 读节点的 region_id 与名字（region_id 为 NULL 表示裸机）。
func (s *Scheduler) nodeRegion(ctx context.Context, nodeID int64) (*int64, string, error) {
	var (
		region sql.NullInt64
		name   sql.NullString
	)
	err := s.db.QueryRowContext(ctx, "SELECT region_id, name FROM nodes WHERE id = ?", nodeID).
		Scan(&region, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", fmt.Errorf("scheduler: 节点 %d 不存在", nodeID)
	}
	if err != nil {
		return nil, "", fmt.Errorf("查询节点 %d 分组失败: %w", nodeID, err)
	}
	var ptr *int64
	if region.Valid {
		v := region.Int64
		ptr = &v
	}
	return ptr, name.String, nil
}

// nodeGroupLabel 生成可读的「哪台机器 / 哪个组」，用于错误文案。
func nodeGroupLabel(nodeName string, region *int64) string {
	group := "裸机（未归组）"
	if region != nil {
		group = fmt.Sprintf("组#%d", *region)
	}
	if nodeName == "" {
		return group
	}
	return nodeName + "（" + group + "）"
}

// bumpMigratedNodes 对源 / 目标各递增一次 config_version（行锁内递增，复用 nodestore）。
func (s *Scheduler) bumpMigratedNodes(ctx context.Context, fromNodeID, toNodeID int64) error {
	now := time.Now()
	if _, err := nodestore.BumpConfigVersion(ctx, s.db, fromNodeID, now); err != nil {
		return fmt.Errorf("迁移后递增源节点配置版本失败: %w", err)
	}
	if _, err := nodestore.BumpConfigVersion(ctx, s.db, toNodeID, now); err != nil {
		return fmt.Errorf("迁移后递增目标节点配置版本失败: %w", err)
	}
	return nil
}

// migrateBatch 用一个事务搬一批用户（并写入这一批的迁移历史），整批成功或整批回滚。
func (s *Scheduler) migrateBatch(ctx context.Context, userIDs []uint64, fromNodeID, toNodeID int64) ([]uint64, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("开启迁移事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rows := make([]migrationRow, 0, len(userIDs))
	movedIDs := make([]uint64, 0, len(userIDs))
	for _, uid := range userIDs {
		ok, err := moveUser(ctx, tx, uid, fromNodeID, toNodeID)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		rows = append(rows, migrationRow{userID: uid, fromNodeID: fromNodeID, toNodeID: toNodeID})
		movedIDs = append(movedIDs, uid)
	}
	if err := insertMigrations(ctx, tx, reasonFailover, rows); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("提交迁移事务失败: %w", err)
	}
	return movedIDs, nil
}

// nodeUserIDsAfter 按 user_id 游标往后取某节点上的用户（keyset 分页）：
// 边搬边取不会漏也不会重复，因为游标只往前走。
func (s *Scheduler) nodeUserIDsAfter(ctx context.Context, nodeID int64, afterUserID uint64, n int) ([]uint64, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT user_id
		FROM user_nodes
		WHERE node_id = ? AND user_id > ?
		ORDER BY user_id
		LIMIT ?`, nodeID, afterUserID, n)
	if err != nil {
		return nil, fmt.Errorf("查询节点 %d 上的用户失败: %w", nodeID, err)
	}
	defer rows.Close()

	ids := make([]uint64, 0, n)
	for rows.Next() {
		var id uint64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("读取节点 %d 上的用户失败: %w", nodeID, err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历节点 %d 上的用户失败: %w", nodeID, err)
	}
	return ids, nil
}

// targetMigrateLimit 按目标节点容量折算本次最多能迁多少（count<=0 保持「不限」语义）。
//
// capacity 为 NULL 或 <=0：不限，原样返回 count（0 = 全部）。
// capacity>0：剩余 = capacity − 已绑数；剩余<=0 返回 ErrTargetNodeFull；
// count<=0（全部迁移）或 count>剩余 时截断成剩余。
func (s *Scheduler) targetMigrateLimit(ctx context.Context, toNodeID int64, count int) (int, error) {
	var (
		capacity sql.NullInt64
		bound    int64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT n.capacity, COUNT(CASE WHEN `+groupdispatch.UsableUserWhere+` THEN 1 END)
		FROM nodes n
		LEFT JOIN user_nodes un ON un.node_id = n.id
		LEFT JOIN users u ON u.id = un.user_id
		WHERE n.id = ?
		GROUP BY n.id, n.capacity`, toNodeID).Scan(&capacity, &bound)
	if err != nil {
		return 0, fmt.Errorf("查询目标节点 %d 容量失败: %w", toNodeID, err)
	}
	if !capacity.Valid || capacity.Int64 <= 0 {
		return count, nil // 不限容量，照旧（0 = 全部）
	}

	remaining := capacity.Int64 - bound
	if remaining <= 0 {
		return 0, fmt.Errorf("%w（节点 %d：容量 %d，已绑 %d）", ErrTargetNodeFull, toNodeID, capacity.Int64, bound)
	}
	// 剩余可能大于 int 上限的场景不存在（capacity 是 int 列），但仍做一次安全折算。
	if remaining > int64(math.MaxInt) {
		remaining = int64(math.MaxInt)
	}
	if count <= 0 || int64(count) > remaining {
		return int(remaining), nil
	}
	return count, nil
}

// ensureNodesExist 确认源 / 目标节点都存在（user_nodes 没有外键，写错 id 会留下脏绑定）。
func (s *Scheduler) ensureNodesExist(ctx context.Context, nodeIDs ...int64) error {
	for _, id := range nodeIDs {
		var got int64
		err := s.db.QueryRowContext(ctx, "SELECT id FROM nodes WHERE id = ?", id).Scan(&got)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("scheduler: 节点 %d 不存在", id)
		}
		if err != nil {
			return fmt.Errorf("查询节点 %d 失败: %w", id, err)
		}
	}
	return nil
}
