package subscription

// 面板侧 gost 服务端监督器单测：全部注入 fake（假 gost 进程 / 假二进制准备），
// 只有「tar.gz 解压」与「manifest 解析」用真实文件，不联网、不起真进程。
//
// 覆盖：条件不满足不启动、满足会启动（含隧道认证参数）、进程退出重拉（带退避）、
// 关开关停、端口变化重启、非 linux 跳过、拿不到密钥不启动、查询失败按无处理、
// tar.gz 下载 + 校验 + 解压 + 缓存复用。

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"controlhub-server/internal/nodeapi"
)

// ---- fakes ----

// fakeGostProcess 是 gostProcess 的测试替身：exited/stopped 由测试控制。
type fakeGostProcess struct {
	pid    int
	done   chan struct{}
	closed sync.Once
	stop   sync.Once
	// stoppedCh 在 Stop 被调用时关闭（用来看「监督器有没有停它」）。
	stoppedCh chan struct{}

	mu  sync.Mutex
	err error
}

func newFakeGostProcess(pid int) *fakeGostProcess {
	return &fakeGostProcess{pid: pid, done: make(chan struct{}), stoppedCh: make(chan struct{})}
}

func (p *fakeGostProcess) Pid() int { return p.pid }

func (p *fakeGostProcess) Exited() <-chan struct{} { return p.done }

func (p *fakeGostProcess) ExitErr() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

// exit 模拟进程自行退出（模拟崩溃/被外部 kill）。
func (p *fakeGostProcess) exit(err error) {
	p.mu.Lock()
	p.err = err
	p.mu.Unlock()
	p.closed.Do(func() { close(p.done) })
}

func (p *fakeGostProcess) Stop(time.Duration) error {
	p.stop.Do(func() { close(p.stoppedCh) })
	p.exit(nil) // Stop 语义上保证进程已退出
	return nil
}

func (p *fakeGostProcess) wasStopped() bool {
	select {
	case <-p.stoppedCh:
		return true
	default:
		return false
	}
}

// gostSpawnCall 记录一次启动请求（二进制路径 + gost -C 配置文件路径）。
type gostSpawnCall struct {
	Bin    string
	Config string
}

// fakeGostSpawner 记录 spawn 调用并给每次调用造一个新 fake 进程。
type fakeGostSpawner struct {
	mu    sync.Mutex
	calls []gostSpawnCall
	procs []*fakeGostProcess
	err   error
}

func (f *fakeGostSpawner) spawn(bin, config string) (gostProcess, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, gostSpawnCall{Bin: bin, Config: config})
	if f.err != nil {
		return nil, f.err
	}
	p := newFakeGostProcess(4100 + len(f.procs))
	f.procs = append(f.procs, p)
	return p, nil
}

func (f *fakeGostSpawner) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeGostSpawner) lastCall() gostSpawnCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return gostSpawnCall{}
	}
	return f.calls[len(f.calls)-1]
}

func (f *fakeGostSpawner) procAt(i int) *fakeGostProcess {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i < 0 || i >= len(f.procs) {
		return nil
	}
	return f.procs[i]
}

// gostTestEnv 是一套「开关 + 隧道前置机数 + 假时钟 + 假进程」的监督器环境。
type gostTestEnv struct {
	t      *testing.T
	root   string
	server *gostServer
	spawn  *fakeGostSpawner

	mu        sync.Mutex
	cfg       map[string]string
	relays    int
	relayErr  error
	clock     time.Time
	prepareNo int
}

// newGostTestEnv 构造监督器；默认 goos=linux、二进制准备返回固定路径、进程用 fake。
// 证书解析默认返回 false（测试不读真实证书目录），需要 wss 的用例自行替换 server.resolveCert。
func newGostTestEnv(t *testing.T, cfg map[string]string) *gostTestEnv {
	t.Helper()
	root := t.TempDir()
	e := &gostTestEnv{
		t:     t,
		root:  root,
		cfg:   cfg,
		clock: time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC),
		spawn: &fakeGostSpawner{},
	}
	settings := NewRelaySettingsWithLoader(func(context.Context) (map[string]string, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		out := make(map[string]string, len(e.cfg))
		for k, v := range e.cfg {
			out[k] = v
		}
		return out, nil
	}, time.Nanosecond)

	e.server = newGostServer(GostServerOptions{
		Settings:  settings,
		AssetRoot: root,
		TunnelRelays: func(context.Context) (int, error) {
			e.mu.Lock()
			defer e.mu.Unlock()
			return e.relays, e.relayErr
		},
		Logger: log.New(io.Discard, "", 0),
		ResolveCert: func(string) (string, string, bool) {
			return "", "", false
		},
	})
	e.server.now = func() time.Time {
		e.mu.Lock()
		defer e.mu.Unlock()
		return e.clock
	}
	e.server.goos = "linux"
	e.server.prepare = func() (string, error) {
		e.mu.Lock()
		e.prepareNo++
		e.mu.Unlock()
		return "/opt/controlhub/assets/gost/bin/gost", nil
	}
	e.server.spawn = e.spawn.spawn
	return e
}

func (e *gostTestEnv) set(key, value string) {
	e.mu.Lock()
	e.cfg[key] = value
	e.mu.Unlock()
	// 设置缓存是 5s TTL，测试里改成 1ns 也不够可靠（时钟精度），改完强刷一次。
	_, _ = e.server.settings.Reload(context.Background())
}

func (e *gostTestEnv) setRelays(n int, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.relays, e.relayErr = n, err
}

func (e *gostTestEnv) prepareCalls() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.prepareNo
}

// readGostConfigAt 读取 gost -C 配置文件内容（断言认证/监听类型/限制项用）。
func readGostConfigAt(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读配置 %s 失败: %v", path, err)
	}
	return string(b)
}

// advance 推进假时钟（退避判断用）。
func (e *gostTestEnv) advance(d time.Duration) {
	e.mu.Lock()
	e.clock = e.clock.Add(d)
	e.mu.Unlock()
}

func (e *gostTestEnv) reconcile() {
	e.t.Helper()
	e.server.reconcile(context.Background())
}

// ---- 用例 ----

// TestGostServerOnlyRunsWhenNeeded：三个「不该启动」的分支都不能下载二进制、不能起进程。
func TestGostServerOnlyRunsWhenNeeded(t *testing.T) {
	t.Run("总开关关闭", func(t *testing.T) {
		e := newGostTestEnv(t, map[string]string{relayCfgEnabled: "0", relayCfgKey: relayTestKey})
		e.setRelays(1, nil)

		e.reconcile()

		if got := e.spawn.callCount(); got != 0 {
			t.Fatalf("总开关关闭时不该启动 gost，实际启动 %d 次", got)
		}
		if got := e.prepareCalls(); got != 0 {
			t.Fatalf("总开关关闭时不该准备二进制，实际准备 %d 次", got)
		}
	})

	t.Run("没有隧道前置机", func(t *testing.T) {
		e := newGostTestEnv(t, map[string]string{relayCfgEnabled: "1", relayCfgKey: relayTestKey})
		e.setRelays(0, nil)

		e.reconcile()

		if got := e.spawn.callCount(); got != 0 {
			t.Fatalf("没有隧道前置机时不该启动 gost，实际启动 %d 次", got)
		}
		if got := e.prepareCalls(); got != 0 {
			t.Fatalf("没有隧道前置机时不该准备二进制，实际准备 %d 次", got)
		}
	})

	t.Run("查询失败按无处理", func(t *testing.T) {
		e := newGostTestEnv(t, map[string]string{relayCfgEnabled: "1", relayCfgKey: relayTestKey})
		// 模拟 sub_relays 还没建表：查询直接报错。
		e.setRelays(0, errors.New("Error 1146: Table 'controlhub.sub_relays' doesn't exist"))

		e.reconcile()

		if got := e.spawn.callCount(); got != 0 {
			t.Fatalf("查询失败应按「无隧道前置机」处理，实际启动 %d 次", got)
		}
		if e.server.proc != nil {
			t.Fatal("查询失败时不该有受托管进程")
		}
	})
}

// TestGostServerStartsWithTunnelAuth：条件满足 → 写 config.yaml 并启动 gost -C（认证、转发目标、限制项都在配置里）。
func TestGostServerStartsWithTunnelAuth(t *testing.T) {
	e := newGostTestEnv(t, map[string]string{
		relayCfgEnabled:    "1",
		relayCfgKey:        relayTestKey,
		relayCfgTunnelPort: "12345",
	})
	e.setRelays(2, nil)

	e.reconcile()

	if got := e.spawn.callCount(); got != 1 {
		t.Fatalf("应启动 1 次，实际 %d 次", got)
	}
	call := e.spawn.lastCall()
	if call.Bin != "/opt/controlhub/assets/gost/bin/gost" {
		t.Fatalf("启动的二进制 = %q", call.Bin)
	}
	wantPath := filepath.Join(e.root, "gost", "config.yaml")
	if call.Config != wantPath {
		t.Fatalf("配置路径 = %q，期望 %q", call.Config, wantPath)
	}
	cfg := readGostConfigAt(t, call.Config)
	for _, want := range []string{
		"type: relay",
		// 默认没有 TunnelHost → 明文 ws。
		"type: ws",
		`username: 'relay'`,
		`password: '` + relayTestKey + `'`,
		`addr: '0.0.0.0:12345'`,
		"bind: false",
		`addr: '127.0.0.1:1919'`,
	} {
		if !strings.Contains(cfg, want) {
			t.Fatalf("配置缺少 %q：\n%s", want, cfg)
		}
	}
	if strings.Contains(cfg, "type: wss") {
		t.Fatalf("没有证书时不该写 wss：\n%s", cfg)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(call.Config)
		if err != nil {
			t.Fatalf("stat 配置失败: %v", err)
		}
		if perm := info.Mode().Perm(); perm != gostConfigFilePerm {
			t.Fatalf("配置文件权限 = %o，期望 %o", perm, gostConfigFilePerm)
		}
	}
	if e.server.proc == nil || e.server.port != 12345 {
		t.Fatalf("启动后应记录运行态：proc=%v port=%d", e.server.proc, e.server.port)
	}
}

// TestGostServerDefaultTunnelPort：未配置时用 11919（RelaySettings 的缺省）。
func TestGostServerDefaultTunnelPort(t *testing.T) {
	e := newGostTestEnv(t, map[string]string{relayCfgEnabled: "1", relayCfgKey: relayTestKey})
	e.setRelays(1, nil)

	e.reconcile()

	want := `addr: '0.0.0.0:11919'`
	cfg := readGostConfigAt(t, e.spawn.lastCall().Config)
	if !strings.Contains(cfg, want) {
		t.Fatalf("默认监听端口配置缺少 %q：\n%s", want, cfg)
	}
}

// TestGostServerIgnoresConnectEndpoint：CNIX 公网回连地址只给前置机脚本用，
// 面板 gost 仍按面板主机证书决定 wss/ws，并继续监听本机隧道端口。
func TestGostServerIgnoresConnectEndpoint(t *testing.T) {
	e := newGostTestEnv(t, map[string]string{
		relayCfgEnabled:     "1",
		relayCfgKey:         relayTestKey,
		relayCfgTunnelPort:  "11919",
		relayCfgConnectHost: "203.0.113.50",
		relayCfgConnectPort: "24443",
		relayCfgOriginHost:  "origin-only.example.org",
	})
	e.setRelays(1, nil)
	e.server.tunnelHost = "panel.example.com"
	var certHosts []string
	e.server.resolveCert = func(host string) (string, string, bool) {
		certHosts = append(certHosts, host)
		return "/etc/ssl/panel.example.com.pem", "/etc/ssl/panel.example.com.key", true
	}

	e.reconcile()

	if len(certHosts) != 1 || certHosts[0] != "panel.example.com" {
		t.Fatalf("证书解析必须使用面板主机，实际 %v", certHosts)
	}
	cfg := readGostConfigAt(t, e.spawn.lastCall().Config)
	for _, want := range []string{"listener:\n    type: wss\n", "addr: '0.0.0.0:11919'"} {
		if !strings.Contains(cfg, want) {
			t.Fatalf("gost 配置缺少 %q：\n%s", want, cfg)
		}
	}
	for _, forbidden := range []string{"24443", "203.0.113.50", "origin-only.example.org"} {
		if strings.Contains(cfg, forbidden) {
			t.Fatalf("CNIX 回连/回源展示地址 %q 不应写入面板 gost 配置：\n%s", forbidden, cfg)
		}
	}

	e.set(relayCfgConnectHost, "cnix.example.net")
	e.set(relayCfgConnectPort, "34443")
	e.set(relayCfgOriginHost, "origin.example.net")
	e.reconcile()
	if got := e.spawn.callCount(); got != 1 {
		t.Fatalf("仅修改 CNIX 回连端点/回源展示地址不应重启面板 gost，实际累计启动 %d 次", got)
	}
}

// TestGostServerNoKeyDoesNotStart：拿不到共享密钥 → 不启动、不下发二进制，下一轮还会再试。
func TestGostServerNoKeyDoesNotStart(t *testing.T) {
	// 设置里没有 sub_relay_key，且测试设置的 save 为空 → EnsureRelayKey 必然失败。
	e := newGostTestEnv(t, map[string]string{relayCfgEnabled: "1"})
	e.setRelays(1, nil)

	e.reconcile()

	if got := e.spawn.callCount(); got != 0 {
		t.Fatalf("没有隧道认证密钥时不该启动，实际启动 %d 次", got)
	}
	if got := e.prepareCalls(); got != 0 {
		t.Fatalf("没有密钥时不该准备二进制，实际准备 %d 次", got)
	}
	if e.server.nextAttempt.IsZero() {
		t.Fatal("失败后应安排退避重试（nextAttempt 不该为空）")
	}
	// 退避期内不会反复重试。
	e.reconcile()
	if got := e.spawn.callCount(); got != 0 {
		t.Fatalf("退避期内不该重试，实际启动 %d 次", got)
	}
}

// TestGostServerStopsWhenSwitchOff：关总开关 → 停进程；再打开 → 立即重启。
func TestGostServerStopsWhenSwitchOff(t *testing.T) {
	e := newGostTestEnv(t, map[string]string{relayCfgEnabled: "1", relayCfgKey: relayTestKey})
	e.setRelays(1, nil)
	e.reconcile()

	first := e.spawn.procAt(0)
	if first == nil {
		t.Fatal("条件满足后应启动进程")
	}

	e.set(relayCfgEnabled, "0")
	e.reconcile()

	if e.server.proc != nil {
		t.Fatal("关总开关后不该再持有进程")
	}
	if !first.wasStopped() {
		t.Fatal("关总开关后应停掉 gost 进程")
	}
	if got := e.spawn.callCount(); got != 1 {
		t.Fatalf("关闭时不该重新启动，实际累计启动 %d 次", got)
	}

	// 再打开：不需要等退避，立刻回来。
	e.set(relayCfgEnabled, "1")
	e.reconcile()
	if got := e.spawn.callCount(); got != 2 {
		t.Fatalf("重新打开后应立即启动，累计启动 %d 次", got)
	}
}

// TestGostServerRestartsAfterExit：进程退出 → 记退出码、按退避重拉（不是每 5 秒）。
func TestGostServerRestartsAfterExit(t *testing.T) {
	e := newGostTestEnv(t, map[string]string{relayCfgEnabled: "1", relayCfgKey: relayTestKey})
	e.setRelays(1, nil)
	e.reconcile()

	first := e.spawn.procAt(0)
	if first == nil {
		t.Fatal("条件满足后应启动进程")
	}

	// 模拟 gost 崩了（exit status 2）。
	first.exit(errors.New("exit status 2"))
	e.reconcile() // 这一轮只收割退出、安排退避

	if e.server.proc != nil {
		t.Fatal("进程退出后不该还持有它")
	}
	if got := e.spawn.callCount(); got != 1 {
		t.Fatalf("退避期内不该立刻重拉，累计启动 %d 次", got)
	}
	if e.server.nextAttempt.IsZero() {
		t.Fatal("进程退出后应安排退避重试")
	}

	// 退避到期 → 重拉。
	e.advance(gostBackoffBase + time.Second)
	e.reconcile()
	if got := e.spawn.callCount(); got != 2 {
		t.Fatalf("退避到期后应重拉，累计启动 %d 次", got)
	}
	if e.server.proc == nil {
		t.Fatal("重拉后应持有新进程")
	}
}

// TestGostServerRestartsOnPortChange：隧道端口改了 → 停旧起新。
func TestGostServerRestartsOnPortChange(t *testing.T) {
	e := newGostTestEnv(t, map[string]string{relayCfgEnabled: "1", relayCfgKey: relayTestKey})
	e.setRelays(1, nil)
	e.reconcile()

	first := e.spawn.procAt(0)
	if first == nil {
		t.Fatal("条件满足后应启动进程")
	}

	e.set(relayCfgTunnelPort, "12999")
	e.reconcile()

	if !first.wasStopped() {
		t.Fatal("端口变化后应停掉旧进程")
	}
	if got := e.spawn.callCount(); got != 2 {
		t.Fatalf("端口变化应触发一次重启，累计启动 %d 次", got)
	}
	if cfg := readGostConfigAt(t, e.spawn.lastCall().Config); !strings.Contains(cfg, `addr: '0.0.0.0:12999'`) {
		t.Fatalf("新进程配置应监听新端口：\n%s", cfg)
	}

	// 端口没变时不重复重启。
	e.reconcile()
	if got := e.spawn.callCount(); got != 2 {
		t.Fatalf("端口没变不该重启，累计启动 %d 次", got)
	}
}

// TestGostServerRestartsOnKeyChange：共享密钥被改 → 必须重启，否则前置机带新密码会一直 unauthorized。
func TestGostServerRestartsOnKeyChange(t *testing.T) {
	e := newGostTestEnv(t, map[string]string{relayCfgEnabled: "1", relayCfgKey: relayTestKey})
	e.setRelays(1, nil)
	e.reconcile()

	first := e.spawn.procAt(0)
	if first == nil {
		t.Fatal("条件满足后应启动进程")
	}

	// 40 位 hex 风格的新密钥（用 Repeat 拼，免得源码里出现一串像真密钥的常量）。
	newKey := strings.Repeat("c3", 20)
	e.set(relayCfgKey, newKey)
	e.reconcile()

	if !first.wasStopped() {
		t.Fatal("密钥变更后应停掉旧进程")
	}
	if got := e.spawn.callCount(); got != 2 {
		t.Fatalf("密钥变更应触发一次重启，累计启动 %d 次", got)
	}
	if cfg := readGostConfigAt(t, e.spawn.lastCall().Config); !strings.Contains(cfg, `password: '`+newKey+`'`) {
		t.Fatalf("新进程配置应使用新密钥：\n%s", cfg)
	}

	// 密钥没变时不重复重启。
	e.reconcile()
	if got := e.spawn.callCount(); got != 2 {
		t.Fatalf("密钥没变不该重启，累计启动 %d 次", got)
	}
}

// TestGostServerSkipsNonLinux：Windows/macOS 面板跳过托管，只记一条日志。
func TestGostServerSkipsNonLinux(t *testing.T) {
	e := newGostTestEnv(t, map[string]string{relayCfgEnabled: "1", relayCfgKey: relayTestKey})
	e.setRelays(1, nil)
	e.server.goos = "windows"
	var buf bytes.Buffer
	e.server.logger = log.New(&buf, "", 0)

	e.reconcile()
	e.reconcile()

	if got := e.spawn.callCount(); got != 0 {
		t.Fatalf("非 linux 不该启动 gost，实际 %d 次", got)
	}
	if got := e.prepareCalls(); got != 0 {
		t.Fatalf("非 linux 不该准备二进制，实际 %d 次", got)
	}
	if !strings.Contains(buf.String(), "windows") {
		t.Fatalf("应记一条「当前系统是 windows」的日志，实际 %q", buf.String())
	}
	if n := strings.Count(buf.String(), "未启动"); n != 1 {
		t.Fatalf("跳过日志只该打一次，实际 %d 次：%q", n, buf.String())
	}
}

// TestGostServerSpawnErrorBackoff：启动失败按退避重试，退避期内不重复下载/启动。
func TestGostServerSpawnErrorBackoff(t *testing.T) {
	e := newGostTestEnv(t, map[string]string{relayCfgEnabled: "1", relayCfgKey: relayTestKey})
	e.setRelays(1, nil)
	e.spawn.err = errors.New("exec: permission denied")

	e.reconcile()
	if got := e.spawn.callCount(); got != 1 {
		t.Fatalf("失败也应记一次启动尝试，实际 %d 次", got)
	}

	e.reconcile()
	if got := e.spawn.callCount(); got != 1 {
		t.Fatalf("退避期内不该重试，实际 %d 次", got)
	}

	e.spawn.err = nil
	e.advance(gostBackoffBase + time.Second)
	e.reconcile()
	if got := e.spawn.callCount(); got != 2 {
		t.Fatalf("退避到期后应重试，实际 %d 次", got)
	}
	if e.server.proc == nil {
		t.Fatal("重试成功后应持有进程")
	}
}

// TestGostBackoffDelay：退避曲线（30s 起步翻倍，封顶 10 分钟）。
func TestGostBackoffDelay(t *testing.T) {
	cases := []struct {
		n    int
		want time.Duration
	}{
		{0, 0},
		{1, gostBackoffBase},
		{2, 2 * gostBackoffBase},
		{3, 4 * gostBackoffBase},
		{4, 8 * gostBackoffBase},
		{5, 16 * gostBackoffBase},
		{6, gostBackoffMax}, // 第 6 次翻倍后越过封顶 → 10 分钟
		{100, gostBackoffMax},
	}
	for _, c := range cases {
		if got := gostBackoffDelay(c.n); got != c.want {
			t.Fatalf("gostBackoffDelay(%d) = %v，期望 %v", c.n, got, c.want)
		}
	}
}

// TestRunGostServerSupervisorStopsOnContextCancel：ctx 结束 → 监督器退出并停掉子进程。
func TestRunGostServerSupervisorStopsOnContextCancel(t *testing.T) {
	e := newGostTestEnv(t, map[string]string{relayCfgEnabled: "1", relayCfgKey: relayTestKey})
	e.setRelays(1, nil)
	e.server.interval = 10 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		e.server.run(ctx)
		close(done)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for e.spawn.callCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if e.spawn.callCount() == 0 {
		cancel()
		<-done
		t.Fatal("ctx 生效前监督器应已启动 gost")
	}
	proc := e.spawn.procAt(0)

	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("监督器未随 ctx 取消退出")
	}
	if proc == nil || !proc.wasStopped() {
		t.Fatal("ctx 取消时应停掉 gost 子进程")
	}
}

// ---- 真实子进程 ----

// TestGostExecProcessRealExit 用真实 exec 路径起一个「立刻失败退出」的子进程（测试二进制自己：
// 它不认识 -L 参数，会以退出码 2 退出），验证 Wait 回收、退出码描述与 Stop 幂等。
//
// 这是唯一一处真起进程的用例：其余用例都用 fake，避免依赖 gost 二进制。
func TestGostExecProcessRealExit(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Skipf("拿不到测试二进制路径: %v", err)
	}
	proc, err := startGostProcess(self, "config.yaml", io.Discard)
	if err != nil {
		t.Fatalf("启动真实子进程失败: %v", err)
	}
	select {
	case <-proc.Exited():
	case <-time.After(15 * time.Second):
		_ = proc.Stop(time.Second)
		t.Fatal("子进程未在 15s 内退出（Wait 没回收？）")
	}
	if desc := gostExitDesc(proc.ExitErr()); !strings.Contains(desc, "退出码") {
		t.Fatalf("退出描述应带退出码，实际 %q", desc)
	}
	if err := proc.Stop(time.Second); err != nil {
		t.Fatalf("对已退出进程调用 Stop 应是空操作: %v", err)
	}
}

// ---- 二进制准备（真实 tar.gz / 真实文件）----

// TestGostPrepareBinaryDownloadExtractCache 覆盖三件事：
//  1. 本地缺包 → 按 manifest url 下载 + sha256 校验 + 解压出 <根>/gost/bin/gost（0755）；
//  2. 第二次调用不再下载、不再解压（缓存判据）；
//  3. 压缩包被改坏（sha256 不符）→ 重新下载并恢复可执行文件。
func TestGostPrepareBinaryDownloadExtractCache(t *testing.T) {
	arch, ok := nodeapi.GostManifestArch(runtime.GOARCH)
	if !ok {
		t.Skipf("当前架构 %q 没有 gost 产物，跳过", runtime.GOARCH)
	}

	binPayload := []byte("fake-gost-binary-bytes")
	tgz := buildGostTarGz(t, map[string][]byte{
		"gost":      binPayload,
		"README.md": []byte("gost 3.3.3"),
	})
	sum := sha256.Sum256(tgz)
	sumHex := hex.EncodeToString(sum[:])

	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = w.Write(tgz)
	}))
	defer srv.Close()

	root := t.TempDir()
	archiveName := "gost_test_linux.tar.gz"
	writeGostTestManifest(t, root, arch, archiveName, sumHex, srv.URL)

	s := newGostServer(GostServerOptions{AssetRoot: root, Logger: log.New(io.Discard, "", 0)})
	binPath := filepath.Join(root, "gost", "bin", gostBinaryName)

	got, err := s.prepareBinary()
	if err != nil {
		t.Fatalf("首次准备 gost 二进制失败: %v", err)
	}
	if got != binPath {
		t.Fatalf("返回路径 = %q，期望 %q", got, binPath)
	}
	if body, err := os.ReadFile(binPath); err != nil || !bytes.Equal(body, binPayload) {
		t.Fatalf("解压内容不对: %q err=%v", body, err)
	}
	info, err := os.Stat(binPath)
	if err != nil {
		t.Fatalf("stat 可执行文件失败: %v", err)
	}
	if perm := info.Mode().Perm(); runtime.GOOS != "windows" && perm != 0o755 {
		// Windows 的 chmod 只影响只读位（Perm 恒 0666），权限断言只在支持它的系统上做。
		t.Fatalf("可执行文件权限 = %o，期望 755", perm)
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Fatalf("首次应下载 1 次，实际 %d 次", n)
	}

	// 第二次：压缩包已在且 sha256 对、可执行文件比包新 → 不再下载、不再解压。
	if _, err := s.prepareBinary(); err != nil {
		t.Fatalf("第二次准备失败: %v", err)
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Fatalf("缓存命中时不该再下载，实际下载 %d 次", n)
	}

	// 压缩包被改坏：sha256 不再匹配 → 重新下载 + 重新解压。
	archivePath := filepath.Join(root, "gost", archiveName)
	if err := os.WriteFile(archivePath, []byte("tampered"), 0o644); err != nil {
		t.Fatalf("篡改压缩包失败: %v", err)
	}
	if err := os.WriteFile(binPath, []byte("broken"), 0o755); err != nil {
		t.Fatalf("写坏可执行文件失败: %v", err)
	}
	if _, err := s.prepareBinary(); err != nil {
		t.Fatalf("压缩包被改后应重新下载并恢复: %v", err)
	}
	if n := atomic.LoadInt32(&hits); n != 2 {
		t.Fatalf("校验不过应重新下载，实际下载 %d 次", n)
	}
	if body, err := os.ReadFile(binPath); err != nil || !bytes.Equal(body, binPayload) {
		t.Fatalf("重新解压后的内容不对: %q err=%v", body, err)
	}
}

// TestGostPrepareBinaryErrors：清单缺条目 / 包里没有 gost / 没有下载地址，都要报错而不是静默成功。
func TestGostPrepareBinaryErrors(t *testing.T) {
	t.Run("清单缺 gost 条目", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "manifest.json"), []byte(`{"xray":{}}`), 0o644); err != nil {
			t.Fatalf("写 manifest 失败: %v", err)
		}
		s := newGostServer(GostServerOptions{AssetRoot: root, Logger: log.New(io.Discard, "", 0)})
		if _, err := s.prepareBinary(); err == nil {
			t.Fatal("清单缺 gost 段应报错")
		}
	})

	t.Run("包里没有 gost", func(t *testing.T) {
		root := t.TempDir()
		tgz := buildGostTarGz(t, map[string][]byte{"other": []byte("x")})
		archivePath := filepath.Join(root, "gost", "gost.tar.gz")
		if err := os.MkdirAll(filepath.Dir(archivePath), 0o755); err != nil {
			t.Fatalf("建目录失败: %v", err)
		}
		if err := os.WriteFile(archivePath, tgz, 0o644); err != nil {
			t.Fatalf("写 tar.gz 失败: %v", err)
		}
		if err := extractGostBinary(archivePath, filepath.Join(root, "gost", "bin", "gost")); err == nil {
			t.Fatal("包里没有 gost 时应报错")
		}
	})

	t.Run("缺包且清单无下载地址", func(t *testing.T) {
		arch, ok := nodeapi.GostManifestArch(runtime.GOARCH)
		if !ok {
			t.Skipf("当前架构 %q 没有 gost 产物，跳过", runtime.GOARCH)
		}
		root := t.TempDir()
		writeGostTestManifest(t, root, arch, "gost_missing.tar.gz", strings.Repeat("a", 64), "")
		s := newGostServer(GostServerOptions{AssetRoot: root, Logger: log.New(io.Discard, "", 0)})
		if _, err := s.prepareBinary(); err == nil {
			t.Fatal("本地缺包且没有下载地址时应报错")
		}
	})
}

// ---- 测试夹具 ----

// buildGostTarGz 造一个 tar.gz（结构同 gost Release：根目录下的 gost + 说明文件）。
func buildGostTarGz(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, data := range files {
		hdr := &tar.Header{
			Name:     name,
			Mode:     0o755,
			Size:     int64(len(data)),
			Typeflag: tar.TypeReg,
			ModTime:  time.Now(),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("写 tar 头失败: %v", err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatalf("写 tar 内容失败: %v", err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("关闭 tar 失败: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("关闭 gzip 失败: %v", err)
	}
	return buf.Bytes()
}

// writeGostTestManifest 写一份只含 gost 段的 manifest.json（与仓库格式一致）。
func writeGostTestManifest(t *testing.T, root, arch, file, sha, url string) {
	t.Helper()
	m := map[string]any{
		"gost": map[string]any{
			"default": "3.3.3",
			"versions": map[string]any{
				"3.3.3": map[string]any{
					"assets": []map[string]any{{
						"arch":   arch,
						"file":   file,
						"sha256": sha,
						"size":   1,
						"url":    url,
					}},
				},
			},
		},
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatalf("序列化 manifest 失败: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "manifest.json"), raw, 0o644); err != nil {
		t.Fatalf("写 manifest 失败: %v", err)
	}
}
