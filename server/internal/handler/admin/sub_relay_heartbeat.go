package admin

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const (
	// subRelayHeartbeatFreshFor 是心跳把 tunnel 前置机判为在线的有效期。
	subRelayHeartbeatFreshFor = 120 * time.Second
	// subRelayHeartbeatThrottle 抑制同状态、同版本的重复写库。
	subRelayHeartbeatThrottle = 20 * time.Second
	// subRelayConfigVersionMaxLen 对齐 sub_relays.config_version varchar(16)。
	subRelayConfigVersionMaxLen = 16
)

// RecordHeartbeat 接收 tunnel 前置机经来源与密钥校验后的心跳并写回在线状态。
//
// host 统一为小写裸主机名；直接调用方与监听器都不应把心跳写到 direct 行。
func (d *SubRelayDomain) RecordHeartbeat(ctx context.Context, host, configVersion string) error {
	if d == nil || d.store == nil {
		return nil
	}
	host = normalizeSubRelayHost(host)
	configVersion = strings.TrimSpace(configVersion)
	if host == "" || configVersion == "" {
		return nil
	}
	if len(host) > subRelayMaxAddrLen {
		return fmt.Errorf("前置机地址超过 %d 个字符", subRelayMaxAddrLen)
	}
	if len(configVersion) > subRelayConfigVersionMaxLen {
		return fmt.Errorf("前置机配置版本超过 %d 个字符", subRelayConfigVersionMaxLen)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := d.store.RecordHeartbeat(ctx, host, configVersion, d.clock()); err != nil {
		return fmt.Errorf("写入前置机心跳失败: %w", err)
	}
	return nil
}

// normalizeSubRelayHost 对齐 DNS/URL 口径：去空白、方括号、尾点并转小写。
func normalizeSubRelayHost(raw string) string {
	host := strings.TrimSpace(raw)
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = strings.TrimSpace(host[1 : len(host)-1])
	}
	host = strings.TrimSuffix(host, ".")
	return strings.ToLower(host)
}

// subRelayHeartbeatFresh 仅对 tunnel 模式生效；过旧或未来时间戳都恢复外网探测。
func subRelayHeartbeatFresh(row *SubRelay, now time.Time) bool {
	if row == nil || row.Mode != subRelayModeTunnel || row.LastHeartbeatAt == nil {
		return false
	}
	age := now.Sub(*row.LastHeartbeatAt)
	return age >= 0 && age < subRelayHeartbeatFreshFor
}
