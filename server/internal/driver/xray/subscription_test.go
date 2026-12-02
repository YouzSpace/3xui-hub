package xray

// WS 订阅地址（wsServerName）的边界测试。
//
// 这段逻辑决定订阅里 WS+TLS 节点填什么地址：serverName 合法就用它（CF 域名），
// 不合法必须回落节点 host —— 写进订阅的地址拼错一个字符，客户端就是连不上。

import "testing"

func TestPlainHostName(t *testing.T) {
	good := []string{
		"cf.example.com",
		"a-b.example.com",
		"1.2.3.4",
		"sub_domain.example.com",
	}
	for _, s := range good {
		if !plainHostName(s) {
			t.Fatalf("plainHostName(%q) = false, want true", s)
		}
	}

	bad := []string{
		"",                        // 空
		"localhost",               // 不含点，拼不出公网地址
		"https://cf.example.com",  // 带协议
		"cf.example.com:443",      // 带端口（订阅侧还会再拼一次端口）
		"cf.example.com/ws",       // 带路径
		"cf example.com",          // 空格
		"2001:db8::1",             // IPv6 字面量（需要方括号，回落 host 更安全）
		"例子.example.com",          // 非 ASCII
	}
	for _, s := range bad {
		if plainHostName(s) {
			t.Fatalf("plainHostName(%q) = true, want false", s)
		}
	}
}

func TestWsServerNameOnlyForWsTls(t *testing.T) {
	wsTLS := []byte(`{"network":"ws","security":"tls","tlsSettings":{"serverName":"cf.example.com"}}`)
	if got := wsServerName(Inbound{StreamSettings: wsTLS}); got != "cf.example.com" {
		t.Fatalf("ws+tls 应取 serverName, got %q", got)
	}

	// 非 ws 传输：serverName 不是连接地址（reality 的 serverNames 是伪装目标）。
	tcpTLS := []byte(`{"network":"tcp","security":"tls","tlsSettings":{"serverName":"mask.example.com"}}`)
	if got := wsServerName(Inbound{StreamSettings: tcpTLS}); got != "" {
		t.Fatalf("tcp+tls 不该用 serverName 当订阅地址, got %q", got)
	}

	// ws 但没有 tlsSettings（明文 ws）：没有 serverName 可用。
	wsPlain := []byte(`{"network":"ws","security":"none"}`)
	if got := wsServerName(Inbound{StreamSettings: wsPlain}); got != "" {
		t.Fatalf("ws+none 不该有 serverName, got %q", got)
	}

	// ws+tls 但 serverName 是伪装假域名/带端口：必须回落空串，让调用方用节点 host。
	badSN := []byte(`{"network":"ws","security":"tls","tlsSettings":{"serverName":"mask.example.com:443"}}`)
	if got := wsServerName(Inbound{StreamSettings: badSN}); got != "" {
		t.Fatalf("带端口的 serverName 应回落, got %q", got)
	}

	// JSON 坏掉：不 panic、返回空串。
	if got := wsServerName(Inbound{StreamSettings: []byte(`{oops`)}); got != "" {
		t.Fatalf("坏 JSON 应返回空串, got %q", got)
	}
}
