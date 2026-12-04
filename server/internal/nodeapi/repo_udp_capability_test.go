package nodeapi

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"testing"

	_ "github.com/go-sql-driver/mysql"
)

// udpRepoSocksSettings 是本文件单测用的 socks 出站 settings（与对拍文件同形）。
const udpRepoSocksSettings = `{"servers":[{"address":"203.0.113.10","port":1080,"users":[{"user":"alice","pass":"secret"}]}]}`

// TestEnabledOutboundsUDPCapability 验证生产下发通道（Repo.enabledOutbounds）把探测
// 三列读成 UDPCapability，且按目标指纹失效。真连 MySQL，独立库 ch_udp_repo_*。
func TestEnabledOutboundsUDPCapability(t *testing.T) {
	db, ctx := newUDPRepoDB(t)
	r := NewRepo(db)

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("执行失败: %v\nSQL: %s", err, q)
		}
	}
	// 指纹匹配 + 支持
	mustExec(`INSERT INTO xray_outbounds (node_id, tag, protocol, settings, udp_support, udp_probe_target)
		VALUES (1, 'socks-match', 'socks', ?, 1, '203.0.113.10:1080|alice')`, udpRepoSocksSettings)
	// 指纹失配（记录支持，但目标已换）
	mustExec(`INSERT INTO xray_outbounds (node_id, tag, protocol, settings, udp_support, udp_probe_target)
		VALUES (1, 'socks-stale', 'socks', ?, 1, '198.51.100.9:1080|alice')`, udpRepoSocksSettings)
	// 从未探测
	mustExec(`INSERT INTO xray_outbounds (node_id, tag, protocol, settings)
		VALUES (1, 'socks-fresh', 'socks', ?)`, udpRepoSocksSettings)
	// http 即使误存支持也不认
	mustExec(`INSERT INTO xray_outbounds (node_id, tag, protocol, settings, udp_support, udp_probe_target)
		VALUES (1, 'http-x', 'http', '{"servers":[]}', 1, '203.0.113.10:1080|alice')`)

	out, err := r.enabledOutbounds(ctx, 1)
	if err != nil {
		t.Fatalf("查询出站失败: %v", err)
	}
	got := map[string]*bool{}
	for _, ob := range out {
		got[ob.Tag] = ob.UDPCapability
	}
	if len(out) != 4 {
		t.Fatalf("出站条数 = %d，期望 4", len(out))
	}
	if c := got["socks-match"]; c == nil || !*c {
		t.Fatalf("socks-match 应读成支持，实际 %v", c)
	}
	if c := got["socks-stale"]; c != nil {
		t.Fatalf("socks-stale 指纹失配应读成 nil，实际 %v", *c)
	}
	if c := got["socks-fresh"]; c != nil {
		t.Fatalf("socks-fresh 未探测应读成 nil，实际 %v", *c)
	}
	if c := got["http-x"]; c != nil {
		t.Fatalf("http 出站不应有 UDP 能力值，实际 %v", *c)
	}
}

// newUDPRepoDB 建独立库（ch_udp_repo_<pid>）+ 仅 xray_outbounds 表。
func newUDPRepoDB(t *testing.T) (*sql.DB, context.Context) {
	t.Helper()
	schema := fmt.Sprintf("ch_udp_repo_%d", os.Getpid())
	admin, err := sql.Open("mysql", region02TestDSN())
	if err != nil {
		t.Skipf("打不开 MySQL（%v），跳过 UDP 出站读取测试", err)
	}
	if err := admin.Ping(); err != nil {
		admin.Close()
		t.Skipf("连不上 MySQL（%v），跳过 UDP 出站读取测试", err)
	}
	t.Cleanup(func() { admin.Close() })
	if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + schema + "`"); err != nil {
		t.Fatalf("清理旧测试库失败: %v", err)
	}
	if _, err := admin.Exec("CREATE DATABASE `" + schema + "` DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci"); err != nil {
		t.Fatalf("建测试库失败: %v", err)
	}
	t.Cleanup(func() {
		again, err := sql.Open("mysql", region02TestDSN())
		if err != nil {
			return
		}
		defer again.Close()
		again.Exec("DROP DATABASE IF EXISTS `" + schema + "`")
	})
	db, err := sql.Open("mysql", region02WithSchema(region02TestDSN(), schema))
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE xray_outbounds (
		id bigint unsigned NOT NULL AUTO_INCREMENT,
		node_id bigint unsigned NOT NULL,
		tag varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL,
		protocol varchar(32) COLLATE utf8mb4_unicode_ci NOT NULL,
		settings json DEFAULT NULL,
		stream_settings json DEFAULT NULL,
		secret_key text COLLATE utf8mb4_unicode_ci,
		enabled tinyint(1) NOT NULL DEFAULT 1,
		sort int unsigned NOT NULL DEFAULT 0,
		remark varchar(128) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
		udp_support tinyint DEFAULT NULL,
		udp_probe_target varchar(320) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
		udp_probe_at timestamp NULL DEFAULT NULL,
		created_at timestamp NULL DEFAULT NULL,
		updated_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`); err != nil {
		t.Fatalf("建 xray_outbounds 失败: %v", err)
	}
	return db, context.Background()
}
