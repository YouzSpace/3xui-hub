package task

import "testing"

// 验证 REALITY 巡检的 dest 自环判定（issue #179）：
// dest 指向节点自身（本机回环 / 节点 host + 本机入站端口）时巡检必须告警，
// 外部正常 target 不能误报。
func TestRealitySelfLoopIssue(t *testing.T) {
	localPorts := map[int64]string{443: "main-tls", 2096: "hy2"}

	cases := []struct {
		name     string
		dest     string
		nodeHost string
		wantHit  bool
	}{
		{"回环地址命中本机入站", "127.0.0.1:443", "1.2.3.4", true},
		{"回环地址无端口", "localhost", "1.2.3.4", true},
		{"回环地址端口不落在本机入站", "127.0.0.1:9999", "1.2.3.4", true},
		{"IPv6 回环命中本机入站", "[::1]:443", "1.2.3.4", true},
		{"节点 host 命中本机入站", "1.2.3.4:2096", "1.2.3.4", true},
		{"节点 host 端口不命中本机入站", "1.2.3.4:8443", "1.2.3.4", true},
		{"外部正常目标", "www.docomo.ne.jp:443", "1.2.3.4", false},
		{"外部目标端口撞本机入站也不误报", "www.docomo.ne.jp:443", "1.2.3.4", false},
		{"空 dest", "", "1.2.3.4", false},
		{"节点 host 为空但回环地址仍告警", "127.0.0.1:443", "", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := realitySelfLoopIssue(tc.dest, tc.nodeHost, localPorts)
			if tc.wantHit && got == "" {
				t.Fatalf("dest=%q nodeHost=%q 应判自环，实际没告警", tc.dest, tc.nodeHost)
			}
			if !tc.wantHit && got != "" {
				t.Fatalf("dest=%q nodeHost=%q 不该判自环，实际告警: %s", tc.dest, tc.nodeHost, got)
			}
		})
	}
}

func TestXrayDestPortOf(t *testing.T) {
	cases := []struct {
		dest string
		want int64
	}{
		{"www.example.com:443", 443},
		{"127.0.0.1:8080", 8080},
		{"[::1]:443", 443},
		{"example.com", 0},
		{"", 0},
		{"example.com:0", 0},
		{"example.com:70000", 0},
		{"example.com:abc", 0},
	}
	for _, tc := range cases {
		if got := xrayDestPortOf(tc.dest); got != tc.want {
			t.Fatalf("xrayDestPortOf(%q) = %d, want %d", tc.dest, got, tc.want)
		}
	}
}

func TestRealityDestOf(t *testing.T) {
	stream := `{"security":"reality","realitySettings":{"dest":" 127.0.0.1:443 ","serverNames":["a.com"]}}`
	if got := realityDestOf(stream); got != "127.0.0.1:443" {
		t.Fatalf("realityDestOf = %q, want %q", got, "127.0.0.1:443")
	}
	if got := realityDestOf(`{"security":"tls"}`); got != "" {
		t.Fatalf("非 reality 入站应返回空，实际 %q", got)
	}
	if got := realityDestOf(`not json`); got != "" {
		t.Fatalf("非法 JSON 应返回空，实际 %q", got)
	}
}
