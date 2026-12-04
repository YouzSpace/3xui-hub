package admin

// socks 出站 UDP 探测三列的读写测试（真连 MySQL，独立库 ch_udp_*，自建自删）。
//
// 钉两点：
//  1. 探测结论（udp_support / udp_probe_target / udp_probe_at）能落库并原样读回；
//  2. 普通编辑出站（UDPProbeSet=false）不会清掉已有探测结论 —— 否则每改一次备注
//     就要重新探测一轮，且期间 UDP 会被误判为不支持。

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

// newUDPDB 建独立库（ch_udp_*）并建本次真正读写的 xray_outbounds 表。
func newUDPDB(t *testing.T, tag string) *sql.DB {
	t.Helper()
	schema := fmt.Sprintf("ch_udp_%s_%d", tag, os.Getpid())
	admin, err := sql.Open("mysql", region24DSN())
	if err != nil {
		t.Skipf("连不上 MySQL（%v），跳过 UDP 探测列读写测试", err)
	}
	admin.SetMaxOpenConns(1)
	if err := admin.Ping(); err != nil {
		admin.Close()
		t.Skipf("连不上 MySQL（%v），跳过 UDP 探测列读写测试", err)
	}
	t.Cleanup(func() { admin.Close() })

	if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + schema + "`"); err != nil {
		t.Fatalf("清理旧测试库失败: %v", err)
	}
	if _, err := admin.Exec("CREATE DATABASE `" + schema + "` DEFAULT CHARSET utf8mb4 COLLATE utf8mb4_unicode_ci"); err != nil {
		t.Fatalf("建测试库失败: %v", err)
	}
	t.Cleanup(func() {
		again, err := sql.Open("mysql", region24DSN())
		if err != nil {
			return
		}
		defer again.Close()
		again.Exec("DROP DATABASE IF EXISTS `" + schema + "`")
	})

	db, err := sql.Open("mysql", region24WithSchema(region24DSN(), schema))
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	db.SetMaxOpenConns(4)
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
		relay_target_node_id bigint unsigned DEFAULT NULL,
		relay_target_inbound_id bigint unsigned DEFAULT NULL,
		udp_support tinyint DEFAULT NULL,
		udp_probe_target varchar(320) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
		udp_probe_at timestamp NULL DEFAULT NULL,
		created_at timestamp NULL DEFAULT NULL,
		updated_at timestamp NULL DEFAULT NULL,
		PRIMARY KEY (id),
		UNIQUE KEY xray_outbounds_node_id_tag_unique (node_id, tag)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`); err != nil {
		t.Fatalf("建 xray_outbounds 失败: %v", err)
	}
	return db
}

// udpTargetFingerprint 用与渲染层同一函数拼指纹，避免测试自己写死格式。
const udpTargetFingerprint = `203.0.113.10:1080|alice`

const udpSocksSettings = `{"servers":[{"address":"203.0.113.10","port":1080,"users":[{"user":"alice","pass":"secret"}]}]}`

func TestXrayOutboundUDPProbeStore(t *testing.T) {
	db := newUDPDB(t, "store")
	store := NewNodeSQLStore(db, nil)
	ctx := context.Background()
	probeAt := time.Date(2026, 12, 4, 8, 30, 0, 0, time.UTC)
	yes := true

	created, err := store.CreateXrayOutbound(ctx, XrayOutboundInput{
		NodeID:         1,
		Tag:            "socks-us",
		Protocol:       "socks",
		Settings:       []byte(udpSocksSettings),
		UDPProbeSet:    true,
		UDPSupport:     &yes,
		UDPProbeTarget: udpStrPtr(udpTargetFingerprint),
		UDPProbeAt:     &probeAt,
	})
	if err != nil {
		t.Fatalf("建 socks 出站失败: %v", err)
	}
	if created.UDPSupport == nil || !*created.UDPSupport {
		t.Fatalf("回读 udp_support 丢失/错误: %v", created.UDPSupport)
	}
	if created.UDPProbeTarget == nil || *created.UDPProbeTarget != udpTargetFingerprint {
		t.Fatalf("回读 udp_probe_target 丢失/错误: %v", created.UDPProbeTarget)
	}
	if created.UDPProbeAt == nil || !created.UDPProbeAt.Equal(probeAt) {
		t.Fatalf("回读 udp_probe_at 丢失/错误: %v", created.UDPProbeAt)
	}

	// 普通编辑（只改备注）：UDPProbeSet=false 必须保留探测三列。
	updated, err := store.UpdateXrayOutbound(ctx, created.ID, XrayOutboundInput{
		Tag:      "socks-us",
		Protocol: "socks",
		Settings: []byte(udpSocksSettings),
		Remark:   udpStrPtr("美国家宽"),
	})
	if err != nil {
		t.Fatalf("普通更新失败: %v", err)
	}
	if updated.UDPSupport == nil || !*updated.UDPSupport ||
		updated.UDPProbeTarget == nil || *updated.UDPProbeTarget != udpTargetFingerprint {
		t.Fatalf("普通编辑不应清空探测结论: support=%v target=%v",
			updated.UDPSupport, updated.UDPProbeTarget)
	}

	// 探测回写：改成不支持 + 新指纹。
	no := false
	newTarget := "203.0.113.11:1080|alice"
	reprobed, err := store.UpdateXrayOutbound(ctx, created.ID, XrayOutboundInput{
		Tag:            "socks-us",
		Protocol:       "socks",
		Settings:       []byte(udpSocksSettings),
		UDPProbeSet:    true,
		UDPSupport:     &no,
		UDPProbeTarget: udpStrPtr(newTarget),
	})
	if err != nil {
		t.Fatalf("探测回写失败: %v", err)
	}
	if reprobed.UDPSupport == nil || *reprobed.UDPSupport {
		t.Fatalf("探测回写后 udp_support 应为 0，实际 %v", reprobed.UDPSupport)
	}
	if reprobed.UDPProbeTarget == nil || *reprobed.UDPProbeTarget != newTarget {
		t.Fatalf("探测回写后目标指纹不对: %v", reprobed.UDPProbeTarget)
	}
	if reprobed.UDPProbeAt != nil {
		t.Fatalf("未传 udp_probe_at 时应落 NULL，实际 %v", reprobed.UDPProbeAt)
	}

	// 列表查询也必须带这三列（生产下发用的就是 XrayOutboundsByNode）。
	list, err := store.XrayOutboundsByNode(ctx, 1, true)
	if err != nil {
		t.Fatalf("列出出站失败: %v", err)
	}
	if len(list) != 1 || list[0].UDPSupport == nil || *list[0].UDPSupport {
		t.Fatalf("列表回读 udp_support 不对: %#v", list)
	}
	if strings.TrimSpace(*list[0].UDPProbeTarget) != newTarget {
		t.Fatalf("列表回读 udp_probe_target 不对: %v", list[0].UDPProbeTarget)
	}
}

func udpStrPtr(s string) *string { return &s }
