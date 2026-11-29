// Package clientmatrix 集中回答一个问题：某个订阅客户端能不能忠实表达这个节点。
//
// 为什么要有这个包：这套判断升级前散在 parse.go 的 5 个 if 里（Clash 两处、sing-box 三处），
// 加一个传输或改一个客户端行为要同时改多处，而且难免只改一边 —— 于是同一台机器在
// Clash 里能出现、在 sing-box 里静默消失，用户和运维都看不到原因。
//
// 边界（刻意收窄）：
//   - 只管「客户端类型」这一层（Clash 系 / sing-box）。**不猜内核版本** —— UA 拿不到
//     mihomo 是 1.18 还是 1.19，按版本分支只会得到更隐蔽的错。
//   - 不定义协议词汇。协议/传输/安全的真源是 server/internal/protocol，这里只读特征、
//     回答「行不行」，避免形成两套标准。
//   - 表只列「明确不支持」的例外，没命中即支持：将来新增协议默认放行，不会因为忘加
//     规则而静默丢掉新协议。
package clientmatrix

import "strings"

// Client 订阅目标客户端。
type Client string

const (
	Clash   Client = "clash"
	SingBox Client = "singbox"
)

// 跳过原因（沿用升级前的字符串，面板上的跳过统计口径不变）。
const (
	ReasonClashXhttp         = "clash-xhttp"
	ReasonClashTrojanTCPHTTP = "clash-trojan-tcphttp"
	ReasonSingboxXhttp       = "xhttp"
	ReasonSingboxTCPHTTP     = "singbox-tcphttp"
	ReasonSingboxTransport   = "singbox-transport"
)

// Node 判定要用到的节点特征。
//
// 只放规则真正读的字段；不要把它当成协议定义的副本。
type Node struct {
	Protocol   string // vless / vmess / trojan / ss / hysteria2 / tuic ...
	Transport  string // 链接里的 type 参数：tcp / ws / grpc / httpupgrade / xhttp / kcp ...
	HeaderType string // TCP 伪装头：http / none
}

// Verdict 判定结果。Supported 为 false 时 Reason 非空，可直接作为跳过计数键。
type Verdict struct {
	Supported bool
	Reason    string
}

// singboxTransports sing-box 能忠实表达的传输（空串按 tcp 处理）。
var singboxTransports = map[string]bool{
	"": true, "tcp": true, "none": true,
	"ws": true, "grpc": true, "httpupgrade": true,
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
	}

	// 未知客户端不拦：宁可输出一条可能不通的节点，也不要静默丢弃。
	return Verdict{Supported: true}
}

// norm 统一大小写与空白，避免 "HTTP" / "http " 这类写法漏判。
func norm(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
