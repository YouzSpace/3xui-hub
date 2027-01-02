-- ControlHub schema（Go 后端化：全新安装建表，由 PHP 迁移最终状态导出）
-- 生成时间: 2026-10-24T19:57:49+00:00
SET NAMES utf8mb4;
SET FOREIGN_KEY_CHECKS = 0;

-- Table: access_tokens
CREATE TABLE `access_tokens` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `user_id` bigint unsigned NOT NULL,
  `token` varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL,
  `expires_at` timestamp NULL DEFAULT NULL,
  `last_used_at` timestamp NULL DEFAULT NULL,
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `access_tokens_token_unique` (`token`),
  KEY `access_tokens_user_id_index` (`user_id`),
  CONSTRAINT `access_tokens_user_id_foreign` FOREIGN KEY (`user_id`) REFERENCES `users` (`id`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: admins
CREATE TABLE `admins` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `username` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `password` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `google2fa_secret` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `google2fa_enabled` tinyint(1) NOT NULL DEFAULT '0',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `admins_username_unique` (`username`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: async_task_items
CREATE TABLE `async_task_items` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `task_id` bigint unsigned NOT NULL,
  `item_key` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `status` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'pending',
  `attempts` int unsigned NOT NULL DEFAULT '0',
  `error` text COLLATE utf8mb4_unicode_ci,
  `started_at` timestamp NULL DEFAULT NULL,
  `finished_at` timestamp NULL DEFAULT NULL,
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `async_task_items_task_id_item_key_unique` (`task_id`,`item_key`),
  KEY `async_task_items_status_index` (`status`),
  CONSTRAINT `async_task_items_task_id_foreign` FOREIGN KEY (`task_id`) REFERENCES `async_tasks` (`id`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: async_tasks
CREATE TABLE `async_tasks` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `type` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `status` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'pending',
  `subject_type` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `subject_id` bigint unsigned DEFAULT NULL,
  `total` int unsigned NOT NULL DEFAULT '0',
  `completed` int unsigned NOT NULL DEFAULT '0',
  `failed` int unsigned NOT NULL DEFAULT '0',
  `attempts` int unsigned NOT NULL DEFAULT '0',
  `max_attempts` int unsigned NOT NULL DEFAULT '3',
  `error` text COLLATE utf8mb4_unicode_ci,
  `meta` json DEFAULT NULL,
  `started_at` timestamp NULL DEFAULT NULL,
  `finished_at` timestamp NULL DEFAULT NULL,
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  KEY `async_tasks_subject_type_subject_id_index` (`subject_type`,`subject_id`),
  KEY `async_tasks_type_created_at_index` (`type`,`created_at`),
  KEY `async_tasks_status_index` (`status`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: cache
CREATE TABLE `cache` (
  `key` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `value` mediumtext COLLATE utf8mb4_unicode_ci NOT NULL,
  `expiration` bigint NOT NULL,
  PRIMARY KEY (`key`),
  KEY `cache_expiration_index` (`expiration`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: cache_locks
CREATE TABLE `cache_locks` (
  `key` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `owner` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `expiration` bigint NOT NULL,
  PRIMARY KEY (`key`),
  KEY `cache_locks_expiration_index` (`expiration`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: discount_code_folders
CREATE TABLE `discount_code_folders` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `name` varchar(60) COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '文件夹名',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: discount_codes
CREATE TABLE `discount_codes` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `code` varchar(32) COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '码本身，大写',
  `source` varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL COMMENT 'invite | redeem | admin',
  `user_id` bigint unsigned DEFAULT NULL COMMENT '持有者（admin 生成的为 null）',
  `discount` decimal(3,2) NOT NULL COMMENT '0.90 表示 9 折',
  `max_uses` int unsigned NOT NULL DEFAULT '1' COMMENT '该码总可用次数',
  `used_count` int unsigned NOT NULL DEFAULT '0' COMMENT '已使用次数',
  `max_uses_per_user` int unsigned NOT NULL DEFAULT '1' COMMENT '每用户可用次数',
  `expires_at` datetime DEFAULT NULL COMMENT '有效期，null = 永久',
  `note` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '自定义说明文字（展示给用户）',
  `status` varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'active' COMMENT 'active | used_up | expired | refreshed',
  `plan_id` bigint unsigned DEFAULT NULL COMMENT '绑定套餐，null = 不限',
  `folder_id` bigint unsigned DEFAULT NULL COMMENT '所属文件夹 id，null = 未归档',
  `source_order_id` bigint unsigned DEFAULT NULL COMMENT '兑换码来源订单 id（发奖幂等）',
  `refreshed_at` timestamp NULL DEFAULT NULL COMMENT '邀请码最近刷新时间',
  `next_refresh_at` timestamp NULL DEFAULT NULL COMMENT '邀请码下次刷新时间',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `discount_codes_code_unique` (`code`),
  KEY `discount_codes_user_id_source_index` (`user_id`,`source`),
  KEY `discount_codes_source_status_index` (`source`,`status`),
  KEY `discount_codes_folder_id_index` (`folder_id`),
  UNIQUE KEY `discount_codes_source_order_id_unique` (`source_order_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: domains
CREATE TABLE `domains` (
  `id` int unsigned NOT NULL AUTO_INCREMENT,
  `domain` varchar(190) COLLATE utf8mb4_unicode_ci NOT NULL,
  `is_primary` tinyint(1) NOT NULL DEFAULT '0',
  `enabled` tinyint(1) NOT NULL DEFAULT '1',
  `ssl_status` varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'none',
  `cert_expires_at` datetime DEFAULT NULL,
  `last_error` text COLLATE utf8mb4_unicode_ci,
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `domains_domain_unique` (`domain`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: failed_jobs
CREATE TABLE `failed_jobs` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `uuid` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `connection` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `queue` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `payload` longtext COLLATE utf8mb4_unicode_ci NOT NULL,
  `exception` longtext COLLATE utf8mb4_unicode_ci NOT NULL,
  `failed_at` timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP,
  PRIMARY KEY (`id`),
  UNIQUE KEY `failed_jobs_uuid_unique` (`uuid`),
  KEY `failed_jobs_connection_queue_failed_at_index` (`connection`,`queue`,`failed_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: job_batches
CREATE TABLE `job_batches` (
  `id` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `name` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `total_jobs` int NOT NULL,
  `pending_jobs` int NOT NULL,
  `failed_jobs` int NOT NULL,
  `failed_job_ids` longtext COLLATE utf8mb4_unicode_ci NOT NULL,
  `options` mediumtext COLLATE utf8mb4_unicode_ci,
  `cancelled_at` int DEFAULT NULL,
  `created_at` int NOT NULL,
  `finished_at` int DEFAULT NULL,
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: jobs
CREATE TABLE `jobs` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `queue` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `payload` longtext COLLATE utf8mb4_unicode_ci NOT NULL,
  `attempts` smallint unsigned NOT NULL,
  `reserved_at` int unsigned DEFAULT NULL,
  `available_at` int unsigned NOT NULL,
  `created_at` int unsigned NOT NULL,
  PRIMARY KEY (`id`),
  KEY `jobs_queue_index` (`queue`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: mail_logs
CREATE TABLE `mail_logs` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `type` varchar(20) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'batch',
  `status` varchar(20) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'sent',
  `to_email` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `to_email_hash` varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '收件人邮箱 HMAC-SHA256（APP_KEY 为键），不存明文',
  `to_user_id` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `subject` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `error` text COLLATE utf8mb4_unicode_ci,
  `scene` varchar(40) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `batch_id` bigint unsigned DEFAULT NULL,
  `ip` varchar(45) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '发起发码请求的客户端 IP',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  KEY `mail_logs_type_status_index` (`type`,`status`),
  KEY `mail_logs_batch_id_index` (`batch_id`),
  KEY `mail_logs_to_user_id_index` (`to_user_id`),
  KEY `mail_logs_created_at_index` (`created_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: mail_batches（手动发信任务，进度持久化）
CREATE TABLE `mail_batches` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `batch_id` bigint unsigned NOT NULL,
  `kind` varchar(20) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'manual',
  `mode` varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '',
  `subject` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `total` int NOT NULL DEFAULT 0,
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `mail_batches_batch_id_unique` (`batch_id`),
  KEY `mail_batches_created_at_index` (`created_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: migrations
CREATE TABLE `migrations` (
  `id` int unsigned NOT NULL AUTO_INCREMENT,
  `migration` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `batch` int NOT NULL,
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: monitor_daily
CREATE TABLE `monitor_daily` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `node_id` bigint unsigned NOT NULL,
  `date` date NOT NULL COMMENT '站点时区下的自然日',
  `sent_delta` bigint unsigned NOT NULL DEFAULT '0',
  `recv_delta` bigint unsigned NOT NULL DEFAULT '0',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `monitor_daily_node_id_date_unique` (`node_id`,`date`),
  CONSTRAINT `monitor_daily_node_id_foreign` FOREIGN KEY (`node_id`) REFERENCES `nodes` (`id`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: monitor_samples
CREATE TABLE `monitor_samples` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `node_id` bigint unsigned NOT NULL,
  `sent` bigint unsigned NOT NULL DEFAULT '0' COMMENT '累计发送字节（netTraffic.sent / agent net_total_up）',
  `recv` bigint unsigned NOT NULL DEFAULT '0' COMMENT '累计接收字节（netTraffic.recv / agent net_total_down）',
  `cpu` decimal(5,2) DEFAULT NULL,
  `mem` decimal(5,2) DEFAULT NULL,
  `sampled_at` datetime NOT NULL,
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  KEY `monitor_samples_node_id_sampled_at_index` (`node_id`,`sampled_at`),
  KEY `monitor_samples_sampled_at_index` (`sampled_at`),
  CONSTRAINT `monitor_samples_node_id_foreign` FOREIGN KEY (`node_id`) REFERENCES `nodes` (`id`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: node_api_commands
CREATE TABLE `node_api_commands` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `node_id` bigint unsigned NOT NULL,
  `user_id` bigint unsigned DEFAULT NULL,
  `action` varchar(32) COLLATE utf8mb4_unicode_ci NOT NULL,
  `payload` json DEFAULT NULL,
  `status` varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'pending',
  `result` text COLLATE utf8mb4_unicode_ci,
  `acknowledged_at` timestamp NULL DEFAULT NULL,
  `executed_at` timestamp NULL DEFAULT NULL,
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  KEY `node_api_commands_user_id_foreign` (`user_id`),
  KEY `node_api_commands_node_id_status_created_at_index` (`node_id`,`status`,`created_at`),
  KEY `node_api_commands_status_index` (`status`),
  KEY `node_api_commands_status_updated_at_index` (`status`,`updated_at`),
  CONSTRAINT `node_api_commands_node_id_foreign` FOREIGN KEY (`node_id`) REFERENCES `nodes` (`id`) ON DELETE CASCADE,
  CONSTRAINT `node_api_commands_user_id_foreign` FOREIGN KEY (`user_id`) REFERENCES `users` (`id`) ON DELETE SET NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: node_inbounds
CREATE TABLE `node_inbounds` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `node_id` bigint unsigned NOT NULL,
  `protocol` varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL,
  `driver_type` varchar(32) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'xray',
  `inbound_id` bigint NOT NULL,
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `node_inbounds_node_id_protocol_inbound_id_unique` (`node_id`,`protocol`,`inbound_id`),
  CONSTRAINT `node_inbounds_node_id_foreign` FOREIGN KEY (`node_id`) REFERENCES `nodes` (`id`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: node_warp_accounts
CREATE TABLE `node_warp_accounts` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `node_id` bigint unsigned NOT NULL,
  `device_id` varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `access_token` text COLLATE utf8mb4_unicode_ci,
  `private_key` text COLLATE utf8mb4_unicode_ci,
  `public_key` varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `peer_public_key` varchar(128) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `peer_endpoint` varchar(190) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `addresses` json DEFAULT NULL,
  `reserved` json DEFAULT NULL,
  `license_key` varchar(128) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `client_id` varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `auto_rotate_hours` smallint unsigned NOT NULL DEFAULT '0',
  `last_rotate_at` timestamp NULL DEFAULT NULL,
  `enabled` tinyint(1) NOT NULL DEFAULT '0',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `node_warp_accounts_node_id_unique` (`node_id`),
  CONSTRAINT `node_warp_accounts_node_id_foreign` FOREIGN KEY (`node_id`) REFERENCES `nodes` (`id`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: nodes
CREATE TABLE `nodes` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `name` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `host` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `port` int NOT NULL DEFAULT '443',
  `scheme` varchar(8) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'https',
  `web_base_path` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '',
  `username` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '',
  `password` text COLLATE utf8mb4_unicode_ci,
  `api_key` text COLLATE utf8mb4_unicode_ci,
  `enabled` tinyint(1) NOT NULL DEFAULT '1',
  `driver_type` varchar(32) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'xray',
  `driver_version` varchar(16) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `driver_config` json DEFAULT NULL,
  `verify_ssl` tinyint(1) NOT NULL DEFAULT '0',
  `status` varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'offline',
  `traffic_multiplier` decimal(6,2) DEFAULT NULL,
  `latency` int NOT NULL DEFAULT '0',
  `cpu` decimal(5,2) DEFAULT NULL,
  `mem` decimal(5,2) DEFAULT NULL,
  `last_check_at` timestamp NULL DEFAULT NULL,
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  `deleted_at` timestamp NULL DEFAULT NULL,
  `region_id` bigint unsigned DEFAULT NULL COMMENT '所属地区 id，NULL=不参与地区过滤',
  `dispatch_mode` varchar(16) NOT NULL DEFAULT 'inherit',
  `capacity` int DEFAULT NULL COMMENT '承载用户数上限，NULL=不限',
  `render_clients` int NOT NULL DEFAULT -1 COMMENT '上次成功下发的客户端数，-1=未知',
  `is_custom_config` tinyint NOT NULL DEFAULT 0 COMMENT '1=该节点配置已单独改过，不跟随模板',
  PRIMARY KEY (`id`),
  KEY `nodes_driver_type_enabled_index` (`driver_type`,`enabled`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: operation_logs
CREATE TABLE `operation_logs` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `type` varchar(20) COLLATE utf8mb4_unicode_ci NOT NULL,
  `actor_id` bigint unsigned DEFAULT NULL,
  `actor_name` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `action` varchar(120) COLLATE utf8mb4_unicode_ci NOT NULL,
  `method` varchar(10) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `path` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `status` int DEFAULT NULL,
  `error` text COLLATE utf8mb4_unicode_ci,
  `ip` varchar(45) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `created_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  KEY `operation_logs_type_created_at_index` (`type`,`created_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: orders
CREATE TABLE `orders` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `order_no` varchar(32) COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '订单号',
  `user_id` bigint unsigned NOT NULL,
  `order_type` varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'plan' COMMENT '订单类型：plan=节点套餐',
  `plan_id` bigint unsigned DEFAULT NULL,
  `plan_name_snapshot` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '套餐被物理删除后保留的套餐名快照',
  `amount` decimal(10,2) NOT NULL COMMENT '订单金额(元)',
  `original_amount` decimal(10,2) DEFAULT NULL COMMENT '原价',
  `discount_code_id` bigint unsigned DEFAULT NULL COMMENT '使用的折扣码 id',
  `discount_amount` decimal(10,2) DEFAULT NULL COMMENT '实际优惠掉的金额',
  `currency` varchar(8) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'CNY',
  `status` varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'pending' COMMENT 'pending/paid/failed/expired',
  `payment_config_id` bigint unsigned DEFAULT NULL,
  `reset_traffic_applied` int NOT NULL DEFAULT '0' COMMENT '重置流量已加次数（仅0时允许加，幂等）',
  `payment_driver_type` varchar(32) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `payment_metadata` json DEFAULT NULL,
  `trade_no` varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '第三方交易号',
  `paid_at` timestamp NULL DEFAULT NULL,
  `pay_ip` varchar(45) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  `pay_url` varchar(2048) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '缓存的支付链接，过期/支付后清空',
  `pay_expires_at` datetime DEFAULT NULL COMMENT '支付链接失效时刻（下单时按全局支付有效期算出）',
  `api_client_id` bigint unsigned NOT NULL DEFAULT 0 COMMENT 'API 对接方 id，0=面板自营',
  `api_order_no` varchar(64) DEFAULT NULL COMMENT '下游订单号（幂等键）',
  `delivery_enc` text NULL COMMENT '交付信息快照（加密 JSON），getOrder 复用',
  PRIMARY KEY (`id`),
  UNIQUE KEY `orders_order_no_unique` (`order_no`),
  KEY `orders_user_id_foreign` (`user_id`),
  KEY `orders_payment_config_id_foreign` (`payment_config_id`),
  KEY `orders_plan_id_foreign` (`plan_id`),
  KEY `orders_order_type_status_index` (`order_type`,`status`),
  CONSTRAINT `orders_payment_config_id_foreign` FOREIGN KEY (`payment_config_id`) REFERENCES `payment_configs` (`id`) ON DELETE SET NULL,
  CONSTRAINT `orders_plan_id_foreign` FOREIGN KEY (`plan_id`) REFERENCES `plans` (`id`) ON DELETE CASCADE,
  CONSTRAINT `orders_user_id_foreign` FOREIGN KEY (`user_id`) REFERENCES `users` (`id`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: password_reset_tokens
CREATE TABLE `password_reset_tokens` (
  `email` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `token` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `created_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`email`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: payment_configs
CREATE TABLE `payment_configs` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `name` varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '配置名称',
  `driver_type` varchar(32) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'wwspay',
  `driver_config` json DEFAULT NULL,
  `gateway` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '支付网关地址',
  `query_gateway` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '查询网关地址',
  `member_id` varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '商户号',
  `api_key` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL COMMENT 'API密钥',
  `notify_url` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '回调地址',
  `bank_code` varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'alipay' COMMENT '支付方式编码',
  `enabled` tinyint(1) NOT NULL DEFAULT '1',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: plans
CREATE TABLE `plans` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `name` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `price` decimal(10,2) NOT NULL DEFAULT '0.00',
  `reset_price` decimal(10,2) NOT NULL DEFAULT '0.00' COMMENT '重置流量价格(元)',
  `reset_enabled` tinyint(1) NOT NULL DEFAULT '0' COMMENT '允许用户自助重置流量（关闭则用户端不显示按钮）',
  `type` varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL,
  `months` int DEFAULT NULL,
  `monthly_traffic` bigint DEFAULT NULL,
  `period_traffic` bigint DEFAULT NULL,
  `total_traffic` bigint DEFAULT NULL,
  `is_active` tinyint(1) NOT NULL DEFAULT '1' COMMENT '是否上架可购买',
  `include_local` tinyint(1) NOT NULL DEFAULT '1' COMMENT '订阅是否包含本地节点',
  `third_party_sub_ids` text COLLATE utf8mb4_unicode_ci COMMENT '注入的第三方订阅 ID（JSON 数组，空 = 不含第三方）',
  `region_ids` json DEFAULT NULL COMMENT '旧「可用地区」（只读，已由 plan_grants 取代）',
  `plan_grants` json DEFAULT NULL COMMENT '组级勾选：{"regions":[],"nodes":[],"inbounds":[]}，空=普通套餐',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  `deleted_at` timestamp NULL DEFAULT NULL COMMENT '管理员软删除时间，NULL=未删除',
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;


-- Table: scheduled_task_runs
CREATE TABLE `scheduled_task_runs` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `command` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `status` varchar(20) COLLATE utf8mb4_unicode_ci NOT NULL,
  `error` text COLLATE utf8mb4_unicode_ci,
  `duration_ms` int unsigned DEFAULT NULL,
  `ran_at` timestamp NOT NULL,
  PRIMARY KEY (`id`),
  KEY `scheduled_task_runs_ran_at_index` (`ran_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: sessions
CREATE TABLE `sessions` (
  `id` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `user_id` bigint unsigned DEFAULT NULL,
  `ip_address` varchar(45) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `user_agent` text COLLATE utf8mb4_unicode_ci,
  `payload` longtext COLLATE utf8mb4_unicode_ci NOT NULL,
  `last_activity` int NOT NULL,
  PRIMARY KEY (`id`),
  KEY `sessions_user_id_index` (`user_id`),
  KEY `sessions_last_activity_index` (`last_activity`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: site_configs
CREATE TABLE `site_configs` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `key` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `value` text COLLATE utf8mb4_unicode_ci,
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `site_configs_key_unique` (`key`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: smtp_accounts
CREATE TABLE `smtp_accounts` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `host` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `port` int NOT NULL DEFAULT '587',
  `username` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '',
  `password_enc` text COLLATE utf8mb4_unicode_ci,
  `encryption` varchar(8) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'tls',
  `from_name` varchar(100) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `weight` int NOT NULL DEFAULT '1',
  `daily_limit` int NOT NULL DEFAULT '0',
  `sent_today` int NOT NULL DEFAULT '0',
  `last_used_at` timestamp NULL DEFAULT NULL,
  `reset_at` timestamp NULL DEFAULT NULL,
  `status` varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'active',
  `cooldown_until` timestamp NULL DEFAULT NULL,
  `error_count` int NOT NULL DEFAULT '0',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  `is_default` tinyint(1) NOT NULL DEFAULT 0 COMMENT '1=默认优先使用的账号',
  PRIMARY KEY (`id`),
  KEY `smtp_accounts_status_index` (`status`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: third_party_subs
CREATE TABLE `third_party_subs` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `name` varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '管理员备注名（仅后台可见）',
  `url` text COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '第三方订阅链接（含机场 token，仅管理端展示）',
  `enabled` tinyint(1) NOT NULL DEFAULT '1' COMMENT '这条订阅是否参与注入',
  `cached_links` mediumtext COLLATE utf8mb4_unicode_ci COMMENT '最近一次拉取到的节点链接缓存',
  `node_count` int unsigned NOT NULL DEFAULT '0' COMMENT '最近一次拉取到的节点数',
  `last_fetched_at` timestamp NULL DEFAULT NULL COMMENT '最近一次拉取时间',
  `last_status` varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'pending' COMMENT 'pending/success/failed',
  `last_error` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '最近一次拉取失败原因',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: traffic_snapshots
CREATE TABLE `traffic_snapshots` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `user_id` bigint unsigned NOT NULL,
  `node_id` bigint unsigned NOT NULL,
  `upload` bigint NOT NULL DEFAULT '0',
  `download` bigint NOT NULL DEFAULT '0',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `traffic_snapshots_user_id_node_id_unique` (`user_id`,`node_id`),
  KEY `traffic_snapshots_node_id_foreign` (`node_id`),
  CONSTRAINT `traffic_snapshots_node_id_foreign` FOREIGN KEY (`node_id`) REFERENCES `nodes` (`id`) ON DELETE CASCADE,
  CONSTRAINT `traffic_snapshots_user_id_foreign` FOREIGN KEY (`user_id`) REFERENCES `users` (`id`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: tutorials
CREATE TABLE `tutorials` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `title` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `category` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '默认',
  `content` longtext COLLATE utf8mb4_unicode_ci NOT NULL,
  `icon` varchar(512) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '文档图标：内置名称或图片链接，空=自动匹配',
  `sort` int NOT NULL DEFAULT '0',
  `enabled` tinyint(1) NOT NULL DEFAULT '1',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: user_traffic_daily
CREATE TABLE `user_traffic_daily` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `user_id` bigint unsigned NOT NULL,
  `node_id` bigint unsigned NOT NULL,
  `date` date NOT NULL,
  `up_delta` bigint unsigned NOT NULL DEFAULT '0' COMMENT '面板侧原始上行字节（未乘倍率）',
  `down_delta` bigint unsigned NOT NULL DEFAULT '0' COMMENT '面板侧原始下行字节（未乘倍率）',
  `weighted_delta` bigint unsigned NOT NULL DEFAULT '0' COMMENT '乘节点倍率后的字节（= 套餐扣费口径）',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `user_traffic_daily_user_id_node_id_date_unique` (`user_id`,`node_id`,`date`),
  KEY `user_traffic_daily_node_id_foreign` (`node_id`),
  KEY `user_traffic_daily_date_user_id_index` (`date`,`user_id`),
  KEY `user_traffic_daily_date_node_id_index` (`date`,`node_id`),
  CONSTRAINT `user_traffic_daily_node_id_foreign` FOREIGN KEY (`node_id`) REFERENCES `nodes` (`id`) ON DELETE CASCADE,
  CONSTRAINT `user_traffic_daily_user_id_foreign` FOREIGN KEY (`user_id`) REFERENCES `users` (`id`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: user_traffic_hourly
CREATE TABLE `user_traffic_hourly` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `user_id` bigint unsigned NOT NULL,
  `node_id` bigint unsigned NOT NULL,
  `hour_start` datetime NOT NULL,
  `up_delta` bigint unsigned NOT NULL DEFAULT '0' COMMENT '面板侧原始上行字节（未乘倍率）',
  `down_delta` bigint unsigned NOT NULL DEFAULT '0' COMMENT '面板侧原始下行字节（未乘倍率）',
  `weighted_delta` bigint unsigned NOT NULL DEFAULT '0' COMMENT '乘节点倍率后的字节（= 套餐扣费口径）',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `user_traffic_hourly_unique` (`user_id`,`node_id`,`hour_start`),
  KEY `user_traffic_hourly_node_id_foreign` (`node_id`),
  KEY `user_traffic_hourly_hour_start_user_id_index` (`hour_start`,`user_id`),
  KEY `user_traffic_hourly_hour_start_node_id_index` (`hour_start`,`node_id`),
  CONSTRAINT `user_traffic_hourly_node_id_foreign` FOREIGN KEY (`node_id`) REFERENCES `nodes` (`id`) ON DELETE CASCADE,
  CONSTRAINT `user_traffic_hourly_user_id_foreign` FOREIGN KEY (`user_id`) REFERENCES `users` (`id`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: user_traffic_daily_archive
-- 删节点前的流量流水归档：user_traffic_daily 挂着 node_id 外键（ON DELETE CASCADE），
-- 删节点会把该节点全部用户的按天流水一起静默删掉 —— 那是「已用流量对不上」时的唯一取证链。
-- 归档表**不带任何外键**（node_id 留着原值，节点没了行也必须在）；由 DeleteNode 在同一事务里写入。
CREATE TABLE `user_traffic_daily_archive` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `user_id` bigint unsigned NOT NULL,
  `node_id` bigint unsigned NOT NULL,
  `user_name` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '归档时的用户名（用户行可能随后删除）',
  `node_name` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '删除时的节点名（节点行随后即删）',
  `date` date NOT NULL,
  `up_delta` bigint unsigned NOT NULL DEFAULT '0' COMMENT '面板侧原始上行字节（未乘倍率）',
  `down_delta` bigint unsigned NOT NULL DEFAULT '0' COMMENT '面板侧原始下行字节（未乘倍率）',
  `weighted_delta` bigint unsigned NOT NULL DEFAULT '0' COMMENT '乘节点倍率后的字节（= 套餐扣费口径）',
  `archived_at` timestamp NULL DEFAULT NULL COMMENT '归档时间',
  PRIMARY KEY (`id`),
  KEY `user_traffic_daily_archive_user_id_date_index` (`user_id`,`date`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: user_traffic_daily_history
-- 用户端流量详情的滚动历史（最近 30 个北京时间自然日）。
-- 刻意不带外键：节点或用户删除后，展示记录仍保留到滚动窗口结束。
-- 旧审计归档 user_traffic_daily_archive 保持原职责，不参与 30 天清理。
CREATE TABLE `user_traffic_daily_history` (
    `id` bigint unsigned NOT NULL AUTO_INCREMENT,
    `user_id` bigint unsigned NOT NULL,
    `node_id` bigint unsigned NOT NULL,
    `user_name` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
    `node_name` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
    `date` date NOT NULL COMMENT 'Asia/Shanghai 自然日',
    `up_delta` bigint unsigned NOT NULL DEFAULT '0',
    `down_delta` bigint unsigned NOT NULL DEFAULT '0',
    `weighted_delta` bigint unsigned NOT NULL DEFAULT '0',
    `created_at` timestamp NOT NULL,
    `updated_at` timestamp NOT NULL,
    PRIMARY KEY (`id`),
    UNIQUE KEY `uk_traffic_history_user_node_date` (`user_id`,`node_id`,`date`),
    KEY `idx_traffic_history_user_date` (`user_id`,`date`),
    KEY `idx_traffic_history_date` (`date`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: sub_relays
-- 订阅分发前置机（面板域名被墙时的订阅入口容灾）。每行一台用户自己买的反向代理机；
-- 老库升级由 ensureSchema 幂等补建，默认空表 + 总开关关闭，行为与升级前一致。
CREATE TABLE `sub_relays` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `addr` varchar(128) COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '前置机地址（IP 或域名）',
  `mode` varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'direct' COMMENT 'direct=直连 / tunnel=gost 隧道',
  `cert_mode` varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'acme' COMMENT 'acme=自动证书 / selfsigned=自签证书',
  `port` int NOT NULL DEFAULT '443' COMMENT '前置机对外端口',
  `tunnel_connect_host` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '该前置机的 CNIX 入口地址；空=沿用全局',
  `tunnel_connect_port` int unsigned DEFAULT NULL COMMENT '该前置机的 CNIX 入口端口；NULL=沿用全局',
  `tunnel_origin_host` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '该前置机的 CNIX 清单回源目标地址；空=沿用全局',
  `note` varchar(128) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '备注',
  `status` varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'unknown' COMMENT 'unknown / online / offline',
  `config_version` varchar(16) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '探测时从 X-Relay-Config 读到的配置版本',
  `install_token` varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '一次性安装脚本 token',
  `last_check_at` timestamp NULL DEFAULT NULL,
  `last_heartbeat_at` timestamp NULL DEFAULT NULL,
  `last_error` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `uk_sub_relays_addr` (`addr`),
  KEY `idx_sub_relays_status` (`status`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: users
CREATE TABLE `users` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `email` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `password` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `token` varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL,
  `uuid` char(36) COLLATE utf8mb4_unicode_ci NOT NULL,
  `driver_identifier` varchar(128) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `client_config` json DEFAULT NULL,
  `protocol` varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'vless',
  `plan_id` bigint unsigned DEFAULT NULL,
  `traffic_limit` bigint NOT NULL DEFAULT '0',
  `traffic_used` bigint NOT NULL DEFAULT '0',
  `monthly_traffic_used` bigint NOT NULL DEFAULT '0',
  `monthly_traffic_limit` bigint NOT NULL DEFAULT '0',
  `next_traffic_reset_at` datetime DEFAULT NULL COMMENT '下次流量重置时间',
  `expired_at` datetime DEFAULT NULL,
  `balance` bigint NOT NULL DEFAULT '0' COMMENT '账户余额(分)',
  `enabled` tinyint(1) NOT NULL DEFAULT '1',
  `traffic_disabled_at` timestamp NULL DEFAULT NULL COMMENT '最近一次确认关闭 3x-ui 流量的时间，null=未关闭',
  `used_invite_code_id` bigint unsigned DEFAULT NULL COMMENT '该用户用过的邀请码 id，非空即永久锁死',
  `invite_code_used_at` timestamp NULL DEFAULT NULL COMMENT '邀请码使用时间',
  `app_version_code` int DEFAULT NULL COMMENT '客户端上报的版本号（build code）',
  `app_version_name` varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '客户端上报的版本名',
  `app_version_reported_at` datetime DEFAULT NULL COMMENT '最近一次客户端版本上报时间',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  `deleted_at` timestamp NULL DEFAULT NULL,
  `dispatch_all` tinyint(1) NOT NULL DEFAULT 0 COMMENT '1=全节点下发（跳过组级均衡，调试用），0=每组一台',
  PRIMARY KEY (`id`),
  UNIQUE KEY `users_token_unique` (`token`),
  UNIQUE KEY `users_uuid_unique` (`uuid`),
  KEY `users_plan_id_foreign` (`plan_id`),
  KEY `users_updated_at_index` (`updated_at`),
  CONSTRAINT `users_plan_id_foreign` FOREIGN KEY (`plan_id`) REFERENCES `plans` (`id`) ON DELETE SET NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: client_hwids
-- 订阅请求上报的设备标识（只做统计，不做封禁）。唯一键 user+hwid：
-- 同一台设备重复请求只累加 request_count，不同用户互不影响。
CREATE TABLE `client_hwids` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `user_id` bigint unsigned NOT NULL,
  `hwid` varchar(128) COLLATE utf8mb4_unicode_ci NOT NULL,
  `os` varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `device_model` varchar(128) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `first_seen_at` timestamp NULL DEFAULT NULL,
  `last_seen_at` timestamp NULL DEFAULT NULL,
  `request_count` int NOT NULL DEFAULT '0',
  PRIMARY KEY (`id`),
  UNIQUE KEY `client_hwids_user_hwid_unique` (`user_id`,`hwid`),
  KEY `client_hwids_user_last_seen_index` (`user_id`,`last_seen_at`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: xray_inbounds
CREATE TABLE `xray_inbounds` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `node_id` bigint unsigned NOT NULL,
  `tag` varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL,
  `remark` varchar(128) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `protocol` varchar(32) COLLATE utf8mb4_unicode_ci NOT NULL,
  `port` int unsigned NOT NULL,
  `listen` varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '0.0.0.0',
  `client_host` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '订阅链接里给客户端用的地址（CDN 域名等）；空 = 用节点地址',
  `client_port` int unsigned DEFAULT NULL COMMENT '订阅链接里给客户端用的端口（入口网关/CDN 前置端口）；NULL = 用入站 port',
  `region_id` bigint unsigned DEFAULT NULL COMMENT '归属地区 id，NULL=跟随节点地区',
  `client_targets` json DEFAULT NULL COMMENT '下发客户端（JSON 数组），NULL=公共组全量下发',
  `settings` json DEFAULT NULL,
  `stream_settings` json DEFAULT NULL,
  `sniffing` json DEFAULT NULL,
  `reality_private_key` text COLLATE utf8mb4_unicode_ci,
  `salamander_password` text COLLATE utf8mb4_unicode_ci,
  `enabled` tinyint(1) NOT NULL DEFAULT '1',
  `sort` int unsigned NOT NULL DEFAULT '0',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `xray_inbounds_node_id_tag_unique` (`node_id`,`tag`),
  KEY `xray_inbounds_node_id_enabled_index` (`node_id`,`enabled`),
  KEY `idx_xray_inbounds_region` (`region_id`),
  CONSTRAINT `xray_inbounds_node_id_foreign` FOREIGN KEY (`node_id`) REFERENCES `nodes` (`id`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: xray_outbound_subscriptions
CREATE TABLE `xray_outbound_subscriptions` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `node_id` bigint unsigned NOT NULL,
  `remark` varchar(128) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '管理员备注名',
  `url` text COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '订阅地址（http/https）',
  `tag_prefix` varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '出站 tag 前缀；留空回退 sub<id>-',
  `update_interval` int unsigned NOT NULL DEFAULT '600' COMMENT '刷新间隔（秒）',
  `prepend` tinyint(1) NOT NULL DEFAULT '0' COMMENT '注入位置：true=排在自定义出站之前',
  `priority` int unsigned NOT NULL DEFAULT '0' COMMENT '同组内排序（小者靠前）',
  `enabled` tinyint(1) NOT NULL DEFAULT '1',
  `fetched` mediumtext COLLATE utf8mb4_unicode_ci COMMENT '最近一次成功拉取的出站 JSON 数组',
  `link_identities` mediumtext COLLATE utf8mb4_unicode_ci COMMENT 'identity → tag 映射（保 tag 稳定）',
  `content_hash` varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '最近一次成功拉取的内容指纹',
  `node_count` int unsigned NOT NULL DEFAULT '0' COMMENT '最近一次拉取到的出站数',
  `last_fetched_at` timestamp NULL DEFAULT NULL COMMENT '最近一次拉取时间',
  `last_status` varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'pending' COMMENT 'pending/success/failed',
  `last_error` varchar(500) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '最近一次拉取失败原因',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  KEY `xray_outbound_subscriptions_node_id_enabled_index` (`node_id`,`enabled`),
  KEY `xray_outbound_subscriptions_enabled_priority_index` (`enabled`,`priority`),
  CONSTRAINT `xray_outbound_subscriptions_node_id_foreign` FOREIGN KEY (`node_id`) REFERENCES `nodes` (`id`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: xray_outbound_traffic
CREATE TABLE `xray_outbound_traffic` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `node_id` bigint unsigned NOT NULL,
  `tag` varchar(128) COLLATE utf8mb4_unicode_ci NOT NULL,
  `upload` bigint unsigned NOT NULL DEFAULT '0',
  `download` bigint unsigned NOT NULL DEFAULT '0',
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `xray_outbound_traffic_node_id_tag_unique` (`node_id`,`tag`),
  CONSTRAINT `xray_outbound_traffic_node_id_foreign` FOREIGN KEY (`node_id`) REFERENCES `nodes` (`id`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: xray_outbounds
CREATE TABLE `xray_outbounds` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `node_id` bigint unsigned NOT NULL,
  `tag` varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL,
  `protocol` varchar(32) COLLATE utf8mb4_unicode_ci NOT NULL,
  `settings` json DEFAULT NULL,
  `stream_settings` json DEFAULT NULL,
  `secret_key` text COLLATE utf8mb4_unicode_ci,
  `enabled` tinyint(1) NOT NULL DEFAULT '1',
  `sort` int unsigned NOT NULL DEFAULT '0',
  `remark` varchar(128) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `relay_target_node_id` bigint unsigned DEFAULT NULL,
  `relay_target_inbound_id` bigint unsigned DEFAULT NULL,
  `udp_support` tinyint DEFAULT NULL COMMENT 'socks 出站 UDP 能力：NULL=未探测/失效，1=支持，0=不支持',
  `udp_probe_target` varchar(320) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '探测时的目标指纹 addr:port|user',
  `udp_probe_at` timestamp NULL DEFAULT NULL COMMENT '最近一次 UDP 探测时间',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `xray_outbounds_node_id_tag_unique` (`node_id`,`tag`),
  KEY `xray_outbounds_node_id_enabled_index` (`node_id`,`enabled`),
  CONSTRAINT `xray_outbounds_node_id_foreign` FOREIGN KEY (`node_id`) REFERENCES `nodes` (`id`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: xray_relay_clients
CREATE TABLE `xray_relay_clients` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `node_id` bigint unsigned NOT NULL,
  `inbound_id` bigint unsigned NOT NULL,
  `email` varchar(128) COLLATE utf8mb4_unicode_ci NOT NULL,
  `client_id` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL,
  `source_node_id` bigint unsigned DEFAULT NULL,
  `source_inbound_id` bigint unsigned DEFAULT NULL,
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `xray_relay_clients_node_id_email_unique` (`node_id`,`email`),
  UNIQUE KEY `xray_relay_clients_node_id_inbound_id_client_id_unique` (`node_id`,`inbound_id`,`client_id`),
  KEY `xray_relay_clients_inbound_id_foreign` (`inbound_id`),
  KEY `xray_relay_clients_source_node_id_source_inbound_id_index` (`source_node_id`,`source_inbound_id`),
  CONSTRAINT `xray_relay_clients_inbound_id_foreign` FOREIGN KEY (`inbound_id`) REFERENCES `xray_inbounds` (`id`) ON DELETE CASCADE,
  CONSTRAINT `xray_relay_clients_node_id_foreign` FOREIGN KEY (`node_id`) REFERENCES `nodes` (`id`) ON DELETE CASCADE,
  CONSTRAINT `xray_relay_clients_source_node_id_foreign` FOREIGN KEY (`source_node_id`) REFERENCES `nodes` (`id`) ON DELETE SET NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- Table: xray_routing_rules
CREATE TABLE `xray_routing_rules` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `node_id` bigint unsigned NOT NULL,
  `domains` json DEFAULT NULL,
  `ips` json DEFAULT NULL,
  `port` varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `network` varchar(16) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `protocol` varchar(16) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `inbound_tag` varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `outbound_tag` varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL,
  `remark` varchar(128) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `enabled` tinyint(1) NOT NULL DEFAULT '1',
  `sort` int unsigned NOT NULL DEFAULT '0',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  KEY `xray_routing_rules_node_id_enabled_sort_index` (`node_id`,`enabled`,`sort`),
  CONSTRAINT `xray_routing_rules_node_id_foreign` FOREIGN KEY (`node_id`) REFERENCES `nodes` (`id`) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE `giftcard_folders` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `name` varchar(60) COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '文件夹名',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE `giftcards` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `code` varchar(32) COLLATE utf8mb4_unicode_ci NOT NULL COMMENT '兑换码，格式 XXXX-XXXX-XXXX-XXXX',
  `name` varchar(255) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '' COMMENT '名称/备注',
  `value` bigint NOT NULL COMMENT '面值(分)',
  `status` varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT 'active' COMMENT 'active=未用 / used=已用 / disabled=作废',
  `used_by` bigint unsigned DEFAULT NULL COMMENT '使用它的用户 id，null=未用',
  `used_at` timestamp NULL DEFAULT NULL COMMENT '使用时间',
  `expires_at` datetime DEFAULT NULL COMMENT '过期时间，null=永久',
  `created_by` bigint unsigned DEFAULT NULL COMMENT '创建的管理员 id',
  `note` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '管理员备注',
  `folder_id` bigint unsigned DEFAULT NULL COMMENT '所属文件夹 id，null=未归档',
  `created_at` timestamp NULL DEFAULT NULL,
  `updated_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `giftcards_code_unique` (`code`),
  KEY `giftcards_status_index` (`status`),
  KEY `giftcards_used_by_index` (`used_by`),
  KEY `giftcards_folder_id_index` (`folder_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE `balance_logs` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `user_id` bigint unsigned NOT NULL COMMENT '用户 id',
  `amount` bigint NOT NULL COMMENT '变动额(分)，正=加 / 负=扣',
  `type` varchar(16) COLLATE utf8mb4_unicode_ci NOT NULL COMMENT 'recharge=充值 / consume=消费 / redeem=兑换 / admin=管理员调整 / rebate=邀请返佣',
  `order_id` bigint unsigned DEFAULT NULL COMMENT '关联订单 id（充值/消费/返佣）',
  `giftcard_id` bigint unsigned DEFAULT NULL COMMENT '关联兑换码 id（兑换）',
  `operator_id` bigint unsigned DEFAULT NULL COMMENT '操作管理员 id（admin 调整时）',
  `balance_after` bigint NOT NULL COMMENT '变动后余额(分)',
  `note` varchar(255) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  `created_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  KEY `balance_logs_user_id_index` (`user_id`),
  KEY `balance_logs_type_index` (`type`),
  KEY `balance_logs_order_id_index` (`order_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE `affiliate_rebates` (
  `id` bigint unsigned NOT NULL AUTO_INCREMENT,
  `inviter_id` bigint unsigned NOT NULL COMMENT '邀请人用户 id（返佣收款方）',
  `invitee_id` bigint unsigned NOT NULL COMMENT '被邀请人用户 id（产生订单的人）',
  `order_id` bigint unsigned NOT NULL COMMENT '触发的订单 id，唯一 = 同一订单只返一次',
  `order_no` varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '' COMMENT '订单号（留痕，订单删了也能看）',
  `amount` bigint NOT NULL COMMENT '返佣金额(分)，正数',
  `rate` decimal(5,4) NOT NULL DEFAULT '0.0000' COMMENT '发放时的比例（如 0.1000）',
  `created_at` timestamp NULL DEFAULT NULL,
  PRIMARY KEY (`id`),
  UNIQUE KEY `affiliate_rebates_order_unique` (`order_id`),
  KEY `affiliate_rebates_inviter_index` (`inviter_id`),
  KEY `affiliate_rebates_invitee_index` (`invitee_id`)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

-- ─────────────────────────────────────────────────────────────
-- 以下 12 张表此前只由 ensureSchema（启动时幂等补建）创建，新装走本文件时缺失，
-- 靠服务启动补齐才自愈。这里补齐为同一份 DDL（含 ensureColumn 事后补的列），
-- 消除「schema.sql 与 ensureSchema 漂移」。
-- 改任一处必须同步另一处；server/cmd/server/schema_drift_test.go 会拦。
-- ─────────────────────────────────────────────────────────────

CREATE TABLE `regions` (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  name varchar(64) COLLATE utf8mb4_unicode_ci NOT NULL,
  sort int NOT NULL DEFAULT 0,
  created_at timestamp NULL DEFAULT NULL,
  updated_at timestamp NULL DEFAULT NULL,
  `strict` tinyint(1) NOT NULL DEFAULT 0,
  PRIMARY KEY (id),
  UNIQUE KEY regions_name_unique (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE `user_nodes` (
  user_id bigint unsigned NOT NULL,
  node_id bigint unsigned NOT NULL,
  PRIMARY KEY (user_id, node_id),
  KEY idx_node (node_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE `node_group_legacy` (
  node_id bigint unsigned NOT NULL,
  user_id bigint unsigned NOT NULL,
  created_at timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP,
  PRIMARY KEY (node_id, user_id),
  KEY idx_user (user_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE `user_node_migrations` (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  user_id bigint unsigned NOT NULL,
  from_node_id bigint unsigned DEFAULT NULL,
  to_node_id bigint unsigned NOT NULL,
  reason varchar(32) COLLATE utf8mb4_unicode_ci NOT NULL DEFAULT '',
  operator varchar(64) COLLATE utf8mb4_unicode_ci DEFAULT NULL,
  created_at timestamp NULL DEFAULT NULL,
  `batch_id` varchar(36) COLLATE utf8mb4_unicode_ci DEFAULT NULL COMMENT '迁移批次号，NULL=非接口产生的记录',
  PRIMARY KEY (id),
  KEY idx_user (user_id),
  KEY idx_batch (batch_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE `node_metrics` (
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
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE `api_clients` (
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
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COMMENT='对外 API 对接方';

CREATE TABLE `api_client_logs` (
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
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COMMENT='对接方余额流水';

CREATE TABLE `xray_certificates` (
  id bigint unsigned NOT NULL AUTO_INCREMENT,
  name varchar(190) NOT NULL,
  domain varchar(190) DEFAULT NULL,
  cert_pem mediumtext,
  key_enc mediumtext,
  not_after datetime DEFAULT NULL,
  created_at timestamp NULL DEFAULT NULL,
  updated_at timestamp NULL DEFAULT NULL,
  `method` varchar(16) NOT NULL DEFAULT 'http-01' COMMENT 'ACME 验证方式（http-01/dns-01），续签沿用',
  PRIMARY KEY (id),
  UNIQUE KEY xray_certificates_name_unique (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE `xray_template_inbounds` (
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
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE `xray_template_outbounds` (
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
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE `xray_template_routing` (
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
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;

CREATE TABLE `schema_version` (
  version varchar(32) NOT NULL COMMENT '结构版本',
  applied_at timestamp NOT NULL DEFAULT CURRENT_TIMESTAMP COMMENT '该版本首次落库时间',
  PRIMARY KEY (version)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci COMMENT='结构版本记录（只记版本，不做迁移）';

SET FOREIGN_KEY_CHECKS = 1;
