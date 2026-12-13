package main

// registerRoutes 集中注册所有路由。四段路由与 PHP 逐条对齐：
//   - 用户端   /api/*         （公开 + api.auth + 支付 + 补充端点）
//   - 订阅     /api/sub/:token
//   - 节点端   /api/node-api/*（node.auth）+ 资产 /node-*
//   - 管理端   /admin-api/*   （admin.auth + 认证 + 补充端点）
//
// 依赖全部从 httpx.App 的 DB/Cfg 构造；store 用各包已有的 New*SQLStore。

import (
	"context"
	"database/sql"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"controlhub-server/internal/cache"
	"controlhub-server/internal/collector"
	"controlhub-server/internal/handler/admin"
	"controlhub-server/internal/handler/api"
	"controlhub-server/internal/handler/openapi"
	"controlhub-server/internal/httpx"
	"controlhub-server/internal/metrics"
	"controlhub-server/internal/nodeapi"
	"controlhub-server/internal/scheduler"
	"controlhub-server/internal/subscription"
	"controlhub-server/internal/task"
	"controlhub-server/internal/tgbot"
	"controlhub-server/internal/web"
	"controlhub-server/internal/ws"

	"github.com/gin-gonic/gin"
)

func registerRoutes(r *gin.Engine, app *httpx.App, col *collector.Collector, tgSender *tgbot.Sender, cacheClient *cache.Client) (*ws.Server, *admin.MailDomain) {
	logger := log.Default()
	db := app.DB
	cfg := app.Cfg

	// 管理端路径前缀（安全改造 · 任务 C）：启动时从 site_configs 读一次
	// （默认 admin，坏值回落默认），之后保存时由管理 API 走 atomic 立即生效。
	loadAdminPath(db, logger)

	// 安全响应头：挂在最前面，保证后面所有响应（含 NoRoute 的 index.html、真实 404、
	// API JSON）都带上 HSTS / XFO / nosniff / Referrer-Policy 与 Report-Only CSP。
	r.Use(httpx.SecurityHeaders())

	// 操作审计中间件（RecordOperationLog）：挂在全局，内部按路径过滤。
	// 先构造，限流器/探测守卫要把它的 RecordBan 作为封禁审计回调。
	opLog := httpx.NewOperationLogMiddleware(db, logger)

	// 全局限流（安全审计 6.2）：挂在审计之前 —— 被限流的请求不写 operation_logs，
	// 否则单 IP 一分钟 762 次扫描能把审计表刷满。参数默认走 env；配了库后由
	// site_configs 的 rate_ip_per_minute / rate_preset 覆盖（60 秒缓存，改完立即生效），
	// 不依赖 nginx。算法是进程内固定窗口计数，超阈值直接封禁（第 1、2 次 5 分钟，
	// 第 3 次起 30 分钟），触发封禁时写一条 type=system 审计。
	if limiter := httpx.NewGlobalRateLimiterFromEnv(logger.Printf); limiter != nil {
		r.Use(limiter.Handler())
		// 封禁审计：在判定「本次触发封禁」的那一刻由限流器回调写入（不逐请求写）。
		limiter.SetBanAudit(opLog.RecordBan)
		// DB 配置来源：读 site_configs 的限流参数。app.DB 在只测路由的单测里可能为 nil，
		// 此时不注入 —— 限流器退回 env/默认值，行为与升级前一致。
		if app.DB != nil {
			limiter.SetConfigSource(func(ctx context.Context, keys []string) (map[string]string, error) {
				return admin.NewSQLStore(app.DB).SiteConfigMany(ctx, keys)
			})
		}
	}

	r.Use(opLog.Handler())

	// 404 探测封禁（issue #188）：按每 IP 每分钟 404 次数单独记账，超阈值封禁
	// （首次 5 分钟，重犯翻倍，封顶 1 小时）。必须挂在 r.NoRoute 之前 ——
	// gin 在 NoRoute 时才固化中间件链，挂晚了探测请求根本走不到这里。
	//
	// 与全局限流共用同一个审计回调：封禁触发时写一条 type=system 审计。
	probeGuard := httpx.NewProbeGuard(httpx.ProbeGuardOptions{Logf: logger.Printf})
	probeGuard.SetBanAudit(opLog.RecordBan)
	r.Use(probeGuard.Handler())
	if app.DB != nil {
		probeGuard.SetConfigSource(func(ctx context.Context, keys []string) (map[string]string, error) {
			return admin.NewSQLStore(app.DB).SiteConfigMany(ctx, keys)
		})
	}

	// ── 用户端 /api/* ──
	apiStore := api.NewSQLStore(db)
	apiCache := api.NewDBCache(db, "controlhub")
	apiMailer := api.NewSMTPMailer(apiStore, cfg, logger)
	apiSwitcher := api.NewPanelSwitcher(apiStore, cfg, logger)

	// 异步队列（P9 task.Queue）：建号后异步下发 client
	asyncSvc := task.NewService(db, nil)
	queue := task.NewQueue(asyncSvc, task.QueueOptions{
		Logf: logger.Printf,
		// 单个单元整链 5 分钟封顶（含退避等待）：超时即收终态、worker 立刻回池。
		// 缺省就有 5 分钟，这里显式写出来是为了让线上调参时一眼找到入口。
		JobTimeout: queueJobTimeout(),
	})
	registerProvisionHandler(queue, db, cfg.AppKey, logger)
	registerDomainHandler(queue, asyncSvc, db, logger)
	// 节点类 Job（初始化 / 入站同步 / 扫描 / 删除清理）。不注册的话节点域派出的
	// async_tasks 会被队列按「不支持的任务类型」丢掉，任务永远 pending。
	registerNodeJobs(queue, db, cfg.AppKey, asyncSvc, logger)
	// 用户节点下发（换套餐 / 支付完成）走后台任务：接口只改库，下发与失败原因进
	// async_tasks，管理员在「异步任务」页能看到哪一步失败。
	userOps := NewUserPanelOps(col, logger)
	userDelivery := NewUserDelivery(queue, asyncSvc, admin.NewAdminUserSQLStore(db), userOps, logger)
	registerUserDelivery(queue, userDelivery)
	// 流量同步 item 的执行体。不注册的话 /sync-traffic 派出的 SyncNodeTrafficJob
	// 会被队列按「不支持的任务类型」直接 failItem，按钮等于白点。
	task.RegisterTrafficSync(queue, asyncSvc,
		task.NewCollectorSyncer(col, db, cfg.AppKey), &task.SQLNodeGate{DB: db})
	queue.Start()

	provisioner := NewQueueProvisioner(db, queue, cfg.AppKey, logger)

	// 用户端下行消息通道：WS 端点与「重置订阅」等管理动作共用同一实例。
	userHub := api.NewUserHub()

	apiHandler := api.New(api.Deps{
		Store:          apiStore,
		Cache:          apiCache,
		Config:         cfg,
		Mailer:         apiMailer,
		Provisioner:    provisioner,
		ProtocolSwitch: apiSwitcher,
		UserHub:        userHub,
		Logger:         logger,
		// 人机验证入口开关的升级补写要直接写 site_configs（store 接口没有这个能力）。
		DB: db,
	})
	apiHandler.Register(r)

	// ── 地区调度器（#地区功能-14）──
	// 一个实例覆盖两处用到的地方：支付成功后的自动分配（下面的 AssignUserNodes）
	// 与管理端的迁移引擎（NewSchedulerEngine）。两者都不持有状态，可以共享。
	//
	// 锁的选择：装了 Redis 就用跨实例分布式锁（cache.Client 的 Lock 与 scheduler.Locker
	// 签名一致）；没装则退回进程内锁 —— 单实例部署功能不降级，多实例部署必须装 Redis。
	var assignLocker scheduler.Locker = cacheClient
	if cacheClient.Disabled() {
		assignLocker = newLocalLocker()
	}
	sched := scheduler.New(db, assignLocker)

	// 支付（P7：独立 RegisterPayment，公开 + 鉴权两段）
	payStore := api.NewPaymentSQLStore(db)

	// 管理端 Store 在支付设置 / Telegram / 备份 / 调度四个域间共享（都是 site_configs 读写）。
	adminStore := admin.NewSQLStore(db)
	// 管理端剩余路由（教程 / 优惠码 / 站点配置）仍走 admin.Handler.Register。
	// 代理商城相关产品线已下线，对应的 handler 与路由已整体移除。
	adminHandler := admin.New(admin.Deps{
		Store:  adminStore,
		Logger: logger,
	})
	paySvc := api.NewPaymentService(payStore, api.PaymentServiceOptions{
		Panel:       NewPaymentPanelSyncer(col, admin.NewAdminUserSQLStore(db), userDelivery, logger),
		TGSender:    tgSender,
		SiteConfigs: apiStore,
		RateGuard:   api.NewDiscountRateGuard(apiCache, apiStore),
		// 套餐生效后按地区给用户绑节点。错误在 PaymentService 内部只记日志，
		// 绝不会把支付回调打回 FAIL（钱已收到）。
		AssignUserNodes: func(ctx context.Context, userID uint64) error {
			_, err := sched.Assign(ctx, userID)
			return err
		},
		// 换套餐后先清掉新套餐不允许地区的绑定，再由上面这步按新套餐补齐（#地区功能-15）。
		PruneUserNodes: sched.PrunePlanRegions,
	}, logger)
	payHandlers := api.NewPaymentHandlers(apiHandler, payStore, paySvc)
	payHandlers.RegisterPayment(r)

	// ── 对外 API（供货接口）──
	// 两个协议层（通用 OpenAPI / 独角兽）共用同一套业务逻辑，只是认证和响应形状不同。
	// 加新平台只需在 openapi 包新建文件实现 Platform 接口，这里不用动。
	// db 为 nil 只出现在「只测路由/中间件」的单元测试里，这时不挂对外 API。
	var openapiSvc *openapi.Service
	if db != nil {
		openapiSvc = openapi.NewService(openapi.Deps{
			DB:          db,
			AppKey:      cfg.AppKey,
			Logger:      logger,
			Provisioner: provisioner,
			AssignNodes: func(ctx context.Context, userID uint64) error {
				_, err := sched.Assign(ctx, userID)
				return err
			},
			PruneNodes: sched.PrunePlanRegions,
		})
	}
	if openapiSvc != nil {
		for _, plat := range openapi.AllPlatforms() {
			plat.RegisterRoutes(r, openapiSvc)
		}
	}

	// 用户端补充端点（sync-traffic / invite / discount）
	// sync-traffic 同样接 asyncSvc：用户端也会建 traffic_sync 任务，手搓 INSERT 一样永远 pending。
	userExtras := api.NewUserExtras(apiHandler, db, asyncSvc, payStore, paySvc).
		// 重置订阅后重建节点 client（3x-ui + 裸内核都覆盖）：复用管理员端同一套下发实现。
		WithNodeRebuild(NewUserPanelOps(col, logger), admin.NewAdminUserSQLStore(db))
	extrasAuth := r.Group("", apiHandler.AuthMiddleware())
	userExtras.Register(extrasAuth)

	// ── 订阅 /api/sub/:token ──
	subRepo := subscription.NewSQLRepository(db, cfg.AppKey)
	subHandler := subscription.NewHandler(subRepo)
	subHandler.Register(r)

	// ── 节点端 /api/node-api/* + 资产 ──
	nodeRepo := nodeapi.NewRepo(db)
	// cert_issue 的回执里有节点证书私钥：落库前用 APP_KEY 加密，避免只读库的人直接拿到私钥。
	nodeRepo.ResultKey = cfg.AppKey
	nodeHandler := nodeapi.NewHandler(nodeRepo, cfg.AppKey)
	nodeHandler.RegisterRoutes(r)

	// 节点资产（公开，无鉴权）。默认路径对齐 NewAssetHandler 的空默认（../assets）：
	// 资产自持在发布仓根目录 assets/（Xray 内核 zip + agent 二进制 + 安装脚本），
	// 相对 server/ 工作目录一层 .. 即可定位。历史默认 storage/app/node-bin 是错的（少了 xray 且多套 node-bin）。
	assetRoot := envOr("NODE_ASSET_ROOT", filepath.Join("..", "assets"))
	geoRoot := envOr("NODE_GEO_ROOT", filepath.Join("..", "assets", "geo"))
	assetHandler := nodeapi.NewAssetHandler(assetRoot, geoRoot)
	assetHandler.RegisterRoutes(r)

	// ── 节点 WS 长连接通道（agent 实时通道；PHP 是独立 node:ws-serve 进程监听 8091，
	// Go 侧内置到主进程：ServeHTTP 挂 /node-ws，Run 起轮询/心跳节拍由 main 启动）──
	wsServer := ws.NewServer(ws.Options{
		Backend:  nodeRepo,
		Outbound: &ws.SqOutboundStore{DB: db},
		AppKey:   cfg.AppKey,
		Logf:     logger.Printf,
	})
	r.GET("/node-ws", func(c *gin.Context) {
		// 与 HTTP 节点端点同口径：把真实来源 IP 带进 context，供鉴权失败节流使用。
		ctx := nodeapi.WithClientIP(c.Request.Context(), c.ClientIP())
		wsServer.ServeHTTP(c.Writer, c.Request.WithContext(ctx))
	})

	// ── 管理端 /admin-api/* ──
	adminGroup := r.Group("/admin-api")
	adminGroup.Use(app.AdminAuth(func(format string, args ...any) {
		logger.Printf(format, args...)
	}))

	// 管理端认证（login 在 AdminAuth 之外）
	adminAuth := admin.NewAdminAuthRoutes(app, db)
	adminAuth.SetAppKey(cfg.AppKey)
	// 历史 TOTP 种子是明文：启动时就地加密（幂等；失败只记日志，不阻断启动）。
	if err := adminAuth.MigrateTOTPSecrets(context.Background()); err != nil {
		logger.Printf("迁移管理员 2FA 密钥加密失败: %v", err)
	}
	// 登录限流阈值的 DB 来源（安全改造 2026-12）：site_configs 有值覆盖 env，60 秒缓存。
	if db != nil {
		adminAuth.SetRateConfigLoader(func(ctx context.Context) (map[string]string, error) {
			return admin.NewSQLStore(db).SiteConfigMany(ctx, admin.LoginRateConfigKeys())
		})
	}
	adminAuth.RegisterLogin(r) // POST /admin-api/login
	adminAuth.RegisterAuthed(adminGroup)

	// 限流配置读写（GET/PUT /admin-api/rate-limits，安全改造 2026-12，契约 1.5）。
	admin.NewRateLimitDomain(admin.NewSQLStore(db)).Register(adminGroup)
	// 已删除节点的流量归档查询（只读，取证用）
	admin.NewTrafficArchiveDomain(admin.TrafficArchiveDeps{Store: admin.NewTrafficArchiveSQLStore(db)}).Register(adminGroup)

	// 教程 / 优惠码 / 站点配置（代理商城相关接口已下线，不再挂载）。
	adminHandler.Register(adminGroup)

	// 对外 API 的后台管理（平台列表 / 对接方 / 余额 / 订单 / 文档）
	if openapiSvc != nil {
		openapi.NewAdminDomain(openapiSvc).Register(adminGroup)
	}

	// 邮件域：必须在用户域之前构造 —— 续费/重置流量要用它解锁自动通知的防重标记，
	// collector 的流量用尽通知也要走同一个邮件队列。
	mailDomain := admin.NewMailDomain(admin.MailDeps{
		Store:  admin.NewMailSQLStoreWithKey(db, cfg.AppKey),
		AppKey: cfg.AppKey,
		Logger: logger,
	})
	mailDomain.Register(adminGroup)

	// 人机验证配置独立成域：key 跟 SMTP 无关，后面接 hCaptcha/reCAPTCHA 都往这里加。
	captchaStore := admin.NewMailSQLStoreWithKey(db, cfg.AppKey)
	admin.NewCaptchaDomain(admin.CaptchaDeps{
		Store:  captchaStore,
		AppKey: cfg.AppKey,
		DB:     db,
		Logger: logger,
	}).Register(adminGroup)

	// 管理端路径前缀（安全改造 · 任务 C）：SET / GET /admin-path，保存后立即生效。
	admin.NewAdminPathDomain(admin.AdminPathDeps{Store: captchaStore}).Register(adminGroup)

	// 验证码发信（注册 / 找回密码）统一走账号池：把邮件域注入给 api 侧的发信器。
	// 必须在 mailDomain 构造之后、apiHandler 已存在之后调用（两处都在本函数内，顺序安全）。
	apiMailer.SetPoolMailer(mailDomain)

	// 单用户通知（流量用尽通知 + 解锁防重标记）：collector 与用户域共用一份实现。
	sceneNotifier := task.NewSceneNotifier(task.CommandDeps{
		DB:        db,
		Logf:      logger.Printf,
		MailQueue: &taskMailSender{q: mailDomain.MailQueue()},
	})
	if col != nil {
		col.SetMailNotifier(sceneNotifier)
	}

	// 用户/套餐/订单/统计域（P8a）
	userDomain := admin.NewUserDomain(admin.UserDeps{
		Users:   admin.NewAdminUserSQLStore(db),
		Plans:   admin.NewPlanSQLStore(db),
		Orders:  admin.NewOrderSQLStore(db),
		Stats:   admin.NewStatsSQLStore(db),
		Traffic: admin.NewTrafficSQLStore(db),
		Config: admin.UserConfig{
			BcryptRounds:     cfg.BcryptRounds,
			AppTimezone:      "UTC",
			BusinessTimezone: "Asia/Shanghai",
		},
		Ops:      userOps,
		Delivery: userDelivery,
		// 建号 / 换套餐后按地区给用户绑 1 台（默认组「每人 1 台」）。
		// 与支付链路的自动分配复用同一个调度器（sched），口径一致。
		AssignNodes: func(ctx context.Context, userID uint64) error {
			_, err := sched.Assign(ctx, userID)
			return err
		},
		PruneNodes: sched.PrunePlanRegions,
		Notifier:   api.NewUserNotifier(userHub, logger),
		Alerts:     alertRestorer{notifier: sceneNotifier},
		Logger:     logger,
	})
	userDomain.Register(adminGroup)

	// 节点域（P8b）
	nodeStore := admin.NewNodeSQLStore(db, cfg.AppKey)
	// 旧版全局 DNS Token 明文迁移到各 DNS-01 证书（加密）并删除全局行。
	if n, err := admin.MigrateLegacyDNSCFToken(context.Background(), db, cfg.AppKey); err != nil {
		logger.Printf("迁移旧版 DNS Token 失败（全局明文仍保留，请手工处理）: %v", err)
	} else if n > 0 {
		logger.Printf("已把旧版全局 DNS Token 迁移到 %d 张 DNS-01 证书", n)
	}
	// 地区域要先于节点域构造：入站列表要回显归属地区名（#入站级分组），
	// NodeDomain.Regions 直接复用同一个无状态 Store。
	regionStore := admin.NewRegionSQLStore(db)
	nodeDomain := admin.NewNodeDomain(admin.NodeDeps{
		Store:   nodeStore,
		Regions: regionStore,
		Ops:     admin.NewRealNodeOps(admin.NodeConfig{AppKey: cfg.AppKey, PanelURL: os.Getenv("APP_URL")}, nodeStore, logger),
		// 节点任务（初始化 / 入站同步 / 删除清理）必须派发，否则永远 pending。
		Tasks: newNodeTaskDispatcher(asyncSvc, queue),
		Config: admin.NodeConfig{
			AppKey:     cfg.AppKey,
			PanelURL:   os.Getenv("APP_URL"),
			PanelURLV6: os.Getenv("APP_URL_V6"),
			// 端口跳跃首次可能要先装 iptables，等待上限比 reality_scan 长。
			HopWait:       envInt("PANEL_HOP_WAIT", 0),
			CertIssueWait: envInt("PANEL_CERT_ISSUE_WAIT", 0),
			// sysctl / BBR 下发：写 conf + modprobe + sysctl -p + 读回，正常 1-2 秒。
			SysctlWait: envInt("PANEL_SYSCTL_WAIT", 0),
		},
		Logger: logger,
	})
	nodeDomain.Register(adminGroup)

	// 地区域（#地区功能）：地区 CRUD + 节点归属/容量 + 调度看板总览。
	// 只做管理与查询；迁移/均衡/自动分配在各自的域，不在这里。
	//
	// Metrics 只给 GET /nodes/:node/capacity-recommend 读 node_metrics 用：
	// Store 无状态（只包一个连接池），与 main.go 的采样器实例共用同一张表，
	// 各自 new 一个不影响采样副作用。
	regionDomain := admin.NewRegionDomain(admin.RegionDeps{
		Store:   regionStore,
		Metrics: metrics.NewStore(db),
		Logger:  logger,
	})
	regionDomain.Register(adminGroup)

	// 配置模板（#地区功能-19）：标准入站/出站/路由模板 CRUD + 一键套用到 xray 节点。
	admin.NewXrayTemplateDomain(admin.XrayTemplateDeps{DB: db, AppKey: cfg.AppKey, Logger: logger}).Register(adminGroup)

	// 迁移与调度（#地区功能-10）：故障迁移 / 批量均衡 / 迁移历史 / 撤销 / 后台任务进度。
	// locker 与支付分配共用同一个（Redis 有就用 Redis，没有就是进程内锁）；迁移/均衡
	// 本身不抢分配锁，传进去是为了让 Assign/AssignRegion 在任何入口都能用同一套互斥。
	admin.NewMigrationDomain(admin.MigrationDeps{DB: db, Engine: admin.NewSchedulerEngine(db, assignLocker), Logger: logger}).Register(adminGroup)

	// 支付配置域
	paymentDomain := admin.NewPaymentDomain(admin.PaymentDeps{
		Store: admin.NewPaymentSQLStore(db),
		// 全局支付设置（订单支付有效期）读写 site_configs，与自动备份开关同一套存储。
		Settings: adminStore,
	})
	paymentDomain.Register(adminGroup)

	// 余额域（兑换码 + 用户余额管理）
	balanceDomain := admin.NewBalanceDomain(admin.BalanceDeps{
		Store:  admin.NewBalanceSQLStore(db),
		Logger: logger,
	})
	balanceDomain.Register(adminGroup)

	// 邀请返佣域（只读：返佣流水列表）
	affiliateDomain := admin.NewAffiliateDomain(admin.AffiliateDeps{
		Store:  admin.NewAffiliateSQLStore(db),
		Logger: logger,
	})
	affiliateDomain.Register(adminGroup)

	// Telegram 机器人（通知渠道：节点离线/支付到账/备份推送）
	telegramDomain := admin.NewTelegramDomain(admin.TelegramDeps{
		Store:  adminStore,
		AppKey: cfg.AppKey,
		Logger: logger,
	})
	telegramDomain.Register(adminGroup)

	// 域名域
	domainDomain := admin.NewDomainsDomain(admin.DomainDeps{
		Store:  admin.NewDomainSQLStore(db),
		Tasks:  NewDomainTaskSubmitter(asyncSvc),
		Logger: logger,
	})
	domainDomain.Register(adminGroup)

	// 备份域
	backupDomain := admin.NewBackupDomain(admin.BackupDeps{
		Store: admin.NewBackupSQLStore(db),
		Tools: admin.NewOSBackupTools(),
		Zip:   admin.NewOSBackupZip(),
		Files: admin.NewOSBackupFiles(),
		// 自动备份开关读写 site_configs（键 sched_db-backup_enabled，与调度器共用）。
		Settings: adminStore,
		DB: admin.BackupDBConfig{
			Host:     cfg.DB.Host,
			Port:     cfg.DB.Port,
			Database: cfg.DB.Database,
			Username: cfg.DB.Username,
			Password: cfg.DB.Password,
		},
		EnvPath: envOr("CONFIG_ENV", filepath.Join("..", ".env")),
		Logger:  logger,
	})
	backupDomain.Register(adminGroup)

	// 系统域
	// geo 目录必须与上面 assetHandler 的 geoRoot 同一个，否则「更新写 A、分发读 B」，
	// 节点下载到的文件与指令里的 sha256 对不上，每次同步都失败。
	geoService := admin.NewGeodataService(db, envOr("GEODATA_DIR", filepath.Join("..", "assets", "geo")), nil)
	// 系统状态页要与调度器共用同一套 when 条件（条件不满足的任务不跑、也不显示）。
	taskLookups := &task.SQLLookups{DB: db}
	systemDomain := admin.NewSystemDomain(admin.SystemDeps{
		Store:     admin.NewSystemSQLStore(db),
		Geo:       geoService,
		MailQueue: mailDomain,                // 监控页「排队中/运行中/失败」读内存队列水位，不读恒 0 的 jobs 表
		TaskQueue: taskQueueStater{q: queue}, // 节点任务队列同理：这条队列也不落表
		Condition: task.ConditionChecker(taskLookups),
		Logger:    logger,
	})
	systemDomain.Register(adminGroup)
	systemDomain.RegisterGeodata(adminGroup)

	// 管理端补充端点（monitor / sync-traffic / async-tasks）
	// sync-traffic 必须接 asyncSvc（已挂 queue）：只有 FindOrCreateTrafficSync 会拆 items
	// 并派发 SyncNodeTrafficJob，手搓 INSERT 的任务永远 pending。
	adminExtras := admin.NewAdminExtras(db, asyncSvc)
	adminExtras.Register(adminGroup)

	// 前端静态服务：生产由 go:embed 打进二进制（-tags=embed），本地开发从磁盘读 dist。
	// dist 为空（只有 .gitkeep 占位、前端没构建）时返回 nil，下面的 NoRoute 退回 API 口径 404。
	frontend := web.FrontendServer()
	// 站点元信息由服务端注入 index.html：后台「站点设置」里的标题/描述/关键词直接写进
	// 返回的 HTML，浏览器首帧就是最终标题（不再先闪静态默认值再被 JS 改写），
	// 爬虫不执行 JS 也能读到。DB 不可用（单测里 app.DB 为 nil）时不接管，退回静态默认值。
	if frontend != nil && app.DB != nil {
		web.SetSiteMetaProvider(func() web.SiteMeta {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			values, err := admin.NewSQLStore(app.DB).SiteConfigMany(ctx, []string{
				"site_title", "site_subtitle", "site_description", "site_keywords",
			})
			if err != nil {
				return web.SiteMeta{}
			}
			title := values["site_title"]
			if sub := values["site_subtitle"]; sub != "" && title != "" {
				title = title + " - " + sub
			}
			return web.SiteMeta{
				Title:       title,
				Description: values["site_description"],
				Keywords:    values["site_keywords"],
			}
		})
	}
	// 静态资源分支的包装器只构造一次：它在 NoRoute 里按请求复用，
	// 不必每次请求都重新包一层（闭包分配虽小，但每个扫描器请求都会走到）。
	var staticFrontend http.Handler
	if frontend != nil {
		staticFrontend = httpx.SPAFallbackNotFound(frontend)
	}

	// 管理端 404 兜底（PHP bootstrap/app.php 口径）
	//
	// 三类路径分开处理（2026-11-06 修「任意路径都回 200 + index.html」）：
	//   1. /admin-api/*           → 管理端 JSON 口径 404
	//      （管理端 API 前缀可配：请求已由 AdminPathRewriteMiddleware 改写，
	//      命中不到路由的 /<custom>-api/* 走到这里时路径已是 /admin-api/*）
	//   2. /api、/node-* 等后端路径 → API 口径 404（见 web.IsAPIPath）
	//   3. 其它：只有**真正的前端路由**才回 index.html；静态资源类路径（带扩展名、
	//      隐藏文件/目录）交给前端处理器后把 index.html 兜底改写成真实 404。
	//      这样 /robots.txt、/.env、/backup.zip、/.git/config 不再伪装成 200。
	r.NoRoute(func(c *gin.Context) {
		p := c.Request.URL.Path
		// 反枚举：任何 <任意前缀>-api/login-config 都回与真实接口同形状的空配置。
		//
		// 原来错误前缀走 404、正确前缀走 200，攻击者拿字典刷 login-config 就能
		// 定位真实后台路径（渗透测试报告 V2）。现在假前缀也回 200 空对象，
		// 200/404 差异消失；真实前缀的配置（provider/site_key）不泄露给探测器。
		// /admin-api 旧前缀仍按原设计 404（它是废弃路径，不该被"激活"）。
		if strings.HasSuffix(p, "-api/login-config") && !httpx.IsLegacyAdminAPIPath(p) {
			opLog.RecordProbe(c, 404)
			// 假响应必须与真实响应同形状（同一构造函数 admin.LoginConfigData），
			// 否则「多一个键」本身就变成识别真实后台前缀的指纹（见上）。
			c.JSON(200, gin.H{
				"code": 0,
				"data": admin.LoginConfigData("", "", "", "", "", false),
			})
			return
		}
		// 反枚举：任何 <任意前缀>-api/login 都回与真实登录失败同形状的响应。
		//
		// 原来错误前缀落到 NoRoute 回 404、正确前缀由真实 handler 回 401/400，
		// 攻击者拿字典 POST 就能靠状态码定位真实后台路径（与 login-config 同类问题）。
		// 现在假前缀按真实 handler 的两条失败分支回应：请求体能解码 → 401 账号或
		// 密码错误；解码失败 → 400 参数错误。不经过真实 handler，也不计入登录失败
		// 限流（login_guard 只在 admin.Login 里跑）。
		//
		// 只接管 POST：真实登录只有 POST 路由，GET/HEAD 打到真实前缀本来就是 404。
		// 若这里不限方法，假前缀的 GET 会回 401、真实前缀的 GET 回 404，反而新开一
		// 条枚举通道。
		if c.Request.Method == http.MethodPost && isFakeAdminLoginProbe(p) {
			opLog.RecordProbe(c, 401)
			// 请求体结构与 AdminAuthRoutes.Login 保持一致：解码口径必须逐字节同形，
			// 否则「username 传数字」这类边界会让真实端回 400、假端回 401，又成指纹。
			var body struct {
				Username       string `json:"username"`
				Password       string `json:"password"`
				OTP            string `json:"otp"`
				TurnstileToken string `json:"turnstile_token"`
			}
			if err := c.ShouldBindJSON(&body); err != nil {
				c.Data(http.StatusBadRequest, "application/json; charset=utf-8",
					fakeLoginFailBody(http.StatusBadRequest, "参数错误"))
				return
			}
			c.Data(http.StatusUnauthorized, "application/json; charset=utf-8",
				fakeLoginFailBody(http.StatusUnauthorized, "账号或密码错误"))
			return
		}
		if httpx.IsLegacyAdminAPIPath(p) {
			opLog.RecordProbe(c, 404)
			writeAPI404(c)
			return
		}
		// /api、/admin-api、/node-* 是后端路径，不参与 SPA fallback
		if frontend == nil || web.IsAPIPath(p) {
			opLog.RecordProbe(c, 404)
			writeAPI404(c)
			return
		}
		if httpx.IsFrontendPath(p) {
			// 真正的前端路由：回 index.html，交给 Vue Router
			// （刷新 /admin/users、/dashboard/tutorial/3 这类深链不再 404）
			frontend.ServeHTTP(c.Writer, c.Request)
			return
		}
		// 静态资源类路径：dist 里有就照常发，没有就是真实 404。
		// 打到这里说明不是前端路由（不带 # 的深链已在上面处理），记一条探测。
		opLog.RecordProbe(c, 404)
		staticFrontend.ServeHTTP(c.Writer, c.Request)
	})

	return wsServer, mailDomain
}

// queueJobTimeout 读 QUEUE_JOB_TIMEOUT_MINUTES（分钟，缺省 5）。
//
// 为什么要它：旧实现的重试退避是 worker 内 sleep，合计可达 81 分钟，4 个卡住的单元
// 就能占满默认 4 个 worker、把后续任务全部饿死（2026-10-31 实测：裸内核同步子项把
// worker 占满后，用户手动同步的 7 个子项一次都没跑上，全被清扫成「任务超时未完成」）。
// 现在整条重试链按此值封顶，到点收终态并释放 worker。
func queueJobTimeout() time.Duration {
	const def = 5 * time.Minute
	raw := strings.TrimSpace(os.Getenv("QUEUE_JOB_TIMEOUT_MINUTES"))
	if raw == "" {
		return def
	}
	minutes, err := strconv.Atoi(raw)
	if err != nil || minutes <= 0 {
		return def
	}
	return time.Duration(minutes) * time.Minute
}

// writeAPI404 输出 API 口径的 404。
//
// HTTP status 用真实的 404（不是 200 + body code 404）：扫描器打 /admin-api/xxx
// 在日志里必须一眼能认出是「不存在」而不是「读到数据」（安全审计 6.1）。
func writeAPI404(c *gin.Context) {
	c.JSON(http.StatusNotFound, gin.H{"code": 404, "msg": "接口不存在", "data": nil})
}

// writeAPI404Raw 是 writeAPI404 的 net/http 版，供 gin 外层的 AdminPathHTTPMiddleware
// 在「旧管理端前缀一律 404」时使用（那里拿不到 *gin.Context）。JSON 口径与 writeAPI404 一致。
func writeAPI404Raw(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"code":404,"msg":"接口不存在","data":null}`))
}

// isFakeAdminLoginProbe 报告 path 是否是需要「假装成真实登录端点」的探测路径。
//
// 判据是「以 -api/login 结尾、又不是任何真实管理端路径」：
//   - 旧注册前缀 /admin-api/* 是废弃入口，不能因为反枚举把它"激活"（与 login-config 一致）；
//   - 当前配置前缀 /<admin>-api/* 是真实入口 —— 中间件改写后通常已变成 /admin-api/*、
//     进不了 NoRoute，但仍在这里排除，避免改写条件变化时假响应盖到真实端点上。
//
// 只判路径，不含 HTTP 方法（方法过滤由调用方做：真实登录只有 POST）。
func isFakeAdminLoginProbe(path string) bool {
	if !strings.HasSuffix(path, "-api/login") {
		return false
	}
	return !httpx.IsLegacyAdminAPIPath(path) && !httpx.AdminAPIPathMatch(path)
}

// fakeLoginFailBody 构造与 admin 包 phpEncode 逐字节一致的登录失败体。
//
// 真实 handler 走 phpEncode：键序 code,msg,data，中文字符串转成小写 \uXXXX。
// QuoteToASCII 生成的转义口径与之相同（BMP 内用 \u），假响应因此不会在编码上
// 留下「真实/假前缀」的指纹。
func fakeLoginFailBody(code int, msg string) []byte {
	return []byte(`{"code":` + strconv.Itoa(code) + `,"msg":` + strconv.QuoteToASCII(msg) + `,"data":null}`)
}

// loadAdminPath 启动时从 site_configs 读 admin_path 并落到 httpx 的全局状态。
//
// 读不到（表不存在、db 为 nil、没配过）或值非法一律回落默认 admin：
// 管理端路径是所有后台入口的前提，不能因为一次查询失败就把站点切到不可用前缀。
func loadAdminPath(db *sql.DB, logger *log.Logger) {
	raw := ""
	if db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var v sql.NullString
		if err := db.QueryRowContext(ctx,
			"SELECT value FROM site_configs WHERE `key` = 'admin_path'").Scan(&v); err != nil && err != sql.ErrNoRows {
			logger.Printf("读取 admin_path 失败，使用默认路径 %q: %v", httpx.DefaultAdminPath, err)
		}
		raw = v.String
	}
	p := httpx.NormalizeAdminPath(raw)
	httpx.SetAdminPath(p)
	if raw != "" && p != strings.TrimSpace(strings.ToLower(raw)) {
		logger.Printf("site_configs.admin_path=%q 非法，已回落默认路径 %q", raw, p)
	}
}
