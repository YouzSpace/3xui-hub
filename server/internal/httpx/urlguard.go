package httpx

// urlguard.go 公共的 URL 防 SSRF 校验（仅 http/https + 公网地址）。
//
// 背景：回调地址 / 订阅地址都是用户（下游或管理员）可填的 URL，服务端主动发起
// 请求。只对 IP 字面量调 net.ParseIP 会导致 `2130706433`（十进制）、`127.1`
// （简写）、`0x7f000001`（十六进制）、`0` 等写法解析失败而被跳过；域名解析到
// 内网（如 nip.io）同样绕过。因此这里分三层拦：
//  1. 字面量归一化：拒绝十进制/八进制/十六进制/简写等非标准写法，只允许标准点分四段 IPv4；
//  2. 域名解析：LookupHost 拿到全部地址，任一落在保留网段即拒；
//  3. 重定向禁用：调用方 client 不跟随 3xx，避免公网 302 到内网。
//
// 解析依赖可注入 fuzz 测试替换。

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// guardedDialControl 是连接层的 IP 校验；抽成变量便于测试隔离两层防护
// （测试需要单独验证 CheckRedirect 时，把它替换成放行，否则内网靶子
// 会被连接层先拦掉，重定向那一层根本没机会执行）。
var guardedDialControl = func(network, address string, c syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("地址格式不正确: %w", err)
	}
	ip := net.ParseIP(host)
	if ip == nil {
		// 走到 Control 时对端必须已经是 IP，解析不出来说明异常，保守拒绝。
		return fmt.Errorf("无法识别的目标地址: %s", host)
	}
	if isReservedIP(ip) {
		return fmt.Errorf("不允许连接内网/保留地址: %s", host)
	}
	return nil
}

// NewGuardedClient 返回一个防 SSRF 的外呼 HTTP 客户端。
//
// 两道闸：
//  1. CheckRedirect 拒绝一切 3xx —— URL 校验只看得到第一跳，公网地址 302 到
//     127.0.0.1 / 169.254.169.254 时校验已通过，若不拦住就直接打穿内网。
//  2. DialContext 的 Control 里对**解析后的 IP** 再查一遍保留网段 —— 防 DNS
//     重绑定（校验时解析到公网、真正连接时解析到内网）。
//
// 调用方只需要：拿到用户填的 URL → ValidatePublicURL 一次 → 用本函数返回的
// client 发请求。两处缺一不可。
func NewGuardedClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   guardedDialControl,
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext:           dialer.DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: timeout,
		},
		// 3xx 一律不跟随：跟随就等于绕过第一跳的全部校验。
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// LookupIPFunc 是域名解析接缝；默认 net.DefaultResolver.LookupIPAddr。
type LookupIPFunc func(ctx context.Context, host string) ([]net.IP, error)

var resolveHostIPs LookupIPFunc = func(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, a.IP)
	}
	return out, nil
}

// isReservedIP 判断 IP 是否落在回环/私有/链路本地/未指定/组播/保留网段。
// 口径与 net.IP 方法 + PHP FILTER_FLAG_NO_PRIV_RANGE|NO_RES_RANGE 取并集。
func isReservedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		// Go 的 IsPrivate 不含 0/8、100.64/10、224/4、240/4、192.0.0/24 等，
		// 这里逐段补齐，宁可多拒。
		switch {
		case v4[0] == 0:
			return true
		case v4[0] == 10:
			return true
		case v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127: // CGNAT 100.64/10
			return true
		case v4[0] == 127:
			return true
		case v4[0] == 169 && v4[1] == 254:
			return true
		case v4[0] == 172 && v4[1] >= 16 && v4[1] <= 31:
			return true
		case v4[0] == 192 && v4[1] == 0 && v4[2] == 0: // 192.0.0.0/24
			return true
		case v4[0] == 192 && v4[1] == 0 && v4[2] == 2: // TEST-NET-1
			return true
		case v4[0] == 192 && v4[1] == 168:
			return true
		case v4[0] == 198 && (v4[1] == 18 || v4[1] == 19): // benchmarking 198.18/15
			return true
		case v4[0] == 198 && v4[1] == 51 && v4[2] == 100: // TEST-NET-2
			return true
		case v4[0] == 203 && v4[1] == 0 && v4[2] == 113: // TEST-NET-3
			return true
		case v4[0] >= 224: // 组播 224/4 + 保留 240/4 + 广播
			return true
		}
		return false
	}
	if ip.Equal(net.IPv6zero) || ip.Equal(net.IPv6loopback) || ip.Equal(net.IPv6unspecified) {
		return true
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() ||
		ip.IsMulticast() || ip.IsPrivate() {
		return true
	}
	// IPv4 映射/兼容地址：::ffff:127.0.0.1、::127.0.0.1 等也按 v4 判定。
	if v4 := ip.To4(); v4 != nil {
		return isReservedIP(v4)
	}
	// 6to4 / Teredo 可能内嵌 IPv4，这里保守拒绝。
	if len(ip) == net.IPv6len && (ip[0] == 0x20 && ip[1] == 0x02 || ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0x00 && ip[3] == 0x00) {
		return true
	}
	return false
}

// parseStandardIPv4 严格解析点分十进制四段 IPv4（拒绝前导零、简写、十六进制）。
func parseStandardIPv4(host string) (net.IP, bool) {
	parts := strings.Split(host, ".")
	if len(parts) != 4 {
		return nil, false
	}
	octets := make(net.IP, 4)
	for i, p := range parts {
		if p == "" || len(p) > 3 {
			return nil, false
		}
		if len(p) > 1 && p[0] == '0' {
			return nil, false // 012 这种八进制写法不接受
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || n > 255 {
			return nil, false
		}
		octets[i] = byte(n)
	}
	return octets, true
}

// looksLikeNumericHost 判断 host 是否只由数字/点/0x 组成（简写或非十进制 IP 形态）。
// 例如 2130706433、127.1、0x7f000001、0177.0.0.1、0 都算；正常域名不算。
func looksLikeNumericHost(host string) bool {
	h := strings.ToLower(strings.Trim(host, "[]"))
	if h == "" {
		return false
	}
	for _, part := range strings.Split(h, ".") {
		if part == "" {
			return false
		}
		// 允许 0x 十六进制段
		if strings.HasPrefix(part, "0x") {
			if len(part) == 2 {
				return false
			}
			for _, c := range part[2:] {
				if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
					return false
				}
			}
			continue
		}
		for _, c := range part {
			if c < '0' || c > '9' {
				return false
			}
		}
	}
	// 每段都是纯十进制或 0x 十六进制（如 2130706433、127.1、0x7f000001、0177.0.0.1）
	// 均属非标准 IP 写法，统一交 parseStandardIPv4 判定。
	return true
}

// ValidatePublicURL 校验一个外呼 URL：只允许 http/https，主机必须是公网地址。
//
// 校验顺序：scheme → 主机名 → 拒绝 localhost/*.local/*.internal → 字面量形态
// （非标准数字写法直接拒绝）→ 字面量 IP 保留网段 → DNS 解析后逐 IP 检查。
// DNS 解析失败时保守拒绝（宁可不发也不放过）。
func ValidatePublicURL(ctx context.Context, raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("地址不能为空")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("地址格式不正确: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("仅支持 http/https")
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("地址格式不正确")
	}
	lower := strings.ToLower(host)
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") ||
		strings.HasSuffix(lower, ".local") || strings.HasSuffix(lower, ".internal") {
		return fmt.Errorf("不允许指向内网/本地地址")
	}

	// 字面量 IPv6（含括号）走标准解析。
	stripped := strings.Trim(host, "[]")
	if strings.Contains(stripped, ":") {
		ip := net.ParseIP(stripped)
		if ip == nil {
			return fmt.Errorf("地址格式不正确")
		}
		if isReservedIP(ip) {
			return fmt.Errorf("不允许指向内网/保留地址")
		}
		return nil
	}

	// IPv4 字面量：必须是标准四段写法；简写/十进制/十六进制等直接拒。
	if looksLikeNumericHost(host) {
		ip, ok := parseStandardIPv4(host)
		if !ok {
			return fmt.Errorf("地址格式不正确")
		}
		if isReservedIP(ip) {
			return fmt.Errorf("不允许指向内网/保留地址")
		}
		return nil
	}

	// 域名：解析后所有地址都必须是公网。
	ips, err := resolveHostIPs(ctx, stripped)
	if err != nil || len(ips) == 0 {
		return fmt.Errorf("域名无法解析")
	}
	for _, ip := range ips {
		if isReservedIP(ip) {
			return fmt.Errorf("域名解析到内网/保留地址，已拒绝")
		}
	}
	return nil
}
