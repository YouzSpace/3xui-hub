package subscription

// 1919 中继监听器 / 监督器单测：起真实 TCP 监听（回环 :0），不连数据库。
//
// 复用包内既有 fakeRepo（sub_hardening_test.go）与 newTestHandler。

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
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

func TestRelayListenerHeartbeatOnlyAfterGuards(t *testing.T) {
	settings := newStaticRelaySettings(t, map[string]string{relayCfgKey: relayTestKey})
	repo := &fakeRepo{users: map[string]*User{}}
	h := newTestHandler(repo, 0, 0, func() time.Time {
		return time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	})
	l := NewRelayListener("127.0.0.1:0", settings, h, log.New(io.Discard, "", 0))
	l.sources = newRelaySourceGuard(func(context.Context) ([]string, error) {
		return []string{"203.0.113.7"}, nil
	}, func(context.Context, string) ([]string, error) {
		return nil, fmt.Errorf("test should not resolve host")
	}, log.New(io.Discard, "", 0))

	type heartbeatCall struct {
		host, configVersion string
	}
	var (
		mu    sync.Mutex
		calls []heartbeatCall
	)
	l.heartbeat = func(_ context.Context, host, configVersion string) error {
		mu.Lock()
		calls = append(calls, heartbeatCall{host: host, configVersion: configVersion})
		mu.Unlock()
		return fmt.Errorf("simulated db failure")
	}
	callsSnapshot := func() []heartbeatCall {
		mu.Lock()
		defer mu.Unlock()
		return append([]heartbeatCall(nil), calls...)
	}
	do := func(path, remote, key, host, version string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = remote
		if key != "" {
			req.Header.Set("X-Relay-Key", key)
		}
		if host != "" {
			req.Header.Set("X-Relay-Host", host)
		}
		if version != "" {
			req.Header.Set("X-Relay-Config", version)
		}
		rec := httptest.NewRecorder()
		l.engine().ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}

	if code, body := do("/api/sub/__probe", "203.0.113.8:5555", relayTestKey,
		"Relay.Example.com", "v2"); code != http.StatusForbidden || body != "[403] source not allowed\n" {
		t.Fatalf("非白名单来源应被来源门禁拒绝，实际 %d %q", code, body)
	}
	if code, body := do("/api/sub/__probe", "203.0.113.7:5555", "wrong-key",
		"Relay.Example.com", "v2"); code != http.StatusForbidden || body != "[403] relay key invalid\n" {
		t.Fatalf("错 key 应被密钥门禁拒绝，实际 %d %q", code, body)
	}
	if code, body := do("/api/sub/__probe", "203.0.113.7:5555", relayTestKey,
		"", "v2"); code != http.StatusOK || !strings.Contains(body, "[404] 用户不存在") {
		t.Fatalf("缺 X-Relay-Host 时探针仍需正常响应，实际 %d %q", code, body)
	}
	if code, body := do("/api/sub/__probe", "203.0.113.7:5555", relayTestKey,
		"Relay.Example.com", ""); code != http.StatusOK || !strings.Contains(body, "[404] 用户不存在") {
		t.Fatalf("缺 X-Relay-Config 时探针仍需正常响应，实际 %d %q", code, body)
	}
	if code, body := do("/api/sub/real-token", "203.0.113.7:5555", relayTestKey,
		"Relay.Example.com", "v2"); code != http.StatusOK || !strings.Contains(body, "[404] 用户不存在") {
		t.Fatalf("普通订阅请求仍需正常响应，实际 %d %q", code, body)
	}
	if got := callsSnapshot(); len(got) != 0 {
		t.Fatalf("门禁失败/缺头/普通订阅均不应触发心跳，实际 %+v", got)
	}

	// 双重门禁通过且为固定探针：触发一次心跳；回调失败不改变探针响应。
	if code, body := do("/api/sub/__probe", "203.0.113.7:5555", relayTestKey,
		"  Sub.Qdian.Sbs.  ", " v2 "); code != http.StatusOK || !strings.Contains(body, "[404] 用户不存在") {
		t.Fatalf("合法探针仍应返回 200 + [404]，实际 %d %q", code, body)
	}
	got := callsSnapshot()
	if len(got) != 1 || got[0].host != "Sub.Qdian.Sbs." || got[0].configVersion != "v2" {
		t.Fatalf("心跳参数不符: %+v", got)
	}
}

func TestRelayListenerHeartbeatErrorLogDoesNotContainUserHost(t *testing.T) {
	settings := newStaticRelaySettings(t, map[string]string{relayCfgKey: relayTestKey})
	h := newTestHandler(&fakeRepo{users: map[string]*User{}}, 0, 0, time.Now)
	var logs bytes.Buffer
	l := NewRelayListener("127.0.0.1:0", settings, h, log.New(&logs, "", 0))
	l.sources = newRelaySourceGuard(func(context.Context) ([]string, error) {
		return nil, nil
	}, func(context.Context, string) ([]string, error) {
		return nil, fmt.Errorf("test should not resolve host")
	}, log.New(io.Discard, "", 0))
	l.heartbeat = func(context.Context, string, string) error {
		return fmt.Errorf("simulated db failure")
	}

	const injected = "evil.example\r\nFAKE LOG LINE"
	req := httptest.NewRequest(http.MethodGet, "/api/sub/__probe", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	req.Header.Set("X-Relay-Key", relayTestKey)
	req.Header.Set("X-Relay-Host", injected)
	req.Header.Set("X-Relay-Config", "v2")
	rec := httptest.NewRecorder()
	l.engine().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "[404] 用户不存在") {
		t.Fatalf("心跳回调失败不应改变探针响应，实际 %d %q", rec.Code, rec.Body.String())
	}
	got := logs.String()
	if !strings.Contains(got, "订阅中继心跳处理失败") || !strings.Contains(got, "simulated db failure") {
		t.Fatalf("心跳失败应写入日志，实际 %q", got)
	}
	if strings.Contains(got, "evil.example") || strings.Contains(got, "FAKE LOG LINE") {
		t.Fatalf("日志不应包含用户可控的 X-Relay-Host，实际 %q", got)
	}
}

func TestRelaySupervisorWiresHeartbeat(t *testing.T) {
	settings := newStaticRelaySettings(t, map[string]string{
		relayCfgEnabled: "1",
		relayCfgListen:  "127.0.0.1:0",
		relayCfgKey:     relayTestKey,
	})
	h := newTestHandler(&fakeRepo{users: map[string]*User{}},
		0, 0, func() time.Time { return time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC) })
	called := make(chan string, 1)
	sup := &relaySupervisor{
		settings: settings,
		handler:  h,
		logger:   log.New(io.Discard, "", 0),
		interval: time.Second,
		heartbeat: func(_ context.Context, host, configVersion string) error {
			called <- host + "|" + configVersion
			return nil
		},
	}
	sup.reconcile(context.Background())
	defer sup.stopCurrent("测试结束", context.Background())
	if sup.current == nil {
		t.Fatal("总开关打开时应启动监听器")
	}

	req := httptest.NewRequest(http.MethodGet, "/api/sub/__probe", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	req.Header.Set("X-Relay-Key", relayTestKey)
	req.Header.Set("X-Relay-Host", "Sub.Qdian.Sbs")
	req.Header.Set("X-Relay-Config", "v2")
	rec := httptest.NewRecorder()
	sup.current.engine().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("合法探针应 200，实际 %d %q", rec.Code, rec.Body.String())
	}
	select {
	case got := <-called:
		if got != "Sub.Qdian.Sbs|v2" {
			t.Fatalf("监督器未装配心跳回调，实际参数 %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("监督器未把心跳回调装配到监听器")
	}
}

func TestRelayListenerInstallRoute(t *testing.T) {
	settings := newStaticRelaySettings(t, map[string]string{relayCfgKey: relayTestKey})
	l := NewRelayListener("127.0.0.1:0", settings,
		newTestHandler(&fakeRepo{users: map[string]*User{}}, 0, 0, time.Now),
		log.New(io.Discard, "", 0))
	req := httptest.NewRequest(http.MethodGet, "/sub-relay/install.sh?t=token", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	rec := httptest.NewRecorder()
	l.engine().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未注入安装处理器时应 404，实际 %d", rec.Code)
	}

	var gotHost, gotPort string
	l.installHandler = func(c *gin.Context) {
		gotHost = c.GetHeader("X-Forwarded-Host")
		gotPort = c.GetHeader("X-Forwarded-Port")
		c.String(http.StatusOK, "script")
	}
	req = httptest.NewRequest(http.MethodGet, "/sub-relay/install.sh?t=token", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	req.Header.Set("X-Forwarded-Host", "sub.qdian.sbs")
	req.Header.Set("X-Forwarded-Port", "3999")
	rec = httptest.NewRecorder()
	l.engine().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "script" {
		t.Fatalf("安装脚本代理路由应返回处理器响应，实际 %d %q", rec.Code, rec.Body.String())
	}
	if gotHost != "sub.qdian.sbs" || gotPort != "3999" {
		t.Fatalf("转发头丢失: host=%q port=%q", gotHost, gotPort)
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
