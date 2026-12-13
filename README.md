<div align="center">

# ControlHub

多面板代理管理平台

在一个面板里管理 Xray 节点、用户套餐、订单支付与订阅分发：节点一键部署与自动运维、按套餐自动开号、多格式订阅输出、余额与优惠码、域名证书自动签发续期。

[![Version][version-shield]][version-url]
[![License][license-shield]][license-url]
[![Go][go-shield]][go-url]
[![Vue][vue-shield]][vue-url]

[界面预览](#界面预览) · [功能](#功能) · [安装](#安装) · [下载](https://github.com/YouzSpace/3xui-hub/releases) · [常见问题](#常见问题)

</div>

## 功能

- **节点管理**：面板节点（兼容 3x-ui）与裸内核节点；agent 自动部署、自升级、批量升级、实时指标；IPv4 / IPv6 双地址族，入站按地址族绑定、订阅按地址族出链接
- **节点配置**：入站 / 出站 / 路由 / WARP 出口；多协议（含 Hysteria2 全链路）、多传输方式与伪装；TLS 从证书库填充；入站批量删除
- **地区分组**：服务器与入站归组；普通组按容量在组内均衡（每人每组一台，用户只看自己那台）；严格组默认不下发、套餐勾选后才给；支持整组 / 单台 / 单入站三种粒度。订阅、节点配置、对账、分配四处同一口径——订阅里看不到的入口，节点配置里也没有他的账号
- **用户与套餐**：增删改查、分配套餐、续费、重置流量 / 密码、切换协议、重置订阅；周期套餐与总量套餐、流量倍率、第三方订阅捆绑
- **订单与支付**：多渠道支付与回调；签名规则可配置（字段 / 编码方式，平台改版改配置即可）；余额支付、兑换码充值、管理员调账（含审计）
- **优惠码与邀请**：文件夹分组（可改名、删文件夹只退回未归档）、批量导出 CSV、批量删除；邀请返佣按比例入余额
- **订阅**：Clash / Sing-box / Base64 三种输出；节点旗帜、正则重命名、流量信息节点；协议通用，节点上开什么入站就出什么线路；Shadowsocks 2022 多用户（每客户端独立密钥）
- **多域名与证书**：面板内绑定域名、自动签发与续期（Let's Encrypt）；nginx 配置表驱动整份重建
- **邮件系统**：SMTP 多账号池轮换（按最久未用挑号、失败自动冷却）、通知场景开关、批量群发（实时进度）、每月定时发信、发信日志
- **安全**：10 组接口限流全部后台可调（每组独立开关 + 阈值，改完立即生效）；人机验证 ALTCHA / Turnstile / Cap；管理员后台路径可自定义；验证码与找回密码邮件写审计（掩码 + HMAC）
- **自动化**：流量每 5 分钟同步；超量 / 到期只关流量，**永不封禁账号**（用户仍可登录续费）；节点 client 对账每 5 分钟自动恢复被关掉的账号；队列分流防阻塞
- **系统工具**：异步任务日志（失败可重试）、数据库备份与差异合并、Google 二步验证

## 安装

先把安装脚本落盘、审阅后再以 root 执行（不要直接 `curl | bash`）。`TAG` 换成要安装的 Release tag：

```bash
TAG=vX.Y.Z
curl -fsSL -o install.sh "https://raw.githubusercontent.com/YouzSpace/3xui-hub/${TAG}/install.sh"
less install.sh   # 建议先审阅，确认无误再执行
sudo bash install.sh
```

装完访问 `http://服务器IP/`。安装器会生成随机管理员口令并在安装结果里**只显示一次**（账号 `admin`）；首次登录必须修改密码后才能使用其它功能。

生产环境建议直接启用 HTTPS：设置 `PANEL_DOMAIN` 并提供已有证书 `PANEL_TLS_CERT` / `PANEL_TLS_KEY`，或安装后在面板「域名管理」签发证书，并把 `.env` 的 `APP_URL` 改成 `https://域名`。没有 TLS 就中止安装可设 `REQUIRE_HTTPS=1`：

```bash
export PANEL_DOMAIN=panel.example.com
export PANEL_TLS_CERT=/root/fullchain.pem
export PANEL_TLS_KEY=/root/privkey.pem
export REQUIRE_HTTPS=1
TAG=vX.Y.Z
curl -fsSL -o install.sh "https://raw.githubusercontent.com/YouzSpace/3xui-hub/${TAG}/install.sh"
sudo env \
  PANEL_DOMAIN="$PANEL_DOMAIN" \
  PANEL_TLS_CERT="$PANEL_TLS_CERT" \
  PANEL_TLS_KEY="$PANEL_TLS_KEY" \
  REQUIRE_HTTPS="$REQUIRE_HTTPS" \
  bash install.sh
```

> 生产环境请固定 Release tag，不要用 `main` 分支的原始文件。Release 的二进制产物由 `checksums.txt` 覆盖，但 `checksums.txt` **不包含** `install.sh`、`3hub`、`uninstall.sh` 等仓库脚本；脚本的强校验请用 GitHub keyless 构建证明：`gh attestation verify install.sh -R YouzSpace/3xui-hub`。
>
> 节点通道（`/api/node-api/*`、`/node-ws`）默认要求 HTTPS/WSS：面板没上 TLS 时节点会拒绝注册；内网调试可显式设 `ALLOW_INSECURE_NODE_CHANNEL=1`。

**已安装的机器升级**

```bash
3hub update
```

新版安装方式已改为「不可变安装包 + `releases/<版本>/` 版本目录 + `current` 软链」，数据与配置放在 `shared/`。老结构（源码目录）的机器跑一次 `3hub update` 会自动完成迁移：先备份数据库和 `.env`/assets/storage，再切换；任何一步失败都会自动回退到原结构，现有服务不受影响。

**Docker**

```bash
git clone https://github.com/YouzSpace/3xui-hub.git
cd 3xui-hub/docker && docker-compose up -d
```

访问 `http://localhost:8080`；宿主端口被占用时 `CONTROLHUB_PORT=18080 docker-compose up -d`。

**源码编译**（在服务器上编译，需联网下载 Go 与 Node 工具链）

```bash
TAG=vX.Y.Z
curl -fsSL -o install.sh "https://raw.githubusercontent.com/YouzSpace/3xui-hub/${TAG}/install.sh"
sudo env FROM_SOURCE=1 bash install.sh
```

> 源码编译会以 root 执行 `npm ci`，npm 默认会运行依赖包的生命周期脚本（`postinstall` 等），相当于让第三方依赖以 root 身份执行代码。不需要这些脚本时，设置 `NPM_IGNORE_SCRIPTS=1` 传给安装器：`sudo env FROM_SOURCE=1 NPM_IGNORE_SCRIPTS=1 bash install.sh`（个别需要原生二进制的包在忽略脚本后可能需手动补齐，构建报错时按提示处理）。

贡献代码前先读 [CONTRIBUTING.md](CONTRIBUTING.md)：环境、提交前必须通过的命令、代码规范都在里面。

## 界面预览

| 用户端首页 | 管理端仪表盘 |
|---|---|
| ![用户端首页](screenshots/home.png) | ![管理端仪表盘](screenshots/admin-dashboard.png) |

管理端 · 节点管理：

![管理端节点管理](screenshots/admin-nodes.png)

## 3hub 命令

| 命令 | 作用 |
|---|---|
| `3hub status` | 系统状态 |
| `3hub check-update` | 检测新版本 |
| `3hub update` | 更新系统（含节点 agent） |
| `3hub port <端口>` | 改面板端口（systemd 与 nginx 一起改，校验不过整组回滚） |
| `3hub fix-nginx` | 按规范模板重写受管 nginx 配置 |
| `3hub cf-realip` | 写入 Cloudflare 真实 IP 段 |
| `3hub backup` | 数据库备份（`/var/backups/3xui-hub`，保留 7 份，每天 03:30） |
| `3hub ssl-status [域名]` | 查看证书状态；签发 / 续期在面板「域名管理」里操作 |
| `3hub admin-user` / `3hub admin-pass` | 修改管理员账号 / 密码 |
| `3hub restart` | 重启服务 |
| `3hub log` | 后端日志 |
| `3hub uninstall` | 卸载（`--panel` / `--app` / `--all`） |

## 常见问题

**安装失败** —— 看日志 `cat /tmp/3xui-hub*-install*.log`（安装脚本退出时会打印实际文件名）

**流量不同步** —— `3hub sync-status` 看状态，必要时 `3hub sync` 手动触发

**节点任务一直 pending** —— `3hub status` 看服务是否在跑，`3hub log` 看后端日志

**500 错误** —— `journalctl -u controlhub --no-pager -n 50`

**忘记密码** —— `3hub admin-pass`

**时间整体偏移 8 小时 / 今日成交额不对** —— 面板时间按 UTC 存储、按北京时间显示，数据库会话时区必须是 UTC。新版安装脚本与 Docker 已自动固定，后端连接串也带 `time_zone='+00:00'`；只有手动部署的老机器需要按 `install.sh` 里的 `default-time-zone` 设置补齐

## 许可

MIT License，见 [LICENSE](LICENSE)。

## 免责声明

本项目仅供个人学习与研究使用，仅限合法、合规用途。使用者须确保其使用行为符合所在国家或地区的法律法规，并自行承担使用本项目带来的一切风险。

<!-- 徽章定义 -->
[version-shield]: https://img.shields.io/github/v/release/YouzSpace/3xui-hub?label=version
[version-url]: https://github.com/YouzSpace/3xui-hub/releases
[license-shield]: https://img.shields.io/badge/license-MIT-green
[license-url]: #许可
[go-shield]: https://img.shields.io/badge/Go-1.26-00ADD8
[go-url]: https://go.dev
[vue-shield]: https://img.shields.io/badge/Vue-3-4FC08D
[vue-url]: https://vuejs.org
