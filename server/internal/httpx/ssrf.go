package httpx

// SSRF 防护工具：订阅抓取、支付回调这类「用户可填 URL、面板主动发起请求」的
// 场景统一走这里。
//
// 只在 URL 入口做字面量校验不够：域名可以解析到内网，302 也可以跳到内网。
// SafeDialControl 挂在 net.Dialer.Control 上，在 DNS 解析后、真正 connect 前
// 拿到目标 IP 做最后一道拦截，重定向同样经过这里。

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"
)

// allowPrivateSubscribeEnv 兼容「订阅源在内网」的自建部署。
// 只对订阅抓取生效（NewSubscribeClient），支付回调绝不读取这个开关。
const allowPrivateSubscribeEnv = "CONTROLHUB_ALLOW_PRIVATE_SUBSCRIBE"

// IsBlockedIP 判断是否属于不允许主动访问的地址段：
// 回环 / 私有 / 链路本地（单播+组播）/ 未指定 / 组播。
// IPv4-mapped IPv6（::ffff:127.0.0.1）先转成 IPv4 再判断。
func IsBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	// net.IP 没有 Unmap：IPv4-mapped IPv6 先收窄成 4 字节。
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
	}
	return ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() ||
		ip.IsMulticast()
}

// IsBlockedHost 判断 host（可带端口、可带 IPv6 方括号）是否被禁止。
//
// 域名只做明确的本地名拦截；域名解析到内网由 SafeDialControl 在拨号时兜底。
func IsBlockedHost(host string) bool {
	host = strings.TrimSpace(host)
	if host == "" {
		return true
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if ip := net.ParseIP(host); ip != nil {
		return IsBlockedIP(ip)
	}
	lower := strings.ToLower(strings.TrimSuffix(host, "."))
	return lower == "localhost" ||
		strings.HasSuffix(lower, ".local") ||
		strings.HasSuffix(lower, ".internal")
}

// SafeDialControl 是 net.Dialer.Control：address 已是「IP:port」（DNS 已解析），
// 命中内网/保留地址就拒绝连接。错误里带 "ssrf" 便于调用方和测试识别。
func SafeDialControl(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("ssrf: 无法解析拨号地址 %q: %w", address, err)
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return fmt.Errorf("ssrf: 拨号地址不是 IP: %q", host)
	}
	if IsBlockedIP(ip) {
		return fmt.Errorf("ssrf: 拒绝连接内网/保留地址 %s", ip)
	}
	return nil
}

// NewSafeTransport 返回禁用环境代理、带拨号前 SSRF 拦截的 Transport。
//
// Proxy 必须置 nil：否则 HTTP_PROXY 会把请求交给代理，代理侧解析域名，
// 本进程的 Control 就看不到真实目标 IP。
func NewSafeTransport() *http.Transport {
	// 默认 Transport 正常是 *http.Transport；被测试/探针替换时退回一个干净实例，
	// 不因类型断言 panic（安全防护本身不能成为可用性风险）。
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok || base == nil {
		base = &http.Transport{}
	} else {
		base = base.Clone()
	}
	transport := base
	transport.Proxy = nil
	transport.DialContext = (&net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   SafeDialControl,
	}).DialContext
	return transport
}

// NewSafeClient 返回严格禁止内网/保留地址的客户端。
func NewSafeClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: NewSafeTransport()}
}

// NewSubscribeClient 返回订阅抓取用客户端。
//
// 默认与 NewSafeClient 相同；仅当 CONTROLHUB_ALLOW_PRIVATE_SUBSCRIBE=1 时
// 退回普通客户端，允许访问内网自建订阅源。支付回调不得使用本函数。
func NewSubscribeClient(timeout time.Duration) *http.Client {
	if strings.TrimSpace(os.Getenv(allowPrivateSubscribeEnv)) == "1" {
		return &http.Client{Timeout: timeout}
	}
	return NewSafeClient(timeout)
}
