package admin

// 套餐软删除接口集成测试：真连 MySQL，独立库 ch_region15_*（复用 plan15 基建）。
//
// 覆盖：
//  1. DELETE /admin-api/plans/:id 落 deleted_at + is_active=0；列表隐藏、详情 404；
//  2. 已无用户引用 → 紧接着物理删除（保留历史订单快照）；
//  3. 仍有用户引用（过期也算）→ 只软删，不删套餐行。

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"controlhub-server/internal/planpurge"

	"github.com/gin-gonic/gin"
)

func planSoftDeleteCreate(t *testing.T, engine *gin.Engine, body string) uint64 {
	t.Helper()
	resp := plan15Call(t, engine, http.MethodPost, "/admin-api/plans", body)
	if resp.Code != 0 {
		t.Fatalf("建套餐失败: code=%d msg=%s", resp.Code, resp.Msg)
	}
	var p plan15Plan
	if err := json.Unmarshal(resp.Data, &p); err != nil {
		t.Fatalf("解析新建套餐失败: %v", err)
	}
	return p.ID
}

func newPlanSoftDeleteRouter(t *testing.T, db *sql.DB, purge func(context.Context, uint64) error) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	NewUserDomain(UserDeps{
		Store:     NewAdminUserSQLStore(db),
		Plans:     NewPlanSQLStore(db),
		PurgePlan: purge,
	}).Register(engine.Group("/admin-api"))
	return engine
}

func TestPlanSoftDeleteHidesPlanFromAdminList(t *testing.T) {
	db := newPlanRegion15DB(t, "softdel_hide")
	engine := newPlanRegion15Router(t, db)

	id := planSoftDeleteCreate(t, engine, `{"name":"定制12个月","type":"period","months":12,"monthly_traffic":1024,"price":"99.00"}`)
	path := "/admin-api/plans/" + strconv.FormatUint(id, 10)

	resp := plan15Call(t, engine, http.MethodDelete, path, "")
	if resp.Code != 0 {
		t.Fatalf("软删除失败: code=%d msg=%s", resp.Code, resp.Msg)
	}

	var deletedAt sql.NullTime
	var isActive int
	if err := db.QueryRow("SELECT deleted_at, is_active FROM plans WHERE id = ?", id).
		Scan(&deletedAt, &isActive); err != nil {
		t.Fatalf("读取软删除后的套餐失败: %v", err)
	}
	if !deletedAt.Valid {
		t.Fatal("plans.deleted_at 应写入删除时间")
	}
	if isActive != 0 {
		t.Fatalf("软删除后 is_active = %d，期望 0（不可再购买）", isActive)
	}

	for _, listPath := range []string{"/admin-api/plans?all=1", "/admin-api/plans"} {
		listResp := plan15Call(t, engine, http.MethodGet, listPath, "")
		if listResp.Code != 0 {
			t.Fatalf("列表 %s 失败: code=%d msg=%s", listPath, listResp.Code, listResp.Msg)
		}
		var list []map[string]any
		if err := json.Unmarshal(listResp.Data, &list); err != nil {
			t.Fatalf("解析列表失败: %v", err)
		}
		if len(list) != 0 {
			t.Fatalf("列表 %s 仍返回已软删除套餐: %s", listPath, listResp.Data)
		}
	}

	show := plan15Call(t, engine, http.MethodGet, path, "")
	if show.Code != 404 {
		t.Fatalf("已删除套餐详情应 404，实际 code=%d", show.Code)
	}

	// 重复删除幂等，不把已有 deleted_at 改掉。
	resp = plan15Call(t, engine, http.MethodDelete, path, "")
	if resp.Code != 0 {
		t.Fatalf("重复删除应幂等成功: code=%d msg=%s", resp.Code, resp.Msg)
	}
}

func TestPlanSoftDeletePurgeOnlyWhenNoUserReferences(t *testing.T) {
	db := newPlanRegion15DB(t, "softdel_purge")
	for _, ddl := range []string{
		`CREATE TABLE users (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			plan_id bigint unsigned DEFAULT NULL,
			expired_at datetime DEFAULT NULL,
			deleted_at timestamp NULL DEFAULT NULL,
			PRIMARY KEY (id),
			KEY users_plan_id_foreign (plan_id),
			CONSTRAINT users_plan_id_foreign FOREIGN KEY (plan_id) REFERENCES plans (id) ON DELETE SET NULL
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
		`CREATE TABLE orders (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			user_id bigint unsigned NOT NULL,
			plan_id bigint unsigned DEFAULT NULL,
			plan_name_snapshot varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
			status varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'pending',
			PRIMARY KEY (id),
			CONSTRAINT orders_plan_id_foreign FOREIGN KEY (plan_id) REFERENCES plans (id) ON DELETE CASCADE
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
	} {
		if _, err := db.Exec(ddl); err != nil {
			t.Fatalf("建表失败: %v\nSQL: %s", err, ddl)
		}
	}

	var purgeCalls []uint64
	engine := newPlanSoftDeleteRouter(t, db, func(ctx context.Context, planID uint64) error {
		purgeCalls = append(purgeCalls, planID)
		_, err := planpurge.PurgeIfUnused(ctx, db, planID)
		return err
	})

	// 1) 无人引用：删除接口落软删后立即物理删除；订单保留套餐名快照。
	id := planSoftDeleteCreate(t, engine, `{"name":"无人引用套餐","type":"period","months":1,"monthly_traffic":1024,"price":"10.00"}`)
	if _, err := db.Exec(`INSERT INTO orders (id, user_id, plan_id, status) VALUES (1, 9, ?, 'paid')`, id); err != nil {
		t.Fatalf("建订单失败: %v", err)
	}
	resp := plan15Call(t, engine, http.MethodDelete, "/admin-api/plans/"+strconv.FormatUint(id, 10), "")
	if resp.Code != 0 {
		t.Fatalf("删除失败: code=%d msg=%s", resp.Code, resp.Msg)
	}
	var planCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM plans WHERE id = ?", id).Scan(&planCount); err != nil {
		t.Fatal(err)
	}
	if planCount != 0 {
		t.Fatalf("无人引用套餐应被物理删除，实际还剩 %d 行", planCount)
	}
	var orderPlanID sql.NullInt64
	var snapshot sql.NullString
	if err := db.QueryRow("SELECT plan_id, plan_name_snapshot FROM orders WHERE id = 1").
		Scan(&orderPlanID, &snapshot); err != nil {
		t.Fatalf("历史订单被连带删除: %v", err)
	}
	if orderPlanID.Valid || !snapshot.Valid || snapshot.String != "无人引用套餐" {
		t.Fatalf("订单快照不对：plan_id=%v snapshot=%v", orderPlanID, snapshot)
	}

	// 2) 还有过期用户引用：只软删，套餐行保留；用户被清空引用后才删。
	id2 := planSoftDeleteCreate(t, engine, `{"name":"有人驻留套餐","type":"period","months":3,"monthly_traffic":1024,"price":"20.00"}`)
	if _, err := db.Exec(
		`INSERT INTO users (id, plan_id, expired_at) VALUES (1, ?, '2026-01-01 00:00:00')`, id2); err != nil {
		t.Fatalf("建过期用户失败: %v", err)
	}
	resp = plan15Call(t, engine, http.MethodDelete, "/admin-api/plans/"+strconv.FormatUint(id2, 10), "")
	if resp.Code != 0 {
		t.Fatalf("删除失败: code=%d msg=%s", resp.Code, resp.Msg)
	}
	var deletedAt sql.NullTime
	if err := db.QueryRow("SELECT deleted_at FROM plans WHERE id = ?", id2).Scan(&deletedAt); err != nil {
		t.Fatalf("套餐被误删或读取失败: %v", err)
	}
	if !deletedAt.Valid {
		t.Fatal("有用户驻留时应保留软删行（deleted_at 非空）")
	}
	var userPlanID sql.NullInt64
	if err := db.QueryRow("SELECT plan_id FROM users WHERE id = 1").Scan(&userPlanID); err != nil {
		t.Fatal(err)
	}
	if !userPlanID.Valid || userPlanID.Int64 != int64(id2) {
		t.Fatalf("软删不应改用户 plan_id，实际 %v", userPlanID)
	}

	// 用户离开后再次触发清理（这里直接调 planpurge，模拟后续换套餐触发）。
	if _, err := db.Exec(`UPDATE users SET plan_id = NULL WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	deleted, err := planpurge.PurgeIfUnused(context.Background(), db, id2)
	if err != nil {
		t.Fatalf("清理失败: %v", err)
	}
	if !deleted {
		t.Fatal("最后一个用户离开后应删除套餐")
	}
	if len(purgeCalls) < 2 {
		t.Fatalf("软删除后应尝试清理，purge 调用记录 = %v", purgeCalls)
	}
}
