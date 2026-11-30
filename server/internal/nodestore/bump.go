// Package nodestore 放「节点配置版本」这类跨模块共用的小操作。
//
// 为什么单独成一个包：`config_version` 只允许通过「行锁内递增」推进（裸 UPDATE 会丢并发写、
// 也可能覆盖心跳回写的其它键）。collector / scheduler / admin 三处都要 bump，
// 各自复制一份迟早走样，所以把规范实现放这里，谁要用谁调。
package nodestore

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// BumpConfigVersion 在行锁内递增 nodes.driver_config.config_version 并写 config_changed_at。
//
// 键序不保证：用 encoding/json 就地改两个键（保留 UseNumber 避免精度丢失），
// 读取方都按 key 解析，键序没有语义。
//
// 返回递增后的版本号。节点不存在时返回 sql.ErrNoRows 包装的错误。
func BumpConfigVersion(ctx context.Context, db *sql.DB, nodeID int64, now time.Time) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("开启配置版本事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var raw sql.NullString
	if err := tx.QueryRowContext(ctx,
		"SELECT driver_config FROM nodes WHERE id = ? FOR UPDATE", nodeID).Scan(&raw); err != nil {
		if err == sql.ErrNoRows {
			return 0, fmt.Errorf("节点 %d 不存在", nodeID)
		}
		return 0, fmt.Errorf("读取节点 %d 配置失败: %w", nodeID, err)
	}

	cfg := map[string]any{}
	if raw.Valid && strings.TrimSpace(raw.String) != "" {
		dec := json.NewDecoder(strings.NewReader(raw.String))
		dec.UseNumber()
		var parsed any
		if err := dec.Decode(&parsed); err == nil {
			if obj, ok := parsed.(map[string]any); ok {
				cfg = obj
			}
		}
	}

	version := int64(1)
	if cur, ok := asInt64(cfg["config_version"]); ok {
		version = cur + 1
	}
	cfg["config_version"] = version
	cfg["config_changed_at"] = now.UTC().Format("2006-01-02T15:04:05+00:00")

	body, err := json.Marshal(cfg)
	if err != nil {
		return 0, fmt.Errorf("序列化节点 %d 配置失败: %w", nodeID, err)
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE nodes SET driver_config = ?, updated_at = ? WHERE id = ?",
		string(body), now.UTC(), nodeID); err != nil {
		return 0, fmt.Errorf("写回节点 %d 配置失败: %w", nodeID, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("提交节点 %d 配置失败: %w", nodeID, err)
	}
	return version, nil
}

// asInt64 把 json.Number / float64 / int64 统一取成 int64。
func asInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		n, err := x.Int64()
		if err != nil {
			return 0, false
		}
		return n, true
	case float64:
		return int64(x), true
	case int64:
		return x, true
	case int:
		return int64(x), true
	default:
		return 0, false
	}
}
