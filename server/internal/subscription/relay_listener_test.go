package subscription

// 1919 中继监听器 / 监督器单测：起真实 TCP 监听（回环 :0），不连数据库。
//
// 复用包内既有 fakeRepo（sub_hardening_test.go）与 newTestHandler。

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// relayTestKey 是测试用 X-Relay-Key（40 位 hex，与生成规格同形）。
const relayTestKey = "0123456789abcdef0123456789abcdef01234567"

// relayHTTPDo 发一次请求并返回（状态码、Content-Type、正文）。
func relayHTTPDo(t *testing.T, client *http.Client, method, url string, headers map[string]string) (int, string, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("请求 %s %s 失败: %v", method, url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读取响应体失败: %v", err)
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), string(body)
}

// newRelayTestListener 起一个「空用户库」的 1919 监听器。
func newRelayTestListener(t *testing.T, settings *RelaySettings) *RelayListener {
	t.Helper()
	repo := &fakeRepo{users: map[string]*User{}}
	h := newTestHandler(repo, 0, 0, func() time.Time {
		return time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	})
	l := NewRelayListener("127.0.0.1:0", settings, h, log.New(io.Discard, "", 0))
	if err := l.Start(); err != nil {
		t.Fatalf("启动 1919 测试监听失败: %v", err)
	}
	t.Cleanup(func() {
		if err := l.Stop(context.Background()); err != nil {
			t.Errorf("停止 1919 测试监听失败: %v", err)
		}
	})
	return l
}

func TestRelayListenerRouting(t *testing.T) {
	settings := newStaticRelaySettings(t, map[string]string{relayCfgKey: relayTestKey})
	l := newRelayTestListener(t, settings)

	addr := l.Addr()
	if addr == "" || strings.HasSuffix(addr, ":0") {
		t.Fatalf("Addr 应返回系统分配的实际地址，实际 %q", addr)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" || port == "0" {
		t.Fatalf("实际监听地址不对: %q (err=%v)", addr, err)
	}

	// http.Server 的超时必须按要求设置（订阅正文可能 MB 级）。
	l.mu.Lock()
	srv := l.srv
	l.mu.Unlock()
	if srv == nil {
		t.Fatal("Start 后 srv 不应为 nil")
	}
	if srv.ReadHeaderTimeout != 10*time.Second || srv.ReadTimeout != 30*time.Second ||
		srv.WriteTimeout != 60*time.Second || srv.IdleTimeout != 120*time.Second {
		t.Fatalf("http.Server 超时不符合约定: header=%v read=%v write=%v idle=%v",
			srv.ReadHeaderTimeout, srv.ReadTimeout, srv.WriteTimeout, srv.IdleTimeout)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	base := "http://" + addr
	withKey := map[string]string{"X-Relay-Key": relayTestKey}

	// 1. key 正确 → 交给订阅 Handler，输出与 8080 一致（这里用不存在的 token 验证链路）。
	status, ct, body := relayHTTPDo(t, client, http.MethodGet, base+"/api/sub/x", withKey)
	if status != http.StatusOK {
		t.Fatalf("key 正确时订阅请求应 200，实际 %d body=%q", status, body)
	}
	if !strings.Contains(body, "[404] 用户不存在") {
		t.Fatalf("应原样返回订阅 Handler 的正文，实际 %q", body)
	}
	if !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("订阅响应 Content-Type 应沿用 Handler 的 text/plain，实际 %q", ct)
	}

	// 2. 无 key → 403，正文精确。
	status, ct, body = relayHTTPDo(t, client, http.MethodGet, base+"/api/sub/x", nil)
	if status != http.StatusForbidden {
		t.Fatalf("无 key 应 403，实际 %d body=%q", status, body)
	}
	if body != "[403] relay key invalid\n" {
		t.Fatalf("无 key 的 403 正文必须精确为 %q，实际 %q", "[403] relay key invalid\n", body)
	}
	if !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("403 Content-Type 应为 text/plain，实际 %q", ct)
	}

	// 3. 错 key → 403，正文精确。
	status, _, body = relayHTTPDo(t, client, http.MethodGet, base+"/api/sub/x",
		map[string]string{"X-Relay-Key": "wrong-key"})
	if status != http.StatusForbidden || body != "[403] relay key invalid\n" {
		t.Fatalf("错 key 应 403 + 精确正文，实际 %d %q", status, body)
	}

	// 4. 其它路径（即使带正确 key）→ 404，正文精确。
	status, ct, body = relayHTTPDo(t, client, http.MethodGet, base+"/api/admin/users", withKey)
	if status != http.StatusNotFound {
		t.Fatalf("非订阅路径应 404，实际 %d body=%q", status, body)
	}
	if body != "[404] not found\n" {
		t.Fatalf("404 正文必须精确为 %q，实际 %q", "[404] not found\n", body)
	}
	if !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("404 Content-Type 应为 text/plain，实际 %q", ct)
	}

	// 5. 其它方法 → 404（不能 405/301）。
	status, _, body = relayHTTPDo(t, client, http.MethodPost, base+"/api/sub/x", withKey)
	if status != http.StatusNotFound || body != "[404] not found\n" {
		t.Fatalf("POST 订阅路径应 404 + 精确正文，实际 %d %q", status, body)
	}

	// 6. 尾斜杠不能 301/307 到正确路由，必须 404。
	status, _, body = relayHTTPDo(t, client, http.MethodGet, base+"/api/sub/x/", withKey)
	if status != http.StatusNotFound || body != "[404] not found\n" {
		t.Fatalf("尾斜杠路径应 404（不重定向），实际 %d %q", status, body)
	}

	// 7. Stop 后端口必须释放、请求失败。
	if err := l.Stop(context.Background()); err != nil {
		t.Fatalf("Stop 出错: %v", err)
	}
	if _, _, err := func() (int, string, error) {
		resp, err := client.Get(base + "/api/sub/x")
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode, "", nil
	}(); err == nil {
		t.Fatal("Stop 之后请求应失败（端口已释放）")
	}
}

func TestRelayListenerEmptyKeyAlwaysRejects(t *testing.T) {
	// 密钥未配置时必须 fail closed：空 key 不能等于空请求头而放行。
	settings := newStaticRelaySettings(t, map[string]string{})
	l := newRelayTestListener(t, settings)
	client := &http.Client{Timeout: 5 * time.Second}

	for _, headers := range []map[string]string{
		nil,
		{"X-Relay-Key": ""},
	} {
		status, _, body := relayHTTPDo(t, client, http.MethodGet,
			"http://"+l.Addr()+"/api/sub/x", headers)
		if status != http.StatusForbidden || body != "[403] relay key invalid\n" {
			t.Fatalf("未配置密钥时应一律 403，实际 %d %q", status, body)
		}
	}
}

func TestRelayListenerStartError(t *testing.T) {
	settings := newStaticRelaySettings(t, map[string]string{relayCfgKey: relayTestKey})
	l := NewRelayListener("127.0.0.1:-1", settings, newTestHandler(&fakeRepo{users: map[string]*User{}}, 0, 0, time.Now), log.New(io.Discard, "", 0))
	if err := l.Start(); err == nil {
		_ = l.Stop(context.Background())
		t.Fatal("非法监听地址必须返回 error（交给监督器记日志）")
	}
}

func TestRelayRecheckInterval(t *testing.T) {
	cases := map[string]time.Duration{
		"":    5 * time.Second,
		"0":   5 * time.Second,
		"-3":  5 * time.Second,
		"abc": 5 * time.Second,
		"2":   2 * time.Second,
	}
	for raw, want := range cases {
		t.Setenv("SUB_RELAY_RECHECK_SECONDS", raw)
		if got := relayRecheckInterval(); got != want {
			t.Fatalf("SUB_RELAY_RECHECK_SECONDS=%q 应得 %v，实际 %v", raw, want, got)
		}
	}
}

// TestRunRelaySupervisorStartsAndStops 覆盖 reconcile 的两条主路径：
// 开关打开 → 起监听；开关关闭 → 停监听；ctx 取消 → 监督器退出。
func TestRunRelaySupervisorStartsAndStops(t *testing.T) {
	t.Setenv("SUB_RELAY_RECHECK_SECONDS", "1")

	// 借一个空闲端口（先 Listen 再关闭），固定给监听地址用。
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("无法获取空闲端口: %v", err)
	}
	addr := probe.Addr().String()
	_ = probe.Close()

	var (
		mu  sync.Mutex
		cfg = map[string]string{
			relayCfgEnabled: "1",
			relayCfgListen:  addr,
			relayCfgKey:     relayTestKey,
		}
	)
	settings := NewRelaySettingsWithLoader(func(context.Context) (map[string]string, error) {
		mu.Lock()
		defer mu.Unlock()
		out := make(map[string]string, len(cfg))
		for k, v := range cfg {
			out[k] = v
		}
		return out, nil
	}, 100*time.Millisecond)

	h := newTestHandler(&fakeRepo{users: map[string]*User{}},
		0, 0, func() time.Time { return time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC) })

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		RunRelaySupervisor(ctx, settings, h, log.New(io.Discard, "", 0))
		close(done)
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("监督器未随 ctx 取消退出")
		}
	}()

	client := &http.Client{Timeout: time.Second}
	withKey := map[string]string{"X-Relay-Key": relayTestKey}

	// 1. 打开总开关后应在 5s 内起来并走同一条订阅链路。
	deadline := time.Now().Add(5 * time.Second)
	started := false
	for time.Now().Before(deadline) {
		status, _, body := relaySupervisorProbe(t, client, addr, withKey)
		if status == http.StatusOK && strings.Contains(body, "[404] 用户不存在") {
			started = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !started {
		t.Fatal("总开关打开后 5s 内监听未起来")
	}

	// 2. 关闭总开关 → 下一轮 reconcile 应停止监听（端口不再接受连接）。
	mu.Lock()
	cfg[relayCfgEnabled] = "0"
	mu.Unlock()

	deadline = time.Now().Add(5 * time.Second)
	stopped := false
	for time.Now().Before(deadline) {
		if _, err := client.Get(fmt.Sprintf("http://%s/api/sub/x", addr)); err != nil {
			stopped = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !stopped {
		t.Fatal("总开关关闭后监听未停止")
	}
}

// relaySupervisorProbe 轮询时发一次带 key 的订阅请求；连接失败返回 0。
func relaySupervisorProbe(t *testing.T, client *http.Client, addr string, headers map[string]string) (int, string, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http://"+addr+"/api/sub/x", nil)
	if err != nil {
		return 0, "", ""
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", ""
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Content-Type"), string(body)
}
