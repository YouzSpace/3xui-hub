package subscription

import (
	"hash/crc32"
	"net"
	"strings"

	"controlhub-server/internal/protocol/shadowsocks/ss2022"
)

// 逐条复刻 app/Drivers/Xray/XrayConfigService.php 的「订阅链接」段：
//
//	subscriptionUris() / vlessUri() / vmessUri() / trojanUri() / ssUri()
//	inboundLabel() / serverNameFor() / hostOf() / sameSite() / flowApplies()
//
// 与 3x-ui 节点的区别：xray 节点的链接由面板本地拼（零 HTTP），端口/参数全来自
// xray_inbounds 的结构化字段。

// flow 是 VLESS+Reality 的传输流控（v26 校验要求该值）。
const xrayFlow = "xtls-rprx-vision"

// reality 默认 dest / SNI（dest 不能用 TLS 记录 >8192 字节的站）。
const (
	xrayDefaultDest = "www.cloudflare.com:443"
	xrayDefaultSNI  = "www.cloudflare.com"
)

// xrayDefaultVersion 是 nodes.driver_config 缺 xray_version 时的内核版本
// （与 driver/xray 的 Version() 同口径）。
const xrayDefaultVersion = "v26.3.27"

// minMLKEMVersion 是 REALITY 要求 ClientHello 带 X25519MLKEM768 的内核版本门槛。
//
// Xray-core ≥ 26.9.8 时，ClientHello 不带 X25519MLKEM768（且排在 X25519 之前）
// 的握手会被静默转到 fallback —— 表现为「能连但打不开网站」。老内核不认这个组，
// 无条件下发会打断它们的握手，所以只在服务端版本够时输出。
const minMLKEMVersion = "26.9.8"

// XrayInboundURI 生成「该用户在该入站上」的分享链接（协议不支持时返回空串）。
//
// 导出给 driver/xray.SubscriptionURIs 复用（2026-11-22 合并：订阅链接唯一真相源）。
func XrayInboundURI(node Node, inbound XrayInbound, user *User, host string) string {
	return xrayInboundURI(node, inbound, user, host, false)
}

// xrayInboundURI 是带客户端兼容开关的内部实现：shadowrocket 为 true 时仅
// SS-2022 的 userinfo 改用 Shadowrocket 认得的 base64url 形式，其它协议与默认
// 路径保持逐字节不变。
func xrayInboundURI(node Node, inbound XrayInbound, user *User, host string, shadowrocket bool) string {
	switch inbound.Protocol {
	case "vless":
		return xrayVlessURI(node, inbound, user, host)
	case "vmess":
		return xrayVmessURI(node, inbound, user, host)
	case "trojan":
		return xrayTrojanURI(node, inbound, user, host)
	case "shadowsocks":
		// SS-2022 多用户时链接按用户生成（每用户 PSK 不同），单凭据时同协议用户共用
		return xraySSURI(node, inbound, user, host, shadowrocket)
	case "hysteria":
		return xrayHysteriaURI(node, inbound, user, host)
	default:
		return ""
	}
}

// inboundLabel 对应 inboundLabel()：节点名-tag；填了 remark 就用 remark 替换 tag 段。
func inboundLabel(node Node, inbound XrayInbound) string {
	remark := phpTrim(inbound.Remark)
	if remark != "" {
		return node.Name + "-" + remark
	}
	return node.Name + "-" + inbound.Tag
}

// subscriptionPort 选出该入站链接该用哪个端口。
//
// client_port（对外端口，入口网关映射端口 / CDN 前置端口）非 0 时用它；
// 否则用入站自己的 port —— NULL / 0 = 升级前行为，逐字节不变。
//
// 为什么单独抽一个函数：链接的端口出现在 5 个协议分支里（vless / vmess / trojan /
// hysteria / ss），任何一处漏改都会产出「地址是入口机、端口是落地机」的死链接。
func subscriptionPort(inbound XrayInbound) int64 {
	if inbound.ClientPort > 0 && inbound.ClientPort <= 65535 {
		return inbound.ClientPort
	}
	return inbound.Port
}

// flowApplies 对应 flowApplies()：flow（xtls-rprx-vision）仅适用于 vless + tcp + reality/tls。
func flowApplies(inbound XrayInbound) bool {
	if inbound.Protocol != "vless" {
		return false
	}
	stream := decodeJSONAny(inbound.StreamSettings)
	network := phpString(jsonField(stream, "network"))
	if network == "" {
		network = "tcp"
	}
	security := phpString(jsonField(stream, "security"))
	if security == "" {
		security = "none"
	}
	return network == "tcp" && (security == "reality" || security == "tls")
}

// nodeSupportsMLKEM 判断节点的 xray 内核版本是否 ≥ minMLKEMVersion。
//
// 版本来源：nodes.driver_config 的 xray_version（缺省 v26.3.27）。
// 解析不了/版本低于门槛一律 false：老内核会被 ML-KEM 打断，宁可不给。
func nodeSupportsMLKEM(node Node) bool {
	return versionAtLeast(node.XrayVersion(), minMLKEMVersion)
}

// XrayVersion 取节点 driver_config.xray_version（缺省 v26.3.27）。
//
// 与 driver/xray.Driver.Version() 同口径；坏 JSON / 键不存在都回落缺省值。
func (n Node) XrayVersion() string {
	if v := phpTrim(jsonFieldString(decodeJSONAny(n.DriverConfig), "xray_version")); v != "" {
		return v
	}
	return xrayDefaultVersion
}

// versionAtLeast 比较点分版本：have ≥ need 时返回 true。
//
// 忽略前导 v 与 -beta/+build 等后缀（只比前三段数字）。解析不了返回 false ——
// 无法确认版本时不下发任何依赖新内核的参数，保守优先。
func versionAtLeast(have, need string) bool {
	h, ok := parseVersionTriple(have)
	if !ok {
		return false
	}
	n, ok := parseVersionTriple(need)
	if !ok {
		return false
	}
	for i := 0; i < len(h); i++ {
		if h[i] != n[i] {
			return h[i] > n[i]
		}
	}
	return true
}

// parseVersionTriple 把 "v26.9.8" / "26.9.8-beta1" / "26.9.8+build" 解成三段数字。
// 缺段按 0 补（"26.9" → 26.9.0）；任何一段不是数字都判定为解析失败。
func parseVersionTriple(raw string) ([3]int64, bool) {
	out := [3]int64{}
	s := phpTrim(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	// 丢掉 -beta / +build 这类后缀：版本比较只关心前三个数字段。
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return out, false
	}
	parts := strings.Split(s, ".")
	if len(parts) > 3 {
		parts = parts[:3]
	}
	for i, part := range parts {
		if part == "" || len(part) > 9 || !isAllDigitsASCII(part) {
			return out, false
		}
		out[i] = parseIntPrefix(part)
	}
	return out, true
}

func xrayVlessURI(node Node, inbound XrayInbound, user *User, host string) string {
	stream := decodeJSONAny(inbound.StreamSettings)
	security := phpString(jsonField(stream, "security"))
	if security == "" {
		security = "none"
	}
	network := phpString(jsonField(stream, "network"))
	if network == "" {
		network = "tcp"
	}

	query := "type=" + network + "&security=" + security

	switch security {
	case "reality":
		public := jsonFieldMap(stream, "realitySettings")
		client := jsonFieldMap(public, "settings")
		// uTLS 指纹：入站未指定则回落 chrome（历史行为）
		fp := phpTrim(jsonFieldString(client, "fingerprint"))
		if fp == "" {
			fp = "chrome"
		}
		query += "&fp=" + rawurlencode(fp)

		// dest 传进去：分派池只用同一站点的 SNI（issue #57），坏 SNI 永不分给用户
		sni := serverNameFor(
			jsonFieldSlice(public, "serverNames"),
			user.ID,
			jsonFieldString(public, "dest"),
		)
		query += "&sni=" + rawurlencode(sni) + "&pbk=" + rawurlencode(jsonFieldString(public, "publicKey"))

		if sid := firstString(jsonFieldSlice(public, "shortIds")); sid != "" {
			query += "&sid=" + rawurlencode(sid)
		}
		// spiderX：客户端段优先，兼容旧写法落在 realitySettings 顶层
		spx := jsonFieldString(client, "spiderX")
		if spx == "" {
			spx = jsonFieldString(public, "spiderX")
		}
		if spx != "" {
			query += "&spx=" + rawurlencode(spx)
		}
		// 后量子校验（pqv）
		if pqv := phpTrim(jsonFieldString(client, "mldsa65Verify")); pqv != "" {
			query += "&pqv=" + rawurlencode(pqv)
		}
		// X25519MLKEM768：只有服务端内核 ≥ 26.9.8 才下发（issue #152）。
		// mihomo 的 support-x25519mlkem768 默认 false，必须由订阅显式打开；
		// 老内核不认这个组，下发了反而打断握手 —— 版本拿不到就不输出（保守）。
		if nodeSupportsMLKEM(node) {
			query += "&support-x25519mlkem768=true"
		}
	case "tls":
		tls := jsonFieldMap(stream, "tlsSettings")
		sni := jsonFieldString(tls, "serverName")
		if sni == "" {
			sni = host
		}
		query += "&fp=chrome&sni=" + rawurlencode(sni)
		// alpn：入站显式配置了才下发（存量入站没有 alpn 键 → 链接逐字节不变）。
		// 空数组 = 管理员显式清空（不限制）→ 不带 alpn 参数，客户端按自己的默认协商。
		// 保守口径：只下发合法枚举值，坏值（手工改库）不下发。
		if alpn := tlsALPNForLink(tls); len(alpn) > 0 {
			query += "&alpn=" + rawurlencode(strings.Join(alpn, ","))
		}
		// ECH 配置列表（domain+DoH URL 动态格式）：管理员配了才带，客户端据此
		// 动态查询最新 ECH 密钥（CF 轮换也不怕）。留空不带 —— 不是所有客户端都认。
		if ech := phpTrim(jsonFieldString(jsonFieldMap(tls, "settings"), "echConfigList")); ech != "" {
			query += "&ech=" + rawurlencode(ech)
		}
	default:
		query += "&fp=chrome"
	}

	query += xrayTransportQuery(network, stream)

	// VLESS Encryption：客户端 encryption 值来自入站 settings 顶层（3x-ui 同款）。
	// 只有真的启用（非空、非 none）才写进链接，老入站链接保持逐字节不变。
	settings := decodeJSONAny(inbound.Settings)
	if enc := strings.TrimSpace(jsonFieldString(settings, "encryption")); enc != "" && enc != "none" {
		query += "&encryption=" + rawurlencode(enc)
	}

	// flow 统一在这里追加：vless + tcp + reality/tls 都要（见 flowApplies）。
	// 节点侧渲染（nodeapi/render.go 的 streamAllowsFlow）给这些入站的每个 client 都写了
	// flow=xtls-rprx-vision；链接缺 flow 就是「服务端要求 vision、客户端没开」——握手被拒，
	// 节点整条连不上。此前只有 reality 分支加，tcp+TLS 的入站因此一直拿不到 flow。
	if flowApplies(inbound) {
		query += "&flow=" + xrayFlow
	}

	return "vless://" + user.UUID + "@" + xrayURIHostPort(host, subscriptionPort(inbound)) +
		"?" + query + "#" + rawurlencode(inboundLabel(node, inbound))
}

// tlsALPNForLink 从 tlsSettings 提取链接用的 alpn 列表：只保留合法枚举
// （h3 / h2 / http/1.1），坏值静默过滤；空数组或缺失 → nil（链接不带 alpn）。
var tlsLinkALPNAllowed = map[string]bool{"h3": true, "h2": true, "http/1.1": true}

func tlsALPNForLink(tls phpMap) []string {
	out := []string{}
	for _, v := range jsonFieldSlice(tls, "alpn") {
		s := phpTrim(phpString(v))
		if tlsLinkALPNAllowed[s] {
			out = append(out, s)
		}
	}
	return out
}

// xrayTransportQuery 是「传输层参数」的唯一实现（vless / trojan 共用；vmess 走分享 JSON，单独拼）。
//
// 入站表单里每种传输都有对应字段，节点侧渲染（internal/protocol/transport/*）把它们写进
// streamSettings；订阅链接必须一个不落地带出来，否则客户端按默认值建流：
//   - ws：path + host；httpupgrade：path + host；
//   - grpc：serviceName（服务端配了非空、链接缺 → 必然握手失败）；
//   - xhttp：path/host/mode + extra / x_padding_bytes（与出站链接同源）；
//   - tcp：headerType=http + path + host（HTTP 伪装）。
//
// 返回串以 & 开头；网络没有传输参数时返回空串。
func xrayTransportQuery(network string, stream any) string {
	query := ""
	switch network {
	case "ws":
		query += "&path=" + rawurlencode(coalesceString(jsonField(stream, "wsSettings", "path"), "/"))
		if h := jsonFieldString(stream, "wsSettings", "host"); h != "" {
			query += "&host=" + rawurlencode(h)
		}
	case "httpupgrade":
		query += "&path=" + rawurlencode(coalesceString(jsonField(stream, "httpupgradeSettings", "path"), "/"))
		if h := jsonFieldString(stream, "httpupgradeSettings", "host"); h != "" {
			query += "&host=" + rawurlencode(h)
		}
	case "grpc":
		// v2ray/xray 链接约定：grpc 的 serviceName 走 serviceName 参数。
		// 缺了它，客户端会用空 serviceName 建 stream，服务端配了非空就必然握手失败。
		if sn := jsonFieldString(stream, "grpcSettings", "serviceName"); sn != "" {
			query += "&serviceName=" + rawurlencode(sn)
		}
	case "xhttp":
		// 与出站链接生成器同源：xhttp 参数（含高级字段 extra / x_padding_bytes）
		query += xhttpQuery(jsonFieldMap(stream, "xhttpSettings"))
	case "tcp":
		if jsonFieldString(stream, "tcpSettings", "header", "type") == "http" {
			// TCP header 伪装（与 3x-ui 订阅口径一致：request.path + Host，response 优先）
			// PHP: $header['request']['path'][0] ?? '/'（值为空串时用空串，不回落 '/'）
			reqPath, okPath := firstStringOK(jsonFieldSlice(stream, "tcpSettings", "header", "request", "path"))
			if !okPath {
				reqPath = "/"
			}
			query += "&headerType=http&path=" + rawurlencode(reqPath)
			// PHP：$header['response']['headers']['Host'][0] ?? $header['request']['headers']['Host'][0] ?? ''
			// 注意这里是 `??`（键不存在/值为 null 才回落），空串**不会**触发回落。
			headerHost, ok := firstStringOK(jsonFieldSlice(stream, "tcpSettings", "header", "response", "headers", "Host"))
			if !ok {
				headerHost, _ = firstStringOK(jsonFieldSlice(stream, "tcpSettings", "header", "request", "headers", "Host"))
			}
			if headerHost != "" {
				query += "&host=" + rawurlencode(headerHost)
			}
		}
	}
	return query
}

func xrayVmessURI(node Node, inbound XrayInbound, user *User, host string) string {
	stream := decodeJSONAny(inbound.StreamSettings)
	network := phpString(jsonField(stream, "network"))
	if network == "" {
		network = "tcp"
	}
	security := phpString(jsonField(stream, "security"))
	if security == "" {
		security = "none"
	}
	wsHost := jsonFieldString(stream, "wsSettings", "host")
	wsPath := jsonFieldString(stream, "wsSettings", "path")
	// vmess 分享 JSON 的 "type" 表示 tcp 伪装方式；grpc 的 serviceName 放在 path；
	// xhttp / httpupgrade 没有独立段，path + host 照样落这两个键（否则客户端按默认 `/` 建流）。
	vmType := "none"
	switch network {
	case "grpc":
		wsPath = jsonFieldString(stream, "grpcSettings", "serviceName")
	case "xhttp":
		wsPath = coalesceString(jsonField(stream, "xhttpSettings", "path"), "/")
		wsHost = jsonFieldString(stream, "xhttpSettings", "host")
	case "httpupgrade":
		wsPath = coalesceString(jsonField(stream, "httpupgradeSettings", "path"), "/")
		wsHost = jsonFieldString(stream, "httpupgradeSettings", "host")
	case "tcp":
		if jsonFieldString(stream, "tcpSettings", "header", "type") == "http" {
			vmType = "http"
			headerHost, _ := firstStringOK(jsonFieldSlice(stream, "tcpSettings", "header", "request", "headers", "Host"))
			reqPath, okPath := firstStringOK(jsonFieldSlice(stream, "tcpSettings", "header", "request", "path"))
			if !okPath {
				reqPath = "/"
			}
			if headerHost != "" {
				wsHost = headerHost
			}
			wsPath = reqPath
		}
	}

	tls, sni := "", ""
	if security == "tls" {
		tls = "tls"
		sni = jsonFieldString(stream, "tlsSettings", "serverName")
		if sni == "" {
			sni = host
		}
	}

	payload := obj(
		"v", "2",
		"ps", inboundLabel(node, inbound),
		"add", host,
		"port", itoa(subscriptionPort(inbound)),
		"id", user.UUID,
		"aid", "0",
		"scy", "auto",
		"net", network,
		"type", vmType,
		"host", wsHost,
		"path", wsPath,
		"tls", tls,
		"sni", sni,
	)

	return "vmess://" + b64encode([]byte(jsonCompactUnicode(payload)))
}

func xrayTrojanURI(node Node, inbound XrayInbound, user *User, host string) string {
	stream := decodeJSONAny(inbound.StreamSettings)
	network := phpString(jsonField(stream, "network"))
	if network == "" {
		network = "tcp"
	}
	security := phpString(jsonField(stream, "security"))
	if security == "" {
		security = "none"
	}

	sec := "none"
	sni := ""
	if security == "tls" {
		sec = "tls"
		sni = jsonFieldString(stream, "tlsSettings", "serverName")
		if sni == "" {
			sni = host
		}
	}
	query := "security=" + sec + "&type=" + network
	if sni != "" {
		query += "&sni=" + rawurlencode(sni)
	}
	// trojan 的传输参数与 vless 同源：ws / httpupgrade / grpc / xhttp / tcp 伪装都要带。
	// 只写 type 会让客户端按默认 path、空 serviceName 建流，服务端配了就必然握手失败。
	query += xrayTransportQuery(network, stream)

	return "trojan://" + user.UUID + "@" + xrayURIHostPort(host, subscriptionPort(inbound)) +
		"?" + query + "#" + rawurlencode(inboundLabel(node, inbound))
}

// xrayHysteriaURI 生成 Hysteria2 分享链接：
//
//	hysteria2://<auth>@host:port/?sni=..&security=tls&mport=A-B#备注
//
// auth 是用户 UUID（= clientsFor 注入的 `auth`），明文下发（hy2 userinfo 本来就是明文，
// 3x-ui 的 base64 写法是为了兼容老客户端，解析侧两种都认）。
// 跳跃区间来自 streamSettings.finalmask.quicParams.udpHop.ports（面板 hy_hop_ports 的落点），
// 用 mport 下发；没配就整条参数不出现。
func xrayHysteriaURI(node Node, inbound XrayInbound, user *User, host string) string {
	stream := decodeJSONAny(inbound.StreamSettings)
	sni := jsonFieldString(stream, "tlsSettings", "serverName")
	if sni == "" {
		sni = host
	}

	query := "sni=" + rawurlencode(sni) + "&security=tls"
	if ports := xrayHopPorts(stream); ports != "" {
		query += "&mport=" + rawurlencode(ports)
	}
	// salamander 混淆（issue #94）：密码是入站级单凭据（同协议用户共用），库里存密文，
	// XrayInbounds 已解出明文挂到 inbound.SalamanderPassword。
	// 有密码才写 obfs；没配就整条键不出现（客户端按默认「不混淆」走）。
	// 值原样编码不 trim：写库时已 trim 过，这里再动一个字符就跟服务端密码对不上。
	if password := inbound.SalamanderPassword; strings.TrimSpace(password) != "" {
		query += "&obfs=salamander&obfs-password=" + rawurlencode(password)
	}

	return "hysteria2://" + user.UUID + "@" + xrayURIHostPort(host, subscriptionPort(inbound)) +
		"/?" + query + "#" + rawurlencode(inboundLabel(node, inbound))
}

// xrayHopPorts 读端口跳跃区间：finalmask.quicParams.udpHop.ports（没有则看 hysteriaSettings）。
func xrayHopPorts(stream any) string {
	if ports := phpTrim(jsonFieldString(stream, "finalmask", "quicParams", "udpHop", "ports")); ports != "" {
		return ports
	}
	return phpTrim(jsonFieldString(stream, "hysteriaSettings", "udpHop", "ports"))
}

// xraySSURI 生成 Shadowsocks 链接（SIP002）。
//
// 单凭据（传统 AEAD）：密码在入站侧，同协议用户共用同一链接，base64(method:password)。
// SS-2022 多用户：每用户一条，userinfo 是明文 method:服务端PSK:用户PSK（SIP022；
// 本机实测只给用户 PSK 客户端握不上手）。
// Shadowrocket 不解 SIP022 userinfo 里的百分号转义，此时改用它认得的 base64url
// 形态（ss2022.UserInfoForShadowrocket），其它格式仍走标准 UserInfo。
func xraySSURI(node Node, inbound XrayInbound, user *User, host string, shadowrocket bool) string {
	settings := decodeJSONAny(inbound.Settings)
	method := jsonFieldString(settings, "method")
	if method == "" {
		method = "aes-256-gcm"
	}
	password := jsonFieldString(settings, "password")

	clientPSK := ""
	if user != nil {
		clientPSK = ss2022.ClientKey(method, user.UUID)
	}
	userInfo := func(psk string) string {
		if shadowrocket {
			return ss2022.UserInfoForShadowrocket(method, password, psk)
		}
		return ss2022.UserInfo(method, password, psk)
	}
	if clientPSK == "" || password == "" {
		return "ss://" + userInfo("") + "@" + xrayURIHostPort(host, subscriptionPort(inbound)) +
			"#" + rawurlencode(inboundLabel(node, inbound))
	}
	return "ss://" + userInfo(clientPSK) + "@" + xrayURIHostPort(host, subscriptionPort(inbound)) +
		"#" + rawurlencode(inboundLabel(node, inbound))
}

// xrayURIHostPort 拼链接里的「host:port」：域名/IPv4 与 "host:port" 逐字节一致，
// IPv6 字面量补方括号（否则 "@2602:fa4f::1:443" 会把末段当端口）。
func xrayURIHostPort(host string, port int64) string {
	return net.JoinHostPort(host, itoa(port))
}

// serverNameFor 对应 serverNameFor()：按用户 id 从同一站点的 serverNames 里稳定选一个。
func serverNameFor(serverNames []any, userID int64, dest string) string {
	names := make([]string, 0, len(serverNames))
	for _, raw := range serverNames {
		if s, ok := raw.(string); ok {
			if trimmed := phpTrim(s); trimmed != "" {
				names = append(names, trimmed)
			}
		}
	}
	if len(names) == 0 {
		return xrayDefaultSNI
	}

	if host := hostOf(dest); host != "" {
		usable := make([]string, 0, len(names))
		for _, name := range names {
			if sameSite(name, host) {
				usable = append(usable, name)
			}
		}
		if len(usable) > 0 {
			names = usable
		}
	}

	idx := int(crc32.ChecksumIEEE([]byte(itoa(userID)))) % len(names)
	return names[idx]
}

// hostOf 对应 XrayConfigService::hostOf()：dest 串 → 主机名。
// 支持 "host:443"、"host"、"[2001:db8::1]:443"、"[2001:db8::1]"，解析不出返回空串。
func hostOf(dest string) string {
	dest = phpTrim(dest)
	if dest == "" {
		return ""
	}
	if strings.HasPrefix(dest, "[") {
		end := strings.IndexByte(dest, ']')
		if end < 0 {
			return ""
		}
		return asciiLower(dest[1:end])
	}
	if i := strings.LastIndex(dest, ":"); i >= 0 {
		tail := dest[i+1:]
		if isAllDigitsASCII(tail) {
			dest = dest[:i]
		}
	}
	return asciiLower(phpTrimSet(dest, " \t\n\r\x00\x0B."))
}

// secondLevelSuffixes 是常见两级公共后缀（与 PHP 侧同一张表）。
var secondLevelSuffixes = map[string]bool{
	"co.uk": true, "org.uk": true, "ac.uk": true, "gov.uk": true,
	"co.jp": true, "ne.jp": true, "or.jp": true, "ac.jp": true,
	"com.cn": true, "net.cn": true, "org.cn": true, "gov.cn": true, "edu.cn": true,
	"com.hk": true, "com.tw": true, "com.sg": true, "com.au": true,
	"co.kr": true, "co.nz": true, "com.br": true,
}

// sameSite 对应 sameSite()：相等 / 互为父域 / 同属一个注册域。
func sameSite(a, b string) bool {
	a = asciiLower(phpTrimSet(a, " \t\n\r\x00\x0B."))
	b = asciiLower(phpTrimSet(b, " \t\n\r\x00\x0B."))

	if a == "" || b == "" || strings.Contains(a, "*") || strings.Contains(b, "*") {
		return false
	}
	if a == b {
		return true
	}
	if isIPLiteral(a) || isIPLiteral(b) {
		return false
	}
	if strings.HasSuffix(a, "."+b) || strings.HasSuffix(b, "."+a) {
		return true
	}
	return registeredDomain(a) == registeredDomain(b)
}

// isIPLiteral 近似 PHP 的 filter_var($s, FILTER_VALIDATE_IP)（订阅链路只需要 v4/v6 字面量判定）。
func isIPLiteral(s string) bool {
	if !strings.Contains(s, ".") && !strings.Contains(s, ":") {
		return false
	}
	return isIPv4Literal(s) || isIPv6Literal(s)
}

func isIPv4Literal(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 4 {
		return false
	}
	for _, part := range parts {
		if part == "" || len(part) > 3 || !isAllDigitsASCII(part) {
			return false
		}
		if parseIntPrefix(part) > 255 {
			return false
		}
	}
	return true
}

func isIPv6Literal(s string) bool {
	// 只需要「像 IPv6」：必须含 ':'、只由十六进制/冒号/点组成、冒号数量合理。
	if !strings.Contains(s, ":") {
		return false
	}
	colons := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ':':
			colons++
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F', c == '.':
		default:
			return false
		}
	}
	return colons >= 2
}

// registeredDomain 对应 registeredDomain()：取注册域；取不出时返回原串。
func registeredDomain(host string) string {
	parts := strings.Split(host, ".")
	if len(parts) <= 2 {
		return host
	}
	tail2 := strings.Join(parts[len(parts)-2:], ".")
	if secondLevelSuffixes[tail2] {
		return strings.Join(parts[len(parts)-3:], ".")
	}
	return tail2
}

// xhttpQuery 对应 OutboundLinkGenerator::xhttpQuery()（与 3x-ui 的双编码对齐）。
//
// path/host/mode 之外的高级字段（如 xPaddingBytes）编码为：
//   - extra=<urlencoded-json>：xray-core 系客户端读取的完整 blob
//   - x_padding_bytes=<range>：sing-box 系客户端的 flat 参数
//
// 无高级字段时两者都不产出，老配置链接字节不变。
func xhttpQuery(xhttp phpMap) string {
	query := "&path=" + rawurlencode(coalesceString(jsonField(xhttp, "path"), "/"))
	if host := jsonFieldString(xhttp, "host"); host != "" {
		query += "&host=" + rawurlencode(host)
	}
	if mode := jsonFieldString(xhttp, "mode"); mode != "" {
		query += "&mode=" + rawurlencode(mode)
	}

	// extra 白名单（与 3x-ui sub/service.go buildXhttpExtra 对齐）：只带双向字段。
	// 服务端专属字段不进链接；等于内核默认的 sc* 值剔除（scMinPostsIntervalMs=30 是已知 DPI 指纹）。
	ext := phpMap{}
	padding := phpTrim(jsonFieldString(xhttp, "xPaddingBytes"))
	if padding != "" {
		ext.set("xPaddingBytes", padding)
	}
	if phpBool(jsonField(xhttp, "xPaddingObfsMode")) {
		ext.set("xPaddingObfsMode", true)
		for _, field := range []string{"xPaddingKey", "xPaddingHeader", "xPaddingPlacement", "xPaddingMethod"} {
			if v := phpTrim(jsonFieldString(xhttp, field)); v != "" {
				ext.set(field, v)
			}
		}
	}
	coreDefaults := map[string]string{
		"scMaxEachPostBytes":   "1000000",
		"scMinPostsIntervalMs": "30",
	}
	for _, field := range []string{
		"uplinkHTTPMethod", "sessionIDPlacement", "sessionIDKey", "sessionIDTable",
		"sessionIDLength", "seqPlacement", "seqKey", "uplinkDataPlacement", "uplinkDataKey",
		"scMaxEachPostBytes", "scMinPostsIntervalMs",
	} {
		v := phpTrim(jsonFieldString(xhttp, field))
		if v == "" || v == coreDefaults[field] {
			continue
		}
		ext.set(field, v)
	}
	if phpBool(jsonField(xhttp, "uplinkChunkSize")) {
		ext.set("uplinkChunkSize", jsonNumber(itoa(phpInt(jsonField(xhttp, "uplinkChunkSize")))))
	}
	if phpBool(jsonField(xhttp, "noGRPCHeader")) {
		ext.set("noGRPCHeader", true)
	}
	if len(ext) > 0 {
		query += "&extra=" + rawurlencode(jsonCompactUnicode(ext))
	}
	if padding != "" {
		query += "&x_padding_bytes=" + rawurlencode(padding)
	}

	return query
}

// coalesceString 对应 PHP 的 `$x ?? 'default'`：键不存在 / 值为 null 才回落，
// 空串是**有效值**（PHP 的 `??` 不是 `?:`，这个区别直接影响链接字节）。
func coalesceString(v any, def string) string {
	switch t := v.(type) {
	case nil:
		return def
	case string:
		return t
	case phpMap, []any:
		// PHP 里对数组做字符串拼接会得到 "Array"（并告警），链接里不会出现这种配置；
		// 保守回落到默认值，避免产出 "Array" 这种脏参数。
		return def
	default:
		return phpString(t)
	}
}

// firstString 取数组第一个元素的中转文本（PHP 的 (string)($arr[0] ?? ”)）。
func firstString(items []any, def ...string) string {
	s, ok := firstStringOK(items)
	if !ok || s == "" {
		if len(def) > 0 {
			return def[0]
		}
		return ""
	}
	return s
}

// firstStringOK 严格对应 PHP 的 `$arr[0] ?? null` 判定：
// 数组为空或元素不是字符串时返回 ("", false)，**空串本身是有效值**。
func firstStringOK(items []any) (string, bool) {
	if len(items) == 0 {
		return "", false
	}
	if s, ok := items[0].(string); ok {
		return s, true
	}
	return "", false
}
