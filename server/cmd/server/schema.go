package main

import (
	"database/sql"
	"fmt"
	"strings"

	"controlhub-server/internal/groupdispatch"
)

// ensureSchema 启动时做增量建表 / 加列（全部幂等，老用户升级不用手跑 SQL）。
//
// 为什么必须有这一步：install.sh 只在「全新安装」（数据库表数为 0）时执行
// server/schema/schema.sql；老用户升级（表数 > 0）直接跳过建表。于是新增的表
// 如果只写进 schema.sql，老用户升级后表根本不会建、功能一跑就报「表不存在」。
// 新增列同理：老库的 xray_inbounds 不会有新列，读写会直接 Unknown column 报错。
// 所以每新增一张表 / 一列，都要在这里补一条幂等语句，保证老用户升级全自动。
func ensureSchema(db *sql.DB) error {
	legacyTableExisted, err := tableExists(db, "node_group_legacy")
	if err != nil {
		return err
	}
	stmts := []string{
		// 订阅请求上报的设备标识（只做统计，不做封禁）。唯一键 user+hwid：
		// 同一台设备重复请求只累加 request_count，不同用户互不影响。
		`CREATE TABLE IF NOT EXISTS client_hwids (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			user_id bigint unsigned NOT NULL,
			hwid varchar(128) NOT NULL,
			os varchar(64) DEFAULT NULL,
			device_model varchar(128) DEFAULT NULL,
			first_seen_at timestamp NULL DEFAULT NULL,
			last_seen_at timestamp NULL DEFAULT NULL,
			request_count int NOT NULL DEFAULT 0,
			PRIMARY KEY (id),
			UNIQUE KEY uk_client_hwids_user_hwid (user_id, hwid),
			KEY idx_client_hwids_user_seen (user_id, last_seen_at)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COMMENT='订阅设备标识（只统计）'`,

		// 对外 API 的对接方（下游站/自建系统）。一个对接方 = 一套 key/secret + 一个余额池。
		// 余额单位是分，和 users.balance 同口径。
		`CREATE TABLE IF NOT EXISTS api_clients (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			name varchar(100) NOT NULL,
			platform varchar(20) NOT NULL DEFAULT 'open',
			api_key varchar(64) NOT NULL,
			api_secret_enc text NOT NULL,
			balance bigint NOT NULL DEFAULT 0,
			status tinyint NOT NULL DEFAULT 1,
			allowed_plans text,
			plan_prices text,
			rate_limit int NOT NULL DEFAULT 60,
			ip_whitelist text,
			remark varchar(255) NOT NULL DEFAULT '',
			last_called_at timestamp NULL DEFAULT NULL,
			created_at timestamp NULL DEFAULT NULL,
			updated_at timestamp NULL DEFAULT NULL,
			PRIMARY KEY (id),
			UNIQUE KEY uk_api_clients_key (api_key)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COMMENT='对外 API 对接方'`,

		// 对接方余额流水。amount 正=充值、负=扣费；balance_after 存快照便于对账。
		`CREATE TABLE IF NOT EXISTS api_client_logs (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			api_client_id bigint unsigned NOT NULL,
			amount bigint NOT NULL,
			type varchar(20) NOT NULL,
			balance_after bigint NOT NULL,
			order_id bigint unsigned NOT NULL DEFAULT 0,
			note varchar(255) NOT NULL DEFAULT '',
			operator_id bigint unsigned NOT NULL DEFAULT 0,
			created_at timestamp NULL DEFAULT NULL,
			PRIMARY KEY (id),
			KEY idx_api_client_logs_client (api_client_id, id)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COMMENT='对接方余额流水'`,

		// 多 SMTP 账号池（#66）：备用发信账号，主号风控时自动轮换。
		`CREATE TABLE IF NOT EXISTS smtp_accounts (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			host varchar(255) NOT NULL,
			port int NOT NULL DEFAULT 587,
			username varchar(255) NOT NULL DEFAULT '',
			password_enc text,
			encryption varchar(8) NOT NULL DEFAULT 'tls',
			from_name varchar(100) DEFAULT NULL,
			weight int NOT NULL DEFAULT 1,
			daily_limit int NOT NULL DEFAULT 0,
			sent_today int NOT NULL DEFAULT 0,
			last_used_at timestamp NULL DEFAULT NULL,
			reset_at timestamp NULL DEFAULT NULL,
			status varchar(16) NOT NULL DEFAULT 'active',
			cooldown_until timestamp NULL DEFAULT NULL,
			error_count int NOT NULL DEFAULT 0,
			created_at timestamp NULL DEFAULT NULL,
			updated_at timestamp NULL DEFAULT NULL,
			PRIMARY KEY (id),
			KEY smtp_accounts_status_index (status)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
		// TLS 证书库（HY2）：入站只存 tlsCertId，私钥加密后放这里，
		// 渲染配置时才解密注入 tlsSettings.certificates（私钥永不进 xray_inbounds.stream_settings）。
		`CREATE TABLE IF NOT EXISTS xray_certificates (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			name varchar(190) NOT NULL,
			domain varchar(190) DEFAULT NULL,
			cert_pem mediumtext,
			key_enc mediumtext,
			not_after datetime DEFAULT NULL,
			created_at timestamp NULL DEFAULT NULL,
			updated_at timestamp NULL DEFAULT NULL,
			PRIMARY KEY (id),
			UNIQUE KEY xray_certificates_name_unique (name)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
		// 余额兑换码（#账户余额）：单次使用，面值整数分。
		`CREATE TABLE IF NOT EXISTS giftcards (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			code varchar(32) NOT NULL COMMENT '兑换码，格式 XXXX-XXXX-XXXX-XXXX',
			name varchar(255) NOT NULL DEFAULT '' COMMENT '名称/备注',
			value bigint NOT NULL COMMENT '面值(分)',
			status varchar(16) NOT NULL DEFAULT 'active' COMMENT 'active=未用 / used=已用 / disabled=作废',
			used_by bigint unsigned DEFAULT NULL COMMENT '使用它的用户 id，null=未用',
			used_at timestamp NULL DEFAULT NULL,
			expires_at datetime DEFAULT NULL COMMENT '过期时间，null=永久',
			created_by bigint unsigned DEFAULT NULL COMMENT '创建的管理员 id',
			note varchar(255) DEFAULT NULL COMMENT '管理员备注',
			created_at timestamp NULL DEFAULT NULL,
			updated_at timestamp NULL DEFAULT NULL,
			PRIMARY KEY (id),
			UNIQUE KEY giftcards_code_unique (code),
			KEY giftcards_status_index (status),
			KEY giftcards_used_by_index (used_by)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
		// 余额兑换码文件夹（对齐优惠码的分组口径）：giftcards.folder_id 指向这里。
		// 与 discount_code_folders 同一套语义：删除文件夹默认把码退回「未归档」。
		`CREATE TABLE IF NOT EXISTS giftcard_folders (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			name varchar(60) NOT NULL COMMENT '文件夹名',
			created_at timestamp NULL DEFAULT NULL,
			updated_at timestamp NULL DEFAULT NULL,
			PRIMARY KEY (id)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
		// 余额流水（#账户余额）：每次变动一条，含变动后余额。
		`CREATE TABLE IF NOT EXISTS balance_logs (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			user_id bigint unsigned NOT NULL COMMENT '用户 id',
			amount bigint NOT NULL COMMENT '变动额(分)，正=加 / 负=扣',
			type varchar(16) NOT NULL COMMENT 'recharge=充值 / consume=消费 / redeem=兑换 / admin=管理员调整 / rebate=邀请返佣',
			order_id bigint unsigned DEFAULT NULL COMMENT '关联订单 id（充值/消费/返佣）',
			giftcard_id bigint unsigned DEFAULT NULL COMMENT '关联兑换码 id（兑换）',
			operator_id bigint unsigned DEFAULT NULL COMMENT '操作管理员 id（admin 调整时）',
			balance_after bigint NOT NULL COMMENT '变动后余额(分)',
			note varchar(255) DEFAULT NULL,
			created_at timestamp NULL DEFAULT NULL,
			PRIMARY KEY (id),
			KEY balance_logs_user_id_index (user_id),
			KEY balance_logs_type_index (type),
			KEY balance_logs_order_id_index (order_id)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
		// 邀请返佣流水（#邀请返佣）：一笔订单最多一条 —— order_id 唯一键就是发放幂等闸门，
		// 网关回调重推 / 余额支付重复完成时，第二次 INSERT 撞唯一键即跳过（不加钱、不写流水）。
		`CREATE TABLE IF NOT EXISTS affiliate_rebates (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			inviter_id bigint unsigned NOT NULL COMMENT '邀请人用户 id（返佣收款方）',
			invitee_id bigint unsigned NOT NULL COMMENT '被邀请人用户 id（产生订单的人）',
			order_id bigint unsigned NOT NULL COMMENT '触发的订单 id，唯一 = 同一订单只返一次',
			order_no varchar(64) NOT NULL DEFAULT '' COMMENT '订单号（留痕，订单删了也能看）',
			amount bigint NOT NULL COMMENT '返佣金额(分)，正数',
			rate decimal(5,4) NOT NULL DEFAULT '0.0000' COMMENT '发放时的比例（如 0.1000）',
			created_at timestamp NULL DEFAULT NULL,
			PRIMARY KEY (id),
			UNIQUE KEY affiliate_rebates_order_unique (order_id),
			KEY affiliate_rebates_inviter_index (inviter_id),
			KEY affiliate_rebates_invitee_index (invitee_id)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
		// 地区（#地区功能）：节点按地区分组，后续按地区决定用户可见节点。
		// 纯字典表 —— 升级后保持为空，NULL region_id 的节点 = 不参与地区过滤，
		// 老用户升级后看到的节点、订阅、下发行为与升级前完全一致。
		`CREATE TABLE IF NOT EXISTS regions (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			name varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL,
			sort int NOT NULL DEFAULT 0,
			created_at timestamp NULL DEFAULT NULL,
			updated_at timestamp NULL DEFAULT NULL,
			PRIMARY KEY (id),
			UNIQUE KEY regions_name_unique (name)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
		// 用户 ↔ 节点绑定（#地区功能）：一个用户可绑多个节点。
		// 升级后保持空表 —— 空表 = 不做任何节点过滤（老用户行为不变）。
		`CREATE TABLE IF NOT EXISTS user_nodes (
			user_id bigint unsigned NOT NULL,
			node_id bigint unsigned NOT NULL,
			PRIMARY KEY (user_id, node_id),
			KEY idx_node (node_id)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

		// 均衡组节点的「存量名单」：节点进入默认组（strict=0）那一刻，已经能看到
		// 它的老用户。老用户不补 user_nodes、不改订阅，只靠这张表继续可见；新节点
		// 没有存量行 → 默认 0 人可见，等新购买时再按 user_nodes 分配。
		`CREATE TABLE IF NOT EXISTS node_group_legacy (
			node_id bigint unsigned NOT NULL,
			user_id bigint unsigned NOT NULL,
			created_at timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (node_id, user_id),
			KEY idx_user (user_id)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,

		`CREATE TABLE IF NOT EXISTS user_node_migrations (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			user_id bigint unsigned NOT NULL,
			from_node_id bigint unsigned DEFAULT NULL,
			to_node_id bigint unsigned NOT NULL,
			reason varchar(32) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '',
			operator varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
			created_at timestamp NULL DEFAULT NULL,
			PRIMARY KEY (id),
			KEY idx_user (user_id)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
		// 节点指标采样（#地区功能）：按时间累积，供负载/容量曲线用。
		`CREATE TABLE IF NOT EXISTS node_metrics (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			node_id bigint unsigned NOT NULL,
			ts datetime NOT NULL,
			users int NOT NULL DEFAULT 0,
			mem_used int NOT NULL DEFAULT 0,
			mem_total int NOT NULL DEFAULT 0,
			cpu decimal(5,2) DEFAULT NULL,
			conns int NOT NULL DEFAULT 0,
			PRIMARY KEY (id),
			KEY idx_node_ts (node_id, ts)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
		// 配置模板（#地区功能-19）：一套标准入站/出站/路由，新节点一键套用。
		// 三张表都是纯字典表 —— 升级后保持为空，不套用的节点行为完全不变。
		// 只对 driver_type=xray 的节点生效（3x-ui 节点的配置在面板侧，没有对应表）。
		// 刻意不含 reality_private_key：私钥必须每个节点单独生成，否则全网共用一把。
		`CREATE TABLE IF NOT EXISTS xray_template_inbounds (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			name varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL,
			sort int NOT NULL DEFAULT 0,
			tag varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL,
			remark varchar(128) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
			protocol varchar(32) COLLATE utf8mb4_unicode_ci NOT NULL,
			port int unsigned NOT NULL,
			listen varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '0.0.0.0',
			settings json DEFAULT NULL,
			stream_settings json DEFAULT NULL,
			sniffing json DEFAULT NULL,
			enabled tinyint NOT NULL DEFAULT 1,
			created_at timestamp NULL DEFAULT NULL,
			updated_at timestamp NULL DEFAULT NULL,
			PRIMARY KEY (id)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
		`CREATE TABLE IF NOT EXISTS xray_template_outbounds (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			name varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL,
			sort int NOT NULL DEFAULT 0,
			tag varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL,
			protocol varchar(32) COLLATE utf8mb4_unicode_ci NOT NULL,
			settings json DEFAULT NULL,
			stream_settings json DEFAULT NULL,
			enabled tinyint NOT NULL DEFAULT 1,
			created_at timestamp NULL DEFAULT NULL,
			updated_at timestamp NULL DEFAULT NULL,
			PRIMARY KEY (id)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
		`CREATE TABLE IF NOT EXISTS xray_template_routing (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			name varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL,
			sort int NOT NULL DEFAULT 0,
			domains json DEFAULT NULL,
			ips json DEFAULT NULL,
			port varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
			network varchar(16) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
			protocol varchar(16) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
			inbound_tag varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
			outbound_tag varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL,
			remark varchar(128) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
			enabled tinyint NOT NULL DEFAULT 1,
			created_at timestamp NULL DEFAULT NULL,
			updated_at timestamp NULL DEFAULT NULL,
			PRIMARY KEY (id)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
		// 删节点前的流量流水归档（user_traffic_daily 挂 node_id 外键级联删除，
		// 删节点会静默毁掉该节点全部用户的取证流水）。归档表刻意不带外键，
		// 由 DeleteNode 在同一事务里写入；老库升级自动补建。
		`CREATE TABLE IF NOT EXISTS user_traffic_daily_archive (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			user_id bigint unsigned NOT NULL,
			node_id bigint unsigned NOT NULL,
			node_name varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '删除时的节点名',
			date date NOT NULL,
			up_delta bigint unsigned NOT NULL DEFAULT 0,
			down_delta bigint unsigned NOT NULL DEFAULT 0,
			weighted_delta bigint unsigned NOT NULL DEFAULT 0 COMMENT '乘节点倍率后的字节（= 套餐扣费口径）',
			archived_at timestamp NULL DEFAULT NULL COMMENT '归档时间',
			PRIMARY KEY (id),
			KEY user_traffic_daily_archive_user_id_date_index (user_id, date)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
		// 用户端流量详情的滚动历史。刻意不带外键：节点 / 用户删除后，展示记录仍要保留到
		// 30 天窗口结束；旧审计归档 user_traffic_daily_archive 的职责不变。
		`CREATE TABLE IF NOT EXISTS user_traffic_daily_history (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			user_id bigint unsigned NOT NULL,
			node_id bigint unsigned NOT NULL,
			user_name varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
			node_name varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
			date date NOT NULL COMMENT 'Asia/Shanghai 自然日',
			up_delta bigint unsigned NOT NULL DEFAULT 0,
			down_delta bigint unsigned NOT NULL DEFAULT 0,
			weighted_delta bigint unsigned NOT NULL DEFAULT 0,
			created_at timestamp NOT NULL,
			updated_at timestamp NOT NULL,
			PRIMARY KEY (id),
			UNIQUE KEY uk_traffic_history_user_node_date (user_id, node_id, date),
			KEY idx_traffic_history_user_date (user_id, date),
			KEY idx_traffic_history_date (date)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
		// 订阅分发前置机（订阅入口容灾）：每行一台用户自己买的反向代理机。
		// 老库升级自动补建空表；总开关默认 0、表为空时行为与升级前完全一致。
		`CREATE TABLE IF NOT EXISTS sub_relays (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			addr varchar(128) COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '前置机地址（IP 或域名）',
			mode varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'direct' COMMENT 'direct=直连 / tunnel=gost 隧道',
			cert_mode varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'acme' COMMENT 'acme=自动证书 / selfsigned=自签证书',
			port int NOT NULL DEFAULT 443 COMMENT '前置机对外端口',
			tunnel_connect_host varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '该前置机的 CNIX 入口地址；空=沿用全局',
			tunnel_connect_port int unsigned DEFAULT NULL COMMENT '该前置机的 CNIX 入口端口；NULL=沿用全局',
			tunnel_origin_host varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '该前置机的 CNIX 清单回源目标地址；空=沿用全局',
			note varchar(128) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '备注',
			status varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'unknown' COMMENT 'unknown / online / offline',
			config_version varchar(16) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '探测时从 X-Relay-Config 读到的配置版本',
			install_token varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '一次性安装脚本 token',
			last_check_at timestamp NULL DEFAULT NULL,
			last_heartbeat_at timestamp NULL DEFAULT NULL,
			last_error varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
			created_at timestamp NULL DEFAULT NULL,
			updated_at timestamp NULL DEFAULT NULL,
			PRIMARY KEY (id),
			UNIQUE KEY uk_sub_relays_addr (addr),
			KEY idx_sub_relays_status (status)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci`,
		// 手动发信任务（批次）：队列是内存 goroutine，刷新/重启后要还能看到
		// 「总共多少封、已发多少、失败多少」—— 总数落库，成功/失败按 mail_logs
		// 的 batch_id 聚合，两边拼出可持久化的任务进度。
		`CREATE TABLE IF NOT EXISTS mail_batches (
			id bigint unsigned NOT NULL AUTO_INCREMENT,
			batch_id bigint unsigned NOT NULL,
			kind varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'manual',
			mode varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '',
			subject varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
			total int NOT NULL DEFAULT 0,
			created_at timestamp NULL DEFAULT NULL,
			updated_at timestamp NULL DEFAULT NULL,
			PRIMARY KEY (id),
			UNIQUE KEY mail_batches_batch_id_unique (batch_id),
			KEY mail_batches_created_at_index (created_at)
		) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='手动发信任务（进度持久化）'`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return fmt.Errorf("增量建表失败: %w", err)
		}
	}
	// 增量加列：HY2 的 salamander 混淆密码（issue #94）。密码是高敏字段，
	// 独立加密列存密文，stream_settings 里只留 {"type":"salamander"} 占位。
	columns := []struct{ table, column, definition string }{
		{"xray_inbounds", "salamander_password", "text COLLATE utf8mb4_unicode_ci"},
		// client_host：某些入站要走 CDN（客户端连 CDN 域名，回源才连节点地址），
		// 订阅链接里的地址需要按入站覆盖节点地址；空 = 维持原行为。
		{"xray_inbounds", "client_host", "varchar(255) COLLATE utf8mb4_unicode_ci"},
		// client_port：订阅链接里给客户端用的端口（入口网关 / CDN 前置端口）。
		// NULL = 沿用入站自己的 port（老数据与升级前行为完全一致）；有值 = 下发该端口，
		// 节点侧仍监听真实 port。与 client_host 配对，解决「地址能改、端口不能改」
		// 导致「入口机:映射端口」下发不出去的问题。
		{"xray_inbounds", "client_port", "int unsigned DEFAULT NULL COMMENT '订阅链接里给客户端用的端口，NULL=用入站 port'"},

		// 入站级分组（3.1.0）：NULL = 跟随节点地区（老数据行为完全不变），
		// 非 NULL = 该入站属于这个地区；订阅按 COALESCE(入站, 节点) 过滤。
		{"xray_inbounds", "region_id", "bigint unsigned DEFAULT NULL COMMENT '归属地区 id，NULL=跟随节点地区'"},
		// 下发客户端（issue #152 §4）：JSON 数组 ["xray","clash","singbox"]，
		// NULL / 空数组 = 不限制 = 公共组（三家都发，老数据行为完全不变）。
		// 入站级而非节点级：同一台机器要能对不同客户端给出不同入口。
		{"xray_inbounds", "client_targets", "json DEFAULT NULL COMMENT '下发客户端（JSON 数组），NULL=公共组全量下发'"},
		{"users", "balance", "bigint NOT NULL DEFAULT 0 COMMENT '账户余额(分)'"},
		// 全节点下发**调试开关**（后台用户编辑可临时打开，仅测试/排障用）：
		// 1=该用户无视组级均衡与严格勾选、所有启用节点都下发；0（默认）=正常组级判定。
		// 老数据补 0，行为与升级前一致。
		{"users", "dispatch_all", "tinyint(1) NOT NULL DEFAULT 0 COMMENT '1=全节点下发（跳过组级均衡，调试用），0=每组一台'"},
		// 极老库（v2.7 之前的 Laravel 时代建表）users 缺这几列，而新代码的
		// 批量入组 / 流量重置 / 邀请返佣都会直接引用 → SQL 1054。
		// 全部按「可空 / 有默认值」补，老数据不受影响（客户报的就是缺 deleted_at）。
		{"users", "deleted_at", "timestamp NULL DEFAULT NULL COMMENT '软删除时间'"},
		{"users", "traffic_disabled_at", "timestamp NULL DEFAULT NULL COMMENT '最近一次关闭流量的时间'"},
		{"users", "used_invite_code_id", "bigint unsigned DEFAULT NULL COMMENT '用过的邀请码 id'"},
		{"users", "invite_code_used_at", "timestamp NULL DEFAULT NULL COMMENT '邀请码使用时间'"},
		{"users", "next_traffic_reset_at", "datetime DEFAULT NULL COMMENT '下次流量重置时间'"},
		{"users", "monthly_traffic_used", "bigint NOT NULL DEFAULT 0 COMMENT '本月已用流量'"},
		{"users", "monthly_traffic_limit", "bigint NOT NULL DEFAULT 0 COMMENT '本月流量上限'"},
		// App 版本分布（#App版本页 500 修复）：handler 与客户端上报都在写这三列，
		// 老库从来没有建过 → /admin-api/app-versions 一直 500、上报静默失败。
		{"users", "app_version_code", "int DEFAULT NULL COMMENT '客户端上报的版本号（build code）'"},
		{"users", "app_version_name", "varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '客户端上报的版本名'"},
		{"users", "app_version_reported_at", "datetime DEFAULT NULL COMMENT '最近一次客户端版本上报时间'"},
		// 兑换码归档到文件夹（对齐优惠码分组）：老库升级时补列，null=未归档。
		{"giftcards", "folder_id", "bigint unsigned DEFAULT NULL COMMENT '所属文件夹 id，null=未归档'"},
		// 订单缓存的支付链接：下单时落库，「我的订单」续付直接复用，不再拿原单号去网关
		// 重新下单（payindex 会把同单号判重 → 每次都被作废成 expired）。过期/支付时清空。
		{"orders", "pay_url", "varchar(2048) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '缓存的支付链接，过期/支付后清空'"},
		// 支付链接失效时刻 = 下单时间 + 全局支付有效期（site_configs.payment_ttl_minutes）。
		// 由我们自己的时钟判定过期（前端倒计时同源），不再依赖定时任务。老单为 NULL，按缺省 TTL 兜底。
		{"orders", "pay_expires_at", "datetime DEFAULT NULL COMMENT '支付链接失效时刻（下单时按全局支付有效期算出）'"},
		// 地区（#地区功能）：NULL = 该节点不属于任何地区，不做地区过滤（升级默认状态）。
		{"nodes", "region_id", "bigint unsigned DEFAULT NULL COMMENT '所属地区 id，NULL=不参与地区过滤'"},
		// 分发模式（旧版兼容）：只有显式 full 仍按「全量下发」处理；inherit / group 等
		// 旧值在组级模型下不再有特殊含义，实际下发由 internal/groupdispatch 决定。
		{"nodes", "dispatch_mode", "varchar(16) NOT NULL DEFAULT 'inherit'"},
		// 分组严格模式：1=严格组，只有套餐勾选了该组才下发；0=默认均衡组
		// （老用户组内跟随看整组，新用户建号/换套餐时绑 1 台）。
		{"regions", "strict", "tinyint(1) NOT NULL DEFAULT 0"},
		// 容量（#地区功能）：该节点能承载的用户数上限，NULL = 不限。
		{"nodes", "capacity", "int DEFAULT NULL COMMENT '承载用户数上限，NULL=不限'"},
		// 批次号（#地区功能-10）：同一次故障迁移 / 批量均衡产生的记录共用一个 batch_id，
		// 撤销接口按它整批反向回滚。NULL = 该行不是通过迁移接口产生的（历史数据 / 其他来源）。
		{"user_node_migrations", "batch_id", "varchar(36) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '迁移批次号，NULL=非接口产生的记录'"},
		// 套餐绑定地区（#地区功能-15）：NULL = 不限地区（老套餐行为完全不变），
		// [1,3] = 买了该套餐的用户只能落在 1、3 号地区。写入侧把「不勾地区」归一成 NULL，不存 []。
		{"plans", "region_ids", "json DEFAULT NULL COMMENT '允许的地区 id（JSON 数组），NULL=不限地区'"},
		// 组级下发模型（feat/group-level-dispatch）：套餐勾选的「严格控制」范围。
		// JSON：{"regions":[整组id],"nodes":[整台服务器id],"inbounds":[单个入站id]}。
		// NULL / 空 = 只拿裸机 + 默认组（不受额外严格控制）。与 region_ids 并存：
		// region_ids 是老的「套餐可用地区」（按地区过滤），plan_grants 是新的组级勾选。
		{"plans", "plan_grants", "json DEFAULT NULL COMMENT '组级严格控制勾选 {regions,nodes,inbounds}，NULL=只拿裸机+默认组'"},
		// 独占 socks 池（#地区功能-17）：三个人共用一条线路的现状保持不变，
		// 新增 exclusive = 一条只卖一个人。sold_to/sold_at 记录这条卖给了谁、什么时候，
		// 卖完自动跳到下一条；到期释放（internal/task）把这两列清空，线路重回池子。
		// 配置模板（#地区功能-19）：1 = 该节点的入站/出站/路由被单独改过，
		// 套用模板时默认跳过它（勾「覆盖单独配置」才重写）。套用成功会清回 0。
		// 断崖保护（返工说明 3.1）：上次成功下发的客户端数（-1 = 从未下发过）。
		{"nodes", "render_clients", "int NOT NULL DEFAULT -1 COMMENT '上次成功下发的客户端数，-1=未知'"},
		{"nodes", "is_custom_config", "tinyint NOT NULL DEFAULT 0 COMMENT '1=该节点配置已单独改过，不跟随模板'"},
		// SMTP 账号池的「默认账号」标记：挑号时优先用 is_default=1 的那个（仍受
		// 日限额 / 冷却 / 停用约束），它不可用时才按「最久未用」轮换其它号。
		// 默认账号只允许有一个；接口里「设为默认」会把其它行清零。
		{"smtp_accounts", "is_default", "tinyint(1) NOT NULL DEFAULT 0 COMMENT '1=默认优先使用的账号'"},
		// 对外 API 的订单来源：0 = 面板自营（老数据全是 0，行为不变），
		// 非 0 = 该单由某个 API 对接方下的，用来对账和按渠道统计。
		{"orders", "api_client_id", "bigint unsigned NOT NULL DEFAULT 0 COMMENT 'API 对接方 id，0=面板自营'"},
		// 下游自己的订单号，幂等键：同一个号重复提交直接返回原订单，不重复扣款。
		{"orders", "api_order_no", "varchar(64) DEFAULT NULL COMMENT '下游订单号（幂等键）'"},
		// 交付信息快照（APP_KEY 加密的 JSON）：下游靠轮询 getOrder 拿交付内容，
		// 而密码和 is_new_user 只有下单那一次能生成，必须落库，不能每次重建。
		{"orders", "delivery_enc", "text NULL COMMENT '交付信息快照（加密 JSON），getOrder 复用'"},
		// 用户发验证码 / 找回密码的审计（任务 D）：只记「发给了谁」，不落明文邮箱。
		// to_email 存掩码，to_email_hash 存 HMAC-SHA256(小写 trim 后的邮箱, APP_KEY)，
		// 同一收件人可跨记录比对，但库被拖走也无法还原邮箱。ip 记发起请求的直连地址。
		{"mail_logs", "to_email_hash", "varchar(64) NULL COMMENT '收件人邮箱 HMAC-SHA256（APP_KEY 为键），不存明文'"},
		{"mail_logs", "ip", "varchar(45) NULL COMMENT '发起发码请求的客户端 IP'"},
		// 证书签发的 ACME 验证方式：续签按原方式走（DNS-01 签的证书续签也必须走
		// DNS-01，否则域名挂 CF 小黄云时续期会被 HTTP-01 的重定向打死）。
		// 老数据补 http-01 与历史行为一致。
		{"xray_certificates", "method", "varchar(16) NOT NULL DEFAULT 'http-01' COMMENT 'ACME 验证方式（http-01/dns-01），续签沿用'"},
		// socks 出站 UDP 能力三态（未探测/支持/不支持）：探测结果按目标指纹失效。
		// NULL = 从未探测或指纹已失配，渲染层按不支持兜底（保持升级前行为）。
		{"xray_outbounds", "udp_support", "tinyint DEFAULT NULL COMMENT 'socks 出站 UDP 能力：NULL=未探测/失效，1=支持，0=不支持'"},
		{"xray_outbounds", "udp_probe_target", "varchar(320) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '探测时的目标指纹 addr:port|user'"},
		{"xray_outbounds", "udp_probe_at", "timestamp NULL DEFAULT NULL COMMENT '最近一次 UDP 探测时间'"},
		// 套餐「允许用户自助重置流量」开关：关闭时用户端不显示重置按钮，后端也拒绝下单。
		// 老套餐补 0（关闭）——旧行为是「价格 0 = 免费重置」，那个口子已按产品决定关闭，
		// 站长显式打开并填价后用户才能自助重置。
		{"plans", "reset_enabled", "tinyint(1) NOT NULL DEFAULT '0' COMMENT '允许用户自助重置流量（关闭则用户端不显示按钮）'"},
		// 套餐软删除：管理员删套餐后先落这一列，已购用户照常使用；等最后一个用户
		// 也不再引用该套餐时，由 planpurge 物理删除套餐行。
		{"plans", "deleted_at", "timestamp NULL DEFAULT NULL COMMENT '管理员软删除时间，NULL=未删除'"},
		// 套餐物理删除前，把订单引用的套餐名抄进快照再把 orders.plan_id 置空，
		// 避免外键 ON DELETE CASCADE 连带删掉历史订单。
		{"orders", "plan_name_snapshot", "varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '套餐被物理删除后保留的套餐名快照'"},
		// 流量归档行冗余用户名：归档表刻意不带外键（节点删了行要留），用户被删后就只剩
		// user_id 无法对账，所以删节点时把用户名一起抄一份。
		{"user_traffic_daily_archive", "user_name", "varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '归档时的用户名（用户行可能随后删除）'"},
		// 重置流量订单已加流量标记：下单/回调重复或并发时只加一次流量（AddResetTraffic 幂等闸门）。
		{"orders", "reset_traffic_applied", "int NOT NULL DEFAULT 0 COMMENT '重置流量已加次数（仅0时允许加，幂等）'"},
		// 单篇文档自定义图标：内置图标名或图片链接，空值继续按标题/分类自动匹配。
		{"tutorials", "icon", "varchar(512) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '文档图标：内置名称或图片链接，空=自动匹配'"},
		// 前置机证书模式：老数据补 acme，保持升级前 certbot 行为；selfsigned 仅允许域名。
		{"sub_relays", "cert_mode", "varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'acme' COMMENT 'acme=自动证书 / selfsigned=自签证书'"},
		// 隧道前置机主动心跳：老数据为 NULL，首次收到探针心跳后自然转 online。
		{"sub_relays", "last_heartbeat_at", "timestamp NULL DEFAULT NULL COMMENT '最近一次通过来源和密钥校验的隧道心跳时间'"},
		// 逐台前置机的 CNIX 参数：空/NULL 回退全局设置，兼容已有前置机。
		{"sub_relays", "tunnel_connect_host", "varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '该前置机的 CNIX 入口地址；空=沿用全局'"},
		{"sub_relays", "tunnel_connect_port", "int unsigned DEFAULT NULL COMMENT '该前置机的 CNIX 入口端口；NULL=沿用全局'"},
		{"sub_relays", "tunnel_origin_host", "varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '该前置机的 CNIX 清单回源目标地址；空=沿用全局'"},
	}
	for _, c := range columns {
		if err := ensureColumn(db, c.table, c.column, c.definition); err != nil {
			return err
		}
	}

	// 增量放长列：node_api_commands.action 原为 varchar(16)，但端口跳跃的三个
	// action（firewall_hop_apply=18 / _remove=19 / _status=19）都超长，插库直接
	// 报「Data too long for column 'action'」——跳跃的防火墙规则永远下发不出去，
	// 面板只看到一句「节点指令入队失败」。放宽到 varchar(32)。
	if err := ensureVarcharAtLeast(db, "node_api_commands", "action", 32); err != nil {
		return err
	}

	// 增量加索引：保留期清理（internal/task/retention.go）按 created_at / (status,updated_at)
	// 删行，没有索引就是全表扫。新库 schema.sql 里已带，老库升级时在这里补齐。
	indexes := []struct{ table, name, definition string }{
		{"mail_logs", "mail_logs_created_at_index", "(`created_at`)"},
		{"node_api_commands", "node_api_commands_status_updated_at_index", "(`status`,`updated_at`)"},
		{"giftcards", "giftcards_folder_id_index", "(`folder_id`)"},
		// 兜底作废任务按 (status, pay_expires_at) 扫超时未支付单；没有它就是全表扫。
		{"orders", "orders_status_pay_expires_at_index", "(`status`,`pay_expires_at`)"},
		// 地区（#地区功能）：按地区筛节点（节点列表、订阅渲染）不能全表扫。
		{"nodes", "idx_nodes_region", "(`region_id`)"},
		// 入站级分组（3.1.0）：订阅按 (node_id, 有效地区) 过滤入站，region_id 要能走索引。
		{"xray_inbounds", "idx_xray_inbounds_region", "(`region_id`)"},
		// 批次号（#地区功能-10）：撤销按 batch_id 取整批记录，历史列表也可能按它筛。
		{"user_node_migrations", "idx_batch", "(`batch_id`)"},
		// 幂等键：并发同号请求只能落一单。应用层是「先查后建」，两个请求同时
		// 通过检查会各扣一次钱、各写一单；唯一索引把第二个挡在写库这一步。
		// api_order_no 为 NULL（面板自营单）不受唯一约束影响。
		{"orders", "orders_api_client_order_no_uniq", "UNIQUE (`api_client_id`,`api_order_no`)"},
		// 独占 socks 池（#地区功能-17）：每次下单都是「在池子里找一条未售出的」，
		// 没有这个索引就是全表扫 + 拿不到行锁。
	}
	// 老库可能存在重复 api_order_no（应用层竞态留下的），直接建唯一索引会
	// 失败并阻断启动。先把后到的那几单的幂等键置空（订单本身保留），再建索引。
	if _, err := db.Exec(
		"UPDATE orders o JOIN (" +
			"SELECT api_client_id, api_order_no, MIN(id) AS keep_id FROM orders " +
			"WHERE api_order_no IS NOT NULL AND api_order_no <> '' " +
			"GROUP BY api_client_id, api_order_no HAVING COUNT(*) > 1" +
			") d ON d.api_client_id = o.api_client_id AND d.api_order_no = o.api_order_no " +
			"SET o.api_order_no = NULL WHERE o.id <> d.keep_id"); err != nil {
		return fmt.Errorf("清理重复下游订单号失败: %w", err)
	}
	for _, idx := range indexes {
		if err := ensureIndex(db, idx.table, idx.name, idx.definition); err != nil {
			return err
		}
	}

	// 修正脏数据：2FA 开关开着但密钥为空的老账号。登录侧现在对「开关开 + 密钥缺失」
	// 一律拒绝（不再静默跳过 2FA），不修正的话这些账号升级后会永久登不进去。
	// 幂等：已关闭的行不再命中；表/列不存在直接跳过（最小测试库没有 admins）。
	if hasAdmins, err := tableExists(db, "admins"); err != nil {
		return err
	} else if hasAdmins {
		var cols int
		if err := db.QueryRow(
			"SELECT COUNT(*) FROM information_schema.COLUMNS " +
				"WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'admins' " +
				"AND COLUMN_NAME IN ('google2fa_enabled','google2fa_secret')").Scan(&cols); err != nil {
			return fmt.Errorf("检查 admins 2FA 列失败: %w", err)
		}
		if cols == 2 {
			if _, err := db.Exec(
				"UPDATE admins SET google2fa_enabled = 0 " +
					"WHERE google2fa_enabled = 1 AND (google2fa_secret IS NULL OR google2fa_secret = '')"); err != nil {
				return fmt.Errorf("修正异常 2FA 配置失败: %w", err)
			}
		}
	}

	// 邀请奖励兑换码的幂等键：rewardInviter 先查后插，并发回调下两路都可能查不到
	// 已有兑换码 → 各插一张（同一订单的邀请人拿到两张）。唯一索引把第二路挡在写库
	// 这一步，应用层撞 1062 视为幂等成功（payment_service.go rewardInviter）。
	// discount_codes 只由 schema.sql 建（某些最小测试库没有这张表），先判表存在。
	if hasDiscountCodes, err := tableExists(db, "discount_codes"); err != nil {
		return err
	} else if hasDiscountCodes {
		// 老库可能存在重复 source_order_id（应用层竞态留下的），直接建唯一索引会
		// 失败并阻断启动。先把同一订单多发的兑换码里后到的那几张的来源订单置空
		// （兑换码本身保留、仍可用），只留最早一张，再建索引。
		if _, err := db.Exec(
			"UPDATE discount_codes dc JOIN (" +
				"SELECT source_order_id, MIN(id) AS keep_id FROM discount_codes " +
				"WHERE source_order_id IS NOT NULL " +
				"GROUP BY source_order_id HAVING COUNT(*) > 1" +
				") d ON d.source_order_id = dc.source_order_id " +
				"SET dc.source_order_id = NULL WHERE dc.id <> d.keep_id"); err != nil {
			return fmt.Errorf("清理重复邀请奖励兑换码失败: %w", err)
		}
		if err := ensureIndex(db, "discount_codes",
			"discount_codes_source_order_id_unique", "UNIQUE (`source_order_id`)"); err != nil {
			return err
		}
	}

	// 首次升级：把现有默认组节点的「当前可用老用户」固化成存量名单。
	// 必须放在补列之后：UsableUserWhere 会读 expired_at / traffic_disabled_at /
	// monthly_traffic_* 等列，极老库只有先补列才查得动。新装/已有表不重复回填。
	if !legacyTableExisted {
		if err := backfillNodeGroupLegacy(db); err != nil {
			return err
		}
	}

	// 版本记录：只记「这一版结构已经跑过」。
	// 用 INSERT IGNORE + version 主键做幂等闸门：重复启动不会改 applied_at，
	// 也不会多出行；将来结构再变时把 schemaVersion 调成新值，旧行自然留在表里
	// 当升级历史。老用户升级后第一次启动就会补上这张表和一行记录。
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_version (
		version varchar(32) NOT NULL COMMENT '结构版本',
		applied_at timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP COMMENT '该版本首次落库时间',
		PRIMARY KEY (version)
	) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='结构版本记录'`); err != nil {
		return fmt.Errorf("建结构版本表失败: %w", err)
	}
	// 一次性数据迁移与结构版本解耦：纯加列升级不会重复触发旧数据修正；
	// 每条迁移成功后记入 data_migrations，失败下次启动自动重试。
	if err := runDataMigrations(db, builtinDataMigrations()); err != nil {
		return err
	}
	if _, err := db.Exec("INSERT IGNORE INTO schema_version (version) VALUES (?)", schemaVersion); err != nil {
		return fmt.Errorf("写结构版本失败: %w", err)
	}
	return nil
}

// schemaVersion 是当前 ensureSchema 对应的结构版本。
//
// 只在「结构又变了」时改：由负责该次变更的人把它调成当天的 yyyymmdd，
// 老版本的行保留在 schema_version 里作为升级历史。
const schemaVersion = "20261230"

// ensureIndex 幂等加索引。
//
// 与 ensureColumn 同思路：MySQL 没有 `ADD INDEX IF NOT EXISTS`（MariaDB 才有），
// 所以先查 information_schema.STATISTICS 再决定要不要 ALTER —— 重复启动、重复升级
// 都不会报「Duplicate key name」。
func ensureIndex(db *sql.DB, table, index, columns string) error {
	var n int
	err := db.QueryRow(
		"SELECT COUNT(*) FROM information_schema.STATISTICS "+
			"WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? AND INDEX_NAME = ?",
		table, index).Scan(&n)
	if err != nil {
		return fmt.Errorf("检查索引 %s.%s 失败: %w", table, index, err)
	}
	if n > 0 {
		return nil
	}
	// definition 以 "UNIQUE " 开头时建唯一索引（幂等键这类要靠库兜底的场景）。
	unique := ""
	if strings.HasPrefix(columns, "UNIQUE ") {
		unique = "UNIQUE "
		columns = strings.TrimPrefix(columns, "UNIQUE ")
	}
	if _, err := db.Exec("ALTER TABLE `" + table + "` ADD " + unique + "INDEX `" + index + "` " + columns); err != nil {
		return fmt.Errorf("增量加索引 %s.%s 失败: %w", table, index, err)
	}
	return nil
}

// ensureVarcharAtLeast 幂等把 varchar 列放长到至少 n（已经够长就什么都不做）。
//
// 与 ensureColumn 同思路：MySQL 没有 `MODIFY COLUMN IF ...`，先查
// information_schema.CHARACTER_MAXIMUM_LENGTH 再决定要不要 ALTER。
func ensureVarcharAtLeast(db *sql.DB, table, column string, n int) error {
	var cur sql.NullInt64
	err := db.QueryRow(
		"SELECT CHARACTER_MAXIMUM_LENGTH FROM information_schema.COLUMNS "+
			"WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? AND COLUMN_NAME = ?",
		table, column).Scan(&cur)
	if err != nil {
		return fmt.Errorf("检查列长度 %s.%s 失败: %w", table, column, err)
	}
	if !cur.Valid || cur.Int64 >= int64(n) {
		return nil
	}
	if _, err := db.Exec(fmt.Sprintf(
		"ALTER TABLE `%s` MODIFY COLUMN `%s` varchar(%d) COLLATE utf8mb4_unicode_ci NOT NULL",
		table, column, n)); err != nil {
		return fmt.Errorf("放长列 %s.%s 失败: %w", table, column, err)
	}
	return nil
}

// tableExists 判断当前库是否存在某张表。
func tableExists(db *sql.DB, table string) (bool, error) {
	var n int
	if err := db.QueryRow(
		"SELECT COUNT(*) FROM information_schema.TABLES "+
			"WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?", table).Scan(&n); err != nil {
		return false, fmt.Errorf("检查表 %s 是否存在失败: %w", table, err)
	}
	return n > 0, nil
}

// backfillNodeGroupLegacy 升级迁移：把默认组节点上「还能正常使用」且在本组没有
// user_nodes 绑定的老用户写入存量名单。只跑一次（表首次创建时）。
//
// 旧实现只按「当前可见」回填，会把没购买过、套餐到期、禁用、超量的用户也算进存量；
// 这些用户既不能正常使用，也不应该占用存量名单。回填/快照/清理统一使用
// groupdispatch.UsableUserWhere。已经在同组绑过其它机器的用户由 user_nodes 决定可见性，
// 不写存量，避免同一用户同时看到同组多台节点。
func backfillNodeGroupLegacy(db *sql.DB) error {
	_, err := db.Exec(`
		INSERT IGNORE INTO node_group_legacy (node_id, user_id)
		SELECT n.id, u.id
		FROM nodes n
		JOIN users u ON 1 = 1
		WHERE n.region_id IN (SELECT id FROM regions WHERE strict = 0)
		  AND ` + groupdispatch.UsableUserWhere + `
		  AND NOT EXISTS (
			SELECT 1 FROM user_nodes un
			JOIN nodes n2 ON n2.id = un.node_id
			WHERE un.user_id = u.id AND n2.region_id = n.region_id
		  )`)
	if err != nil {
		return fmt.Errorf("回填均衡组存量名单失败: %w", err)
	}
	return nil
}

// cleanupNodeGroupLegacy 清理存量名单里「不能正常使用」的用户。
//
// 清理口径与 groupdispatch.UsableUserWhere 一致：无套餐 / 禁用 / 软删 / 到期 /
// 总量或月量超限 / 已被流量关闭，以及已经不在节点上的孤儿行。用户已经在同组绑定了
// 其它机器时，旧存量行也一并删除——绑定成功后该组只应看到自己绑定的那台。
func cleanupNodeGroupLegacy(db *sql.DB) error {
	_, err := db.Exec(`
		DELETE l FROM node_group_legacy l
		LEFT JOIN users u ON u.id = l.user_id
		WHERE u.id IS NULL
		   OR u.plan_id IS NULL
		   OR u.enabled = 0
		   OR u.deleted_at IS NOT NULL
		   OR u.traffic_disabled_at IS NOT NULL
		   OR (u.expired_at IS NOT NULL AND u.expired_at <= NOW())
		   OR (u.traffic_limit > 0 AND u.traffic_used >= u.traffic_limit)
		   OR (u.monthly_traffic_limit > 0 AND u.monthly_traffic_used >= u.monthly_traffic_limit)
		   OR NOT EXISTS (SELECT 1 FROM nodes n WHERE n.id = l.node_id)
		   OR EXISTS (
			SELECT 1 FROM user_nodes un
			JOIN nodes n2 ON n2.id = un.node_id
			WHERE un.user_id = l.user_id
			  AND n2.region_id = (SELECT n3.region_id FROM nodes n3 WHERE n3.id = l.node_id)
		   )`)
	if err != nil {
		return fmt.Errorf("清理均衡组存量名单失败: %w", err)
	}
	return nil
}

// ensureColumn 幂等加列。
//
// MySQL 没有 `ADD COLUMN IF NOT EXISTS`（MariaDB 才有），所以先查
// information_schema 再决定要不要 ALTER —— 重复启动、重复升级都不会报
// 「Duplicate column name」。
//
// 表不存在时直接跳过：这类表（如 xray_outbounds）的建表语句只在 schema.sql，
// 全新安装由 schema.sql 一次建全（含新列），ensureSchema 只负责给老库补列。
// 不先判表会在「只跑 ensureSchema 的测试库 / 半初始化库」上报 1146 Table doesn't exist。
func ensureColumn(db *sql.DB, table, column, definition string) error {
	var tbl int
	if err := db.QueryRow(
		"SELECT COUNT(*) FROM information_schema.TABLES "+
			"WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?", table).Scan(&tbl); err != nil {
		return fmt.Errorf("检查表 %s 是否存在失败: %w", table, err)
	}
	if tbl == 0 {
		return nil
	}
	var n int
	err := db.QueryRow(
		"SELECT COUNT(*) FROM information_schema.COLUMNS "+
			"WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? AND COLUMN_NAME = ?",
		table, column).Scan(&n)
	if err != nil {
		return fmt.Errorf("检查列 %s.%s 失败: %w", table, column, err)
	}
	if n > 0 {
		return nil
	}
	if _, err := db.Exec("ALTER TABLE `" + table + "` ADD COLUMN `" + column + "` " + definition); err != nil {
		return fmt.Errorf("增量加列 %s.%s 失败: %w", table, column, err)
	}
	return nil
}
