// Command server 是 ControlHub 面板的 Go 后端入口。
// 与 PHP 后端并存期监听独立端口；前端/MySQL/API 契约不变。
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"controlhub-server/internal/cache"
	"controlhub-server/internal/collector"
	"controlhub-server/internal/config"
	"controlhub-server/internal/domainops"
	"controlhub-server/internal/handler/admin"
	"controlhub-server/internal/httpx"
	"controlhub-server/internal/metrics"
	"controlhub-server/internal/store"
	"controlhub-server/internal/subscription"
	"controlhub-server/internal/task"
	"controlhub-server/internal/tgbot"
	"controlhub-server/internal/userinspect"
	"controlhub-server/internal/ws"

	"github.com/gin-gonic/gin"
)

// Version 是构建版本号，由发布流程通过 -ldflags "-X main.Version=vX.Y.Z" 注入；
// 本地/开发环境未注入时保持 "dev"。用于启动日志与 --version 排查「服务器跑的哪一版」。
var Version = "dev"

func main() {
	// --version：打印构建版本后退出（不连数据库）。供 3hub update 读「当前跑的哪一版」，
	// 版本号由发布流程 -ldflags "-X main.Version=vX.Y.Z" 注入，本地/开发是 "dev"。
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		fmt.Println(Version)
		os.Exit(0)
	}

	// 本地 AI 只读巡查入口：--inspect-users / --inspect-user / --inspect-audit / --inspect-mcp。
	// 必须在 bootstrap 之前拦截：只加载配置并打开数据库，不跑迁移，也不启动 collector、
	// 调度器、HTTP 等任何后台服务；参数非法（含未知参数）的巡查调用也在这里报错退出。
	if userinspect.IsInspectArgs(os.Args[1:]) {
		cfg, err := config.Load(envOr("CONFIG_ENV", config.DefaultEnvPath))
		if err != nil {
			log.Fatalf("启动失败: %v", err)
		}
		db, err := store.Open(cfg.DB)
		if err != nil {
			log.Fatalf("启动失败: %v", err)
		}
		handled, code := userinspect.RunCLI(
			context.Background(), userinspect.NewService(db), os.Args[1:], os.Stdin, os.Stdout, os.Stderr,
		)
		if db != nil {
			_ = db.Close()
		}
		if handled {
			os.Exit(code)
		}
	}

	app, db, err := bootstrap()
	if err != nil {
		log.Fatalf("启动失败: %v", err)
	}
	if db != nil {
		defer db.Close()
	}

	// Telegram 通知（节点离线/支付到账/备份推送，全局共享一个实例）
	tgSender := tgbot.NewSender(db, app.Cfg.AppKey, log.Printf)

	// collector（P6 采集层 + P8a 用户域下发的驱动构造，全局共享一个实例）
	col, colErr := collector.New(collector.Options{
		DB:       db,
		AppKey:   app.Cfg.AppKey,
		Now:      time.Now,
		Logf:     log.Printf,
		TGSender: tgSender,
	})
	if colErr != nil {
		log.Fatalf("初始化 collector 失败: %v", colErr)
	}

	// Redis（#地区功能-14 接线）：地区调度的分配锁、节点实时负载都走它。
	//
	// **连不上不阻断启动**：Redis 是可选增强，面板其余功能（订阅/节点/支付/对账）一律不依赖它。
	// NewFromEnv 探测失败会返回 (nil, nil) —— 只有配置本身非法（REDIS_DB=-1 之类）才返回 error，
	// 那种情况也只降级不退出，把原因打进日志让部署方自己发现。
	// 降级后分配锁退回进程内锁（见 newLocalLocker），单实例部署的功能不受影响；
	// 多实例部署必须装 Redis，否则两个进程的分配互斥会退化成「只在各自进程内互斥」。
	cacheClient, cacheErr := cache.NewFromEnv()
	if cacheErr != nil {
		log.Printf("[cache] Redis 配置非法（检查 REDIS_ADDR / REDIS_DB / REDIS_PASSWORD）: %v", cacheErr)
	}
	if cacheClient.Disabled() {
		log.Printf("[cache] Redis 不可用，调度功能降级（改用进程内锁；多面板实例部署请装 Redis 并配 REDIS_ADDR）")
	} else {
		log.Printf("[cache] Redis 已连接（%s），地区调度使用跨实例分布式锁", envOr("REDIS_ADDR", cache.DefaultAddr))
	}
	// Close 对未启用的 client 是 no-op（nil 接收者安全），无需判空。
	defer func() { _ = cacheClient.Close() }()

	// 默认只听本机：对外必须显式 LISTEN_ADDR=0.0.0.0:8080（或域名/IP）。
	// 部署形态是 nginx 从本机反代到 127.0.0.1:8080，直接暴露 8080 到公网等于
	// 给攻击者一条绕过 nginx、自己填 X-Forwarded-For 的旁路。
	addr := envOr("LISTEN_ADDR", "127.0.0.1:8080")
	router, wsServer, mailDomain, relaySettings, subHandler, subRelayDomain := newRouter(app, col, tgSender, cacheClient)
	// 管理端 API 前缀重写（安全改造 · 任务 C）：必须包在 gin 外层 —— gin 的路由匹配
	// 早于全局中间件，只在 r.Use 里改 URL.Path 不会重新匹配（详见 httpx 包注释）。
	// 每次请求现读 GetAdminPath()，保存新路径后立即生效。
	var handler = httpx.AdminPathHTTPMiddleware(router, writeAPI404Raw)
	srv := &http.Server{
		Handler:           handler,
		Addr:              addr,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	// 优雅退出：收到 SIGINT/SIGTERM 后停止接新连接，给在途请求 15 秒收尾。
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 启动调度器（P9 常驻 goroutine，随服务启动/优雅退出一起关闭）
	startScheduler(ctx, app, db, col, mailDomain, tgSender)

	// 节点指标采集（#地区功能-14）：每 METRICS_INTERVAL_MIN 分钟给每个启用节点写一条
	// node_metrics，作为容量推荐（metrics.Recommend）的历史样本。
	// 为什么单独一个 ticker 而不挂进 P9 调度器：调度器的任务存在 task 表里（要迁移），
	// 而指标采集是纯新增、升级到即生效的常驻逻辑，与 runAgentUpgradeReconciler 同一套做法；
	// 采不到的节点只记日志，绝不影响进程。
	go runMetricsSampler(ctx, col, metrics.NewStore(db), envInt("METRICS_INTERVAL_MIN", 10), log.Default())

	// 启动节点 WS 通道（轮询/心跳节拍；握手由 /node-ws 路由 ServeHTTP 处理）
	if wsServer != nil {
		go wsServer.Run(ctx)
	}

	// 订阅分发前置入口（1919）：按 site_configs 的 sub_relay_enabled / sub_relay_listen
	// 动态起停监听器。默认关闭 = 不监听任何新端口，行为与升级前完全一致；
	// 关总开关 5 秒内停止监听。1919 先校验来源 IP 白名单（回环 + sub_relays 里的地址），
	// 再看 X-Relay-Key（不看 sub_panel_enabled）。
	go subscription.RunRelaySupervisorWithOptions(ctx, subscription.RelaySupervisorOptions{
		Settings:        relaySettings,
		Handler:         subHandler,
		Logger:          log.Default(),
		SourceAllowlist: subRelaySourceAllowlist(db),
		Heartbeat: func(ctx context.Context, host, configVersion string) error {
			if subRelayDomain == nil {
				return nil
			}
			return subRelayDomain.RecordHeartbeat(ctx, host, configVersion)
		},
		InstallHandler: func(c *gin.Context) {
			if subRelayDomain != nil {
				subRelayDomain.ServeInstallThroughRelay(c)
			}
		},
	})

	// 面板侧 gost 服务端（前置机隧道模式）：总开关打开且存在 mode='tunnel' 的前置机时，
	// 准备 gost 二进制并用 YAML 配置（gost -C）启动隧道服务端（认证 + 固定转发本机 1919，
	// 面板域名证书存在时自动 wss）；进程退出自动重拉（带退避），不需要时停掉。
	// 非 linux 面板只记一条日志、什么都不做。
	go subscription.RunGostServerSupervisor(ctx, subscription.GostServerOptions{
		Settings:     relaySettings,
		AssetRoot:    assetRootPath(),
		TunnelRelays: subRelayTunnelCounter(db),
		TunnelHost:   tunnelHostFromEnv(),
		Logger:       log.Default(),
	})

	// 前置机状态探测：每 60s 探测全部前置机（/api/sub/__probe，期望 [404]），写回 status/config_version。
	if subRelayDomain != nil {
		go subRelayDomain.StartProbeLoop(ctx)
	}

	go func() {
		log.Printf("ControlHub Go 后端启动（版本 %s），监听 %s", Version, addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("服务启动失败: %v", err)
		}
	}()

	<-ctx.Done()
	log.Printf("收到退出信号，正在关闭服务…")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("服务关闭异常: %v", err)
	}
}

// bootstrap 加载配置并连接数据库。
// CONFIG_ENV 指定 .env 路径，缺省复用仓库根 .env（含 APP_KEY 与 DB_*）。
func bootstrap() (*httpx.App, *sql.DB, error) {
	cfg, err := config.Load(envOr("CONFIG_ENV", config.DefaultEnvPath))
	if err != nil {
		return nil, nil, err
	}

	db, err := store.Open(cfg.DB)
	if err != nil {
		return nil, nil, err
	}

	// 增量建表：老用户升级时 install.sh 跳过 schema.sql，这里幂等补齐新增表。
	if err := ensureSchema(db); err != nil {
		return nil, nil, err
	}

	// 3x-ui 面板兼容层已下线：库里若还留着面板节点，它们不会有任何采集/下发行为
	// （驱动、订阅、对账全部只认裸内核）。启动时明确报出来，别让人以为是节点掉线。
	if err := reportUnsupportedNodes(db); err != nil {
		log.Printf("[startup] 检查历史 3x-ui 节点失败: %v", err)
	}

	return httpx.NewApp(db, cfg), db, nil
}

// reportUnsupportedNodes 在启动日志里点名「不是 xray 驱动的历史节点」。
//
// 只告警、不阻断启动、不改数据：老实例升级后这些节点仍在库里，管理员需要自己决定
// 是迁移成裸内核节点还是删掉。静默忽略会让「节点列表里有一台永远离线」无从解释。
func reportUnsupportedNodes(db *sql.DB) error {
	rows, err := db.Query(
		"SELECT id, name, COALESCE(driver_type, '') FROM nodes WHERE driver_type IS NULL OR driver_type <> 'xray' ORDER BY id")
	if err != nil {
		return err
	}
	defer rows.Close()

	var count int
	for rows.Next() {
		var (
			id     int64
			name   string
			driver string
		)
		if err := rows.Scan(&id, &name, &driver); err != nil {
			return err
		}
		if driver == "" {
			driver = "(空)"
		}
		log.Printf("[startup] 节点 #%d %q 的 driver_type=%s：3x-ui 面板兼容已下线，"+
			"该节点不会被采集/下发，请迁移为裸内核节点或删除", id, name, driver)
		count++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count > 0 {
		log.Printf("[startup] 共 %d 个非 xray 节点不受支持（仅告警，不影响启动）", count)
	}
	return nil
}

// newRouter 构建 gin 引擎并注册路由。单独拆出来便于单测/健康检查复用。
// 返回 gin 引擎 + 节点 WS 服务（WS 的 Run 需由 main 用 ctx 启动）。
func newRouter(app *httpx.App, col *collector.Collector, tgSender *tgbot.Sender, cacheClient *cache.Client) (*gin.Engine, *ws.Server, *admin.MailDomain, *subscription.RelaySettings, *subscription.Handler, *admin.SubRelayDomain) {
	if app.Cfg.AppEnv == "production" {
		gin.SetMode(gin.ReleaseMode)
	}

	r := gin.New()
	// gin.New() 默认把 0.0.0.0/0、::/0 全列为可信代理，等于「谁都能用
	// X-Forwarded-For 自报 IP」；按 IP 计的限流（登录/发码/试码/注册/兑换码）
	// 因此能被伪造头清零重算。这里显式收敛成「只信本机反代」。
	applyProxyTrust(r, log.Printf)
	r.Use(accessLogger(), gin.Recovery())

	// 路由注册随迁移阶段逐步接入（handler/api、handler/admin）。
	// /api/ping 由 api.Handler.Register 注册（对齐 PHP 契约）。
	wsServer, mailDomain, relaySettings, subHandler, subRelayDomain := registerRoutes(r, app, col, tgSender, cacheClient)

	return r, wsServer, mailDomain, relaySettings, subHandler, subRelayDomain
}

// accessLogger 构造访问日志中间件。
// SkipQueryString 避免 query 里的敏感参数（如 WS 的 ?access_token=）明文进访问日志。
func accessLogger() gin.HandlerFunc {
	return gin.LoggerWithConfig(gin.LoggerConfig{SkipQueryString: true})
}

// defaultTrustedProxies 是未设置 TRUSTED_PROXIES 时的可信代理白名单。
// 部署形态固定为「本机 nginx 反代到 127.0.0.1:8080」，所以只认本机回环地址：
// 只有这两跳递上来的 X-Forwarded-For / X-Real-IP 才可能是 nginx 写的。
var defaultTrustedProxies = []string{"127.0.0.1", "::1"}

// applyProxyTrust 显式设置 gin 的可信代理，堵住 X-Forwarded-For 伪造：
// 只有「直连来源」落在可信代理名单内时，gin 才会采信 XFF/X-Real-IP；
// 其余请求的 ClientIP() 一律取 TCP 对端地址，伪造头不再生效。
//
// 名单来源：TRUSTED_PROXIES（逗号分隔的 IP 或 CIDR，如 `127.0.0.1,10.0.0.0/8`），
// 未设置用 defaultTrustedProxies。配错（IP/CIDR 非法）时**不退回全信任**，
// 而是改用「不信任任何代理头」并打日志 —— 宁可让审计/限流看到 nginx 的 IP，
// 也不能让公网请求自带 XFF 直接改写来源。
//
// 确实要关掉转发头采信时，把 TRUSTED_PROXIES 设成单个用不到的地址即可
// （如 `0.0.0.0/32`），效果等价于 SetTrustedProxies(nil)。
func applyProxyTrust(r *gin.Engine, logf func(string, ...any)) {
	raw := strings.TrimSpace(os.Getenv("TRUSTED_PROXIES"))

	proxies := defaultTrustedProxies
	source := "默认（本机回环）"
	if raw != "" {
		proxies = splitProxies(raw)
		source = "TRUSTED_PROXIES"
		if len(proxies) == 0 {
			applyNoTrustedProxies(r, logf, "TRUSTED_PROXIES 为空（只有逗号/空白）")
			return
		}
	}

	if err := r.SetTrustedProxies(proxies); err != nil {
		// gin 是按顺序解析的：非法项之前的项已经生效，后面的没有。
		// 直接再来一次 nil 覆盖成「不信任任何代理」，避免半截名单留在引擎里。
		applyNoTrustedProxies(r, logf, fmt.Sprintf("%s=%q 解析失败: %v", source, raw, err))
		return
	}
	// 0.0.0.0/0 或 ::/0 等于 gin 的出厂默认「谁都是可信代理」，正是这次要堵的洞。
	// 有人这么配基本是照抄了老配置，按配错处理：宁可少采信一层代理头，也不能全放开。
	if open := openCIDRs(proxies); len(open) > 0 {
		applyNoTrustedProxies(r, logf,
			fmt.Sprintf("%s=%q 包含全网段 %v（等于信任任何来源的转发头）", source, raw, open))
		return
	}
	logf("[proxy] 可信代理=%v（来源：%s），仅这些直连来源的 X-Forwarded-For / X-Real-IP 会被采信", proxies, source)
}

// openCIDRs 返回名单里前缀长度为 0 的网段（0.0.0.0/0、::/0）。
// 这类网段中包含所有地址，意味着任何直连来源都会被当成可信代理。
func openCIDRs(proxies []string) []string {
	var open []string
	for _, p := range proxies {
		s := p
		if !strings.Contains(s, "/") {
			// 裸 IP 按 gin 的口径补全成 /32 或 /128，前缀一定非 0，跳过即可。
			continue
		}
		_, cidr, err := net.ParseCIDR(s)
		if err != nil {
			continue // 非法项交给 SetTrustedProxies 报错，这里不重复判
		}
		if ones, _ := cidr.Mask.Size(); ones == 0 {
			open = append(open, s)
		}
	}
	return open
}

// applyNoTrustedProxies 把引擎切到「不信任任何代理头」，ClientIP() 只会返回 TCP 对端地址。
// SetTrustedProxies(nil) 会把 trustedCIDRs 置空，isTrustedProxy 恒为 false。
func applyNoTrustedProxies(r *gin.Engine, logf func(string, ...any), reason string) {
	if err := r.SetTrustedProxies(nil); err != nil {
		// nil 不会走 CIDR 解析，正常不可能失败；真失败就没别的兜底了，必须吼出来。
		logf("[proxy] 严重：关闭可信代理失败（%v），ClientIP 仍可能采信转发头，原因：%s", err, reason)
		return
	}
	logf("[proxy] 警告：已退回「不信任任何代理头」，ClientIP 只取 TCP 对端地址（原因：%s）", reason)
}

// splitProxies 拆分逗号分隔的代理名单，去掉空白项与空串。
func splitProxies(raw string) []string {
	var out []string
	for _, item := range strings.Split(raw, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// envInt 读整型环境变量；未设置或非法/非正数时返回 def（由调用方补默认）。
func envInt(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 {
		return def
	}
	return n
}

// backupTimeoutMinutes 读 BACKUP_TIMEOUT_MINUTES（默认 30 分钟）。
// 非法值或 <=0 回落到默认，避免一次手滑把备份超时设成 0 秒。
func backupTimeoutMinutes() time.Duration {
	v := os.Getenv("BACKUP_TIMEOUT_MINUTES")
	if v == "" {
		return 30 * time.Minute
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 30 * time.Minute
	}
	return time.Duration(n) * time.Minute
}

// startScheduler 组装并启动定时调度器（P9 常驻 goroutine）。
// 队列分离默认关闭（全部进 default 队列）。
func startScheduler(ctx context.Context, app *httpx.App, db *sql.DB, col *collector.Collector, mailDomain *admin.MailDomain, tgSender *tgbot.Sender) {
	logger := log.Default()
	cfg := app.Cfg

	// 异步任务服务（async-task-timeout 用）
	asyncSvc := task.NewService(db, nil)

	// 节点 store（BumpConfigVersion 复用 Node::bumpXrayConfigVersion 语义）
	nodeStore := admin.NewNodeSQLStore(db, cfg.AppKey)

	// 节点域：定时任务里的 WARP 换 IP（xray:warp-rotate）需要它。
	// 只用到库操作与 CF 注册，不注册路由，故与 routes.go 各建一份（都是无状态包装）。
	nodeDomain := admin.NewNodeDomain(admin.NodeDeps{
		Store:  nodeStore,
		Ops:    admin.NewRealNodeOps(admin.NodeConfig{AppKey: cfg.AppKey, PanelURL: os.Getenv("APP_URL")}, nodeStore, logger),
		Config: admin.NodeConfig{AppKey: cfg.AppKey, PanelURL: os.Getenv("APP_URL"), PanelURLV6: os.Getenv("APP_URL_V6")},
		Logger: logger,
	})

	// 一次性运维入口：把「有入站引用、且不由面板机 acme.sh 维护」的证书立刻重签一遍后退出
	// （定时任务要等窗口期，这个入口给「刚接手一批手工导入证书」的场景用）：
	//
	//	controlhub-server --renew-certs-once
	//
	// 与定时任务同一套实现（同一份入库 + bump 逻辑），跑完退出，不启 HTTP 与调度。
	if len(os.Args) > 1 && os.Args[1] == "--renew-certs-once" {
		res, err := nodeDomain.RenewAllReferencedCertificates(context.Background())
		log.Printf("[certs] 一次性续签：检查=%d 处理=%d 成功=%d 失败=%d 跳过=%d bump节点=%d",
			res.Checked, res.Due, res.Renewed, res.Failed, res.Skipped, res.Bumped)
		for _, r := range res.Reasons {
			log.Printf("[certs]   %s", r)
		}
		if err != nil {
			log.Printf("[certs] 续签出错: %v", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	// 一次性运维入口：本机证书目录 → 证书库同步（acme.sh 续签后跑；内容变了才 bump 节点）：
	//
	//	controlhub-server --sync-local-certs
	if len(os.Args) > 1 && os.Args[1] == "--sync-local-certs" {
		res, err := nodeDomain.SyncLocalCertificates(context.Background())
		log.Printf("[certs] 本机目录同步：目录=%s 扫描=%d 新增=%d 更新=%d 跳过=%d bump节点=%d",
			res.Dir, res.Scanned, res.Created, res.Updated, res.Skipped, res.Bumped)
		for _, r := range res.Reasons {
			log.Printf("[certs]   %s", r)
		}
		if err != nil {
			log.Printf("[certs] 同步出错: %v", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	// 一次性运维入口：逐台比对 agent 版本并**只下发**升级指令（`3hub update` 收尾自动调用）：
	//
	//	controlhub-server --upgrade-agents
	//
	// 只入队、不等回执：节点取走指令后自己下载 → 校验 → 替换 → 重启，面板不在这儿干等
	// （离线/失败的节点由进程内的周期补跑收拾，见 startScheduler 里的 runAgentUpgradeReconciler）。
	// 输出格式刻意做成「一台一行」，好让 `3hub update` 直接透传给用户：
	//   AGENT 最新=1.2.1 检查=5 已下发=4 失败=0 跳过=1
	//   AGENT   US2    1.1.0 → 1.2.1   已下发（节点取走后自动升级）
	//   AGENT   KR01   1.2.1           跳过（已是最新 1.2.1）
	// 只有「连指令都下不去」才算失败（退出码 1），节点执行结果不在这里等。
	if len(os.Args) > 1 && os.Args[1] == "--upgrade-agents" {
		res, err := nodeDomain.UpgradeAllAgents(context.Background())
		if err != nil {
			log.Printf("AGENT 出错: %v", err)
			os.Exit(1)
		}
		log.Printf("AGENT 最新=%s 检查=%d 已下发=%d 失败=%d 跳过=%d",
			res.Latest, res.Total, res.Dispatched, res.Failed, res.Skipped)
		for _, o := range res.Outcomes {
			from := o.From
			if from == "" {
				from = "未上报"
			}
			switch o.Action {
			case "dispatched":
				log.Printf("AGENT   %-8s %s → %s   已下发（节点取走后自动升级）", o.NodeName, from, o.To)
			case "failed":
				log.Printf("AGENT   %-8s %s → %s   失败：%s", o.NodeName, from, o.To, o.Reason)
			default:
				log.Printf("AGENT   %-8s %s   跳过（%s）", o.NodeName, from, o.Reason)
			}
		}
		if res.HasProblem() {
			os.Exit(1)
		}
		os.Exit(0)
	}

	// Geo 数据服务（geodata:update 命令用）。
	// 目录必须与 assets.go 的 geoRoot 同一个（../assets/geo），
	// 否则更新写到 server/storage、分发却从 assets 读 → 节点侧 sha256 校验必失败。
	geoService := admin.NewGeodataService(db, envOr("GEODATA_DIR", filepath.Join("..", "assets", "geo")), nil)

	// 命令运行器（13 个 artisan 命令）
	cmdRunner := task.NewCommandRunner(task.CommandDeps{
		DB:            db,
		AppKey:        cfg.AppKey,
		Logf:          logger.Printf,
		Now:           time.Now,
		BackupBin:     envOr("BACKUP_MYSQLDUMP_BIN", "mysqldump"),
		BackupDir:     envOr("BACKUP_DIR", "/var/backups/3xui-hub"),
		BackupKeep:    7,
		BackupTimeout: backupTimeoutMinutes(),
		TGSender:      tgSender,
		DBHost:        cfg.DB.Host,
		DBPort:        cfg.DB.Port,
		DBName:        cfg.DB.Database,
		DBUser:        cfg.DB.Username,
		DBPassword:    cfg.DB.Password,

		BumpConfigVersion: nodeStore.BumpConfigVersion,
		Geodata:           &geodataAdapter{inner: geoService},
		MailQueue:         &taskMailSender{q: mailDomain.MailQueue()},
		RotateWarp:        nodeDomain.RotateWarp,
		ToggleClient:      col.ToggleClient,
		ReconcileNodes:    reconcileAdapter(col),
	})

	// 一次性运维入口：立刻跑一轮数据保留期清理后退出（定时任务每天 04:00 UTC 跑同一套逻辑）：
	//
	//	controlhub-server --retention-purge-once            # 真删
	//	controlhub-server --retention-purge-once --dry-run  # 只统计会删多少，一行不删
	//
	// 给「刚升级完想先看看会删多少」和「库已经很大、不想等窗口期」两种场景用。
	if len(os.Args) > 1 && os.Args[1] == "--retention-purge-once" {
		dry := "0"
		if len(os.Args) > 2 && os.Args[2] == "--dry-run" {
			dry = "1"
		}
		if err := cmdRunner.Run(context.Background(), "retention:purge",
			map[string]string{"--dry-run": dry}); err != nil {
			log.Printf("[retention] 出错: %v", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	// 一次性运维入口：立刻跑一轮节点对账后退出（定时任务每 5 分钟跑同一套逻辑）：
	//
	//	controlhub-server --reconcile-once
	//
	// 给「改了节点/用户、想立刻对账验证」和「排查对账问题」的场景用，不用等 5 分钟窗口。
	if len(os.Args) > 1 && os.Args[1] == "--reconcile-once" {
		if err := cmdRunner.Run(context.Background(), "users:reconcile-enable", nil); err != nil {
			log.Printf("[reconcile] 出错: %v", err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	// 调度器（DB 用于写 scheduled_task_runs 运行记录与 worker 心跳）
	sched := task.NewScheduler(task.Options{
		Now:  time.Now,
		Logf: logger.Printf,
		DB:   db,
		// 统一任务开关：site_configs 里 sched_<任务名>_enabled，缺省开。
		// 关掉的任务整轮不跑，也不写运行记录（系统状态页也不显示）。
		Toggle: task.NewSQLToggle(db),
	})

	if err := sched.Register(task.DefaultJobs(task.Deps{
		Collector: col,
		Tasks:     asyncSvc,
		Commands:  cmdRunner,
		Lookups:   &task.SQLLookups{DB: db},
		// 本机证书目录同步（acme.sh 续签 → TLS 证书库）：复用节点域的实现，
		// 只用到库操作（加密写私钥）与读目录，不需要 HTTP。
		SyncLocalCerts: certSyncAdapter(nodeDomain.SyncLocalCertificates),
		// 远程证书自动续签（到期前 N 天让对应节点重签，回执 PEM 覆盖证书库并 bump 配置版本）。
		RenewNodeCerts: certRenewAdapter(nodeDomain.RenewDueCertificates),
		// 面板多域名证书自动续签：读 domains 表 enabled 域名 → domainops 用 lego(webroot) 续签
		// → 重建 nginx conf。取代旧 acme.sh 的 root crontab。
		RenewPanelCerts: func(ctx context.Context) (task.PanelCertRenewSummary, error) {
			domains, err := enabledDomains(ctx, db)
			if err != nil {
				return task.PanelCertRenewSummary{}, err
			}
			sum, err := domainops.RenewPanelCerts(ctx, domains)
			if err != nil {
				return task.PanelCertRenewSummary{}, err
			}
			return task.PanelCertRenewSummary{
				Checked: sum.Checked, Due: sum.Due, Renewed: sum.Renewed,
				Failed: sum.Failed, Skipped: sum.Skipped, ConfOK: sum.ConfOK, Reasons: sum.Reasons,
			}, nil
		},
		Logf: logger.Printf,
	})...); err != nil {
		logger.Printf("[schedule] 注册调度任务失败: %v", err)
		return
	}

	sched.Start(ctx)
	logger.Printf("[schedule] 调度器已启动（%d 条任务）", len(sched.Entries()))

	// 节点 agent 自动补跑：离线/失败的节点上线后自动再试（同一目标版本总共 3 次机会、
	// 两次之间至少间隔 10 分钟，可经 AGENT_UPGRADE_MAX_ATTEMPTS / _RETRY_INTERVAL_SECONDS 调）。
	// 为什么用进程内 ticker 而不是调度器里的 DB 任务：现有安装的 task 表里没有这一条，
	// 加 DB 任务就得迁移；ticker 升级到即生效，而它只做「比对版本 + 入队」，开销极小。
	go runAgentUpgradeReconciler(ctx, nodeDomain, logger)
}

// runAgentUpgradeReconciler 周期补跑节点 agent 自动升级，只下发、不等回执。
func runAgentUpgradeReconciler(ctx context.Context, d *admin.NodeDomain, logger *log.Logger) {
	const interval = 5 * time.Minute
	timer := time.NewTimer(time.Minute) // 启动 1 分钟后首跑，先让心跳/清单就位
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			res, err := d.ReconcileAgentUpgrades(ctx)
			switch {
			case err != nil:
				logger.Printf("[agent] 自动补跑出错: %v", err)
			case res.Dispatched > 0 || res.Failed > 0:
				logger.Printf("[agent] 自动补跑：检查=%d 已下发=%d 失败=%d 跳过=%d（目标 %s）",
					res.Total, res.Dispatched, res.Failed, res.Skipped, res.Latest)
			}
			timer.Reset(interval)
		}
	}
}

// localLocker 是 Redis 不可用时的进程内分配锁（scheduler.Locker 的兜底实现）。
//
// 为什么要有它：scheduler 的 Assign 必须抢到地区锁才肯写绑定，Redis 没装时
// cache.Client 的 Lock 返回 ErrDisabled —— 如果就这样把 nil/降级的 client 传进去，
// 单实例部署的「按地区自动分配」会 100% 失败（日志里刷「获取地区分配锁失败」）。
// 面板的实际部署形态就是一个进程 + 本机 MySQL，进程内互斥已经够用；装上 Redis 后
// 自动改用跨实例的分布式锁（routes.go 里按 cacheClient.Disabled() 二选一）。
//
// 语义刻意与 cache.Client.Lock 对齐：拿不到锁返回 (nil, false, nil)（不算错误），
// 拿到返回幂等的释放函数，只释放自己持有的那一把（比对 token，防止超时后误删别人的锁）。
type localLocker struct {
	mu      sync.Mutex
	held    map[string]localLockEntry
	lastTok uint64
}

type localLockEntry struct {
	expires time.Time
	token   uint64
}

func newLocalLocker() *localLocker {
	return &localLocker{held: make(map[string]localLockEntry, 8)}
}

// Lock 实现 scheduler.Locker。
func (l *localLocker) Lock(ctx context.Context, key string, ttl time.Duration) (func(), bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if ttl <= 0 {
		ttl = cache.DefaultLockTTL
	}

	now := time.Now()
	l.mu.Lock()
	if cur, ok := l.held[key]; ok && cur.expires.After(now) {
		l.mu.Unlock()
		return nil, false, nil // 被占用：与 Redis 的 SET NX 失败同语义
	}
	l.lastTok++
	token := l.lastTok
	l.held[key] = localLockEntry{expires: now.Add(ttl), token: token}
	l.mu.Unlock()

	var once sync.Once
	unlock := func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			// 只删自己的：临界区超过 ttl 后锁可能已被别人接管。
			if cur, ok := l.held[key]; ok && cur.token == token {
				delete(l.held, key)
			}
		})
	}
	return unlock, true, nil
}

// runMetricsSampler 周期采集节点指标写入 node_metrics（#地区功能-14）。
//
// 首轮在启动 15 秒后跑（等心跳/节点状态就位，也让升级完立刻有第一条样本），
// 之后每 intervalMin 分钟一轮。单轮的超时上限就等于间隔 —— 一轮拖过一个周期时
// 宁可让这轮失败重来，也不要两轮叠在一起抢数据库连接。
func runMetricsSampler(ctx context.Context, col *collector.Collector, rec *metrics.Store, intervalMin int, logger *log.Logger) {
	if intervalMin <= 0 {
		intervalMin = 10
	}
	if col == nil || rec == nil {
		return
	}
	interval := time.Duration(intervalMin) * time.Minute
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			roundCtx, cancel := context.WithTimeout(ctx, interval)
			res := col.SampleMetrics(roundCtx, rec)
			cancel()
			if res.Sampled > 0 || res.Failed > 0 {
				logger.Printf("[metrics] 节点指标采集：成功=%d 失败=%d（间隔 %d 分钟）",
					res.Sampled, res.Failed, intervalMin)
			}
			timer.Reset(interval)
		}
	}
}

// certSyncAdapter 把 admin 的「本机证书目录同步」结果转成调度层的口径。
//
// 为什么要绕一层：task 包不 import handler/admin（会反向依赖），调度项只认自己的小结构。
func certSyncAdapter(sync func(context.Context) (admin.LocalCertSyncResult, error)) func(context.Context) (task.LocalCertSyncSummary, error) {
	if sync == nil {
		return nil
	}
	return func(ctx context.Context) (task.LocalCertSyncSummary, error) {
		res, err := sync(ctx)
		if err != nil {
			return task.LocalCertSyncSummary{}, err
		}
		return task.LocalCertSyncSummary{
			Dir:     res.Dir,
			Scanned: res.Scanned,
			Created: res.Created,
			Updated: res.Updated,
			Skipped: res.Skipped,
			Bumped:  res.Bumped,
			Reasons: res.Reasons,
		}, nil
	}
}

// certRenewAdapter 把 admin 的「远程证书自动续签」结果转成调度层的口径。
func certRenewAdapter(renew func(context.Context) (admin.CertRenewResult, error)) func(context.Context) (task.CertRenewSummary, error) {
	if renew == nil {
		return nil
	}
	return func(ctx context.Context) (task.CertRenewSummary, error) {
		res, err := renew(ctx)
		if err != nil {
			return task.CertRenewSummary{}, err
		}
		return task.CertRenewSummary{
			Checked: res.Checked,
			Due:     res.Due,
			Renewed: res.Renewed,
			Failed:  res.Failed,
			Skipped: res.Skipped,
			Bumped:  res.Bumped,
			Reasons: res.Reasons,
		}, nil
	}
}
