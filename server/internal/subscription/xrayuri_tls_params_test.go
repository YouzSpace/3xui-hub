package subscription

// B3 批：TLS 入站的 alpn / ech 链接下发口径。
//
// 慎重原则（用户定稿）：
//   - alpn 只在入站显式配置时下发（B1 起新建入站默认 [h2]）；空数组 = 显式清空 → 不带参数
//   - 只下发合法枚举值（h3/h2/http/1.1），坏值（手工改库）静默过滤
//   - ech 只在管理员配了 echConfigList 时带（domain+DoH URL 动态格式，客户端自行查最新密钥）
//   - 存量入站（无 alpn 键）行为完全不变 —— 不带 alpn 参数，客户端按自己默认协商
//
// allowInsecure 清理（对齐 PRD §4.5）：出站导入已忽略 insecure/allowInsecure（见 admin 包），
// 订阅链接从不生成 insecure —— 这里锁死该口径。

import (
	"strings"
	"testing"
)

func TestXrayVlessURI_TLS_ALPN(t *testing.T) {
	node := Node{Name: "JP02", Host: "jp2.example.com"}
	user := &User{ID: 25, UUID: "ddeca4bb-be29-418f-bc49-641ddd05c593"}

	cases := []struct {
		name      string
		tls       string
		wantALPN  string // 期望的 alpn= 值（"" = 不应出现 alpn 参数）
	}{
		{
			// B1 新建入站默认 [h2] → 下发
			name:     "default-h2",
			tls:      `{"serverName":"a.example.com","minVersion":"1.2","maxVersion":"1.3","alpn":["h2"]}`,
			wantALPN: "h2",
		},
		{
			// 显式多值 → 逗号连接按序下发
			name:     "h2-h3",
			tls:      `{"serverName":"a.example.com","alpn":["h2","h3"]}`,
			wantALPN: "h2,h3",
		},
		{
			// 显式清空（[]）→ 不带 alpn，客户端自行协商
			name:     "explicit-empty",
			tls:      `{"serverName":"a.example.com","alpn":[]}`,
			wantALPN: "",
		},
		{
			// 存量入站无 alpn 键 → 行为不变，不带 alpn
			name:     "legacy-no-key",
			tls:      `{"serverName":"a.example.com"}`,
			wantALPN: "",
		},
		{
			// 坏值（手工改库）静默过滤：合法值保留、垃圾丢弃
			name:     "bad-values-filtered",
			tls:      `{"serverName":"a.example.com","alpn":["h2","bogus",""]}`,
			wantALPN: "h2",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inbound := XrayInbound{
				ID: 7, NodeID: 1, Tag: "vless", Protocol: "vless",
				Port: 443,
				StreamSettings: `{"network":"tcp","security":"tls","tlsSettings":` + tc.tls + `}`,
				Enabled:        true,
			}
			link := xrayVlessURI(node, inbound, user, "jp2.example.com")

			if tc.wantALPN == "" {
				if strings.Contains(link, "alpn=") {
					t.Fatalf("不应下发 alpn，链接: %s", link)
				}
				return
			}
			want := "&alpn=" + rawurlencode(tc.wantALPN)
			if !strings.Contains(link, want) {
				t.Fatalf("链接应带 %s\n链接: %s", want, link)
			}
		})
	}
}

func TestXrayVlessURI_TLS_ECH(t *testing.T) {
	node := Node{Name: "JP02", Host: "jp2.example.com"}
	user := &User{ID: 25, UUID: "ddeca4bb-be29-418f-bc49-641ddd05c593"}

	// 管理员配了 ECH 配置列表 → 带 ech=（URL 编码的 domain+DoH 格式）
	inbound := XrayInbound{
		ID: 7, NodeID: 1, Tag: "vless", Protocol: "vless", Port: 443,
		StreamSettings: `{"network":"tcp","security":"tls","tlsSettings":{` +
			`"serverName":"a.example.com",` +
			`"settings":{"echConfigList":"cloudflare-ech.com+https://dns.alidns.com/dns-query"}}}`,
		Enabled: true,
	}
	link := xrayVlessURI(node, inbound, user, "jp2.example.com")
	if !strings.Contains(link, "ech=cloudflare-ech.com%2Bhttps%3A%2F%2Fdns.alidns.com%2Fdns-query") {
		t.Fatalf("链接应带编码后的 ech 参数\n链接: %s", link)
	}

	// 未配置 → 不带
	inbound.StreamSettings = `{"network":"tcp","security":"tls","tlsSettings":{"serverName":"a.example.com"}}`
	link = xrayVlessURI(node, inbound, user, "jp2.example.com")
	if strings.Contains(link, "ech=") {
		t.Fatalf("未配置 ECH 时不应带 ech 参数\n链接: %s", link)
	}
}

// TestXrayVlessURI_NeverInsecure 锁死「订阅链接永不生成 insecure」的口径：
// tlsSettings 里有 allowInsecure（手工改库）也不输出 —— 新内核已移除该字段。
func TestXrayVlessURI_NeverInsecure(t *testing.T) {
	node := Node{Name: "JP02", Host: "jp2.example.com"}
	user := &User{ID: 25, UUID: "ddeca4bb-be29-418f-bc49-641ddd05c593"}
	inbound := XrayInbound{
		ID: 7, NodeID: 1, Tag: "vless", Protocol: "vless", Port: 443,
		StreamSettings: `{"network":"tcp","security":"tls","tlsSettings":{"serverName":"a.example.com","allowInsecure":true}}`,
		Enabled:        true,
	}
	link := xrayVlessURI(node, inbound, user, "jp2.example.com")
	if strings.Contains(link, "insecure") {
		t.Fatalf("订阅链接永不携带 insecure（内核已移除）\n链接: %s", link)
	}
}
