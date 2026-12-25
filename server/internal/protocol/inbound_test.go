package protocol_test

import (
	"strings"
	"testing"

	p "controlhub-server/internal/protocol"

	// 空导入触发各协议 init() 注册（含 BuildInbound）。
	_ "controlhub-server/internal/protocol/http"
	_ "controlhub-server/internal/protocol/hysteria"
	_ "controlhub-server/internal/protocol/shadowsocks"
	_ "controlhub-server/internal/protocol/socks"
	_ "controlhub-server/internal/protocol/trojan"
	_ "controlhub-server/internal/protocol/tunnel"
	_ "controlhub-server/internal/protocol/vless"
	_ "controlhub-server/internal/protocol/vmess"
	_ "controlhub-server/internal/protocol/wireguard"
)

// newCtx 造一个最小 InboundCtx：Input 从 map 读，缺省/整数走简单实现，Fail 记录文案。
func newCtx(in map[string]string, def map[string]string) (*p.InboundCtx, *string) {
	var failed string
	return &p.InboundCtx{
		Input: func(k string) string { return in[k] },
		Int: func(k string) (int64, bool) {
			v, ok := in[k]
			if !ok {
				return 0, false
			}
			return atoi(v), true
		},
		DefaultStr: func(k string) string { return def[k] },
		DefaultInt: func(k string) int64 { return atoi(def[k]) },
		Fail:       func(msg string) { failed = msg },
		FailServer: func(string, error) {},
	}, &failed
}

func atoi(s string) int64 {
	var n int64
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0
		}
		n = n*10 + int64(c-'0')
	}
	return n
}

// TestBuildInboundDispatch 锁定分发契约：注册协议 handled=true 且自动填 Protocol；
// vless 产出带 Spec 缺省的 decryption。
func TestBuildInboundDispatch(t *testing.T) {
	ctx, _ := newCtx(nil, map[string]string{"decryption": "none"})
	out, ok, handled := p.BuildInboundSettings("vless", ctx)
	if !handled || !ok {
		t.Fatalf("vless 应 handled 且 ok，got handled=%v ok=%v", handled, ok)
	}
	if ctx.Protocol != "vless" {
		t.Fatalf("dispatcher 未填 Protocol，got %q", ctx.Protocol)
	}
	if got := string(p.Encode(out)); got != `{"decryption":"none"}` {
		t.Fatalf("vless 入站 settings 不符：%s", got)
	}
}

// TestBuildInboundVlessEncryption 锁定 VLESS Encryption 的落库形态：
// decryption 始终保留，非 none 的 encryption 才额外落键（老入站输出不变）。
func TestBuildInboundVlessEncryption(t *testing.T) {
	dec := "mlkem768x25519plus.native.600s.decryption-key"
	enc := "mlkem768x25519plus.native.0rtt.encryption-key"
	ctx, _ := newCtx(
		map[string]string{"decryption": dec, "encryption": enc},
		map[string]string{"decryption": "none", "encryption": "none"},
	)
	out, ok, handled := p.BuildInboundSettings("vless", ctx)
	if !handled || !ok {
		t.Fatalf("vless 应 handled 且 ok，got handled=%v ok=%v", handled, ok)
	}
	want := `{"decryption":"` + dec + `","encryption":"` + enc + `"}`
	if got := string(p.Encode(out)); got != want {
		t.Fatalf("带 VLESS Encryption 的入站 settings 不符：%s", got)
	}

	// encryption=none 与缺省都不落键，保持老数据逐字节不变。
	for name, input := range map[string]map[string]string{
		"none":   {"decryption": dec, "encryption": "none"},
		"absent": {"decryption": dec},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, _ := newCtx(input, map[string]string{"decryption": "none", "encryption": "none"})
			out, ok, handled := p.BuildInboundSettings("vless", ctx)
			if !handled || !ok {
				t.Fatalf("vless 应 handled 且 ok，got handled=%v ok=%v", handled, ok)
			}
			want := `{"decryption":"` + dec + `"}`
			if got := string(p.Encode(out)); got != want {
				t.Fatalf("未启用 VLESS Encryption 时不应落 encryption：%s", got)
			}
		})
	}
}

// TestBuildInboundUnregistered 未注册协议返回 handled=false（调用方兜底）。
func TestBuildInboundUnregistered(t *testing.T) {
	ctx, _ := newCtx(nil, nil)
	_, _, handled := p.BuildInboundSettings("nope", ctx)
	if handled {
		t.Fatal("未注册协议应 handled=false")
	}
}

// TestBuildInboundSocksRequiresAuth 缺凭据时通过 Fail 回调写文案并返回 false。
func TestBuildInboundSocksRequiresAuth(t *testing.T) {
	ctx, failed := newCtx(map[string]string{}, nil)
	_, ok, handled := p.BuildInboundSettings("socks", ctx)
	if !handled || ok {
		t.Fatalf("socks 缺凭据应 handled=true ok=false，got handled=%v ok=%v", handled, ok)
	}
	if !strings.Contains(*failed, "用户名与密码") {
		t.Fatalf("失败文案不符：%q", *failed)
	}
}

// ssPSK 是 32 字节的合法 SS-2022 服务端 PSK（aes-256-gcm 要求正好 32 字节）。
const ssPSK = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="

// TestBuildInboundShadowsocksAlwaysEnablesUDP 锁定 SS 入站必须带 network="tcp,udp"。
//
// 背景：xray 的 NetworkList.Build() 在 network 字段缺省（nil）时只返回 [TCP]
// （infra/conf/common.go），即「不写这个键 = 入站只监听 TCP」。UDP 报文到内核后
// 没有对应 socket，被静默丢弃，表现为纯 TCP 应用（Telegram、直连 IP）正常、
// 而所有 DNS（UDP 53）全挂 —— 正是「浏览器报找不到 DNS、TG 却正常」的成因。
// 这个断言防止以后有人把 network 键优化掉。
func TestBuildInboundShadowsocksAlwaysEnablesUDP(t *testing.T) {
	for _, method := range []string{"2022-blake3-aes-256-gcm", "2022-blake3-aes-128-gcm", "aes-256-gcm"} {
		t.Run(method, func(t *testing.T) {
			in := map[string]string{"ss_method": method, "ss_password": ssPSK}
			if method == "2022-blake3-aes-128-gcm" {
				// aes-128 要 16 字节 PSK，否则会走「现场生成」分支（测试里生成必然失败）。
				in["ss_password"] = "AAECAwQFBgcICQoLDA0ODw=="
			}
			ctx, _ := newCtx(in, map[string]string{"method": "2022-blake3-aes-256-gcm"})
			out, ok, handled := p.BuildInboundSettings("shadowsocks", ctx)
			if !handled || !ok {
				t.Fatalf("%s 应 handled 且 ok，got handled=%v ok=%v", method, handled, ok)
			}
			got := string(p.Encode(out))
			if !strings.Contains(got, `"network":"tcp,udp"`) {
				t.Fatalf("%s 入站缺少 network=tcp,udp（UDP 会被内核静默丢弃，DNS 全挂）：%s", method, got)
			}
			if !strings.Contains(got, `"method":"`+method+`"`) {
				t.Fatalf("%s 入站 method 不符：%s", method, got)
			}
		})
	}
}
