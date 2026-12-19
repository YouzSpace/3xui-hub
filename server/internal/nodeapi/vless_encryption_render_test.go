package nodeapi

// 回归测试：VLESS 入站下发给节点的配置只能带 decryption，顶层 settings.encryption
// 是面板留给订阅/出站用的客户端值，Xray 入站结构体不认该键，原样下发会被拒绝。

import (
	"strings"
	"testing"
)

func TestRenderVlessInboundStripsEncryption(t *testing.T) {
	dec := "mlkem768x25519plus.native.600s.decryption-key"
	enc := "mlkem768x25519plus.native.0rtt.encryption-key"
	got := renderSSInbound(t, "vless", `{"decryption":"`+dec+`","encryption":"`+enc+`"}`)
	if !strings.Contains(got, `"decryption":"`+dec+`"`) {
		t.Fatalf("服务端 decryption 必须保留: %s", got)
	}
	if strings.Contains(got, `"encryption":"`+enc+`"`) {
		t.Fatalf("VLESS 入站渲染不应带顶层 settings.encryption: %s", got)
	}
}

func TestRenderNonVlessInboundKeepsEncryption(t *testing.T) {
	got := renderSSInbound(t, "vmess", `{"encryption":"legacy-value"}`)
	if !strings.Contains(got, `"encryption":"legacy-value"`) {
		t.Fatalf("非 VLESS 协议不应被剥离 encryption: %s", got)
	}
}
