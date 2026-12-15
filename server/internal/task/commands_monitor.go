package task

// 监控汇总（monitor:rollup）命令体。
// 从 commands.go 按职责拆出（issue #137）。

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// monitorRollupBatchSize 是每次读取 / 删除的样本行数上限，避免百万行一次性载入内存。
const monitorRollupBatchSize = 5000

// runMonitorRollup 对齐 MonitorRollupCommand::handle() → MonitorService::rollup()。
// 把超过保留期的 L0 采样折成 monitor_daily 的当天增量后删除原始样本。
func (r *commandRunner) runMonitorRollup(ctx context.Context) error {
	retainDays := r.siteConfigInt(ctx, "monitor.retain_days", 90)
	if retainDays < 1 {
		retainDays = 90
	}
	cutoff := r.now().UTC().AddDate(0, 0, -retainDays)

	tx, err := r.deps.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // 提交成功后 Rollback 必然返回 ErrTxDone，忽略

	// 时区对齐 businessTimezone（PHP 默认 UTC）
	tz := time.UTC
	type sample struct {
		ID        int64
		NodeID    int64
		SampledAt time.Time
		Sent      int64
		Recv      int64
	}
	type dayKey struct {
		NodeID int64
		Date   string
	}
	groups := map[dayKey][2]int64{}
	lastSeen := map[int64]*sample{}
	totalSamples := 0

	// 分批读过期样本：按 (node_id, sampled_at, id) 升序做 keyset 分页，
	// 跨批保留 lastSeen/groups 状态，语义与一次性全量读取一致。
	var cursor *sample
	for {
		var (
			rows *sql.Rows
			err  error
		)
		if cursor == nil {
			rows, err = tx.QueryContext(ctx,
				`SELECT id, node_id, sampled_at, sent, recv FROM monitor_samples
				 WHERE sampled_at < ? ORDER BY node_id, sampled_at, id LIMIT ?`,
				cutoff, monitorRollupBatchSize)
		} else {
			rows, err = tx.QueryContext(ctx,
				`SELECT id, node_id, sampled_at, sent, recv FROM monitor_samples
				 WHERE sampled_at < ?
				   AND (node_id > ? OR (node_id = ? AND (sampled_at > ? OR (sampled_at = ? AND id > ?))))
				 ORDER BY node_id, sampled_at, id LIMIT ?`,
				cutoff, cursor.NodeID, cursor.NodeID, cursor.SampledAt, cursor.SampledAt, cursor.ID,
				monitorRollupBatchSize)
		}
		if err != nil {
			return fmt.Errorf("查询过期样本失败: %w", err)
		}
		batch := make([]sample, 0, monitorRollupBatchSize)
		for rows.Next() {
			var s sample
			if err := rows.Scan(&s.ID, &s.NodeID, &s.SampledAt, &s.Sent, &s.Recv); err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, s)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(batch) == 0 {
			break
		}

		for i := range batch {
			s := &batch[i]
			date := s.SampledAt.In(tz).Format("2006-01-02")
			prev := lastSeen[s.NodeID]
			lastSeen[s.NodeID] = s

			var dSent, dRecv int64
			if prev != nil {
				dSent = s.Sent - prev.Sent
				dRecv = s.Recv - prev.Recv
				if dSent < 0 {
					dSent = s.Sent
				}
				if dRecv < 0 {
					dRecv = s.Recv
				}
			} else {
				dSent = s.Sent
				dRecv = s.Recv
			}

			key := dayKey{NodeID: s.NodeID, Date: date}
			cur := groups[key]
			groups[key] = [2]int64{cur[0] + dSent, cur[1] + dRecv}
		}
		totalSamples += len(batch)
		last := batch[len(batch)-1]
		cursor = &last
		if len(batch) < monitorRollupBatchSize {
			break
		}
	}

	if totalSamples == 0 {
		return tx.Commit()
	}

	// upsert monitor_daily（覆盖写，幂等）
	for key, deltas := range groups {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO monitor_daily (node_id, date, sent_delta, recv_delta, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?)
			 ON DUPLICATE KEY UPDATE sent_delta = VALUES(sent_delta), recv_delta = VALUES(recv_delta)`,
			key.NodeID, key.Date, deltas[0], deltas[1], r.now().UTC(), r.now().UTC())
		if err != nil {
			return fmt.Errorf("写入 monitor_daily 失败: %w", err)
		}
	}

	// 分批删除过期样本，避免一次性大删除长事务锁表
	var deleted int64
	for {
		res, err := tx.ExecContext(ctx,
			"DELETE FROM monitor_samples WHERE sampled_at < ? ORDER BY id LIMIT ?",
			cutoff, monitorRollupBatchSize)
		if err != nil {
			return fmt.Errorf("删除过期样本失败: %w", err)
		}
		n, _ := res.RowsAffected()
		deleted += n
		if n < monitorRollupBatchSize {
			break
		}
	}

	nodeSet := map[int64]bool{}
	for key := range groups {
		nodeSet[key.NodeID] = true
	}

	r.logf("完成：删除 %d 条过期样本，覆盖 %d 个 (节点, 日期) 分组（%d 个节点）",
		deleted, len(groups), len(nodeSet))
	return tx.Commit()
}

// ── 4. order:expire-pending ─────────────────────────────────────────
