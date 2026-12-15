package httpx

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"
)

// allowAllDial 把连接层闸临时放开，用来单独验证 CheckRedirect 那一层。
// 不这么做的话，内网靶子（127.0.0.1）会先被连接层拦掉，重定向那层永远
// 不执行，测试就变成了「两层防护互相掩盖」——变异掉 CheckRedirect 也照样 PASS。
func allowAllDial(t *testing.T) {
	t.Helper()
	orig := guardedDialControl
	guardedDialControl = func(network, address string, c syscall.RawConn) error { return nil }
	t.Cleanup(func() { guardedDialControl = orig })
}

// TestGuardedClientRejectsRedirect 验证 302 到内网不会被打穿。
//
// 场景：攻击者控制一个公网地址，ValidatePublicURL 校验能过；它返回 302
// 指向 127.0.0.1 的内网服务。若不拦重定向，请求会打到内网拿到数据。
func TestGuardedClientRejectsRedirect(t *testing.T) {
	allowAllDial(t) // 只测重定向这一层

	var internalHit bool
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		internalHit = true
		w.Write([]byte("INTERNAL_SECRET_DATA"))
	}))
	defer internal.Close()

	jump := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, internal.URL, http.StatusFound)
	}))
	defer jump.Close()

	client := NewGuardedClient(3 * time.Second)
	resp, err := client.Get(jump.URL)

	if internalHit {
		t.Fatal("内网靶子被访问了：302 重定向绕过了 SSRF 防护")
	}
	if err != nil {
		t.Fatalf("请求跳板本身不应失败: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("应停在 302，实际 %d", resp.StatusCode)
	}
}

// TestGuardedClientBlocksLoopbackDial 验证连接层闸：即使 URL 校验被绕过
// （DNS 重绑定、或调用方忘了先调 ValidatePublicURL），Control 也会拒绝连内网。
func TestGuardedClientBlocksLoopbackDial(t *testing.T) {
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("INTERNAL_SECRET_DATA"))
	}))
	defer internal.Close()

	client := NewGuardedClient(3 * time.Second)
	resp, err := client.Get(internal.URL) // 直接连内网，跳过 ValidatePublicURL
	if err == nil {
		resp.Body.Close()
		t.Fatalf("连接层闸失效：内网地址 %s 被连上了（status=%d）", internal.URL, resp.StatusCode)
	}
	if !strings.Contains(err.Error(), "内网") && !strings.Contains(err.Error(), "保留地址") {
		t.Fatalf("应因内网地址被拒，实际错误: %v", err)
	}
}

// TestGuardedClientStructure 确保两道闸都装上了。
func TestGuardedClientStructure(t *testing.T) {
	client := NewGuardedClient(5 * time.Second)
	if client == nil {
		t.Fatal("NewGuardedClient 返回 nil")
	}
	if client.CheckRedirect == nil {
		t.Fatal("CheckRedirect 未设置：3xx 会被跟随，SSRF 防护失效")
	}
	if client.Transport == nil {
		t.Fatal("Transport 未设置：连接层 IP 校验失效")
	}
	if err := client.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("CheckRedirect 应返回 ErrUseLastResponse，实际: %v", err)
	}
}

// TestGuardedDialControlRejectsReserved 单独验证连接层判定本身。
func TestGuardedDialControlRejectsReserved(t *testing.T) {
	cases := []struct {
		addr    string
		blocked bool
	}{
		{"127.0.0.1:80", true},
		{"169.254.169.254:80", true},
		{"10.0.0.1:80", true},
		{"192.168.1.1:80", true},
		{"100.64.0.1:80", true}, // CGNAT，旧实现漏了
		{"192.0.0.1:80", true},
		{"198.18.0.1:80", true},
		{"240.0.0.1:80", true},
		{"8.8.8.8:80", false},
		{"1.1.1.1:443", false},
	}
	for _, c := range cases {
		err := guardedDialControl("tcp", c.addr, nil)
		got := err != nil
		if got != c.blocked {
			t.Errorf("%s: 期望 blocked=%v，实际 blocked=%v (err=%v)", c.addr, c.blocked, got, err)
		}
	}
}
