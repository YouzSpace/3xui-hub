// Package clientmatrix 集中回答两个问题：
//
//  1. 某个订阅客户端能不能忠实表达这个节点（Supports）；
//  2. 一组客户端共同能吃哪些协议 / 传输（ProtocolsFor / TransportsFor）。
//
// 为什么要有这个包：这套判断升级前散在 parse.go 的 5 个 if 里（Clash 两处、sing-box 三处），
// 加一个传输或改一个客户端行为要同时改多处，而且难免只改一边 —— 于是同一台机器在
// Clash 里能出现、在 sing-box 里静默消失，用户和运维都看不到原因。
//
// 边界（刻意收窄）：
//   - 只管「客户端类型」这一层（Xray 裸内核 / Clash 系 / sing-box）。**不猜内核版本** ——
//     UA 拿不到 mihomo 是 1.18 还是 1.19，按版本分支只会得到更隐蔽的错。
//   - 不定义协议词汇。协议/传输/安全的真源是 server/internal/protocol，这里只读特征、
//     回答「行不行」，避免形成两套标准。
//   - 判定表只列「明确不支持」的例外，没命中即支持：将来新增协议默认放行，不会因为
//     忘加规则而静默丢掉新协议。能力表（capabilities）则是给面板做下拉联动用的正列表。
package clientmatrix

import (
	"strconv"
	"strings"
)

// Client 订阅目标客户端。
//
// 四个取值与订阅格式一一对应：base64 → Xray，clash → Clash，singbox → SingBox，surge → Surge。
// 入站的 client_targets 存的就是这些值；为空 = 不限制（三个都发，即「公共组」）。
type Client string

const (
	Xray    Client = "xray"
	Clash   Client = "clash"
	SingBox Client = "singbox"
	Surge   Client = "surge"
)

// AllClients 是矩阵的行顺序，也决定前端展示顺序（Xray → Clash → sing-box）。
//
// 顺序固定，不要改成 map 迭代：前端按这个顺序画三行，顺序变了等于改 UI。
var AllClients = []Client{Xray, Clash, SingBox, Surge}

// 跳过原因（沿用升级前的字符串，面板上的跳过统计口径不变）。
const (
	ReasonClashXhttp         = "clash-xhttp"
	ReasonClashTrojanTCPHTTP = "clash-trojan-tcphttp"
	ReasonSingboxXhttp       = "xhttp"
	ReasonSingboxTCPHTTP     = "singbox-tcphttp"
	ReasonSingboxTransport   = "singbox-transport"
	// ReasonSingboxRealityMLKEM 表示「sing-box 连不上这个内核版本的 REALITY」。
	// 与传输类原因分开计数：这条是内核能力边界（改订阅救不了），
	// 处置方式是「别把 REALITY 节点发给 sing-box 用户」或「服务端内核留在 <26.9.8」。
	ReasonSingboxRealityMLKEM = "singbox-reality-mlkem"
	// ReasonSingboxVlessEncryption 表示「sing-box 暂不支持 Xray 的 VLESS Encryption」。
	ReasonSingboxVlessEncryption = "singbox-vless-encryption"
	ReasonSurgeTransport         = "surge-transport"
	ReasonSurgeHeader            = "surge-tcp-http"
	// ReasonClientTarget 表示「入站的下发客户端里没有当前格式」，不是能力缺口。
	// 两者分开计数：前者是管理员的选择，后者是内核限制，运维要做的处置完全不同。
	ReasonClientTarget = "client-target"
)

// Node 判定要用到的节点特征。
//
// 只放规则真正读的字段；不要把它当成协议定义的副本。
type Node struct {
	Protocol   string // vless / vmess / trojan / ss / hysteria2 / tuic ...
	Transport  string // 链接里的 type 参数：tcp / ws / grpc / httpupgrade / xhttp / kcp ...
	HeaderType string // TCP 伪装头：http / none
	Encryption string // VLESS Encryption 的 encryption 参数（空 / none = 未启用）
}

// Verdict 判定结果。Supported 为 false 时 Reason 非空，可直接作为跳过计数键。
type Verdict struct {
	Supported bool
	Reason    string
}

// Capability 是一个客户端能吃的东西（面板下拉联动的正列表）。
//
// Protocols / Transports 都只列「会进入订阅链接」的协议与传输：
// socks / http / tunnel / wireguard 这类入站本来就不产出链接（XrayInboundURI 返回空串），
// 把它们列进来只会让管理员以为「选了客户端就能下发」。
//
// Securities 是安全层。REALITY 与传输层不同，它**不是静态能力**：
// sing-box 官方内核能不能连 REALITY 取决于服务端内核版本（≥ 26.9.8 强制
// X25519MLKEM768，而 sing-box 的 chrome uTLS 指纹发不出这个 key share）。
// 所以这里只标「静态支持」，版本相关的判定留给 RealityVerdict。
type Capability struct {
	Client     Client   `json:"client"`
	Label      string   `json:"label"`
	Protocols  []string `json:"protocols"`
	Transports []string `json:"transports"`
	Securities []string `json:"securities"`
}

// dispatchableProtocols 是真正会进订阅链接的协议（XrayInboundURI 只认这五种）。
// 顺序与能力表一致，也用作 ProtocolsFor 的交集基准。
var dispatchableProtocols = []string{"vless", "vmess", "trojan", "shadowsocks", "hysteria"}

// dispatchableSecurities 是安全层的固定顺序（none / tls / reality）。
var dispatchableSecurities = []string{"none", "tls", "reality"}

// protocolSecurities 是「协议本身允许哪些安全层」——与客户端无关的那一半约束。
//
// 真源是 server/internal/handler/admin/protocol_registry.go 的 inboundProtocolTable，
// 这里镜像一份是因为订阅包与 clientmatrix 都不能反向依赖 admin 包。
// 两边不一致时以 admin 的表为准（protocol_registry_table_test.go 会盯住那张表）。
//
// 为什么这一层不能省（管理员最容易在这里配错）：
//   - shadowsocks **没有安全层**（自带加密），只能 none；
//   - hysteria 是 QUIC，强制 tls，且是唯一合法值；
//   - reality 只有 vless 有；
//   - wireguard / tunnel / socks / http 不进订阅，不在本表里（它们没有「可下发」的概念）。
var protocolSecurities = map[string][]string{
	"vless":       {"none", "tls", "reality"},
	"vmess":       {"none", "tls"},
	"trojan":      {"none", "tls"},
	"shadowsocks": {"none"},
	"hysteria":    {"tls"},
}

// ProtocolSecurities 返回该协议本身允许的安全层（顺序固定）。
//
// 协议不在可下发集合里（socks / http / tunnel / wireguard）时返回 nil：
// 这些入站不产出订阅链接，安全层与客户端无关，调用方应保持原样不裁剪。
func ProtocolSecurities(protocol string) []string {
	list, ok := protocolSecurities[norm(protocol)]
	if !ok {
		return nil
	}
	return append([]string(nil), list...)
}

// ProtocolHasSecurityLayer 判断该协议是否真的有可选的安全层。
//
// 用来回答「这个协议的安全层下拉该不该出现」：
//   - shadowsocks / wireguard 自带加密，安全层恒为 none，不该给下拉；
//   - hysteria 恒为 tls，也不该给下拉（给个只有一项的下拉是噪声）。
//
// 协议不在可下发集合里时返回 true（保持现状：这类入站本来就有安全层选择）。
func ProtocolHasSecurityLayer(protocol string) bool {
	proto := norm(protocol)
	switch proto {
	case "shadowsocks", "wireguard", "hysteria":
		return false
	}
	list, ok := protocolSecurities[proto]
	if !ok {
		return true
	}
	return len(list) > 1
}

// capabilities 是四个客户端的能力表（顺序 = AllClients）。
//
// 传输差异是这张表存在的真正理由：sing-box 内核从来没有 xhttp（见 issue #152 §2.3），
// mihomo 的 xhttp 只给 vless。协议维度目前三家一致，保留列是为了将来分叉时有落点。
//
// 传输列表里**不含** hysteria：HY2 是 QUIC、没有可选的传输层（协议注册表里
// hysteria 的 Transports 只有它自己），把它当成一种「传输」会让 vless 的下拉里
// 冒出一个选不出来的 hysteria 选项。
//
// 安全层里三家都列 reality：sing-box **静态上**支持 REALITY（有 reality 客户端实现），
// 「能不能连」取决于服务端内核版本 —— 那是 RealityVerdict 的职责，不是这张表。
// 把 reality 从 sing-box 行里删掉会让 <26.9.8 内核的节点被无谓排除。
var capabilities = []Capability{
	{
		Client:     Xray,
		Label:      "Xray / v2rayN",
		Protocols:  []string{"vless", "vmess", "trojan", "shadowsocks", "hysteria"},
		Transports: []string{"tcp", "ws", "grpc", "httpupgrade", "xhttp"},
		Securities: []string{"none", "tls", "reality"},
	},
	{
		Client:     Clash,
		Label:      "Clash / mihomo",
		Protocols:  []string{"vless", "vmess", "trojan", "shadowsocks", "hysteria"},
		Transports: []string{"tcp", "ws", "grpc", "httpupgrade", "xhttp"},
		Securities: []string{"none", "tls", "reality"},
	},
	{
		Client:    SingBox,
		Label:     "sing-box",
		Protocols: []string{"vless", "vmess", "trojan", "shadowsocks", "hysteria"},
		// 没有 xhttp：sing-box 官方 V2Ray Transport 只有 HTTP / WebSocket / QUIC /
		// gRPC / HTTPUpgrade，升级内核也不会支持。
		Transports: []string{"tcp", "ws", "grpc", "httpupgrade"},
		// reality 静态支持，但内核 ≥26.9.8 时连不上（见 RealityVerdict）。
		Securities: []string{"none", "tls", "reality"},
	},
	{
		Client:     Surge,
		Label:      "Surge",
		Protocols:  []string{"vless", "vmess", "trojan", "shadowsocks", "hysteria"},
		Transports: []string{"tcp", "ws", "grpc", "httpupgrade", "xhttp"},
		Securities: []string{"none", "tls", "reality"},
	},
}

// Matrix 返回能力表副本（顺序 = AllClients）。前端「客户端兼容」卡片与表单联动都用它。
func Matrix() []Capability {
	out := make([]Capability, len(capabilities))
	for i, c := range capabilities {
		out[i] = Capability{
			Client:     c.Client,
			Label:      c.Label,
			Protocols:  append([]string(nil), c.Protocols...),
			Transports: append([]string(nil), c.Transports...),
			Securities: append([]string(nil), c.Securities...),
		}
	}
	return out
}

// Lookup 查单个客户端的能力。
func Lookup(c Client) (Capability, bool) {
	for _, cap := range capabilities {
		if cap.Client == c {
			return cap, true
		}
	}
	return Capability{}, false
}

// IsClient 判断字符串是不是合法客户端名。
func IsClient(s string) bool {
	_, ok := Lookup(Client(norm(s)))
	return ok
}

// ClientLabel 返回客户端的中文展示名（报错文案与面板共用一份，避免两处文案不一致）。
func ClientLabel(c Client) string {
	if cap, ok := Lookup(c); ok {
		return cap.Label
	}
	return string(c)
}

// Normalize 归一化一组客户端名：去空白、转小写、去重、按 AllClients 顺序排序、
// 丢弃非法值。返回 nil 表示「没有有效目标」= 不限制（公共组）。
//
// 归一化是必须的：入站的 client_targets 会被写进库、再被订阅侧读出来，
// 两边顺序不同就会让「同样的选择」产生不同的字符串，测试与对拍都失去意义。
func Normalize(targets []string) []string {
	if len(targets) == 0 {
		return nil
	}
	seen := map[Client]bool{}
	for _, t := range targets {
		c := Client(norm(t))
		if _, ok := Lookup(c); ok {
			seen[c] = true
		}
	}
	if len(seen) == 0 {
		return nil
	}
	// 全选等价于不限制：存 [] 和存三个名字语义相同，统一成「不限制」，
	// 免得「公共组」在库里出现两种写法、面板显示也不一致。
	if len(seen) == len(AllClients) {
		return nil
	}
	out := make([]string, 0, len(seen))
	for _, c := range AllClients {
		if seen[c] {
			out = append(out, string(c))
		}
	}
	return out
}

// Allows 判断目标集合（已归一化或原始都行）是否包含客户端 c。
// 空集合 = 不限制 = 三个客户端都允许（公共组）。
func Allows(targets []string, c Client) bool {
	if len(targets) == 0 {
		return true
	}
	want := norm(string(c))
	for _, t := range targets {
		if norm(t) == want {
			return true
		}
	}
	return false
}

// ProtocolsFor 返回这组客户端共同能吃的协议（交集）。
//
// targets 为空 = 三个客户端都算，返回全量可下发协议。
func ProtocolsFor(targets []string) []string {
	clients := effectiveClients(targets)
	return intersectProtocols(clients)
}

// TransportsFor 返回这组客户端在给定协议下共同能吃的传输（交集）。
//
// protocol 不是可下发协议（socks / http / tunnel / wireguard 等）时返回 nil：
// 这些协议不进订阅，传输层不受客户端约束，调用方应当保持原样不裁剪。
func TransportsFor(targets []string, protocol string) []string {
	proto := norm(protocol)
	if !contains(dispatchableProtocols, proto) {
		return nil
	}
	// hysteria 是 QUIC，传输层固定它自己，没有「可选传输」这回事：
	// 返回空切片而不是常规列表，调用方据此把传输层固定成 hysteria。
	if proto == "hysteria" {
		return []string{}
	}
	clients := effectiveClients(targets)
	out := []string{}
	for _, t := range unionTransports(clients) {
		if transportsAllowedByAll(clients, proto, t) {
			out = append(out, t)
		}
	}
	return out
}

// effectiveClients 把 targets 展开成客户端列表（空 = 全部）。
func effectiveClients(targets []string) []Client {
	normalized := Normalize(targets)
	if len(normalized) == 0 {
		return AllClients
	}
	out := make([]Client, 0, len(normalized))
	for _, t := range normalized {
		out = append(out, Client(t))
	}
	return out
}

// intersectProtocols 求多个客户端协议列表的交集（保持 dispatchableProtocols 顺序）。
func intersectProtocols(clients []Client) []string {
	out := []string{}
	for _, p := range dispatchableProtocols {
		ok := true
		for _, c := range clients {
			cap, found := Lookup(c)
			if !found || !contains(cap.Protocols, p) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, p)
		}
	}
	return out
}

// unionTransports 按能力表顺序取所有客户端传输层的并集（交集计算的基础集合）。
func unionTransports(clients []Client) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, c := range clients {
		cap, found := Lookup(c)
		if !found {
			continue
		}
		for _, t := range cap.Transports {
			if !seen[t] {
				seen[t] = true
				out = append(out, t)
			}
		}
	}
	return out
}

// transportsAllowedByAll 判断某个传输是否被全部客户端支持（在给定协议下）。
//
// 除能力表外还要看 Supports 的例外规则：mihomo 的 xhttp 只给 vless，
// 所以「vless + xhttp + {xray, clash}」成立，「trojan + xhttp + {xray, clash}」不成立。
func transportsAllowedByAll(clients []Client, protocol, transport string) bool {
	for _, c := range clients {
		cap, found := Lookup(c)
		if !found || !contains(cap.Transports, transport) {
			return false
		}
		if v := Supports(c, Node{Protocol: protocol, Transport: transport}); !v.Supported {
			return false
		}
	}
	return true
}

// IsHysteriaTransport 判断是否是「HY2 + 它自己的 QUIC 传输」这个组合。
//
// 导出给校验层用：hysteria 的传输层不出现在能力表的 transports 里（它不是可选传输），
// 但三家内核全支持 HY2 —— 校验时必须先放行这一组，否则公共组会把 HY2 判成不支持。
func IsHysteriaTransport(protocol, transport string) bool {
	return isHysteriaTransport(protocol, transport)
}

// hysteria 的传输层在能力表里不列（它不是可选传输），但校验时不能因此把它判成
// 「没有客户端支持」。这条判断把「HY2 用 hysteria 传输」放行给所有客户端。
func isHysteriaTransport(protocol, transport string) bool {
	return norm(protocol) == "hysteria" && norm(transport) == "hysteria"
}

// SecuritiesFor 返回这组客户端共同能吃的安全层（交集）。
//
// targets 为空 = 三个客户端都算。顺序固定 none / tls / reality。
//
// 注意：这里只回答「静态上认不认」，**不回答「这个节点的内核版本能不能连」**。
// REALITY 的实际可用性还要过 RealityVerdict（见下）。
func SecuritiesFor(targets []string) []string {
	clients := effectiveClients(targets)
	out := []string{}
	for _, s := range dispatchableSecurities {
		ok := true
		for _, c := range clients {
			cap, found := Lookup(c)
			if !found || !contains(cap.Securities, s) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, s)
		}
	}
	return out
}

// MLKEMMinVersion 是 REALITY 强制 X25519MLKEM768 的内核版本门槛。
//
// 与 subscription 包的 minMLKEMVersion 同值（那边是链接生成的口径，这里是判定口径）。
// 两个包都各自持有一份常量是刻意的：clientmatrix 不依赖 subscription，
// 否则订阅包反向 import 它会成环。
const MLKEMMinVersion = "26.9.8"

// RealityVerdict 判定「该客户端能否连上这个内核版本上的 REALITY 节点」。
//
// 这是安全层唯一真正需要版本判定的地方，也是 issue #152 里明确写了
// 「必须写进用户文档、不能靠改订阅掩盖」的那条：
//   - 服务端内核 ≥ 26.9.8 时，ClientHello 必须带 X25519MLKEM768 key share；
//   - 官方 sing-box 的 chrome uTLS 指纹在多个版本不发这个 key share，
//     且订阅链接没有字段能让它发 —— 对这类节点基本无解；
//   - Xray 裸内核与 mihomo 可以通过 support-x25519mlkem768 显式开启，能连。
//
// serverVersion 是节点的 xray 内核版本（空 / 解析不了按「老内核」处理，
// 与 subscription.nodeSupportsMLKEM 的保守口径一致）。
func RealityVerdict(c Client, serverVersion string) Verdict {
	if !versionAtLeast(serverVersion, MLKEMMinVersion) {
		// 老内核：三家都能连 REALITY，不拦。
		return Verdict{Supported: true}
	}
	if norm(string(c)) == string(SingBox) {
		return Verdict{Reason: ReasonSingboxRealityMLKEM}
	}
	return Verdict{Supported: true}
}

// versionAtLeast 判断版本 a 是否 >= b（点分数字，允许 v 前缀与后缀噪声）。
//
// 与 subscription.versionAtLeast 同口径：取前若干段数字逐段比较，
// 缺的段按 0 处理（26.9 == 26.9.0）。解析不了返回 false（保守：当作老内核）。
func versionAtLeast(a, b string) bool {
	av, okA := parseVersion(a)
	bv, okB := parseVersion(b)
	if !okA || !okB {
		return false
	}
	n := len(av)
	if len(bv) > n {
		n = len(bv)
	}
	for i := 0; i < n; i++ {
		var x, y int
		if i < len(av) {
			x = av[i]
		}
		if i < len(bv) {
			y = bv[i]
		}
		if x != y {
			return x > y
		}
	}
	return true
}

// parseVersion 把 "v26.9.8-rc1" 解析成 [26, 9, 8]；解析不出任何数字返回 false。
//
// 规则：只取开头连续的「数字.数字.数字」段，遇到 -rc / +meta 之类后缀就停。
// 注意不能在第一个非数字字符上直接 break —— "26.9.7" 里的 '.' 是非数字，
// 一 break 就只剩 [26]，26.9.7 会被判成 >= 26.9.8。
func parseVersion(s string) ([]int, bool) {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	if s == "" {
		return nil, false
	}
	var out []int
	i := 0
	for i < len(s) {
		// 读一段连续数字
		j := i
		for j < len(s) && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		if j == i {
			// 当前位置不是数字：开头就失败；在段与段之间则说明版本号结束
			break
		}
		n, err := strconv.Atoi(s[i:j])
		if err != nil {
			return nil, false
		}
		out = append(out, n)
		i = j
		// 数字段之后必须是 '.'，否则（-rc / +meta / 结尾）版本号到此结束
		if i < len(s) && s[i] == '.' {
			i++
			continue
		}
		break
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

// hysteria 也在内：它不是「V2Ray 传输」，而是 sing-box 原生支持的 QUIC 协议族
// （hysteria2 出站）。HY2 是三家内核全支持的协议，任何判定都不得把它拦掉。
var singboxTransports = map[string]bool{
	"": true, "tcp": true, "none": true,
	"ws": true, "grpc": true, "httpupgrade": true,
	"hysteria": true,
}

var surgeTransports = map[string]bool{
	"": true, "tcp": true, "none": true,
	"ws": true, "grpc": true, "httpupgrade": true,
	"xhttp": true, "hysteria": true,
}

// Supports 判定客户端 c 能否忠实表达节点 n。
func Supports(c Client, n Node) Verdict {
	proto := norm(n.Protocol)
	transport := norm(n.Transport)
	if transport == "" {
		transport = "tcp"
	}
	header := norm(n.HeaderType)

	switch c {
	case Clash:
		// mihomo 的 xhttp 只有 vless 支持，其它协议映射过去连不上。
		if transport == "xhttp" && proto != "vless" {
			return Verdict{Reason: ReasonClashXhttp}
		}
		// mihomo 的 trojan 没有 HTTP 伪装。
		if proto == "trojan" && transport == "tcp" && header == "http" {
			return Verdict{Reason: ReasonClashTrojanTCPHTTP}
		}

	case SingBox:
		// 官方 sing-box 出站目前没有 Xray VLESS Encryption 的 encryption 字段；
		// 原样下发会被当成未知字段或直接握手失败，因此跳过并记录能力缺口。
		if proto == "vless" {
			enc := norm(n.Encryption)
			if enc != "" && enc != "none" {
				return Verdict{Reason: ReasonSingboxVlessEncryption}
			}
		}
		// Xray 的「TCP + HTTP 伪装」在 sing-box 里没有忠实对应：它的 http transport
		// 在 TLS 下是 HTTP/2，请求方法/头语义都不同，映射过去只会得到连不上的节点。
		if transport == "tcp" && header == "http" {
			return Verdict{Reason: ReasonSingboxTCPHTTP}
		}
		if !singboxTransports[transport] {
			if transport == "xhttp" {
				return Verdict{Reason: ReasonSingboxXhttp}
			}
			return Verdict{Reason: ReasonSingboxTransport}
		}
	case Surge:
		if transport == "tcp" && header == "http" {
			return Verdict{Reason: ReasonSurgeHeader}
		}
		if !surgeTransports[transport] {
			return Verdict{Reason: ReasonSurgeTransport}
		}
	}

	// 未知客户端 / Xray 裸内核不拦：宁可输出一条可能不通的节点，也不要静默丢弃。
	return Verdict{Supported: true}
}

// contains 判断切片是否含某值（小切片，线性扫比建 map 快）。
func contains(list []string, v string) bool {
	for _, item := range list {
		if item == v {
			return true
		}
	}
	return false
}

// norm 统一大小写与空白，避免 "HTTP" / "http " 这类写法漏判。
func norm(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
