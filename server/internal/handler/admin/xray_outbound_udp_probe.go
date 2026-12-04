package admin

// socks 出站 UDP 能力探测（面板侧执行，不经过 agent）。
//
// 背景：xray 的 socks 出站能否承载 UDP，取决于对端服务端是否实现 SOCKS5
// UDP ASSOCIATE；未探测确认前一律按 TCP-only 处理（protocol.OutboundCarriesUDP），
// 否则被路由进该出站的 UDP 流量会被静默黑洞。这里用一次真实的 SOCKS5 握手 +
// UDP ASSOCIATE + DNS 往返，把结论落进 xray_outbounds 的 udp_support /
// udp_probe_target / udp_probe_at 三列。
//
// 探测算法与网络动作分离：probeSocksUDP 只依赖 udpProbeNet 接口（TCP dial /
// UDP dial），单测注入脚本化连接桩，不真连外网。

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"controlhub-server/internal/protocol"
)

// 探测参数走环境变量（规则：可调参数不硬编码）。
const (
	udpProbeDialTimeoutEnv      = "UDP_PROBE_DIAL_TIMEOUT"      // TCP 连接目标 + 握手超时，默认 8s
	udpProbeRoundTripTimeoutEnv = "UDP_PROBE_ROUNDTRIP_TIMEOUT" // UDP 往返超时，默认 3s
	udpProbeTargetEnv           = "UDP_PROBE_TARGET"            // 往返验证的目标，默认 8.8.8.8:53
	udpProbeQueryNameEnv        = "UDP_PROBE_QUERY_NAME"        // 查询的域名，默认 example.com
)

// udpProbeHTTPNote 是 http 出站的固定结论（内核硬限制，无法绕过）。
const udpProbeHTTPNote = "内核不支持 UDP（不可绕过），无需探测"

// udpProbeConfig 是一次探测的超时与验证目标。
type udpProbeConfig struct {
	DialTimeout      time.Duration
	RoundTripTimeout time.Duration
	ProbeTarget      string // host:port，UDP 往返的目标
	QueryName        string
}

// udpProbeResult 是探测结论：Support=nil 表示不确定（未探测/失效），
// 与 udp_support 列的 SQL NULL 同义。
type udpProbeResult struct {
	Support *bool
	Note    string
}

// udpProbeNet 抽象探测所需的网络动作，单测注入桩实现，不真连外网。
type udpProbeNet interface {
	DialTCP(ctx context.Context, address string, timeout time.Duration) (net.Conn, error)
	DialUDP(ctx context.Context, address string, timeout time.Duration) (net.Conn, error)
}

// newUDPProbeNet 是探测网络层的构造点（测试替换成桩）。
var newUDPProbeNet = func() udpProbeNet { return realUDPProbeNet{} }

// realUDPProbeNet 用系统 socket 直接拨号（面板侧执行，不经过 agent）。
type realUDPProbeNet struct{}

func (realUDPProbeNet) DialTCP(ctx context.Context, address string, timeout time.Duration) (net.Conn, error) {
	return (&net.Dialer{Timeout: timeout}).DialContext(ctx, "tcp", address)
}

func (realUDPProbeNet) DialUDP(ctx context.Context, address string, timeout time.Duration) (net.Conn, error) {
	return (&net.Dialer{Timeout: timeout}).DialContext(ctx, "udp", address)
}

// udpProbeTarget 是一次探测的连接参数（从 socks 出站 settings 解出）。
type udpProbeTarget struct {
	Address  string // host:port
	Host     string
	Port     int
	Username string
	Password string
}

// xrayOutboundUDPProbe 处理 POST /admin-api/nodes/:node/xray-outbounds/:outbound/udp-probe。
//
// 只探测 socks 出站；http 出站返回固定结论（内核不支持 UDP）；其余协议拒绝。
// 网络层失败（连不上 / 认证失败 / 无响应）属于正常探测结论，仍然 HTTP 200 + 结构化 note。
func (d *NodeDomain) xrayOutboundUDPProbe(c *gin.Context) {
	node, ok := d.loadXrayNode(c)
	if !ok {
		return
	}
	ob, ok := d.loadOwnedOutbound(c, node)
	if !ok {
		return
	}

	// http 出站：内核硬限制，探测没有意义，直接给确定性结论（前端也不显示按钮）。
	if ob.Protocol == "http" {
		d.success(c, jo(
			"support", false,
			"note", udpProbeHTTPNote,
			"target", nil,
			"probed_at", nil,
			"config_version", node.ConfigVersion,
		))
		return
	}
	if ob.Protocol != "socks" {
		d.fail(c, "只有 socks 出站需要 UDP 探测", 400)
		return
	}

	target, ok := udpProbeTargetOf(ob.Settings)
	if !ok {
		d.fail(c, "该 socks 出站缺少可连接的服务器地址或端口", 400)
		return
	}
	fingerprint := protocol.OutboundUDPTarget(ob.Settings)
	if fingerprint == "" {
		d.fail(c, "该 socks 出站缺少可连接的服务器地址或端口", 400)
		return
	}

	result := probeSocksUDP(ctxOf(c), target, newUDPProbeNet(), udpProbeConfigFromEnv())

	probedAt := d.now().UTC().Truncate(time.Second)
	if _, err := d.store.UpdateXrayOutbound(ctxOf(c), ob.ID, XrayOutboundInput{
		Tag:            ob.Tag,
		Protocol:       ob.Protocol,
		Settings:       ob.Settings,
		StreamSettings: ob.StreamSettings,
		Remark:         ob.Remark,
		UDPProbeSet:    true,
		UDPSupport:     result.Support,
		UDPProbeTarget: &fingerprint,
		UDPProbeAt:     &probedAt,
	}); err != nil {
		d.failServer(c, "保存 UDP 探测结果", err)
		return
	}

	// 探测结论影响渲染时的 UDP 护栏，必须推进配置版本让节点重拉配置。
	version, err := d.store.BumpConfigVersion(ctxOf(c), node.ID)
	if err != nil {
		d.failServer(c, "递增配置版本", err)
		return
	}

	d.success(c, jo(
		"support", udpBoolValue(result.Support),
		"note", result.Note,
		"target", fingerprint,
		"probed_at", probedAt.Format(time.RFC3339),
		"config_version", version,
	))
}

// udpProbeConfigFromEnv 读取探测参数（非法值回落到默认，不让一个坏环境变量废掉接口）。
func udpProbeConfigFromEnv() udpProbeConfig {
	cfg := udpProbeConfig{
		DialTimeout:      8 * time.Second,
		RoundTripTimeout: 3 * time.Second,
		ProbeTarget:      "8.8.8.8:53",
		QueryName:        "example.com",
	}
	if v := udpProbeEnvDuration(udpProbeDialTimeoutEnv); v > 0 {
		cfg.DialTimeout = v
	}
	if v := udpProbeEnvDuration(udpProbeRoundTripTimeoutEnv); v > 0 {
		cfg.RoundTripTimeout = v
	}
	if v := strings.TrimSpace(os.Getenv(udpProbeTargetEnv)); v != "" {
		if _, _, err := net.SplitHostPort(v); err == nil {
			cfg.ProbeTarget = v
		}
	}
	if v := strings.TrimSpace(os.Getenv(udpProbeQueryNameEnv)); v != "" {
		cfg.QueryName = v
	}
	return cfg
}

func udpProbeEnvDuration(key string) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return 0
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return 0
	}
	return d
}

// udpProbeTargetOf 从 socks 出站 settings 解出 address/port/username/password。
//
// 取值口径与 protocol.OutboundUDPTarget 一致：servers[0].address / port / users[0]。
func udpProbeTargetOf(settings []byte) (udpProbeTarget, bool) {
	parsed, err := parseOrderedJS(settings)
	if err != nil {
		return udpProbeTarget{}, false
	}
	addr := strings.TrimSpace(jsonGetString(parsed, "servers", "0", "address"))
	port := jsonInt(jsonGet(parsed, "servers", "0", "port"))
	if addr == "" || port < 1 || port > 65535 {
		return udpProbeTarget{}, false
	}
	return udpProbeTarget{
		Address:  net.JoinHostPort(addr, strconv.Itoa(int(port))),
		Host:     addr,
		Port:     int(port),
		Username: jsonGetString(parsed, "servers", "0", "users", "0", "user"),
		Password: jsonGetString(parsed, "servers", "0", "users", "0", "pass"),
	}, true
}

// probeSocksUDP 执行任务书规定的六步探测（分类严格，不放宽）。
//
//  1. TCP dial（失败 → nil「连接超时」）
//  2. greeting（0xFF → nil「服务端不接受任何认证方式」）
//  3. 选中 0x02 时做 RFC1929 子协商（失败 → nil「账号密码错误」）
//  4. UDP ASSOCIATE
//  5. REP=0x07 → false；其它非 0 / 超时 / EOF → nil
//  6. 真实 DNS 往返：收到 → true（note 带毫秒）；超时 → false
func probeSocksUDP(ctx context.Context, target udpProbeTarget, network udpProbeNet, cfg udpProbeConfig) udpProbeResult {
	conn, err := network.DialTCP(ctx, target.Address, cfg.DialTimeout)
	if err != nil {
		return udpProbeResult{Note: "连接超时"}
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(cfg.DialTimeout))

	// 2) SOCKS5 greeting：有账号时同时提供 no-auth 与 username/password。
	methods := []byte{0x00}
	if target.Username != "" || target.Password != "" {
		methods = []byte{0x00, 0x02}
	}
	greeting := append([]byte{0x05, byte(len(methods))}, methods...)
	if _, err := conn.Write(greeting); err != nil {
		return udpProbeResult{Note: "无响应"}
	}
	var greetingReply [2]byte
	if _, err := io.ReadFull(conn, greetingReply[:]); err != nil {
		return udpProbeResult{Note: "无响应"}
	}
	if greetingReply[0] != 0x05 {
		return udpProbeResult{Note: fmt.Sprintf("握手响应异常（VER=0x%02X）", greetingReply[0])}
	}
	if greetingReply[1] == 0xFF {
		return udpProbeResult{Note: "服务端不接受任何认证方式"}
	}

	// 3) 选中 username/password 时做 RFC1929 子协商。
	switch greetingReply[1] {
	case 0x00:
		// no-auth，直接继续
	case 0x02:
		if err := socksUserPassAuth(conn, target.Username, target.Password); err != nil {
			return udpProbeResult{Note: "账号密码错误"}
		}
	default:
		return udpProbeResult{Note: fmt.Sprintf("服务端返回了不支持的认证方式（0x%02X）", greetingReply[1])}
	}

	// 4) UDP ASSOCIATE（DST.ADDR/PORT 全 0，由服务端决定中继地址）。
	if _, err := conn.Write([]byte{0x05, 0x03, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}); err != nil {
		return udpProbeResult{Note: "无响应"}
	}

	// 5) 读 4 字节回复头（VER REP RSV ATYP）按 REP 分类。
	var head [4]byte
	if _, err := io.ReadFull(conn, head[:]); err != nil {
		return udpProbeResult{Note: "无响应"}
	}
	if head[0] != 0x05 {
		return udpProbeResult{Note: fmt.Sprintf("ASSOCIATE 响应异常（VER=0x%02X）", head[0])}
	}
	switch head[1] {
	case 0x00:
		// 继续读 BND.ADDR / BND.PORT
	case 0x07:
		return udpProbeResult{Support: udpBoolPtr(false), Note: "服务端未实现 UDP ASSOCIATE（REP=7）"}
	default:
		return udpProbeResult{Note: fmt.Sprintf("REP=%d（不确定）", head[1])}
	}

	relayAddr, err := socksBoundAddress(conn, head[3], tcpPeerHost(conn, target.Host))
	if err != nil {
		return udpProbeResult{Note: "无响应"}
	}

	// 6) 真实往返：发一条 DNS 查询，3s 内收到响应即确认中继可用。
	latency, ok := socksUDPRoundTrip(ctx, network, relayAddr, cfg)
	if !ok {
		return udpProbeResult{Support: udpBoolPtr(false), Note: "ASSOCIATE 被接受但中继不通"}
	}
	return udpProbeResult{
		Support: udpBoolPtr(true),
		Note:    fmt.Sprintf("UDP ASSOCIATE 可用，DNS 往返 %dms", latency.Milliseconds()),
	}
}

// socksUserPassAuth 做 RFC1929 用户名/密码子协商，状态非 0 视为认证失败。
func socksUserPassAuth(conn net.Conn, username, password string) error {
	if len(username) > 255 || len(password) > 255 {
		return fmt.Errorf("凭据过长")
	}
	req := make([]byte, 0, 3+len(username)+len(password))
	req = append(req, 0x01, byte(len(username)))
	req = append(req, username...)
	req = append(req, byte(len(password)))
	req = append(req, password...)
	if _, err := conn.Write(req); err != nil {
		return err
	}
	var reply [2]byte
	if _, err := io.ReadFull(conn, reply[:]); err != nil {
		return err
	}
	if reply[1] != 0x00 {
		return fmt.Errorf("认证失败（status=0x%02X）", reply[1])
	}
	return nil
}

// socksBoundAddress 读 ASSOCIATE 回复里的 BND.ADDR / BND.PORT。
//
// BND.ADDR 为 0.0.0.0 / :: 时按 RFC1928 用「客户端连接服务端时用的地址」。
func socksBoundAddress(conn net.Conn, atyp byte, fallbackHost string) (string, error) {
	var host string
	switch atyp {
	case 0x01:
		var ip [4]byte
		if _, err := io.ReadFull(conn, ip[:]); err != nil {
			return "", err
		}
		host = net.IP(ip[:]).String()
	case 0x04:
		var ip [16]byte
		if _, err := io.ReadFull(conn, ip[:]); err != nil {
			return "", err
		}
		host = net.IP(ip[:]).String()
	case 0x03:
		var length [1]byte
		if _, err := io.ReadFull(conn, length[:]); err != nil {
			return "", err
		}
		name := make([]byte, int(length[0]))
		if _, err := io.ReadFull(conn, name); err != nil {
			return "", err
		}
		host = string(name)
	default:
		return "", fmt.Errorf("不支持的 ATYP=0x%02X", atyp)
	}
	var portRaw [2]byte
	if _, err := io.ReadFull(conn, portRaw[:]); err != nil {
		return "", err
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = fallbackHost
	}
	return net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(portRaw[:])))), nil
}

// tcpPeerHost 取 TCP 连接的对端主机（拿不到时回落到目标地址）。
func tcpPeerHost(conn net.Conn, fallback string) string {
	if addr := conn.RemoteAddr(); addr != nil {
		if host, _, err := net.SplitHostPort(addr.String()); err == nil && host != "" {
			return host
		}
	}
	return fallback
}

// socksUDPRoundTrip 通过 relay 发一条 DNS 查询并等待响应，返回往返耗时。
func socksUDPRoundTrip(ctx context.Context, network udpProbeNet, relayAddr string, cfg udpProbeConfig) (time.Duration, bool) {
	probeHost, probePortRaw, err := net.SplitHostPort(cfg.ProbeTarget)
	if err != nil {
		return 0, false
	}
	probePort, err := strconv.Atoi(probePortRaw)
	if err != nil || probePort < 1 || probePort > 65535 {
		return 0, false
	}

	conn, err := network.DialUDP(ctx, relayAddr, cfg.RoundTripTimeout)
	if err != nil {
		return 0, false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(cfg.RoundTripTimeout))

	queryID, err := udpProbeQueryID()
	if err != nil {
		return 0, false
	}
	datagram, err := buildSocksUDPDatagram(probeHost, probePort, buildDNSQuery(queryID, cfg.QueryName))
	if err != nil {
		return 0, false
	}

	start := time.Now()
	if _, err := conn.Write(datagram); err != nil {
		return 0, false
	}
	buf := make([]byte, 2048)
	n, err := conn.Read(buf)
	if err != nil {
		return 0, false
	}
	payload, ok := parseSocksUDPDatagram(buf[:n])
	if !ok {
		return 0, false
	}
	if !isDNSResponse(payload, queryID) {
		return 0, false
	}
	return time.Since(start), true
}

// buildSocksUDPDatagram 按 RFC1928 封装一条 UDP 数据报（RSV FRAG ATYP ADDR PORT payload）。
func buildSocksUDPDatagram(host string, port int, payload []byte) ([]byte, error) {
	ip := net.ParseIP(host).To4()
	if ip == nil {
		if ip6 := net.ParseIP(host); ip6 != nil {
			out := []byte{0x00, 0x00, 0x00, 0x04}
			out = append(out, ip6.To16()...)
			out = binary.BigEndian.AppendUint16(out, uint16(port))
			return append(out, payload...), nil
		}
		if len(host) == 0 || len(host) > 255 {
			return nil, fmt.Errorf("非法目标主机")
		}
		out := []byte{0x00, 0x00, 0x00, 0x03, byte(len(host))}
		out = append(out, host...)
		out = binary.BigEndian.AppendUint16(out, uint16(port))
		return append(out, payload...), nil
	}
	out := []byte{0x00, 0x00, 0x00, 0x01}
	out = append(out, ip...)
	out = binary.BigEndian.AppendUint16(out, uint16(port))
	return append(out, payload...), nil
}

// parseSocksUDPDatagram 解出 UDP 响应头里的净荷（FRAG != 0 的响应无法拼接，按不可用处理）。
func parseSocksUDPDatagram(datagram []byte) ([]byte, bool) {
	if len(datagram) < 4 {
		return nil, false
	}
	if datagram[2] != 0x00 { // FRAG
		return nil, false
	}
	offset := 4
	switch datagram[3] {
	case 0x01:
		offset += 4
	case 0x04:
		offset += 16
	case 0x03:
		if len(datagram) < offset+1 {
			return nil, false
		}
		offset += 1 + int(datagram[offset])
	default:
		return nil, false
	}
	offset += 2 // PORT
	if offset > len(datagram) {
		return nil, false
	}
	return datagram[offset:], true
}

// buildDNSQuery 构造一条 A 记录查询（标准报文头 + 单问题段）。
func buildDNSQuery(id uint16, name string) []byte {
	out := make([]byte, 12)
	binary.BigEndian.PutUint16(out[0:2], id)
	binary.BigEndian.PutUint16(out[2:4], 0x0100) // 标准查询，RD=1
	binary.BigEndian.PutUint16(out[4:6], 1)      // QDCOUNT
	for _, label := range strings.Split(strings.TrimSuffix(name, "."), ".") {
		if len(label) == 0 || len(label) > 63 {
			continue
		}
		out = append(out, byte(len(label)))
		out = append(out, label...)
	}
	out = append(out, 0x00)       // QNAME 结束
	out = append(out, 0x00, 0x01) // QTYPE=A
	out = append(out, 0x00, 0x01) // QCLASS=IN
	return out
}

// isDNSResponse 校验响应 ID 与 QR 位，确认是本次查询的应答而不是杂包。
func isDNSResponse(payload []byte, id uint16) bool {
	return len(payload) >= 12 && binary.BigEndian.Uint16(payload[0:2]) == id && payload[2]&0x80 != 0
}

func udpProbeQueryID() (uint16, error) {
	var raw [2]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint16(raw[:]), nil
}

func udpBoolPtr(v bool) *bool { return &v }

// udpBoolValue 把 *bool 原样转成 JSON 值（nil → null）。
func udpBoolValue(v *bool) any {
	if v == nil {
		return nil
	}
	return *v
}

// currentUDPTarget 返回 socks 出站当前的目标指纹（非 socks / 解析不出 → nil）。
// 出站列表用它配合 udp_probe_target 判断探测结论是否已失效。
func currentUDPTarget(ob *XrayOutboundRecord) *string {
	if ob.Protocol != "socks" {
		return nil
	}
	target := protocol.OutboundUDPTarget(ob.Settings)
	if target == "" {
		return nil
	}
	return &target
}
