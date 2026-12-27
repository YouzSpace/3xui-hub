package subscription

// 面板侧 gost 服务端（前置机隧道模式）的托管。
//
// 背景：前置机隧道模式下，前置机上的 gost 客户端（-F relay+ws://relay:<key>@面板:11919）
// 要回连面板的 gost 服务端，再由它转到本机 1919（1919 的监听器见 relay_listener.go）。
// 以前这个服务端靠人手敲 `gost -L relay+ws://…`，机器重启 / 进程被杀就断，前置入口静默失效。
// 现在托管进面板进程：
//
//   - 按需：前置入口总开关（sub_relay_enabled）打开 **且** sub_relays 里存在 mode='tunnel'
//     的行才需要跑；任一不满足就停掉（没在跑就什么都不做，连 gost 都不下载）；
//   - 二进制来自 manifest.json 的 gost 段（gost.default 版本）：tar.gz 缓存在
//     <资产根>/gost/（与 /node-bin/gost-linux-<arch> 分发同一份），解出的可执行文件落
//     <资产根>/gost/bin/gost（0755）；
//   - 隧道认证：服务端监听 relay:<共享密钥>@0.0.0.0:<隧道端口>，用户名固定 relay、
//     密码取 sub_relay_key（与前置机安装脚本同一对凭据；实测不带凭据会被拒 unauthorized）；
//   - 启动方式：每次启动/重启按当前端口/密钥/TLS 重写 <资产根>/gost/config.yaml（0600 原子写），
//     用 `gost -C config.yaml` 启动（密钥不进命令行/日志）；TunnelHost 是域名且面板域名证书两文件存在时
//     listener 用 wss + tls.certFile/keyFile，否则回退明文 ws 并只提示一次；
//   - 防跳板：relay handler 的 forwarder 固定转发到面板本机 1919（客户端请求的目标地址被忽略），
//     metadata.bind=false 关闭远程 BIND（gost 3.3.3 实测 bypass 对 relay 不生效，故不采用）；
//   - 进程退出记退出码并按退避重拉，端口/密钥/TLS 变化重启，ctx 结束时先 SIGTERM 再按需 Kill。
//
// 节奏与 RunRelaySupervisor 一致（relayRecheckInterval，SUB_RELAY_RECHECK_SECONDS 可调），
// 不新增配置键。

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"controlhub-server/internal/nodeapi"
)

const (
	// gostRelayUser 是隧道认证用户名（固定 relay，前置机安装脚本写的是同一个）。
	gostRelayUser = "relay"
	// gostBinaryName 是 tar.gz 内的可执行文件名，也是落盘文件名。
	gostBinaryName = "gost"
	// gostArchiveSubdir 是 tar.gz 缓存目录（与 nodeapi 的 gost 分发同目录，互不重复下载）。
	gostArchiveSubdir = "gost"
	// gostBinarySubdir 是解压后可执行文件的目录（<资产根>/gost/bin/gost）。
	gostBinarySubdir = "gost/bin"

	// gostStopTimeout 是 SIGTERM 之后等待进程自行退出的最长时间，超时 Kill。
	gostStopTimeout = 5 * time.Second
	// gostBackoffBase / gostBackoffMax 是失败重试的退避曲线（首次 30s 起步，封顶 10 分钟）：
	// gost 压缩包 18MB，绝不能每 5 秒重下一遍。
	gostBackoffBase = 30 * time.Second
	gostBackoffMax  = 10 * time.Minute
	// gostStableRun 是「这次启动算成功」的最短存活时间：活过它的进程再退出时退避从头算。
	gostStableRun = time.Minute
	// gostLogRepeat 是同一错误的最小日志间隔（状态不变就别刷屏）。
	gostLogRepeat = time.Minute
	// gostDownloadTimeout 是自取 gost 压缩包的 HTTP 超时（18MB，给足时间）。
	gostDownloadTimeout = 60 * time.Second
)

// gostListenDesc 是打日志用的地址描述（密码打码，日志里不留密钥；wss/ws 反映 listener 类型）。
func gostListenDesc(port int, tlsOn bool) string {
	scheme := "ws"
	if tlsOn {
		scheme = "wss"
	}
	return fmt.Sprintf("relay+%s://%s:***@0.0.0.0:%d", scheme, gostRelayUser, port)
}

// GostServerOptions 是监督器的装配参数。
type GostServerOptions struct {
	// Settings 提供总开关、隧道端口与共享密钥（订阅分发设置缓存）。
	Settings *RelaySettings
	// AssetRoot 是资产目录（manifest.json 与 gost/ 缓存所在），空则 ../assets。
	AssetRoot string
	// TunnelRelays 返回 sub_relays 里 mode='tunnel' 的行数。
	// 由 routes.go 注入 SQL 查询：subscription 包不 import admin（admin 反过来引用本包）。
	// 为空视为「没有隧道前置机」；返回错误时监督器按「无」处理并下轮重试。
	TunnelRelays func(ctx context.Context) (int, error)
	// Logger 为空用标准日志。
	Logger *log.Logger
	// Interval 是 reconcile 间隔，<=0 用 relayRecheckInterval()。
	Interval time.Duration
	// HTTPClient 下载 gost 压缩包用，空则 60s 超时的默认客户端。
	HTTPClient *http.Client
	// TunnelHost 是隧道对外主机（前置机安装参数 TUNNEL_HOST，主控传入）。
	// 域名且面板域名证书两文件存在时启用 wss，否则回退明文 ws。
	TunnelHost string
	// ResolveCert 是证书解析注入：host → (certFile, keyFile, ok)。nil 时走 ResolveTunnelTLS。
	ResolveCert func(host string) (certFile, keyFile string, ok bool)
}

// RunGostServerSupervisor 按固定间隔 reconcile gost 服务端的启停，直到 ctx 结束。
//
// 与 RunRelaySupervisor 同构：起不来只记日志，下一轮重试；ctx.Done 时停掉子进程再返回。
func RunGostServerSupervisor(ctx context.Context, opts GostServerOptions) {
	s := newGostServer(opts)
	if s.settings == nil {
		s.logger.Printf("gost 隧道服务端监督器未启动：订阅分发设置为空")
		return
	}
	s.run(ctx)
}

// gostServer 保存监督器的运行态（进程内单实例，没有全局状态）。
type gostServer struct {
	settings     *RelaySettings
	assetRoot    string
	tunnelRelays func(context.Context) (int, error)
	tunnelHost   string
	resolveCert  func(host string) (certFile, keyFile string, ok bool)
	logger       *log.Logger
	interval     time.Duration
	httpClient   *http.Client
	now          func() time.Time
	goos         string

	// prepare / spawn 是二进制准备与进程启动的注入点（测试替换，生产走默认实现）。
	// spawn 收到的是可执行文件路径与 gost -C 用的配置文件路径。
	prepare func() (string, error)
	spawn   func(bin, configPath string) (gostProcess, error)

	// proc 是当前受托管子进程；port / key / tls / certFile / keyFile 是它启动时用的配置。
	proc      gostProcess
	port      int
	key       string
	tls       bool
	certFile  string
	keyFile   string
	startedAt time.Time
	started   bool
	// failures / nextAttempt 是失败退避（成功后清零）。
	failures    int
	nextAttempt time.Time
	// logged / loggedOnce 是日志限频（同一 key 一分钟一条 / 整个进程只打一次）。
	logged     map[string]time.Time
	loggedOnce map[string]bool
}

// newGostServer 构造监督器并填好生产实现。
func newGostServer(opts GostServerOptions) *gostServer {
	logger := opts.Logger
	if logger == nil {
		logger = log.Default()
	}
	interval := opts.Interval
	if interval <= 0 {
		interval = relayRecheckInterval()
	}
	root := strings.TrimSpace(opts.AssetRoot)
	if root == "" {
		root = filepath.Join("..", "assets")
	}
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: gostDownloadTimeout}
	}
	resolveCert := opts.ResolveCert
	if resolveCert == nil {
		resolveCert = ResolveTunnelTLS
	}
	s := &gostServer{
		settings:     opts.Settings,
		assetRoot:    root,
		tunnelRelays: opts.TunnelRelays,
		tunnelHost:   strings.TrimSpace(opts.TunnelHost),
		resolveCert:  resolveCert,
		logger:       logger,
		interval:     interval,
		httpClient:   client,
		now:          time.Now,
		goos:         runtime.GOOS,
		logged:       map[string]time.Time{},
		loggedOnce:   map[string]bool{},
	}
	s.prepare = s.prepareBinary
	s.spawn = func(bin, configPath string) (gostProcess, error) {
		return startGostProcess(bin, configPath, logger.Writer())
	}
	return s
}

func (s *gostServer) run(ctx context.Context) {
	s.reconcile(ctx)
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			s.stop("面板进程退出")
			return
		case <-ticker.C:
			s.reconcile(ctx)
		}
	}
}

// reconcile 让实际运行状态向设置靠拢：
// 关 / 没有隧道前置机 → 停；端口变 → 重启；进程已退出 → 退避后重拉。
func (s *gostServer) reconcile(ctx context.Context) {
	s.reap()

	if !s.settings.Enabled(ctx) {
		if s.proc != nil {
			s.stop("前置入口总开关关闭")
		}
		s.resetBackoff()
		return
	}

	count, err := s.countTunnelRelays(ctx)
	if err != nil {
		// 表不存在 / 查询失败一律按「没有隧道前置机」处理，下一轮再试（日志限频）。
		s.logLimited("relays", "查询隧道模式前置机失败（按无处理，%s 后重试）: %v", s.interval, err)
		count = 0
	}
	if count == 0 {
		if s.proc != nil {
			s.stop("没有隧道模式的前置机")
		}
		return
	}

	port := s.settings.TunnelPort(ctx)
	// 缓存里的共享密钥（不强制刷新）：密钥被管理员改掉后旧进程还在用旧密码，
	// 前置机的 gost 客户端会一直认证失败 —— 所以密钥变了也要重启。
	key := strings.TrimSpace(s.settings.RelayKey(ctx))

	// TLS 判定每轮按当前隧道主机与证书重新做：证书从无到有/从有到无都要触发重启切 wss/ws。
	tlsOn, certFile, keyFile := s.resolveTunnelTLS()
	if !tlsOn {
		s.logTLSFallback()
	}

	if s.proc != nil {
		tlsSame := s.tls == tlsOn && (!tlsOn || (s.certFile == certFile && s.keyFile == keyFile))
		if s.port == port && (key == "" || key == s.key) && tlsSame {
			s.markHealthy()
			return
		}
		reason := fmt.Sprintf("隧道端口变更 %d → %d", s.port, port)
		if key != "" && key != s.key {
			reason = "隧道认证密钥变更"
		} else if s.port == port && !tlsSame {
			reason = "隧道 TLS/证书配置变更"
		}
		s.stop(reason)
	}

	// 非 linux 面板不托管 gost：本地 Windows/macOS 开发时只打一条日志，不当成错误。
	// （gost 二进制只申请 linux 的 amd64/arm64，macOS 开发机上也跑不了这份产物。）
	if s.goos != "linux" {
		s.logOnce("goos", "面板侧 gost 隧道服务端未启动：当前系统是 %s，只有 linux 面板需要托管（隧道模式前置机回源用）", s.goos)
		return
	}

	if now := s.now(); now.Before(s.nextAttempt) {
		return // 退避中，别每轮都重试（尤其别重复下载 18MB）
	}

	// 隧道必须认证：密码取共享密钥（缺就生成一次，与安装脚本同一把）。取不到就不启动。
	key, err = s.settings.EnsureRelayKey(ctx)
	key = strings.TrimSpace(key)
	if err != nil || key == "" {
		s.fail(fmt.Sprintf("获取隧道认证密钥失败: %v", err))
		return
	}

	// 每次启动/重启都按当前端口/密钥/TLS 重写配置文件（gost -C config.yaml）。
	// 文件含隧道密钥，写盘用 0600 原子替换；不把密钥打进日志。先写配置再准备二进制，
	// 配置写不了就别白下载/解压 gost。
	configPath := s.configPath()
	if err := writeGostConfigFile(configPath, buildGostConfig(gostConfigSpec{
		Port:     port,
		Key:      key,
		TLS:      tlsOn,
		CertFile: certFile,
		KeyFile:  keyFile,
	})); err != nil {
		s.fail(fmt.Sprintf("写 gost 配置文件失败: %v", err))
		return
	}

	bin, err := s.prepare()
	if err != nil {
		s.fail(fmt.Sprintf("准备 gost 二进制失败: %v", err))
		return
	}

	proc, err := s.spawn(bin, configPath)
	if err != nil {
		s.fail(fmt.Sprintf("启动 gost 服务端失败（%s）: %v", gostListenDesc(port, tlsOn), err))
		return
	}
	s.proc, s.port, s.key, s.tls, s.certFile, s.keyFile, s.startedAt = proc, port, key, tlsOn, certFile, keyFile, s.now()
	desc := gostListenDesc(port, tlsOn)
	if s.started {
		s.logger.Printf("gost 隧道服务端已重启（pid=%d）: gost -C %s（%s）", proc.Pid(), configPath, desc)
	} else {
		s.started = true
		s.logger.Printf("gost 隧道服务端已启动（首次，pid=%d）: gost -C %s（%s）", proc.Pid(), configPath, desc)
	}
}

// configPath 是 gost -C 使用的配置文件路径：<资产根>/gost/config.yaml。
func (s *gostServer) configPath() string {
	return filepath.Join(s.assetRoot, gostArchiveSubdir, gostConfigName)
}

// resolveTunnelTLS 按当前 TunnelHost 调证书解析器，得到本轮是否 wss 与证书两路径。
func (s *gostServer) resolveTunnelTLS() (tlsOn bool, certFile, keyFile string) {
	if s.tunnelHost == "" || s.resolveCert == nil {
		return false, "", ""
	}
	cert, key, ok := s.resolveCert(s.tunnelHost)
	cert, key = strings.TrimSpace(cert), strings.TrimSpace(key)
	if !ok || cert == "" || key == "" {
		return false, "", ""
	}
	return true, cert, key
}

// logTLSFallback 在回退明文 ws 时打一条日志（只打一次，说明原因，不带密钥）。
func (s *gostServer) logTLSFallback() {
	host, isIP := tunnelHostname(s.tunnelHost)
	switch {
	case s.tunnelHost == "":
		s.logOnce("tls-empty", "gost 隧道服务端未配置隧道主机，使用明文 ws（wss 需要域名证书）")
	case isIP:
		s.logOnce("tls-ip", "隧道主机 %s 是 IP，不启用 wss，gost 隧道服务端使用明文 ws", s.tunnelHost)
	default:
		s.logOnce("tls-nocert", "隧道主机 %s 未找到可用的面板域名证书（证书与私钥须存在且非空），gost 隧道服务端回退明文 ws", host)
	}
}

// countTunnelRelays 读「有几台隧道前置机」；未接线时按 0 处理。
func (s *gostServer) countTunnelRelays(ctx context.Context) (int, error) {
	if s.tunnelRelays == nil {
		return 0, nil
	}
	return s.tunnelRelays(ctx)
}

// reap 收掉已退出的子进程：记退出码，按退避安排下一次尝试。
//
// 子进程退出不是「停」，不能静默：隧道断了订阅入口就全挂，日志必须写明原因和重试时间。
func (s *gostServer) reap() {
	proc := s.proc
	if proc == nil {
		return
	}
	select {
	case <-proc.Exited():
	default:
		return
	}
	err := proc.ExitErr()
	pid, port, uptime := proc.Pid(), s.port, s.now().Sub(s.startedAt)
	s.proc, s.port, s.key, s.tls, s.certFile, s.keyFile = nil, 0, "", false, "", ""

	// 活过一个稳定期的进程再退出，说明这次启动是成功的，退避从头算（别越滚越久）。
	if uptime >= gostStableRun {
		s.failures = 0
	}
	s.failures++
	delay := gostBackoffDelay(s.failures)
	s.nextAttempt = s.now().Add(delay)
	s.logger.Printf("gost 隧道服务端进程已退出（pid=%d，端口 %d，%s，运行 %s），%s 后重试",
		pid, port, gostExitDesc(err), uptime.Round(time.Second), delay)
}

// markHealthy 在「进程还活着且不需要改配置」时清掉退避计数。
func (s *gostServer) markHealthy() {
	if s.now().Sub(s.startedAt) >= gostStableRun {
		s.failures = 0
		s.nextAttempt = time.Time{}
	}
}

// fail 记一次失败：累加退避并安排下次重试时间（日志一分钟一条）。
func (s *gostServer) fail(msg string) {
	s.failures++
	delay := gostBackoffDelay(s.failures)
	s.nextAttempt = s.now().Add(delay)
	s.logLimited("fail", "%s（第 %d 次失败，%s 后重试）", msg, s.failures, delay)
}

// resetBackoff 在「不需要跑」时清空退避：下次真的需要时立即可用。
func (s *gostServer) resetBackoff() {
	s.failures = 0
	s.nextAttempt = time.Time{}
}

// stop 停掉当前子进程（SIGTERM → 超时 Kill），失败也只记日志。
func (s *gostServer) stop(reason string) {
	proc := s.proc
	s.proc, s.port, s.key, s.tls, s.certFile, s.keyFile = nil, 0, "", false, "", ""
	if proc == nil {
		return
	}
	pid := proc.Pid()
	if err := proc.Stop(gostStopTimeout); err != nil {
		s.logger.Printf("gost 隧道服务端停止异常（%s，pid=%d）: %v", reason, pid, err)
		return
	}
	s.logger.Printf("gost 隧道服务端已停止（%s，pid=%d）", reason, pid)
	s.resetBackoff()
}

// logLimited 同一 key 一分钟最多打一条（状态不变就别刷屏）。
func (s *gostServer) logLimited(key, format string, args ...any) {
	now := s.now()
	if last, ok := s.logged[key]; ok && now.Sub(last) < gostLogRepeat {
		return
	}
	s.logged[key] = now
	s.logger.Printf(format, args...)
}

// logOnce 整个进程只打一次（配置类状态变化，不会自己恢复）。
func (s *gostServer) logOnce(key, format string, args ...any) {
	if s.loggedOnce[key] {
		return
	}
	s.loggedOnce[key] = true
	s.logger.Printf(format, args...)
}

// gostBackoffDelay 返回第 n 次失败后的等待时间（30s 起步，翻倍，封顶 10 分钟）。
func gostBackoffDelay(n int) time.Duration {
	if n <= 0 {
		return 0
	}
	delay := gostBackoffBase
	for i := 1; i < n; i++ {
		delay *= 2
		if delay >= gostBackoffMax {
			return gostBackoffMax
		}
	}
	return delay
}

// gostExitDesc 把 Wait 的结果描述成「退出码 N」/原因，便于对日志定位。
func gostExitDesc(err error) string {
	if err == nil {
		return "退出码 0"
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if code := ee.ExitCode(); code >= 0 {
			return fmt.Sprintf("退出码 %d", code)
		}
		return "被信号终止"
	}
	return "错误: " + err.Error()
}

// ---- 二进制准备 ----

// prepareBinary 保证 <资产根>/gost/bin/gost 存在（必要时下载 tar.gz + 解压），返回其路径。
//
// 缓存判据：tar.gz 按 manifest 的 sha256 校验，可执行文件比 tar.gz 新就直接用 ——
// 避免每次重拉/重解压 18MB 的包。
func (s *gostServer) prepareBinary() (string, error) {
	asset, err := nodeapi.LoadGostAsset(filepath.Join(s.assetRoot, "manifest.json"), runtime.GOARCH)
	if err != nil {
		return "", err
	}
	archive := filepath.Join(s.assetRoot, gostArchiveSubdir, asset.File)
	binPath := filepath.Join(s.assetRoot, gostBinarySubdir, gostBinaryName)

	if err := s.ensureArchive(asset, archive); err != nil {
		return "", err
	}
	if gostBinaryFresh(binPath, archive) {
		return binPath, nil
	}
	if err := extractGostBinary(archive, binPath); err != nil {
		return "", err
	}
	return binPath, nil
}

// ensureArchive 保证 tar.gz 在本地且 sha256 与 manifest 一致：
// 已一致就直接用（离线/内网部署不联网），缺失或被改就按清单 url 重下。
func (s *gostServer) ensureArchive(asset *nodeapi.GostAsset, archive string) error {
	if gostFileMatches(archive, asset.SHA256) {
		return nil
	}
	if strings.TrimSpace(asset.URL) == "" {
		return fmt.Errorf("本地缺 %s 且资产清单没有下载地址", filepath.Base(archive))
	}
	if err := nodeapi.FetchRemoteAsset(s.httpClient, asset.URL, asset.SHA256, archive); err != nil {
		return fmt.Errorf("下载 %s 失败: %w", filepath.Base(archive), err)
	}
	return nil
}

// gostFileMatches 判断文件存在且 sha256 与期望一致。
func gostFileMatches(p, wantSHA string) bool {
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() || wantSHA == "" {
		return false
	}
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false
	}
	return strings.EqualFold(hex.EncodeToString(h.Sum(nil)), wantSHA)
}

// gostBinaryFresh 判断可执行文件比 tar.gz 新（说明上次已解压过，不用再解）。
func gostBinaryFresh(binPath, archive string) bool {
	binInfo, err := os.Stat(binPath)
	if err != nil || !binInfo.Mode().IsRegular() || binInfo.Size() == 0 {
		return false
	}
	archiveInfo, err := os.Stat(archive)
	if err != nil || !archiveInfo.Mode().IsRegular() {
		return false
	}
	return !binInfo.ModTime().Before(archiveInfo.ModTime())
}

// extractGostBinary 从 tar.gz 里取名为 gost 的常规文件写到 dest（0755，临时文件 + rename）。
//
// 找不到就报错（gost Release 的包内一定是根目录的 gost）；写盘用临时文件 + rename，
// 半截解压不会留下一个「看起来存在但跑不起来」的可执行文件。
func extractGostBinary(archive, dest string) error {
	f, err := os.Open(archive)
	if err != nil {
		return fmt.Errorf("打开 %s 失败: %w", filepath.Base(archive), err)
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("解压 %s 失败: %w", filepath.Base(archive), err)
	}
	defer gz.Close()

	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建 gost 目录失败: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".gost-extract-*")
	if err != nil {
		return fmt.Errorf("创建临时文件失败: %w", err)
	}
	tmpPath := tmp.Name()
	discard := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}

	tr := tar.NewReader(gz)
	found := false
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return discard(fmt.Errorf("读取 %s 失败: %w", filepath.Base(archive), err))
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		// gost Release 的包内是 ./gost（也可能带目录），按 basename 匹配最稳。
		if path.Base(strings.TrimPrefix(hdr.Name, "./")) != gostBinaryName {
			continue
		}
		if _, err := io.Copy(tmp, tr); err != nil {
			return discard(fmt.Errorf("解压 gost 失败: %w", err))
		}
		found = true
		break
	}
	if !found {
		return discard(fmt.Errorf("%s 内没有 %s 文件", filepath.Base(archive), gostBinaryName))
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("写临时文件失败: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("设置 gost 可执行权限失败: %w", err)
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("落盘 gost 失败: %w", err)
	}
	return nil
}

// ---- 子进程 ----

// gostProcess 是受托管子进程的最小抽象：生产实现是 exec.Command，测试注入 fake。
type gostProcess interface {
	Pid() int
	// Exited 在进程退出（且已被 Wait 回收）后关闭。
	Exited() <-chan struct{}
	// ExitErr 返回 Wait 的结果，只在 Exited 关闭后有效。
	ExitErr() error
	// Stop 先 SIGTERM，超时再 Kill，返回后保证进程已回收（不留僵尸）。
	Stop(timeout time.Duration) error
}

// execGostProcess 是 exec.Command 的实现。
type execGostProcess struct {
	cmd     *exec.Cmd
	done    chan struct{}
	waitErr error
}

// gostProcessArgs 是 gost 服务端的启动参数：用配置文件启动（gost -C <configPath>）。
func gostProcessArgs(configPath string) []string {
	return []string{"-C", configPath}
}

// startGostProcess 启动 `gost -C <configPath>`（监听/认证/TLS/限制都在配置文件里，不把密钥放进命令行与 ps）。
//
// gost 自己的连接日志直接接到面板日志（logw），排查「前置机连不上」时能对上时间线。
func startGostProcess(bin, configPath string, logw io.Writer) (gostProcess, error) {
	cmd := exec.Command(bin, gostProcessArgs(configPath)...)
	if logw != nil {
		cmd.Stdout = logw
		cmd.Stderr = logw
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &execGostProcess{cmd: cmd, done: make(chan struct{})}
	go func() {
		p.waitErr = cmd.Wait() // Wait 同时负责回收，别让子进程变僵尸
		close(p.done)
	}()
	return p, nil
}

func (p *execGostProcess) Pid() int {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

func (p *execGostProcess) Exited() <-chan struct{} { return p.done }

func (p *execGostProcess) ExitErr() error { return p.waitErr }

func (p *execGostProcess) Stop(timeout time.Duration) error {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return nil
	}
	if timeout <= 0 {
		timeout = gostStopTimeout
	}
	select {
	case <-p.done:
		return nil
	default:
	}

	// SIGTERM 的返回值不必处理：不支持的平台（或进程已退出）会直接返回错误，
	// 下面照常等超时再用 Kill 兜底，Kill 的错误才是要报给日志的。
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
		return nil
	case <-time.After(timeout):
	}

	// SIGTERM 没反应：强制结束，再等一次（Kill 之后 Wait 一定会返回）。
	killErr := p.cmd.Process.Kill()
	select {
	case <-p.done:
	case <-time.After(timeout):
		if killErr == nil {
			killErr = errors.New("强制结束信号已发送但仍无响应")
		}
		return fmt.Errorf("SIGTERM 超时后强制结束仍未退出: %w", killErr)
	}
	if killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
		return fmt.Errorf("SIGTERM 后超时，强制结束失败: %w", killErr)
	}
	return nil
}
