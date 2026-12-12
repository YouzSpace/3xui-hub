package subscription

// Clash 渲染的 alpn 对拍：链接带 alpn → Clash alpn 数组；链接不带 → 键不出现。
// 与 xrayuri_tls_params_test.go（生成侧）组成「生成 → 解析 → 渲染」全链路闭环。

import (
	"strings"
	"testing"
)

func TestClashTLSALPNRoundTrip(t *testing.T) {
	node := Node{Name: "JP02", Host: "jp2.example.com"}
	user := &User{ID: 25, UUID: "ddeca4bb-be29-418f-bc49-641ddd05c593"}
	s := &Service{}
	cfg := &siteConfigReader{values: map[string]string{}}

	cases := []struct {
		name     string
		alpn     string // 入站 tlsSettings.alpn JSON（"" = 无键）
		wantLine string // 期望渲染出的 alpn 行（"" = 不应出现）
	}{
		{"h2", `["h2"]`, "    alpn: [h2]\n"},
		{"h2-h3", `["h2","h3"]`, "    alpn: [h2, h3]\n"},
		{"explicit-empty", `[]`, ""},
		{"absent-legacy", "", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tls := `"serverName":"a.example.com"`
			if tc.alpn != "" {
				tls += `,"alpn":` + tc.alpn
			}
			inbound := XrayInbound{
				ID: 7, NodeID: 1, Tag: "vless", Protocol: "vless", Port: 443,
				StreamSettings: `{"network":"tcp","security":"tls","tlsSettings":{` + tls + `}}`,
				Enabled:        true,
			}
			link := xrayVlessURI(node, inbound, user, "jp2.example.com")

			skipped := &skipStats{}
			proxy := s.parseLinkToClashProxy(link, map[string]int{}, cfg, skipped)
			if proxy == nil {
				t.Fatalf("链接应能解析成 Clash proxy: %s", link)
			}
			// 直接走渲染段（与 generateClash 相同的输出代码）
			var b strings.Builder
			b.WriteString("  - name: \"" + phpString(field(proxy, "name")) + "\"\n")
			b.WriteString("    type: " + phpString(field(proxy, "type")) + "\n")
			b.WriteString("    server: " + phpString(field(proxy, "server")) + "\n")
			b.WriteString("    port: " + phpString(field(proxy, "port")) + "\n")
			if alpn, ok := field(proxy, "alpn").([]any); ok && len(alpn) > 0 {
				b.WriteString("    alpn: [" + joinAny(alpn, ", ") + "]\n")
			}
			out := b.String()

			if tc.wantLine == "" {
				if strings.Contains(out, "alpn") {
					t.Fatalf("不应输出 alpn 行:\n%s", out)
				}
				return
			}
			if !strings.Contains(out, tc.wantLine) {
				t.Fatalf("应输出 %q\n实际:\n%s", tc.wantLine, out)
			}
		})
	}
}
