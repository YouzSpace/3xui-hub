package clientmatrix

import (
	"reflect"
	"testing"
)

// 能力表是面板下拉联动的唯一依据：写错了会让管理员在面板上根本选不出 xhttp，
// 或者反过来在只选 sing-box 时还能选出 xhttp。钉死每一行的传输层。
func TestCapabilities(t *testing.T) {
	m := Matrix()
	if len(m) != 4 {
		t.Fatalf("矩阵应有 4 行（xray / clash / singbox / surge），实际 %d", len(m))
	}
	wantClients := []Client{Xray, Clash, SingBox, Surge}
	for i, c := range wantClients {
		if m[i].Client != c {
			t.Fatalf("第 %d 行是 %q，期望 %q（顺序即前端展示顺序）", i, m[i].Client, c)
		}
		if m[i].Label == "" {
			t.Fatalf("%q 缺 label（面板要显示）", c)
		}
	}

	// sing-box 没有 xhttp —— 这是整张表存在的理由。
	sb, ok := Lookup(SingBox)
	if !ok {
		t.Fatal("查不到 singbox 行")
	}
	if contains(sb.Transports, "xhttp") {
		t.Fatal("sing-box 的传输层里出现了 xhttp：内核从来没有这个传输，面板不能让它可选")
	}

	// xray / clash 必须有 xhttp（否则管理员没法建 xhttp 入站）。
	for _, c := range []Client{Xray, Clash} {
		cap, found := Lookup(c)
		if !found {
			t.Fatalf("查不到 %q 行", c)
		}
		if !contains(cap.Transports, "xhttp") {
			t.Fatalf("%q 的传输层缺 xhttp", c)
		}
	}

	// 四个客户端都必须有 hysteria：HY2 是各端内核全支持的协议，任何订阅都不得排除它。
	for _, c := range AllClients {
		cap, _ := Lookup(c)
		if !contains(cap.Protocols, "hysteria") {
			t.Fatalf("%q 的协议列表缺 hysteria：HY2 三家全支持，不能排除", c)
		}
	}

	// 能力表只列会进订阅链接的协议：socks / http / tunnel / wireguard 不产出链接。
	for _, c := range AllClients {
		cap, _ := Lookup(c)
		for _, bad := range []string{"socks", "http", "tunnel", "wireguard", "amneziawg"} {
			if contains(cap.Protocols, bad) {
				t.Fatalf("%q 的协议列表含 %q：这类入站不产出订阅链接，列进来会误导管理员", c, bad)
			}
		}
	}

	// 传输列表里不能出现 hysteria：HY2 是 QUIC，没有可选传输层。
	for _, c := range AllClients {
		cap, _ := Lookup(c)
		if contains(cap.Transports, "hysteria") {
			t.Fatalf("%q 的传输列表含 hysteria：HY2 没有传输层，列进来会让 vless 下拉多出非法项", c)
		}
	}
}

// Matrix 必须返回副本：调用方改了返回值不能污染全局表。
func TestMatrixReturnsCopy(t *testing.T) {
	m := Matrix()
	m[0].Transports[0] = "tampered"
	if got, _ := Lookup(Xray); got.Transports[0] == "tampered" {
		t.Fatal("Matrix 返回的是内部切片引用，外部修改污染了全局能力表")
	}
}

func TestNormalize(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"空 → 不限制", nil, nil},
		{"空切片 → 不限制", []string{}, nil},
		{"全选 → 不限制（语义等价，统一存法）", []string{"xray", "clash", "singbox", "surge"}, nil},
		{"单个客户端", []string{"clash"}, []string{"clash"}},
		{"去空白转小写", []string{" CLASH "}, []string{"clash"}},
		{"去重并按固定顺序", []string{"singbox", "xray", "singbox"}, []string{"xray", "singbox"}},
		{"丢弃非法值", []string{"quantumult", "clash"}, []string{"clash"}},
		{"全是非法值 → 不限制", []string{"quantumult", "loon"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Normalize(tc.in)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Normalize(%v) = %v，期望 %v", tc.in, got, tc.want)
			}
		})
	}
}

func TestAllows(t *testing.T) {
	// 空 = 公共组 = 三个都发。
	for _, c := range AllClients {
		if !Allows(nil, c) {
			t.Fatalf("空目标应当允许 %q（公共组全量下发）", c)
		}
	}
	if !Allows([]string{"clash", "singbox"}, Clash) {
		t.Fatal("clash 在目标集合里却没被允许")
	}
	if Allows([]string{"clash", "singbox"}, Xray) {
		t.Fatal("xray 不在目标集合里却被允许")
	}
}

func TestProtocolsFor(t *testing.T) {
	// 空 = 全量可下发协议（顺序固定，前端按它画下拉）。
	wantAll := []string{"vless", "vmess", "trojan", "shadowsocks", "hysteria"}
	if got := ProtocolsFor(nil); !reflect.DeepEqual(got, wantAll) {
		t.Fatalf("ProtocolsFor(nil) = %v，期望 %v", got, wantAll)
	}
	// 三家协议一致 → 任何子集都是同一份。
	if got := ProtocolsFor([]string{"singbox"}); !reflect.DeepEqual(got, wantAll) {
		t.Fatalf("ProtocolsFor([singbox]) = %v，期望 %v", got, wantAll)
	}
}

func TestTransportsFor(t *testing.T) {
	cases := []struct {
		name     string
		targets  []string
		protocol string
		want     []string
	}{
		{
			// 公共组（不限制）= 三家都支持才叫公共组：xhttp 必须被挡掉，
			// 否则「公共」这条入站到了 sing-box 用户手里就是一条静默消失的节点。
			name: "不限制（公共组）→ 三家交集，没有 xhttp",
			targets: nil, protocol: "vless",
			want: []string{"tcp", "ws", "grpc", "httpupgrade"},
		},
		{
			name: "只选 sing-box → 没有 xhttp",
			targets: []string{"singbox"}, protocol: "vless",
			want: []string{"tcp", "ws", "grpc", "httpupgrade"},
		},
		{
			name: "sing-box + xray → 取交集，xhttp 被 sing-box 挡掉",
			targets: []string{"singbox", "xray"}, protocol: "vless",
			want: []string{"tcp", "ws", "grpc", "httpupgrade"},
		},
		{
			name: "mihomo 的 xhttp 只给 vless：trojan + {xray,clash} 里 xhttp 也不成立",
			targets: []string{"xray", "clash"}, protocol: "trojan",
			want: []string{"tcp", "ws", "grpc", "httpupgrade"},
		},
		{
			name: "非可下发协议不裁剪（返回 nil 让调用方保持原样）",
			targets: []string{"singbox"}, protocol: "wireguard",
			want: nil,
		},
		{
			name: "hysteria 没有可选传输层（返回空切片，传输层固定 hysteria）",
			targets: []string{"singbox"}, protocol: "hysteria",
			want: []string{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := TransportsFor(tc.targets, tc.protocol)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("TransportsFor(%v, %q) = %v，期望 %v", tc.targets, tc.protocol, got, tc.want)
			}
		})
	}
}

func TestIsClient(t *testing.T) {
	for _, s := range []string{"xray", "CLASH", " singbox ", " surge "} {
		if !IsClient(s) {
			t.Fatalf("%q 应当被认成合法客户端", s)
		}
	}
	for _, s := range []string{"", "quantumult"} {
		if IsClient(s) {
			t.Fatalf("%q 不该被认成合法客户端", s)
		}
	}
}

// 安全层首先是「协议属性」：有些协议压根没有可选安全层，这一点不能靠客户端表回答。
func TestProtocolSecurities(t *testing.T) {
	cases := []struct {
		protocol string
		want     []string
	}{
		{"vless", []string{"none", "tls", "reality"}},
		{"vmess", []string{"none", "tls"}},
		{"trojan", []string{"none", "tls"}},
		// SS 自带加密，没有附加安全层
		{"shadowsocks", []string{"none"}},
		// HY2 是 QUIC，强制 TLS
		{"hysteria", []string{"tls"}},
		// 不进订阅的协议：不裁剪，返回 nil
		{"socks", nil},
		{"http", nil},
		{"tunnel", nil},
		{"wireguard", nil},
	}
	for _, tc := range cases {
		t.Run(tc.protocol, func(t *testing.T) {
			got := ProtocolSecurities(tc.protocol)
			if len(got) != len(tc.want) {
				t.Fatalf("ProtocolSecurities(%q) = %v，期望 %v", tc.protocol, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("ProtocolSecurities(%q) = %v，期望 %v", tc.protocol, got, tc.want)
				}
			}
		})
	}
}

// 「这个协议该不该显示安全层下拉」：只有一项的协议不该给下拉（给个单项下拉是噪声）。
func TestProtocolHasSecurityLayer(t *testing.T) {
	// 有可选安全层
	for _, p := range []string{"vless", "vmess", "trojan"} {
		if !ProtocolHasSecurityLayer(p) {
			t.Fatalf("%q 应当有可选安全层", p)
		}
	}
	// 固定无 / 固定 tls：不该给下拉
	for _, p := range []string{"shadowsocks", "hysteria", "wireguard"} {
		if ProtocolHasSecurityLayer(p) {
			t.Fatalf("%q 的安全层是固定的，不该给下拉", p)
		}
	}
	// 不进订阅的协议保持现状（给下拉）
	for _, p := range []string{"socks", "http", "tunnel"} {
		if !ProtocolHasSecurityLayer(p) {
			t.Fatalf("%q 不在可下发集合里，应保持现状（有安全层下拉）", p)
		}
	}
}

// REALITY 的版本闸门：这是 issue #152 里唯一「改订阅救不了」的内核边界。
func TestRealityVerdict(t *testing.T) {
	cases := []struct {
		name    string
		client  Client
		version string
		want    bool
		reason  string
	}{
		// 老内核：三家都能连
		{"老内核 xray 可以", Xray, "26.7.28", true, ""},
		{"老内核 clash 可以", Clash, "26.7.28", true, ""},
		{"老内核 singbox 可以", SingBox, "26.7.28", true, ""},
		{"缺省版本按老内核处理", SingBox, "", true, ""},
		{"坏版本按老内核处理", SingBox, "not-a-version", true, ""},
		// 新内核：sing-box 发不出 ML-KEM key share
		{"≥26.9.8 singbox 不行", SingBox, "26.9.8", false, ReasonSingboxRealityMLKEM},
		{"更高版本 singbox 也不行", SingBox, "v26.10.1", false, ReasonSingboxRealityMLKEM},
		{"≥26.9.8 xray 仍可以（能显式开启 ML-KEM）", Xray, "26.9.8", true, ""},
		{"≥26.9.8 clash 仍可以（能显式开启 ML-KEM）", Clash, "26.9.8", true, ""},
		// 边界
		{"26.9.7 是老内核", SingBox, "26.9.7", true, ""},
		{"带 -rc 后缀按主版本号判定", SingBox, "26.9.8-rc1", false, ReasonSingboxRealityMLKEM},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RealityVerdict(tc.client, tc.version)
			if got.Supported != tc.want {
				t.Fatalf("Supported=%v，期望 %v（版本 %q）", got.Supported, tc.want, tc.version)
			}
			if got.Reason != tc.reason {
				t.Fatalf("reason=%q，期望 %q", got.Reason, tc.reason)
			}
		})
	}
}

func TestVersionAtLeast(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"26.9.8", "26.9.8", true},
		{"26.9.9", "26.9.8", true},
		{"26.10.0", "26.9.8", true},
		{"26.9.7", "26.9.8", false},
		{"v26.9.8", "26.9.8", true},
		{"26.9", "26.9.0", true},
		{"", "26.9.8", false},
		{"bad", "26.9.8", false},
	}
	for _, tc := range cases {
		t.Run(tc.a+"_vs_"+tc.b, func(t *testing.T) {
			if got := versionAtLeast(tc.a, tc.b); got != tc.want {
				t.Fatalf("versionAtLeast(%q, %q) = %v，期望 %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

// 安全层交集：三家都支持 none/tls/reality，所以任何子集都是全量。
func TestSecuritiesFor(t *testing.T) {
	want := []string{"none", "tls", "reality"}
	for _, targets := range [][]string{nil, {"xray"}, {"singbox"}, {"clash", "singbox"}} {
		got := SecuritiesFor(targets)
		if len(got) != len(want) {
			t.Fatalf("SecuritiesFor(%v) = %v，期望 %v", targets, got, want)
		}
	}
}

// 能力表必须带 securities，且三家都含 reality（版本限制由 RealityVerdict 负责）。
func TestCapabilitiesHaveSecurities(t *testing.T) {
	for _, c := range AllClients {
		cap, ok := Lookup(c)
		if !ok {
			t.Fatalf("查不到 %q", c)
		}
		if len(cap.Securities) == 0 {
			t.Fatalf("%q 缺 securities 列", c)
		}
		if !contains(cap.Securities, "reality") {
			t.Fatalf("%q 的 securities 缺 reality：老内核是能连的，删掉会误伤", c)
		}
	}
}
