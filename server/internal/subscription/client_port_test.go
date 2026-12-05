package subscription

// 入站「对外端口」client_port（入口网关 / CDN 前置端口）的回归测试。
//
// 要钉死三条：
//  1. 老数据（client_port 为 0）= 用入站 port，链接与升级前逐字节一致；
//  2. client_port 有值 → 五种协议（vless / vmess / trojan / hysteria / ss）
//     的链接端口全部换成它，入站 port 只影响节点侧监听、不参与下发；
//  3. 越界值（<=0 / >65535）按「没设」处理，绝不产出非法链接。
//
// 为什么五种协议都要测：端口出现在 5 个拼装分支里，任何一处漏改都会产出
// 「地址是入口机、端口是落地机」的死链接，而这种链接在客户端上只表现为超时。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"testing"
)

// portInbound 造一条指定协议 + 端口覆盖的入站。
func portInbound(id int64, protocol string, port int64, clientPort int64) XrayInbound {
	stream := `{"network":"tcp","security":"none"}`
	settings := `{}`
	switch protocol {
	case "hysteria":
		stream = `{"network":"hysteria","security":"tls"}`
		settings = `{"version":2}`
	case "shadowsocks":
		settings = `{"method":"aes-256-gcm","password":"server-psk"}`
	case "vmess":
		settings = `{"clients":[{"id":"11111111-2222-3333-4444-555555555555"}]}`
	}
	return XrayInbound{
		ID:             id,
		NodeID:         1,
		Tag:            protocol + "-" + itoa(id),
		Protocol:       protocol,
		Port:           port,
		ClientPort:     clientPort,
		Listen:         "0.0.0.0",
		Settings:       settings,
		StreamSettings: stream,
		Enabled:        true,
	}
}

// urisFor 用最小仓库跑一遍订阅链接生成。
func urisFor(t *testing.T, inbounds ...XrayInbound) []string {
	t.Helper()
	repo := newInboundRepo(inbounds...)
	uris, err := xraySubscriptionURIs(testNode(), clientTargetsUser(), nil, nil, nil,
		context.Background(), repo, ClientForFormat(FormatBase64), newSkipStats())
	if err != nil {
		t.Fatalf("取链接失败: %v", err)
	}
	return uris
}

// hostPortOf 从链接里取出 "host:port" 段（vless/trojan/hysteria2/ss 的 @ 之后）。
// vmess 是 base64 JSON，单独用 vmessPortOf 取。
func hostPortOf(t *testing.T, uri string) string {
	t.Helper()
	at := strings.LastIndex(uri, "@")
	if at < 0 {
		t.Fatalf("链接里没有 @：%s", uri)
	}
	rest := uri[at+1:]
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[:i]
	}
	host, port, err := net.SplitHostPort(rest)
	if err != nil {
		t.Fatalf("链接的 host:port 段解析失败（%q）：%v", rest, err)
	}
	return host + ":" + port
}

// vmessPortOf 解开 vmess 的 base64 JSON 取 port。
func vmessPortOf(t *testing.T, uri string) string {
	t.Helper()
	raw := strings.TrimPrefix(uri, "vmess://")
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		t.Fatalf("vmess 链接 base64 解码失败: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(decoded, &doc); err != nil {
		t.Fatalf("vmess 链接 JSON 解析失败: %v", err)
	}
	return itoa(int64(phpInt(doc["port"])))
}

// 老数据：client_port 为 0（库里的 NULL）→ 链接端口就是入站 port。
func TestClientPortLegacyUsesInboundPort(t *testing.T) {
	cases := []struct {
		protocol string
		port     int64
	}{
		{"vless", 443},
		{"trojan", 8443},
		{"hysteria", 20001},
		{"shadowsocks", 8388},
	}
	for _, tc := range cases {
		t.Run(tc.protocol, func(t *testing.T) {
			uris := urisFor(t, portInbound(1, tc.protocol, tc.port, 0))
			if len(uris) != 1 {
				t.Fatalf("应产出 1 条链接，实际 %d 条：%v", len(uris), uris)
			}
			want := "1.2.3.4:" + itoa(tc.port)
			if got := hostPortOf(t, uris[0]); got != want {
				t.Fatalf("老数据（client_port=0）链接应为 %s，实际 %s\n%s", want, got, uris[0])
			}
		})
	}

	// vmess 的端口在 base64 JSON 里，单独验一次。
	t.Run("vmess", func(t *testing.T) {
		uris := urisFor(t, portInbound(1, "vmess", 4432, 0))
		if len(uris) != 1 {
			t.Fatalf("应产出 1 条链接，实际 %d 条：%v", len(uris), uris)
		}
		if got := vmessPortOf(t, uris[0]); got != "4432" {
			t.Fatalf("老数据 vmess 端口应为 4432，实际 %s", got)
		}
	})
}

// client_port 有值：五种协议全部换成它，地址不变。
func TestClientPortOverridesAllProtocols(t *testing.T) {
	const (
		realPort   = int64(443)
		gatewayPort = int64(30001)
	)
	cases := []struct{ protocol string }{
		{"vless"}, {"trojan"}, {"hysteria"}, {"shadowsocks"},
	}
	for _, tc := range cases {
		t.Run(tc.protocol, func(t *testing.T) {
			uris := urisFor(t, portInbound(1, tc.protocol, realPort, gatewayPort))
			if len(uris) != 1 {
				t.Fatalf("应产出 1 条链接，实际 %d 条：%v", len(uris), uris)
			}
			want := "1.2.3.4:" + strconv.FormatInt(gatewayPort, 10)
			if got := hostPortOf(t, uris[0]); got != want {
				t.Fatalf("client_port=%d 时链接应为 %s，实际 %s\n%s", gatewayPort, want, got, uris[0])
			}
			// 真实端口绝不能漏进链接：那会绕开入口网关直连落地机。
			if strings.Contains(uris[0], ":"+strconv.FormatInt(realPort, 10)+"#") ||
				strings.Contains(uris[0], "@1.2.3.4:"+strconv.FormatInt(realPort, 10)) {
				t.Fatalf("链接里仍出现真实端口 %d：%s", realPort, uris[0])
			}
		})
	}

	t.Run("vmess", func(t *testing.T) {
		uris := urisFor(t, portInbound(1, "vmess", realPort, gatewayPort))
		if len(uris) != 1 {
			t.Fatalf("应产出 1 条链接，实际 %d 条：%v", len(uris), uris)
		}
		if got := vmessPortOf(t, uris[0]); got != strconv.FormatInt(gatewayPort, 10) {
			t.Fatalf("vmess 端口应为 %d，实际 %s", gatewayPort, got)
		}
	})
}

// 三种订阅格式（base64 / clash / singbox）都必须按 client_port 下发。
//
// 只断言「源 URI 里是 30001」不够：clash / singbox 是把 URI 解析成
// server/port 再写进自己格式的，任何一步用错字段都会在这里现形。
func TestClientPortAllFormats(t *testing.T) {
	inbound := portInbound(1, "vless", 443, 30001)
	repo := newInboundRepo(inbound)
	node, user := testNode(), clientTargetsUser()

	// 1) base64 订阅：链接端口就是 30001。
	t.Run("base64", func(t *testing.T) {
		uris, err := xraySubscriptionURIs(node, user, nil, nil, nil,
			context.Background(), repo, ClientForFormat(FormatBase64), newSkipStats())
		if err != nil {
			t.Fatalf("取链接失败: %v", err)
		}
		if len(uris) != 1 {
			t.Fatalf("应产出 1 条链接，实际 %d 条：%v", len(uris), uris)
		}
		if got := hostPortOf(t, uris[0]); got != "1.2.3.4:30001" {
			t.Fatalf("base64 的链接端口应为 30001，实际 %s", got)
		}
	})

	// 2) Clash：port 字段必须是 30001。
	t.Run("clash", func(t *testing.T) {
		uris, err := xraySubscriptionURIs(node, user, nil, nil, nil,
			context.Background(), repo, ClientForFormat(FormatClash), newSkipStats())
		if err != nil {
			t.Fatalf("取链接失败: %v", err)
		}
		svc := &Service{}
		cfg := &siteConfigReader{values: map[string]string{}}
		out := svc.generateClash(user, nil, uris, cfg, newSkipStats())
		if !strings.Contains(out, "port: 30001") {
			t.Fatalf("Clash 输出里没有 port: 30001\n--- 输出 ---\n%s", out)
		}
		if strings.Contains(out, "port: 443\n") {
			t.Fatalf("Clash 输出里仍出现入站真实端口 443\n--- 输出 ---\n%s", out)
		}
	})

	// 3) sing-box：server_port 必须是 30001。
	t.Run("singbox", func(t *testing.T) {
		uris, err := xraySubscriptionURIs(node, user, nil, nil, nil,
			context.Background(), repo, ClientForFormat(FormatSingbox), newSkipStats())
		if err != nil {
			t.Fatalf("取链接失败: %v", err)
		}
		svc := &Service{}
		cfg := &siteConfigReader{values: map[string]string{}}
		out := svc.generateSingbox(user, nil, uris, cfg, newSkipStats())
		if !strings.Contains(out, `"server_port": 30001`) {
			t.Fatalf("sing-box 输出里没有 server_port 30001\n--- 输出 ---\n%s", out)
		}
		if strings.Contains(out, `"server_port": 443`) {
			t.Fatalf("sing-box 输出里仍出现入站真实端口 443\n--- 输出 ---\n%s", out)
		}
	})
}

// 越界值按「没设」处理：绝不产出非法端口的链接。
func TestClientPortOutOfRangeFallsBack(t *testing.T) {
	for _, bad := range []int64{-1, 65536, 99999} {
		uris := urisFor(t, portInbound(1, "vless", 443, bad))
		if len(uris) != 1 {
			t.Fatalf("client_port=%d 时应产出 1 条链接，实际 %d 条", bad, len(uris))
		}
		if got := hostPortOf(t, uris[0]); got != "1.2.3.4:443" {
			t.Fatalf("client_port=%d 应回落到入站端口 443，实际 %s", bad, got)
		}
	}
}

// client_host 与 client_port 必须能同时生效（入口机 + 映射端口，本次改造的核心场景）。
func TestClientHostAndPortTogether(t *testing.T) {
	inbound := portInbound(1, "vless", 443, 30001)
	inbound.ClientHost = "gw.example.com"

	uris := urisFor(t, inbound)
	if len(uris) != 1 {
		t.Fatalf("应产出 1 条链接，实际 %d 条：%v", len(uris), uris)
	}
	if got := hostPortOf(t, uris[0]); got != "gw.example.com:30001" {
		t.Fatalf("应为入口机:映射端口 gw.example.com:30001，实际 %s\n%s", got, uris[0])
	}
}
