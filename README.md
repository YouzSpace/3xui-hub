# ControlHub

企业级跨境电商网络服务运营平台 | Enterprise Cross-border Network Service Platform

**版本：3.8.1**

<!-- PROJECT SHIELDS -->
[![Version][version-shield]][version-url]
[![License][license-shield]][license-url]
[![Go][go-shield]][go-url]
[![Vue][vue-shield]][vue-url]

---

[English](#english) | 中文

## 界面预览

用户端首页：

![用户端首页](screenshots/home.png)

管理端 · 仪表盘（节点监控 / 3D 地球）：

![管理端仪表盘](screenshots/admin-dashboard.png)

管理端 · 节点管理：

![管理端节点管理](screenshots/admin-nodes.png)

## 一键安装

```bash
curl -fsSL https://raw.githubusercontent.com/YouzSpace/3xui-hub/main/install.sh | bash
```

安装完成后使用 `3hub` 命令管理系统。

## Docker 部署

```bash
git clone https://github.com/YouzSpace/3xui-hub.git
cd 3xui-hub/docker
docker-compose up -d
```

访问 `http://localhost:8080`

> 8080 被别的程序占用时：`CONTROLHUB_PORT=18080 docker-compose up -d` 换宿主端口；
> 脚本安装的面板用 `3hub port 18080`（systemd 与 nginx 一起改，`3hub update` 不会再改回 8080）。

```bash
docker-compose logs -f        # 查看日志
docker-compose down           # 停止
docker-compose restart        # 重启
docker-compose up -d --build  # 更新并重启
```

## 功能特性

### 管理端

- **仪表盘**：用户与收入统计、节点状态与实时指标；流量排行支持"用户口径"与"机器口径"对照，可展开单个用户在各机器上的分布，支持 CSV 导出
- **用户管理**：增删改查、分配套餐、续费、重置流量、重置密码、切换协议、重置订阅（换 token + uuid，不动账号套餐流量）
- **节点管理**：面板节点（兼容 3x-ui）与裸内核节点（agent 自动部署、自升级、批量升级、实时指标）；节点可同时配置 IPv4 与 IPv6 地址，入站按地址族绑定，订阅按入站地址族出链接，agent 连面板 v4 优先、v6 兜底
- **地区分组**：把服务器和入站归进组。普通组按容量在组内均衡分配（每人每组 1 台，用户只看自己那台）；严格组（隔离组）默认不下发，套餐勾选后才给，支持整组 / 单台 / 单入站三种粒度；入站归属优先于服务器归属。订阅、节点配置、对账、分配四处同一口径——订阅里看不到的入口，节点配置里也没有他的账号
- **节点配置**：入站 / 出站 / 路由规则 / WARP 出口，支持多协议（含 Hysteria2 全链路）、多传输方式与伪装配置；TLS 从证书库填充 PEM、远程节点证书签发；入站列表支持多选批量删除
- **套餐与订单**：周期 / 总量套餐、流量倍率、第三方订阅捆绑、多渠道支付与回调；支付签名规则可配置（签名字段 / 编码方式，平台改版改配置即可）
- **优惠码与邀请**：文件夹分组（可改名，删文件夹只退回未归档）、搜索命中文件夹内的码只显示文件夹、勾选批量导出 CSV（文件名自填）与批量删除、生成时自定义码前缀、单次最多生成 500 个；邀请返佣（好友购买套餐后，邀请人按比例返佣到余额，比例后台可调）
- **余额与码管理**：兑换码充值、余额支付买套餐、管理员调账（含审计）；优惠码 + 兑换码统一在「码管理」页管理，兑换码支持批量删除
- **邮件系统**：SMTP 配置与多账号池轮换（按最久未用挑号、失败自动冷却/隔离）、通知场景开关、批量群发（带实时进度条与预计时长）、每月定时发信、发信日志
- **多域名**：绑定、SSL 申请与自动续期、Nginx 配置助手
- **站点与内容**：站点名称 / Logo / 公告 / 自定义首页、教程分类与 Markdown 编辑
- **安全**：登录 / 注册 / 验证码 / 支付回调 / 订阅重置等 **10 组接口限流**全部后台可调（每组独立开关 + 阈值，改完立即生效，关闭即完全放行）；人机验证支持 **ALTCHA**（PBKDF2 自建、零成本）/ Turnstile / Cap 三种；**管理员后台路径可自定义**（改完旧路径立即 404，扫描器扫不到后台）；验证码与找回密码邮件写审计（收件人掩码 + HMAC 指纹，可追溯但不存明文）
- **系统工具**：异步任务日志（失败可重试）、数据库备份与差异合并、Google 二步验证、PHP 运行时安全基线检测

### 用户端

- 登录 / 注册 / 找回密码（邮箱 + Token 双登录方式）
- 仪表盘：流量统计、订阅地址与二维码、节点列表、使用文档入口
- 订阅导出：Clash / Sing-box / Base64 三种格式，支持节点旗帜与重命名；协议通用（不限协议，节点上开什么入站就出什么线路）；Shadowsocks 2022 多用户（每客户端独立密钥）
- 订购与支付：套餐选择、在线支付、余额支付、流量重置包、历史订单查询
- 自助重置订阅：用户端一键换 token + uuid（旧链接失效、不动账号套餐流量）
- 公告与文档：全屏公告页、分类教程二级页面
- 邀请返佣（累计返佣 + 邀请列表）、问题反馈入口

### 自动化

- 流量自动同步：每 5 分钟同步全部用户用量
- 超量 / 到期只关流量，永不封禁账号，用户仍可登录续费
- 到期与超量提醒：同一场景只提醒一次，续费或重置后恢复
- 队列分流：节点任务与邮件任务独立队列，不阻塞定时任务
- 节点 client 对账：每 5 分钟把「面板认为该开、节点上却被关掉」的 client 自动恢复；裸内核节点真比对期望集合（回执按 email 扁平去重 + 心跳指纹短路，指纹没变就跳过全量读），不一致自动重推（`users:reconcile-enable`）
- 节点 agent 自升级

## 3hub 管理命令

```bash
3hub status        # 系统状态
3hub check-update  # 检测更新
3hub update        # 更新系统
3hub admin-user    # 修改管理员账号
3hub admin-pass    # 修改管理员密码
3hub sync          # 手动同步流量
3hub sync-status   # 自动同步状态
3hub backup        # 数据库备份（/var/backups/3xui-hub，保留 7 份，每天 03:30 自动执行）
3hub log           # 错误日志
3hub restart       # 重启服务
3hub ssl           # 配置域名与 SSL
3hub domain        # 多域名管理（add / renew / remove / status）
3hub fix-nginx     # 补全 nginx 节点资产配置（老版本升级后使用）
3hub uninstall     # 卸载（--panel / --app / --all）
```

## 默认账号

- **管理员**: admin / admin123
- 首次登录后请立即修改密码！

## 从源码编译（专业用户）

```bash
# 加 FROM_SOURCE=1 改为源码编译（需联网下载 Go 工具链）
curl -fsSL https://raw.githubusercontent.com/YouzSpace/3xui-hub/main/install.sh | FROM_SOURCE=1 bash
```

贡献代码（后端 / 前端 / 文档）之前先读 [CONTRIBUTING.md](CONTRIBUTING.md)：环境、提交前必须通过的命令、代码规范和 PR 要求都在里面。

## 常见问题

### 安装失败

查看安装日志：`cat /tmp/3xui-hub-install.log`

### 流量不同步

检查同步状态：`3hub sync-status`，必要时手动同步：`3hub sync`

### 节点任务一直 pending / 不执行

```bash
3hub status        # 查看后端服务状态
3hub log           # 查看后端日志（journalctl -u controlhub）
```

### 500 错误

查看日志：`3hub log` 或 `journalctl -u controlhub --no-pager -n 50`

### 忘记密码

```bash
3hub admin-pass
```

### 时间整体偏移 8 小时 / 今日成交额不对

**原因**：面板所有时间列按 **UTC** 存储、按 **北京时间** 展示。数据库连接必须使用 UTC 会话时区；
若 MySQL/MariaDB 的会话时区跟随了主机系统时区（例如 CST+08），时间（含今日成交额、订单时间、到期/重置时间）会整体偏移 8 小时。

**排查**：

```bash
mysql -uroot -e "select @@global.time_zone, @@session.time_zone, now(), utc_timestamp();"
```

**修复**（任选其一，推荐第 1 条——持久化）：

```bash
# 1) 写入 MariaDB 配置（重启数据库也不丢）
echo "[mysqld]
default-time-zone = '+00:00'" > /etc/mysql/mariadb.conf.d/99-controlhub-timezone.cnf

# 2) 立即生效（只影响新建连接，不中断现有连接）
mysql -uroot -e "SET GLOBAL time_zone = '+00:00';"

# 3) 重启面板以刷新连接池
systemctl restart controlhub
```

> 新版 `install.sh` / Docker 部署已自动把数据库会话时区固定为 UTC；后端连接串也带 `time_zone='+00:00'`，
> 即使不做上面第 3 步（重启面板）也能自愈。此节仅供**手动部署**或历史部署排查参考。

## 技术栈

| 层级 | 技术 |
|------|------|
| 后端 | Go 1.25 + MySQL |
| 前端 | Vue 3.5 + Vite 8 + Pinia 3 + Tailwind CSS 3 |
| 动画 | GSAP 3 |
| 认证 | Session（管理员）+ Bearer Token（用户） |
| 支付 | MD5 签名对接第三方支付网关 |
| 2FA | Google Authenticator (TOTP) |

## 版本记录

完整更新历史见 [Releases](https://github.com/YouzSpace/3xui-hub/releases)。

## 许可证

MIT License

---

# English

# ControlHub

Enterprise cross-border network service platform — centralized management of nodes, users, plans, orders and payments.

**Version: 3.8.1**

## Screenshots

![Landing Page](screenshots/home.png)

![Admin Dashboard](screenshots/admin-dashboard.png)

![Admin Nodes](screenshots/admin-nodes.png)

## Quick Install

```bash
curl -fsSL https://raw.githubusercontent.com/YouzSpace/3xui-hub/main/install.sh | bash
```

After installation, use the `3hub` command to manage the system.

## Docker Deploy

```bash
git clone https://github.com/YouzSpace/3xui-hub.git
cd 3xui-hub/docker
docker-compose up -d
```

Visit http://localhost:8080

> If 8080 is taken: `CONTROLHUB_PORT=18080 docker-compose up -d` changes the host port.
> For script installs use `3hub port 18080` (updates systemd + nginx; `3hub update` keeps it).

## Features

- User / node / plan / order management, traffic ranking by user and by machine
- Panel nodes and bare-kernel nodes with an auto-upgrading agent
- Region groups: servers and inbounds can be grouped. Default groups load-balance users across their servers (one server per group per user); strict (isolated) groups are delivered only when a plan grants them — whole group, single server or single inbound. Inbound-level assignment overrides the server's group, and subscription, node config, reconcile and assignment all share one visibility rule.
- Inbound / outbound / routing / WARP configuration, multi-protocol (incl. Hysteria2) and multi-transport, TLS cert issuance
- Plans, orders, multi-channel payment gateway with configurable signing, discount codes, referrals with rebate; balance (redeem codes, balance payment, admin adjustment)
- Email notifications, batch and scheduled sending, delivery logs
- Multi-domain with SSL issuance and renewal
- Protocol-agnostic Clash / Sing-box / Base64 subscription export
- Auto traffic sync; over-quota users lose traffic only — accounts are never banned
- Queue isolation so batch work never blocks scheduled jobs
- Google 2FA, database backup and migration, 3hub CLI

## Tech Stack

- Backend: Go 1.26 + MySQL
- Frontend: Vue 3.5 + Vite 8 + Pinia 3 + Tailwind CSS 3
- Animation: GSAP 3
- Payment: MD5 signed third-party gateway
- 2FA: Google Authenticator (TOTP)

## License

MIT License

<!-- LINKS -->
[version-shield]: https://img.shields.io/badge/version-3.8.1-blue
[version-url]: https://github.com/YouzSpace/3xui-hub/releases
[license-shield]: https://img.shields.io/badge/license-MIT-green
[license-url]: #许可证
[go-shield]: https://img.shields.io/badge/Go-1.25-00ADD8
[go-url]: https://go.dev
[vue-shield]: https://img.shields.io/badge/Vue-3-4FC08D
[vue-url]: https://vuejs.org
