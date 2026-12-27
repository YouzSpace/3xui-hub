package subscription

import (
	"bytes"
	"context"
	"log"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// ---- 配置生成与落盘 ----

// TestBuildGostConfig 覆盖 ws / wss 两种配置的关键内容：认证、监听类型、TLS 证书、
// forwarder 固定本机 1919 与关闭 BIND（防跳板限制项）。
func TestBuildGostConfig(t *testing.T) {
	t.Run("明文 ws", func(t *testing.T) {
		cfg := string(buildGostConfig(gostConfigSpec{Port: 11919, Key: "k" + strings.Repeat("a", 8)}))
		for _, want := range []string{
			"services:\n- name: tunnel\n",
			`addr: '0.0.0.0:11919'`,
			"handler:\n    type: relay\n",
			`username: 'relay'`,
			`password: '` + "k" + strings.Repeat("a", 8) + `'`,
			"metadata:\n      bind: false\n",
			"listener:\n    type: ws\n",
			"forwarder:\n    nodes:\n    - name: target-0\n",
			`addr: '127.0.0.1:1919'`,
		} {
			if !strings.Contains(cfg, want) {
				t.Fatalf("配置缺少 %q：\n%s", want, cfg)
			}
		}
		if strings.Contains(cfg, "type: wss") || strings.Contains(cfg, "certFile") {
			t.Fatalf("明文 ws 配置不该带 wss/tls：\n%s", cfg)
		}
	})

	t.Run("wss 带证书", func(t *testing.T) {
		cfg := string(buildGostConfig(gostConfigSpec{
			Port:     12000,
			Key:      "secret-key",
			TLS:      true,
			CertFile: "/etc/nginx/ssl/example.com.pem",
			KeyFile:  "/etc/nginx/ssl/example.com.key",
		}))
		for _, want := range []string{
			`addr: '0.0.0.0:12000'`,
			"listener:\n    type: wss\n    tls:\n",
			`certFile: '/etc/nginx/ssl/example.com.pem'`,
			`keyFile: '/etc/nginx/ssl/example.com.key'`,
			"bind: false",
			`addr: '127.0.0.1:1919'`,
		} {
			if !strings.Contains(cfg, want) {
				t.Fatalf("wss 配置缺少 %q：\n%s", want, cfg)
			}
		}
		if strings.Contains(cfg, "type: ws\n") {
			t.Fatalf("wss 配置不该再有明文 ws listener：\n%s", cfg)
		}
		// 不写无效的 bypass（gost 3.3.3 实测 relay handler 不执行它）。
		if strings.Contains(cfg, "bypass") {
			t.Fatalf("配置不该宣称未被执行的 bypass：\n%s", cfg)
		}
	})
}

// TestWriteGostConfigFileAtomic 验证原子落盘、0600 权限、重复写覆盖且不留临时文件。
func TestWriteGostConfigFileAtomic(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "gost", "config.yaml")

	if err := writeGostConfigFile(path, []byte("first: 1\n")); err != nil {
		t.Fatalf("首次写配置失败: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "first: 1\n" {
		t.Fatalf("首次配置内容 = %q err=%v", got, err)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat 配置失败: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("配置权限 = %o，期望 600", perm)
		}
	}

	if err := writeGostConfigFile(path, []byte("second: 2\n")); err != nil {
		t.Fatalf("覆盖写配置失败: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "second: 2\n" {
		t.Fatalf("覆盖后配置内容 = %q err=%v", got, err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("读配置目录失败: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "config.yaml" {
		t.Fatalf("配置目录应只剩 config.yaml（无临时文件残留），实际 %v", entries)
	}

	if err := writeGostConfigFile(path, nil); err != nil {
		t.Fatalf("写空配置失败: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || len(got) != 0 {
		t.Fatalf("空配置应成功覆盖为空，实际 %q err=%v", got, err)
	}
}

// TestGostProcessArgs 启动参数必须是 gost -C <配置文件>。
func TestGostProcessArgs(t *testing.T) {
	got := gostProcessArgs("/var/lib/controlhub/assets/gost/config.yaml")
	want := []string{"-C", "/var/lib/controlhub/assets/gost/config.yaml"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("gost 启动参数 = %v，期望 %v", got, want)
	}
}

// ---- TLS 判定 ----

// setTunnelCertEnv 准备隔离的 nginx 路径环境（标准布局）；返回 CERT_DIR。
func setTunnelCertEnv(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	noMarker := filepath.Join(base, "no-bt-panel")
	t.Setenv("BT_PANEL_MARKER", noMarker)
	t.Setenv("BT_NGINX_MARKER", filepath.Join(base, "no-bt-nginx"))
	conf := filepath.Join(base, "conf")
	certs := filepath.Join(base, "ssl")
	if err := os.MkdirAll(conf, 0o755); err != nil {
		t.Fatalf("建 conf 目录失败: %v", err)
	}
	t.Setenv("CONF_DIR", conf)
	t.Setenv("CERT_DIR", certs)
	return certs
}

// TestResolveTunnelTLS 覆盖 IP（v4/带端口/IPv6 方括号）、缺文件、空文件、单边缺失、有效证书。
func TestResolveTunnelTLS(t *testing.T) {
	certs := setTunnelCertEnv(t)
	if err := os.MkdirAll(certs, 0o755); err != nil {
		t.Fatalf("建证书目录失败: %v", err)
	}
	// 即使伪装存在 IP 命名的证书，IP 也必须拒绝。
	_ = os.WriteFile(filepath.Join(certs, "127.0.0.1.pem"), []byte("x"), 0o600)
	_ = os.WriteFile(filepath.Join(certs, "127.0.0.1.key"), []byte("x"), 0o600)

	for _, host := range []string{
		"",
		"   ",
		"127.0.0.1",
		"127.0.0.1:443",
		"[::1]",
		"::1",
		"[2001:db8::1]:11919",
		"../etc/passwd",
		"bad/domain",
	} {
		if cert, key, ok := ResolveTunnelTLS(host); ok || cert != "" || key != "" {
			t.Fatalf("ResolveTunnelTLS(%q) = (%q,%q,%v)，应为 false", host, cert, key, ok)
		}
	}

	domain := "tunnel.example.com"
	certPath := path.Join(certs, domain+".pem")
	keyPath := path.Join(certs, domain+".key")

	// 两文件都不存在。
	if _, _, ok := ResolveTunnelTLS(domain); ok {
		t.Fatal("证书不存在时不该判定可用")
	}
	// 只有证书文件（单边缺失）。
	if err := os.WriteFile(certPath, []byte("cert"), 0o600); err != nil {
		t.Fatalf("写证书失败: %v", err)
	}
	if _, _, ok := ResolveTunnelTLS(domain); ok {
		t.Fatal("只有证书没有私钥时不该判定可用")
	}
	// 私钥存在但是空文件。
	if err := os.WriteFile(keyPath, nil, 0o600); err != nil {
		t.Fatalf("写空私钥失败: %v", err)
	}
	if _, _, ok := ResolveTunnelTLS(domain); ok {
		t.Fatal("私钥为空时不该判定可用")
	}
	// 私钥非空但证书为空。
	if err := os.WriteFile(keyPath, []byte("key"), 0o600); err != nil {
		t.Fatalf("写私钥失败: %v", err)
	}
	if err := os.WriteFile(certPath, nil, 0o600); err != nil {
		t.Fatalf("写空证书失败: %v", err)
	}
	if _, _, ok := ResolveTunnelTLS(domain); ok {
		t.Fatal("证书为空时不该判定可用")
	}
	// 两文件都存在且非空 → 返回证书路径。
	if err := os.WriteFile(certPath, []byte("cert"), 0o600); err != nil {
		t.Fatalf("恢复证书失败: %v", err)
	}
	cert, key, ok := ResolveTunnelTLS(domain)
	if !ok || cert != certPath || key != keyPath {
		t.Fatalf("ResolveTunnelTLS(%q) = (%q,%q,%v)，期望 (%q,%q,true)", domain, cert, key, ok, certPath, keyPath)
	}
	// 带端口也按同一域名取证书。
	if cert2, key2, ok2 := ResolveTunnelTLS(domain + ":443"); !ok2 || cert2 != certPath || key2 != keyPath {
		t.Fatalf("带端口 host 应取同一证书，得到 (%q,%q,%v)", cert2, key2, ok2)
	}
}

// TestResolveTunnelTLSBTLayout：宝塔布局 <certDir>/<域名>/fullchain.pem + privkey.pem。
func TestResolveTunnelTLSBTLayout(t *testing.T) {
	base := t.TempDir()
	marker := filepath.Join(base, "bt-panel")
	if err := os.MkdirAll(marker, 0o755); err != nil {
		t.Fatalf("建宝塔标记目录失败: %v", err)
	}
	certDir := filepath.Join(base, "cert")
	domain := "panel.example.com"
	dir := path.Join(certDir, domain)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("建宝塔证书目录失败: %v", err)
	}
	fullchain := path.Join(dir, "fullchain.pem")
	privkey := path.Join(dir, "privkey.pem")
	if err := os.WriteFile(fullchain, []byte("chain"), 0o600); err != nil {
		t.Fatalf("写 fullchain 失败: %v", err)
	}
	if err := os.WriteFile(privkey, []byte("key"), 0o600); err != nil {
		t.Fatalf("写 privkey 失败: %v", err)
	}
	t.Setenv("BT_PANEL_MARKER", marker)
	t.Setenv("BT_NGINX_MARKER", filepath.Join(base, "no-nginx"))
	t.Setenv("CONF_DIR", filepath.Join(base, "conf"))
	t.Setenv("CERT_DIR", certDir)

	cert, key, ok := ResolveTunnelTLS(domain)
	if !ok || cert != fullchain || key != privkey {
		t.Fatalf("宝塔证书布局解析 = (%q,%q,%v)，期望 (%q,%q,true)", cert, key, ok, fullchain, privkey)
	}
}

// ---- 监督器：证书变化切 ws/wss ----

// TestGostServerSwitchesToWSSWhenCertAvailable：无证书时 ws（提示一次），证书出现 → 重启换 wss，
// 证书路径变化 → 重启，证书消失 → 重启回 ws。
func TestGostServerSwitchesToWSSWhenCertAvailable(t *testing.T) {
	e := newGostTestEnv(t, map[string]string{
		relayCfgEnabled:    "1",
		relayCfgKey:        relayTestKey,
		relayCfgTunnelPort: "12345",
	})
	e.setRelays(1, nil)

	var mu sync.Mutex
	available := false
	altCert := false
	var certHost string
	e.server.tunnelHost = "tunnel.example.com"
	e.server.resolveCert = func(host string) (string, string, bool) {
		mu.Lock()
		defer mu.Unlock()
		certHost = host
		if !available {
			return "", "", false
		}
		if altCert {
			return "/data/certs/alt/fullchain.pem", "/data/certs/alt/privkey.pem", true
		}
		return "/etc/nginx/ssl/tunnel.example.com.pem", "/etc/nginx/ssl/tunnel.example.com.key", true
	}
	var buf bytes.Buffer
	e.server.logger = log.New(&buf, "", 0)

	e.reconcile()
	if got := e.spawn.callCount(); got != 1 {
		t.Fatalf("首次应启动 1 次，实际 %d 次", got)
	}
	if certHost != "tunnel.example.com" {
		t.Fatalf("证书解析应收到 TunnelHost，实际 %q", certHost)
	}
	cfg := readGostConfigAt(t, e.spawn.lastCall().Config)
	if !strings.Contains(cfg, "listener:\n    type: ws\n") || strings.Contains(cfg, "type: wss") {
		t.Fatalf("无证书时应写明文 ws：\n%s", cfg)
	}
	if e.server.tls {
		t.Fatal("无证书时不应记录 tls=true")
	}

	// 再 reconcile 一次：不应重启；回退提示只记一条。
	e.reconcile()
	if got := e.spawn.callCount(); got != 1 {
		t.Fatalf("配置未变不应重启，实际启动 %d 次", got)
	}
	if n := strings.Count(buf.String(), "回退明文 ws"); n != 1 {
		t.Fatalf("回退明文 ws 日志应只打一次，实际 %d 次：%q", n, buf.String())
	}

	// 证书变为可用 → 停旧进程并重启为 wss。
	mu.Lock()
	available = true
	mu.Unlock()
	e.reconcile()

	first := e.spawn.procAt(0)
	if first == nil || !first.wasStopped() {
		t.Fatal("证书变为可用后应停掉旧的 ws 进程")
	}
	if got := e.spawn.callCount(); got != 2 {
		t.Fatalf("证书可用应触发一次重启，累计启动 %d 次", got)
	}
	wssCfg := readGostConfigAt(t, e.spawn.lastCall().Config)
	for _, want := range []string{
		"listener:\n    type: wss\n    tls:\n",
		`certFile: '/etc/nginx/ssl/tunnel.example.com.pem'`,
		`keyFile: '/etc/nginx/ssl/tunnel.example.com.key'`,
	} {
		if !strings.Contains(wssCfg, want) {
			t.Fatalf("切 wss 后配置缺少 %q：\n%s", want, wssCfg)
		}
	}
	if !e.server.tls || e.server.certFile != "/etc/nginx/ssl/tunnel.example.com.pem" {
		t.Fatalf("运行态应记录 tls 与证书路径：tls=%v cert=%q", e.server.tls, e.server.certFile)
	}

	// wss 且证书路径不变 → 不重复重启。
	e.reconcile()
	if got := e.spawn.callCount(); got != 2 {
		t.Fatalf("wss 配置未变不应重启，累计启动 %d 次", got)
	}

	// 证书路径变化（换证书目录/文件）→ 重启。
	mu.Lock()
	altCert = true
	mu.Unlock()
	e.reconcile()
	second := e.spawn.procAt(1)
	if second == nil || !second.wasStopped() {
		t.Fatal("证书路径变化应停掉旧进程")
	}
	if got := e.spawn.callCount(); got != 3 {
		t.Fatalf("证书路径变化应再重启一次，累计启动 %d 次", got)
	}
	if cfg := readGostConfigAt(t, e.spawn.lastCall().Config); !strings.Contains(cfg, "/data/certs/alt/fullchain.pem") {
		t.Fatalf("新配置应使用新证书路径：\n%s", cfg)
	}

	// 证书消失 → 重启回明文 ws。
	mu.Lock()
	available = false
	mu.Unlock()
	e.reconcile()
	if got := e.spawn.callCount(); got != 4 {
		t.Fatalf("证书消失应重启回 ws，累计启动 %d 次", got)
	}
	backCfg := readGostConfigAt(t, e.spawn.lastCall().Config)
	if !strings.Contains(backCfg, "listener:\n    type: ws\n") || strings.Contains(backCfg, "type: wss") {
		t.Fatalf("证书消失后应回退明文 ws：\n%s", backCfg)
	}
	if e.server.tls {
		t.Fatal("回退 ws 后运行态 tls 应为 false")
	}
}

// TestGostServerTLSIPFallbackLogsOnce：TunnelHost 是 IP（走默认 ResolveTunnelTLS）→ ws 且日志说明一次。
func TestGostServerTLSIPFallbackLogsOnce(t *testing.T) {
	setTunnelCertEnv(t)
	e := newGostTestEnv(t, map[string]string{relayCfgEnabled: "1", relayCfgKey: relayTestKey})
	e.setRelays(1, nil)
	e.server.tunnelHost = "127.0.0.1"
	e.server.resolveCert = ResolveTunnelTLS
	var buf bytes.Buffer
	e.server.logger = log.New(&buf, "", 0)

	e.reconcile()
	e.reconcile()

	cfg := readGostConfigAt(t, e.spawn.lastCall().Config)
	if !strings.Contains(cfg, "listener:\n    type: ws\n") || strings.Contains(cfg, "type: wss") {
		t.Fatalf("IP 隧道主机应使用明文 ws：\n%s", cfg)
	}
	if n := strings.Count(buf.String(), "是 IP"); n != 1 {
		t.Fatalf("IP 回退日志应只打一次，实际 %d 次：%q", n, buf.String())
	}
}

// TestGostServerLogOmitsKey：启动/重启日志不得包含隧道认证密钥。
func TestGostServerLogOmitsKey(t *testing.T) {
	e := newGostTestEnv(t, map[string]string{
		relayCfgEnabled:    "1",
		relayCfgKey:        relayTestKey,
		relayCfgTunnelPort: "12345",
	})
	e.setRelays(1, nil)
	var buf bytes.Buffer
	e.server.logger = log.New(&buf, "", 0)

	e.reconcile()
	e.set(relayCfgTunnelPort, "12999")
	e.reconcile()

	out := buf.String()
	if !strings.Contains(out, "gost -C") {
		t.Fatalf("启动日志应说明用 -C 配置文件启动，实际 %q", out)
	}
	if strings.Contains(out, relayTestKey) {
		t.Fatalf("日志泄露了隧道认证密钥：%q", out)
	}
	if !strings.Contains(out, "relay+ws://relay:***@0.0.0.0:12999") {
		t.Fatalf("重启日志应带打码地址描述，实际 %q", out)
	}
}

// TestGostServerConfigWriteFailureBackoff：配置写不了（资产目录被同名文件占住）→ 不启动、安排退避。
func TestGostServerConfigWriteFailureBackoff(t *testing.T) {
	e := newGostTestEnv(t, map[string]string{relayCfgEnabled: "1", relayCfgKey: relayTestKey})
	e.setRelays(1, nil)

	// 把 <root>/gost 做成普通文件，MkdirAll 必然失败。
	blocker := filepath.Join(e.root, "gost")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("造阻塞文件失败: %v", err)
	}

	e.reconcile()
	if got := e.spawn.callCount(); got != 0 {
		t.Fatalf("配置写失败时不该启动 gost，实际启动 %d 次", got)
	}
	if e.server.nextAttempt.IsZero() {
		t.Fatal("配置写失败后应安排退避")
	}
	if got := e.prepareCalls(); got != 0 {
		t.Fatalf("配置写失败前不应走到二进制准备? 实际准备 %d 次", got)
	}
}

// 编译期确认 newGostServer 会采用注入的 ResolveCert；未注入时走导出的默认实现。
func TestNewGostServerTLSResolverDefaults(t *testing.T) {
	var called bool
	wantCert := "/tmp/cert.pem"
	s := newGostServer(GostServerOptions{
		Settings:   NewRelaySettingsWithLoader(func(context.Context) (map[string]string, error) { return nil, nil }, 0),
		Logger:     log.New(&bytes.Buffer{}, "", 0),
		TunnelHost: "  tunnel.example.com  ",
		ResolveCert: func(host string) (string, string, bool) {
			called = true
			if host != "tunnel.example.com" {
				t.Fatalf("TunnelHost 应去空白后再传入，实际 %q", host)
			}
			return wantCert, "/tmp/key.pem", true
		},
	})
	tlsOn, cert, key := s.resolveTunnelTLS()
	if !called {
		t.Fatal("应调用注入的 ResolveCert")
	}
	if !tlsOn || cert != wantCert || key != "/tmp/key.pem" {
		t.Fatalf("resolveTunnelTLS = (%v,%q,%q)，期望启用并返回路径", tlsOn, cert, key)
	}

	// 没有 TunnelHost 时即使解析器返回 ok 也不启用（空主机无证书域名）。
	s.tunnelHost = ""
	if tlsOn, _, _ := s.resolveTunnelTLS(); tlsOn {
		t.Fatal("TunnelHost 为空时不该启用 wss")
	}

	// 未注入 ResolveCert 时默认用 ResolveTunnelTLS（IP 主机必为明文）。
	def := newGostServer(GostServerOptions{
		Settings:   NewRelaySettingsWithLoader(func(context.Context) (map[string]string, error) { return nil, nil }, 0),
		Logger:     log.New(&bytes.Buffer{}, "", 0),
		TunnelHost: "127.0.0.1",
	})
	if def.resolveCert == nil {
		t.Fatal("未注入 ResolveCert 时应回落到 ResolveTunnelTLS")
	}
	if tlsOn, _, _ := def.resolveTunnelTLS(); tlsOn {
		t.Fatal("IP 隧道主机用默认解析器不该启用 wss")
	}
}
