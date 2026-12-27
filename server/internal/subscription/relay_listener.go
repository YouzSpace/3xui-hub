package subscription

// 订阅分发（前置入口）的 1919 监听器与监督器。
//
// 1919 是给前置机 nginx 回源用的入口：GET /api/sub/:token 先校验 X-Relay-Key，
// 再交给现有 subscription.Handler（保证与 8080 的输出逐字节一致）；
// GET /sub-relay/install.sh 复用面板的 token 鉴权安装脚本端点。
// 其余路径/方法一律 404 —— 用独立 gin 引擎天然不经过 8080 的 404 探测限流，
// 也不暴露管理端路由。
//
// 监听生命周期由 RunRelaySupervisor 每 5 秒 reconcile 一次：总开关关闭 → 停，
// 监听地址变化 → 重启，监听失败只记日志等下一轮重试。

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	// 1919 的 http.Server 超时（订阅正文可能 MB 级，写超时给 60s）。
	relayReadHeaderTimeout = 10 * time.Second
	relayReadTimeout       = 30 * time.Second
	relayWriteTimeout      = 60 * time.Second
	relayIdleTimeout       = 120 * time.Second
	relayShutdownTimeout   = 5 * time.Second

	// relayRecheckSeconds 是监督器默认的 reconcile 间隔（SUB_RELAY_RECHECK_SECONDS 可覆盖）。
	relayRecheckSeconds = 5
)

// RelayListener 是 1919 的独立 HTTP 监听器。
type RelayListener struct {
	addr     string
	settings *RelaySettings
	handler  *Handler
	logger   *log.Logger
	// sources 是来源 IP 白名单判定器；nil = 不做来源限制（旧行为）。
	sources *relaySourceGuard
	// heartbeat 在来源和密钥校验都通过后接收前置机心跳；nil = 不记录心跳。
	heartbeat func(ctx context.Context, host, configVersion string) error
	// installHandler 是面板注入的安装脚本站点处理器；nil = 不开放该路由。
	installHandler gin.HandlerFunc

	mu     sync.Mutex
	ln     net.Listener
	srv    *http.Server
	actual string
}

// NewRelayListener 构造监听器；addr 传 ":0" 时由系统分配端口（测试用）。
func NewRelayListener(addr string, settings *RelaySettings, h *Handler, logger *log.Logger) *RelayListener {
	if logger == nil {
		logger = log.Default()
	}
	return &RelayListener{addr: addr, settings: settings, handler: h, logger: logger}
}

// newRelayListenerWithGuard 构造带来源白名单的监听器；sources 为 nil 时等价 NewRelayListener。
func newRelayListenerWithGuard(addr string, settings *RelaySettings, h *Handler, logger *log.Logger, sources *relaySourceGuard) *RelayListener {
	l := NewRelayListener(addr, settings, h, logger)
	l.sources = sources
	return l
}

// Start 开始监听；net.Listen 失败时把 error 交给调用方（监督器负责记日志并下轮重试）。
// 已在运行时为幂等空操作。
func (l *RelayListener) Start() error {
	if l == nil {
		return errors.New("订阅中继监听器未初始化")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.srv != nil {
		return nil
	}

	ln, err := net.Listen("tcp", l.addr)
	if err != nil {
		return fmt.Errorf("订阅中继监听 %s 失败: %w", l.addr, err)
	}
	srv := &http.Server{
		Handler:           l.engine(),
		ReadHeaderTimeout: relayReadHeaderTimeout,
		ReadTimeout:       relayReadTimeout,
		WriteTimeout:      relayWriteTimeout,
		IdleTimeout:       relayIdleTimeout,
	}
	l.ln = ln
	l.srv = srv
	l.actual = ln.Addr().String()

	logger, actual := l.logger, l.actual
	go func() {
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			if logger != nil {
				logger.Printf("订阅中继监听 %s 异常退出: %v", actual, serveErr)
			}
		}
	}()
	return nil
}

// Stop 关闭监听器：Shutdown 最多等 5 秒处理在途请求，超时则强制关闭。
func (l *RelayListener) Stop(ctx context.Context) error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	srv := l.srv
	ln := l.ln
	l.srv = nil
	l.ln = nil
	l.actual = ""
	l.mu.Unlock()

	if srv == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), relayShutdownTimeout)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		// Shutdown 超时后强制关掉底层监听，保证端口一定释放。
		if ln != nil {
			_ = ln.Close()
		}
		return fmt.Errorf("关闭订阅中继监听失败: %w", err)
	}
	return nil
}

// Addr 返回实际监听地址（测试用 ":0" 时拿到系统分配的端口）。
func (l *RelayListener) Addr() string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.actual != "" {
		return l.actual
	}
	return l.addr
}

// engine 构造 1919 专用的最小 gin 引擎：只挂一个订阅路由 + 统一 404。
func (l *RelayListener) engine() http.Handler {
	r := gin.New()
	r.Use(gin.Recovery())
	// 关掉 gin 的自动重定向/方法协商：/api/sub/x/ 之类的路径必须落到 404，
	// 不能 301/307 到正确路由（前置机只该看到「通」或「拒绝」两种结果）。
	r.RedirectTrailingSlash = false
	r.RedirectFixedPath = false
	r.HandleMethodNotAllowed = false

	// 中间件顺序固定：先来源 IP 白名单，再 X-Relay-Key —— 被来源拒的请求
	// 不会走到 key 校验，响应只暴露来源错误，不泄露 key 是否正确。
	r.GET("/api/sub/:token", l.sourceGuard(), l.keyGuard(), l.heartbeatGuard(), l.showSubscription)
	r.GET("/sub-relay/install.sh", l.sourceGuard(), l.installGuard())
	r.NoRoute(func(c *gin.Context) {
		c.Header("Content-Type", "text/plain; charset=UTF-8")
		c.String(http.StatusNotFound, "[404] not found\n")
	})
	return r
}

func (l *RelayListener) installGuard() gin.HandlerFunc {
	return func(c *gin.Context) {
		if l.installHandler == nil {
			c.Header("Content-Type", "text/plain; charset=UTF-8")
			c.String(http.StatusNotFound, "[404] not found\n")
			return
		}
		l.installHandler(c)
	}
}

// sourceGuard 校验请求来源 IP 白名单（在 keyGuard 之前）。
//
// 只放行回环与本机配置的前置机地址（sub_relays.addr）；白名单查询出错时
// fail-closed（非回环一律拒）。sources == nil 时直接放行，保持旧行为。
func (l *RelayListener) sourceGuard() gin.HandlerFunc {
	return func(c *gin.Context) {
		if l.sources == nil {
			c.Next()
			return
		}
		if !l.sources.allowed(c.Request.Context(), c.Request.RemoteAddr) {
			c.Header("Content-Type", "text/plain; charset=UTF-8")
			c.String(http.StatusForbidden, relaySourceDenyBody)
			c.Abort()
			return
		}
		c.Next()
	}
}

// keyGuard 校验 X-Relay-Key。
//
// 未配置密钥时一律拒绝（fail closed）：空密钥等于没有门禁，1919 会变成公开订阅口。
// 比较用常量时间，避免按字节提前返回泄露密钥前缀。
func (l *RelayListener) keyGuard() gin.HandlerFunc {
	return func(c *gin.Context) {
		want := ""
		if l.settings != nil {
			want = l.settings.RelayKey(c.Request.Context())
		}
		got := c.GetHeader("X-Relay-Key")
		if want == "" || subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			c.Header("Content-Type", "text/plain; charset=UTF-8")
			c.String(http.StatusForbidden, "[403] relay key invalid\n")
			c.Abort()
			return
		}
		c.Next()
	}
}

// heartbeatGuard 接收前置机固定探针请求的心跳。
//
// 它必须排在 sourceGuard / keyGuard 之后：只有来源和密钥都通过才读取 nginx
// 注入的 X-Relay-Host / X-Relay-Config。普通订阅流量不更新心跳，避免用户请求
// 掩盖前置机探针/隧道已经失效。回调失败不改变订阅响应。
func (l *RelayListener) heartbeatGuard() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.Param("token") != "__probe" || l.heartbeat == nil {
			c.Next()
			return
		}
		host := strings.TrimSpace(c.GetHeader("X-Relay-Host"))
		configVersion := strings.TrimSpace(c.GetHeader("X-Relay-Config"))
		if host == "" || configVersion == "" {
			c.Next()
			return
		}
		if err := l.heartbeat(c.Request.Context(), host, configVersion); err != nil && l.logger != nil {
			l.logger.Printf("订阅中继心跳处理失败（host=%s）: %v", host, err)
		}
		c.Next()
	}
}

// showSubscription 复用 8080 的订阅 Handler（输出逐字节一致）。
func (l *RelayListener) showSubscription(c *gin.Context) {
	if l.handler == nil {
		c.Header("Content-Type", "text/plain; charset=UTF-8")
		c.String(http.StatusInternalServerError, "[500] subscription handler missing\n")
		return
	}
	l.handler.Show(c)
}

// RelaySupervisorOptions 是 1919 监督器的装配参数（对齐 GostServerOptions 风格）。
type RelaySupervisorOptions struct {
	// Settings 提供总开关与监听地址（订阅分发设置缓存）。
	Settings *RelaySettings
	// Handler 是订阅 Handler（输出与 8080 逐字节一致）。
	Handler *Handler
	// Logger 为空用标准日志。
	Logger *log.Logger
	// SourceAllowlist 返回 sub_relays.addr 原始字符串（IP 或域名），
	// 由 routes.go 注入 SQL 查询（subscription 包不 import admin）。
	// 为 nil 时不做来源 IP 限制（未接线/测试兼容，保持旧行为）；
	// 返回空列表时只放行回环；返回错误时 fail-closed（非回环一律拒）。
	SourceAllowlist RelaySourceAllowlistFunc
	// Heartbeat 在 tunnel 前置机的固定探针通过来源与密钥校验后调用。
	// 由 main 注入，subscription 包不 import admin。
	Heartbeat func(ctx context.Context, host, configVersion string) error
	// InstallHandler 让已经安装好的前置机代理安装脚本，供后续一键安装复用。
	InstallHandler gin.HandlerFunc
	// LookupHost 解析白名单里的域名（测试注入用）；nil 用 net.DefaultResolver.LookupHost。
	LookupHost func(ctx context.Context, host string) ([]string, error)
}

// RunRelaySupervisor 按固定间隔 reconcile 1919 监听器的启停，直到 ctx 结束。
//
// 薄包装：等价于 RunRelaySupervisorWithOptions 且不启用来源 IP 白名单（旧行为）。
func RunRelaySupervisor(ctx context.Context, settings *RelaySettings, h *Handler, logger *log.Logger) {
	RunRelaySupervisorWithOptions(ctx, RelaySupervisorOptions{
		Settings: settings,
		Handler:  h,
		Logger:   logger,
	})
}

// RunRelaySupervisorWithOptions 按固定间隔 reconcile 1919 监听器的启停，直到 ctx 结束。
//
// 间隔读 SUB_RELAY_RECHECK_SECONDS（秒，<=0 / 非法 → 5 秒）。
// 监听失败只记日志，下一轮继续重试；ctx.Done 时停掉监听再返回。
func RunRelaySupervisorWithOptions(ctx context.Context, opts RelaySupervisorOptions) {
	logger := opts.Logger
	if logger == nil {
		logger = log.Default()
	}
	if opts.Settings == nil || opts.Handler == nil {
		logger.Printf("订阅中继监督器未启动：设置或订阅 Handler 为空")
		return
	}
	sup := &relaySupervisor{
		settings:       opts.Settings,
		handler:        opts.Handler,
		logger:         logger,
		interval:       relayRecheckInterval(),
		sources:        newRelaySourceGuard(opts.SourceAllowlist, opts.LookupHost, logger),
		heartbeat:      opts.Heartbeat,
		installHandler: opts.InstallHandler,
	}
	sup.run(ctx)
}

// relaySupervisor 保存监督器的运行态（没有全局状态，进程内单实例）。
type relaySupervisor struct {
	settings *RelaySettings
	handler  *Handler
	logger   *log.Logger
	interval time.Duration
	// sources 是来源 IP 白名单判定器；nil = 不启用来源限制。监听器重启时沿用同一份缓存。
	sources        *relaySourceGuard
	heartbeat      func(ctx context.Context, host, configVersion string) error
	installHandler gin.HandlerFunc

	current *RelayListener
	curAddr string
	started bool
}

func (s *relaySupervisor) run(ctx context.Context) {
	s.reconcile(ctx)
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			s.stopCurrent("进程退出", context.Background())
			return
		case <-ticker.C:
			s.reconcile(ctx)
		}
	}
}

// reconcile 让实际监听状态向设置靠拢：关 → 停；地址变 → 重启；起不来 → 下轮再试。
func (s *relaySupervisor) reconcile(ctx context.Context) {
	if !s.settings.Enabled(ctx) {
		if s.current != nil {
			s.stopCurrent("总开关关闭", context.Background())
		}
		return
	}

	addr := s.settings.ListenAddr(ctx)
	if s.current != nil && addr == s.curAddr {
		return
	}
	if s.current != nil {
		s.stopCurrent("监听地址变更 → "+addr, context.Background())
	}

	listener := newRelayListenerWithGuard(addr, s.settings, s.handler, s.logger, s.sources)
	listener.heartbeat = s.heartbeat
	listener.installHandler = s.installHandler
	if err := listener.Start(); err != nil {
		s.logger.Printf("订阅中继监听 %s 失败: %v（%s 后重试）", addr, err, s.interval)
		return
	}
	s.current, s.curAddr = listener, addr
	if s.started {
		s.logger.Printf("订阅中继监听已重启: %s", listener.Addr())
	} else {
		s.logger.Printf("订阅中继监听已启动（首次）: %s", listener.Addr())
		s.started = true
	}
}

// stopCurrent 停掉当前监听并清空运行态；失败也只记日志（下一轮会再次尝试）。
func (s *relaySupervisor) stopCurrent(reason string, ctx context.Context) {
	listener := s.current
	s.current, s.curAddr = nil, ""
	if listener == nil {
		return
	}
	addr := listener.Addr()
	if err := listener.Stop(ctx); err != nil {
		s.logger.Printf("订阅中继监听停止失败（%s，%s）: %v", reason, addr, err)
		return
	}
	s.logger.Printf("订阅中继监听已停止（%s，%s）", reason, addr)
}

// relayRecheckInterval 读 SUB_RELAY_RECHECK_SECONDS；缺省/非法/<=0 一律 5 秒。
func relayRecheckInterval() time.Duration {
	raw := strings.TrimSpace(os.Getenv("SUB_RELAY_RECHECK_SECONDS"))
	if raw == "" {
		return relayRecheckSeconds * time.Second
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds <= 0 {
		return relayRecheckSeconds * time.Second
	}
	return time.Duration(seconds) * time.Second
}
