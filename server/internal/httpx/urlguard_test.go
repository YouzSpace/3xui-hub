package httpx

import (
	"context"
	"net"
	"testing"
)

func TestValidatePublicURL_Rejects(t *testing.T) {
	// 解析接缝固定返回公网 IP：确保非标准数字写法/字面量内网 IP 的拒绝
	// 不依赖本机 DNS 行为（某些系统会把 2130706433 解析成 127.0.0.1，
	// 掩盖 looksLikeNumericHost 回归）。
	orig := resolveHostIPs
	resolveHostIPs = func(ctx context.Context, host string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}
	t.Cleanup(func() { resolveHostIPs = orig })

	cases := []string{
		"http://2130706433/",
		"http://127.1/",
		"http://0x7f000001/",
		"http://0177.0.0.1/",
		"http://localhost/",
		"http://10.0.0.1/",
		"http://169.254.169.254/",
		"http://192.168.1.1/",
		"http://[::1]/",
		"ftp://example.com/",
		"http:///",
		"",
	}
	for _, raw := range cases {
		if err := ValidatePublicURL(context.Background(), raw); err == nil {
			t.Errorf("ValidatePublicURL(%q) = nil, want error", raw)
		}
	}
}

func TestValidatePublicURL_AcceptsPublicHost(t *testing.T) {
	orig := resolveHostIPs
	resolveHostIPs = func(ctx context.Context, host string) ([]net.IP, error) {
		if host != "example.com" {
			t.Fatalf("unexpected host %q", host)
		}
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}
	t.Cleanup(func() { resolveHostIPs = orig })

	if err := ValidatePublicURL(context.Background(), "https://example.com/"); err != nil {
		t.Fatalf("ValidatePublicURL(example.com) = %v, want nil", err)
	}
}

func TestValidatePublicURL_RejectsDomainResolvingToPrivate(t *testing.T) {
	orig := resolveHostIPs
	resolveHostIPs = func(ctx context.Context, host string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("10.0.0.1")}, nil
	}
	t.Cleanup(func() { resolveHostIPs = orig })

	if err := ValidatePublicURL(context.Background(), "http://evil.example.com/"); err == nil {
		t.Fatal("ValidatePublicURL(domain->private) = nil, want error")
	}
}
