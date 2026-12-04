#!/bin/bash
# ============================================================
# 3xui-hub 一键安装脚本
# https://github.com/YouzSpace/3xui-hub
# ============================================================

set -e

# 颜色
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
NC='\033[0m'

# 配置
INSTALL_DIR="/www/wwwroot/3xui-hub"
# 数据库备份目录：与 3hub 的 BACKUP_DIR 一致（Go 调度器 backup 落同一处）
BACKUP_DIR="/var/backups/3xui-hub"
LOG_FILE="/tmp/3xui-hub-install.log"
REPO_URL="https://github.com/YouzSpace/3xui-hub.git"
VERSION="1.0.0"
# ACME 管理员邮箱（可选）：留空则装完后只钉默认 CA、不注册账户。
# 由环境变量 ACME_EMAIL 覆盖；install.sh 本身不签发证书（证书由 `3hub ssl` 申请），
# 这里备好 acme.sh 账户与默认 CA，避免首次签发落到 ZeroSSL 报 EAB 错误。
ACME_EMAIL="${ACME_EMAIL:-}"
# nginx 环境（detect_nginx_env 填充）：bt | standard
NGINX_ENV_TYPE=""
NGINX_CONF_DIR=""
# 面板监听端口（resolve_listen_port 填充）：.env / systemd unit / nginx upstream 三处都按它生成
PANEL_PORT=""
# ACME HTTP-01 挑战目录：全机统一标准 = /var/www/acme。
# 与 3hub 的 ACME_WEBROOT、3hub-domain 的 WEBROOT 一致；签发（--issue -w）与续期
# （acme.sh 读 conf 里的 Le_Webroot）必须同一目录，否则挑战文件落错地方 → 续期静默失败。
# 不用 frontend/dist：那是前端产物目录，会被构建/更新清空。
ACME_WEBROOT="/var/www/acme"

# 非致命但会「装完不能用」的失败项（issue #172 缺口 4）。
# 这些步骤失败后安装继续跑（避免半路中断留下更难收拾的状态），但必须：
#   1. 在结尾的「安装完成」里以醒目错误逐条列出；
#   2. 脚本以非 0 退出码结束，让自动化/用户能感知到「没完全装好」。
FAILED_ITEMS=()
# 多域名助手是否失败（供 show_result 决定是否提示修复命令）
DOMAIN_SUPPORT_FAILED=0

# 日志函数
log() {
    echo "[$(date '+%Y-%m-%d %H:%M:%S')] $1" >> "$LOG_FILE"
}

info() {
    echo -e "${BLUE}[INFO]${NC} $1"
    log "INFO: $1"
}

success() {
    echo -e "${GREEN}[OK]${NC} $1"
    log "OK: $1"
}

warn() {
    echo -e "${YELLOW}[WARN]${NC} $1"
    log "WARN: $1"
}

error() {
    echo -e "${RED}[ERROR]${NC} $1"
    log "ERROR: $1"
}

error_exit() {
    error "$1"
    echo ""
    echo -e "${RED}============================================================${NC}"
    echo -e "${RED}  安装失败！${NC}"
    echo -e "${RED}============================================================${NC}"
    echo ""
    # 生成可复制的错误报告
    echo -e "${YELLOW}请复制以下信息发给开发者排查：${NC}"
    echo -e "${BLUE}---------- 复制开始 ----------${NC}"
    echo "【错误】$1"
    echo "【系统】$OS $OS_VERSION ($PKG_MANAGER)"
    echo "【架构】$(uname -m)"
    echo "【时间】$(date '+%Y-%m-%d %H:%M:%S')"
    # 显示日志最后几行关键错误
    if [ -f "$LOG_FILE" ]; then
        LAST_ERROR=$(grep -i 'error\|fatal\|fail\|denied\|not found\|No such' "$LOG_FILE" | tail -5)
        if [ -n "$LAST_ERROR" ]; then
            echo "【日志】$LAST_ERROR"
        fi
    fi
    echo -e "${BLUE}---------- 复制结束 ----------${NC}"
    echo ""
    echo -e "完整日志: ${LOG_FILE}"
    echo -e "查看命令: ${YELLOW}cat ${LOG_FILE}${NC}"
    exit 1
}

# 检测系统
detect_os() {
    if [ -f /etc/os-release ]; then
        . /etc/os-release
        OS=$ID
        OS_VERSION=$VERSION_ID
    elif [ -f /etc/centos-release ]; then
        OS="centos"
        OS_VERSION=$(grep -oE '[0-9]+\.[0-9]+' /etc/centos-release | head -1)
    else
        error_exit "不支持的操作系统"
    fi

    case $OS in
        centos|rhel|almalinux|rocky)
            PKG_MANAGER="yum"
            ;;
        ubuntu|debian)
            PKG_MANAGER="apt"
            ;;
        *)
            error_exit "不支持的发行版: $OS"
            ;;
    esac

    info "检测到系统: $OS $OS_VERSION ($PKG_MANAGER)"
}

# 检测架构
detect_arch() {
    ARCH=$(uname -m)
    info "系统架构: $ARCH"
}

# 检查是否 root
check_root() {
    if [ "$(id -u)" -ne 0 ]; then
        error_exit "请使用 root 用户运行此脚本 (sudo bash install.sh)"
    fi
}

# ── 面板端口 ────────────────────────────────────────────────────────────────
#
# 为什么要探测：面板默认 8080，而 1Panel 等面板默认也占 8080。不探测的话安装会一路
# 装到 systemctl restart 才失败，systemd Restart=always 每 3 秒重拉、日志刷同一条错，
# 用户看不出根因。这里在写 unit / nginx 之前就把端口定下来，全程只用一个值。

# unit 里现有的监听端口（没有 unit / 没有 LISTEN_ADDR 时输出空）。
# 这是「老用户升级端口一个字节都不变」的唯一依据：unit 里写的是什么就用什么。
unit_listen_port() {
    local unit="${1:-/etc/systemd/system/controlhub.service}"
    [ -f "$unit" ] || return 0
    grep -oE 'LISTEN_ADDR=[^[:space:]]*' "$unit" 2>/dev/null \
        | head -1 | sed -E 's/^LISTEN_ADDR=//; s/^.*://'
}

# 端口是否已被监听
port_in_use() {
    ss -tln "sport = :$1" 2>/dev/null | grep -q LISTEN
}

# 确定面板端口，结果写全局 PANEL_PORT：
#   1) unit 存在 → 读它的端口（老用户升级必须沿用，绝不变更）
#   2) 该端口空闲 → 用它
#   3) 该端口被占 → 从它开始向上探测（最多 100 个），取第一个空闲的
#   4) 没有 unit（全新安装）→ 从 8080 开始探测
# 纯逻辑、不打 info/success（便于离线测），日志由调用方打。
resolve_listen_port() {
    local unit="${1:-/etc/systemd/system/controlhub.service}"
    local cur start p i

    cur=$(unit_listen_port "$unit")
    # 非数字视为没读到（unit 里可能被手改成域名之类，别拿它去探测）
    case "$cur" in
        '' | *[!0-9]*) cur="" ;;
    esac
    # 前导零规范化（08080 → 8080）：bash 算术会把 0 开头当八进制，08080 直接报错
    [ -n "$cur" ] && cur=$((10#$cur))
    start="${cur:-8080}"

    for i in $(seq 0 99); do
        p=$((start + i))
        [ "$p" -le 65535 ] || break
        if ! port_in_use "$p"; then
            PANEL_PORT="$p"
            return 0
        fi
    done

    PANEL_PORT=""
    return 1
}

# 清理历史 CLI opcache 配置（旧版曾默认开启，之后回退为默认关）
#
# 为什么回退：面板的常驻进程（队列 worker / WS 服务）由 systemd 各自 fork+exec 拉起，
# 而 OPcache 的共享段只能被 fork 的子进程共享（php-fpm / workerman 的 worker 属于
# 这种情况，共享有效）—— 独立进程之间一个字节都共享不到。给 CLI 打开 opcache 后，
# 每个进程反而净增约 7MB（实测；2 核机型 6 个常驻进程合计约 34MB），零收益。
#
# 旧版装过的机器会在「扫描目录」（php --ini 的 "Scan for additional .ini files in"）
# 残留 99-3xui-hub-opcache.ini：安装/更新时按同一方式探测路径删除。
# 目录读不到 / 为 (none) / php 不可用时只告警跳过，绝不中断安装 —— 删不掉也不影响面板。
remove_cli_opcache() {
    if ! command -v php >/dev/null 2>&1; then
        warn "php 不可用，跳过 CLI opcache 配置清理"
        return 0
    fi

    local scan_dir ini
    scan_dir=$(php --ini 2>/dev/null | awk -F': ' '/Scan for additional .ini files in/ {print $2; exit}')
    if [ -z "$scan_dir" ] || [ "$scan_dir" = "(none)" ] || [ ! -d "$scan_dir" ]; then
        warn "未找到 PHP 的 ini 扫描目录（php --ini），跳过 CLI opcache 配置清理"
        return 0
    fi

    ini="${scan_dir}/99-3xui-hub-opcache.ini"
    if [ -f "$ini" ]; then
        rm -f "$ini"
        success "已清理历史 CLI opcache 配置（${ini}）"
    fi

    return 0
}

# 安装 Nginx
install_nginx() {
    if command -v nginx &>/dev/null; then
        success "Nginx 已安装"
        return 0
    fi

    info "安装 Nginx..."
    case $PKG_MANAGER in
        yum)
            yum install -y nginx
            ;;
        apt)
            apt-get install -y nginx
            ;;
    esac

    systemctl enable nginx
    systemctl start nginx

    success "Nginx 安装完成"
}

# 安装 Go 工具链（源码编译路径用，需与 server/go.mod 的 go 指令对齐，
# 否则老机器上的旧 toolchain 会直接报 needs go >= 1.26.11）。优先国内镜像，失败退回官方。
GO_VERSION="1.26.11"

# 比较两个 Go 版本号：$1 >= $2 返回 0，否则返回 1。纯函数，不读任何环境。
# 入参允许带前导 v（go version 输出或手写都行），缺位的段不补（1.26 与 1.26.11 比较时
# 短的一方按 0 补齐，即 1.26.0 < 1.26.11）。非数字段一律视为 0，避免旧格式输出
#（带 devel / rc / beta 后缀的行）让比较器崩掉。
# 不用 sort -V：busybox / 老 coreutils 不保证有，install.sh 又要能跑在最小镜像上。
go_version_ge() {
    local IFS=.
    local -a have want
    read -r -a have <<< "${1#v}"
    read -r -a want <<< "${2#v}"

    local i a b
    for i in 0 1 2; do
        a="${have[$i]:-0}"
        b="${want[$i]:-0}"
        case "$a" in '' | *[!0-9]*) a=0 ;; esac
        case "$b" in '' | *[!0-9]*) b=0 ;; esac
        # 10# 前缀：避免 08 之类被 bash 算术当八进制
        a=$((10#$a))
        b=$((10#$b))
        if [ "$a" -gt "$b" ]; then return 0; fi
        if [ "$a" -lt "$b" ]; then return 1; fi
    done
    return 0
}

install_go() {
    # 已有 go：只有版本够新才复用；旧版本必须继续往下走安装流程，
    # 覆盖 /usr/local/go 并更新 PATH —— 老用户升级时不能因为机器上「有没有 go」
    # 就跳过，否则 go.mod 要求 1.26.11、机器上是旧版本，编译必然失败。
    if command -v go &>/dev/null; then
        GO_VER=$(go version 2>/dev/null | grep -oE '[0-9]+\.[0-9]+\.[0-9]+' | head -1)
        if go_version_ge "$GO_VER" "$GO_VERSION"; then
            success "Go 已安装 (v$GO_VER，满足 >= ${GO_VERSION})"
            return 0
        fi
        warn "Go 版本过低（v${GO_VER:-未知} < ${GO_VERSION}），将安装 ${GO_VERSION} 覆盖旧版本"
    fi

    # 已解压到 /usr/local/go 但没进 PATH：同样校验版本，旧版本继续走安装
    if [ -x /usr/local/go/bin/go ]; then
        GO_VER=$(/usr/local/go/bin/go version 2>/dev/null | grep -oE '[0-9]+\.[0-9]+\.[0-9]+' | head -1)
        if go_version_ge "$GO_VER" "$GO_VERSION"; then
            export PATH="/usr/local/go/bin:$PATH"
            success "Go 已安装 (/usr/local/go，v$GO_VER)"
            return 0
        fi
        warn "/usr/local/go 版本过低（v${GO_VER:-未知} < ${GO_VERSION}），将重新安装"
    fi

    info "安装 Go $GO_VERSION..."
    local GO_ARCH
    case "$(uname -m)" in
        x86_64|amd64) GO_ARCH="amd64" ;;
        aarch64|arm64) GO_ARCH="arm64" ;;
        *) error_exit "不支持的架构: $(uname -m)" ;;
    esac

    local GO_TAR="go${GO_VERSION}.linux-${GO_ARCH}.tar.gz"
    local GO_URLS=(
        "https://mirrors.aliyun.com/golang/${GO_TAR}"
        "https://golang.google.cn/dl/${GO_TAR}"
        "https://go.dev/dl/${GO_TAR}"
    )

    local downloaded=""
    for url in "${GO_URLS[@]}"; do
        info "下载 $url"
        if curl -fL --connect-timeout 15 --max-time 300 -o "/tmp/${GO_TAR}" "$url" 2>&1 | tee -a "$LOG_FILE"; then
            # PIPESTATUS 兜底：管道里 tee 恒 0，直接 if 会吞掉 curl 的下载失败 → fallback 失效
            if [ "${PIPESTATUS[0]}" -eq 0 ]; then
                downloaded="/tmp/${GO_TAR}"
                break
            fi
        fi
        warn "下载失败，尝试下一个镜像..."
    done

    if [ -z "$downloaded" ]; then
        error_exit "Go 下载失败（已尝试所有镜像）"
    fi

    rm -rf /usr/local/go
    tar -C /usr/local -xzf "$downloaded"
    export PATH="/usr/local/go/bin:$PATH"
    rm -f "$downloaded"

    success "Go 安装完成: $(go version)"
}

# 编译 Go 后端（静态链接，无 CGO 依赖）—— 仅 --from-source 源码编译路径使用
build_go() {
    info "编译 Go 后端..."
    cd "$INSTALL_DIR/server"
    # 用 PATH 上的 go：install_go 校验的就是它（可能是 /usr/local/go，也可能是机器上
    # 已有的达标版本）。写死 /usr/local/go/bin/go 会绕过校验，PATH 上版本够新而
    # /usr/local/go 是旧版时，编译照样报 requires go >= 1.26.11。
    CGO_ENABLED=0 go build -o controlhub-server ./cmd/server 2>&1 | tee -a "$LOG_FILE"
    [ "${PIPESTATUS[0]}" -eq 0 ] || error_exit "Go 编译失败"
    success "Go 后端编译完成"
}

# 下载预编译 Go 后端二进制（默认路径，避免小服务器 go build 占满 CPU/内存 OOM）。
# 版本号来源：**git tag**（git describe --tags），保证「代码 commit ↔ Release 二进制」严格对应；
# 无 tag（浅克隆等）时才回退 frontend/package.json 的 version，并告警。
# 架构由 uname -m 检测（amd64/arm64），二进制下载到 server/controlhub-server。
# 下载源按序回退：GitHub Release → gh-proxy → ghfast.top（国内镜像加速）。
# 下载后用 Release 的 checksums.txt 校验 sha256（镜像站是第三方中转，校验可排除坏包）。
download_binary() {
    info "下载 Go 后端二进制（预编译，免编译）..."

    local VER
    # 以 git tag 为准：git reset --hard 到某 commit 后，tag 天然对应那个发布版本
    VER=$(git -C "$INSTALL_DIR" describe --tags --abbrev=0 2>/dev/null | sed 's/^v//')
    if [ -z "$VER" ]; then
        VER=$(grep -oE '"version"[[:space:]]*:[[:space:]]*"[^"]+"' "$INSTALL_DIR/frontend/package.json" 2>/dev/null \
            | head -1 | grep -oE '[0-9]+\.[0-9]+\.[0-9]+' | head -1)
        [ -n "$VER" ] || error_exit "无法确定版本号（无 git tag，也读不到 frontend/package.json）"
        warn "未找到 git tag，回退用 package.json 版本 ${VER}（可能与代码不一致）"
    fi

    local ARCH
    case "$(uname -m)" in
        x86_64|amd64) ARCH="amd64" ;;
        aarch64|arm64) ARCH="arm64" ;;
        *) error_exit "不支持的架构: $(uname -m)" ;;
    esac

    local BIN="controlhub-server-linux-${ARCH}"
    local URLS=(
        "https://github.com/YouzSpace/3xui-hub/releases/download/v${VER}/${BIN}"
        "https://gh-proxy.com/https://github.com/YouzSpace/3xui-hub/releases/download/v${VER}/${BIN}"
        "https://ghfast.top/https://github.com/YouzSpace/3xui-hub/releases/download/v${VER}/${BIN}"
    )

    local TMP="${INSTALL_DIR}/server/.controlhub-server.new"
    local downloaded=""
    for url in "${URLS[@]}"; do
        info "下载 $url"
        if curl -fL --connect-timeout 15 --max-time 300 -o "$TMP" "$url" 2>&1 | tee -a "$LOG_FILE"; then
            # PIPESTATUS 兜底：管道里 tee 恒 0，直接 if 会吞掉 curl 的下载失败 → fallback 失效
            if [ "${PIPESTATUS[0]}" -eq 0 ]; then
                downloaded="ok"
                break
            fi
        fi
        warn "下载失败，尝试下一个镜像..."
    done

    [ -n "$downloaded" ] || error_exit "二进制下载失败（已尝试所有镜像）"

    # sha256 校验（Release 里带 checksums.txt）：排除镜像站中转造成的坏包/串味
    local SUM_URL="https://github.com/YouzSpace/3xui-hub/releases/download/v${VER}/checksums.txt"
    local SUM_FILE="/tmp/.controlhub-checksums.$$"
    if curl -fsSL --connect-timeout 10 --max-time 60 -o "$SUM_FILE" "$SUM_URL" 2>/dev/null; then
        local EXPECT ACTUAL
        EXPECT=$(grep -E "controlhub-server-linux-${ARCH}\$" "$SUM_FILE" 2>/dev/null | awk '{print $1}' | head -1)
        ACTUAL=$(sha256sum "$TMP" 2>/dev/null | awk '{print $1}')
        if [ -n "$EXPECT" ] && [ -n "$ACTUAL" ] && [ "$EXPECT" != "$ACTUAL" ]; then
            rm -f "$SUM_FILE" "$TMP"
            error_exit "二进制校验失败（期望 ${EXPECT}，实际 ${ACTUAL}），已中止"
        fi
        [ -n "$EXPECT" ] && info "二进制 sha256 校验通过"
    else
        warn "未取到 checksums.txt，跳过校验"
    fi
    rm -f "$SUM_FILE"

    chmod +x "$TMP"
    # 原子替换：curl 直写运行中的二进制会 Text file busy（内核拒绝覆盖正在执行的文件），
    # 所以先下到临时文件，再停服务 + mv（mv 换新 inode，Linux 允许覆盖）。全新装时
    # controlhub.service 尚未创建，stop 静默跳过，后续 setup_go_service 会 start。
    systemctl stop controlhub 2>/dev/null || true
    mv -f "$TMP" "${INSTALL_DIR}/server/controlhub-server"
    success "Go 后端二进制就绪（v${VER} / linux-${ARCH}）"
}

# 获取 Go 后端：默认下载预编译二进制；FROM_SOURCE=1 时源码编译（专业用户）。
fetch_backend_binary() {
    if [ "${FROM_SOURCE:-0}" = "1" ]; then
        install_go
        build_go
    else
        download_binary
    fi
}

# 写 systemd 服务并启动 Go 后端（单进程：HTTP + scheduler + WS 内置）
setup_go_service() {
    info "配置 Go 后端服务..."
    cat > /etc/systemd/system/controlhub.service << EOF
[Unit]
Description=ControlHub Go 后端（面板 API + 定时调度 + 节点 WS 通道）
After=network.target mysqld.service mariadb.service mysql.service
# 拉起失败上限：端口被占这类持续性错误 5 次内就停手，而不是每 3 秒重拉、日志刷几百遍
# 同一条错把根因埋掉（restart 计数器 60 秒内不清零）。
StartLimitIntervalSec=60
StartLimitBurst=5

[Service]
Type=simple
User=root
WorkingDirectory=${INSTALL_DIR}/server
Environment=CONFIG_ENV=${INSTALL_DIR}/.env
# 只听本机：nginx 与本服务同机，反代走 127.0.0.1:${PANEL_PORT}（端口由 resolve_listen_port 确定）。
# 写成 :${PANEL_PORT} 等于把端口暴露到公网，攻击者可绕过 nginx 直连并自带 X-Forwarded-For 伪造来源 IP。
# 确有必要对外直连时再显式改成 0.0.0.0:${PANEL_PORT}（注意此时务必同时设置 TRUSTED_PROXIES）。
Environment=LISTEN_ADDR=127.0.0.1:${PANEL_PORT}
ExecStart=${INSTALL_DIR}/server/controlhub-server
Restart=always
RestartSec=3
TimeoutStopSec=20
StandardOutput=journal
StandardError=journal

[Install]
WantedBy=multi-user.target
EOF
    systemctl daemon-reload
    systemctl enable controlhub 2>/dev/null || true
    systemctl restart controlhub
    sleep 1
    if systemctl is-active --quiet controlhub; then
        success "Go 后端服务已启动（127.0.0.1:${PANEL_PORT}）"
    else
        # 失败时直接把根因摆出来：最近日志 + 端口占用者。否则用户只能看到
        # 「启动失败」和一堆重复的 Restart=always 日志，根本不知道是端口被占了。
        error "Go 后端服务启动失败，最近日志:"
        journalctl -u controlhub -n 10 --no-pager 2>/dev/null || true
        echo ""
        error "端口 ${PANEL_PORT} 占用情况:"
        ss -tlnp "sport = :${PANEL_PORT}" 2>/dev/null || true
        error_exit "Go 后端服务启动失败（详见上方日志与端口占用；换端口可执行 3hub port 18080）"
    fi
}

# 安装 MySQL
# 保证 MySQL/MariaDB 会话时区为 UTC。
#
# 服务端代码的契约是「所有时间列按 UTC 存」（DSN loc=UTC；驱动另带 time_zone=+00:00）。
# 但库里的时间列大量是 TIMESTAMP，其读写受「MySQL 会话时区」影响：MariaDB 默认会话时区跟随
# 主机系统时区，装到非 UTC 主机（如 CST+08）就会让同一行数据读成相差 8 小时的字面量，
# 今日成交额、订单/到期/重置时间全部偏移（2026-12-02 迁机到马来机器实测踩过）。
# 这里把 `default-time-zone` 写进 conf.d（持久化，重启数据库不丢）并立即 SET GLOBAL 生效。
# 幂等：配置文件无条件覆盖为同一内容；SET GLOBAL 只影响新建连接，不切断现有连接、无需重启。
ensure_mysql_utc_timezone() {
    local conf_dir="/etc/mysql/mariadb.conf.d"
    [ -d "$conf_dir" ] || conf_dir="/etc/mysql/conf.d"
    if [ -d "$conf_dir" ]; then
        cat > "$conf_dir/99-controlhub-timezone.cnf" <<'EOF'
# ControlHub 要求：数据库会话时区必须是 UTC（代码按 UTC 读写所有时间列）。
# 不设会被 MariaDB 默认跟随主机系统时区，非 UTC 主机上时间整体偏移 8 小时。
[mysqld]
default-time-zone = '+00:00'
EOF
    else
        warn "未找到 MySQL conf.d 目录，仅设置运行时会话时区（数据库重启后可能回退，请手动检查）"
    fi
    # 立即生效（只影响此后新建的连接）
    mysql -u root -e "SET GLOBAL time_zone = '+00:00';" 2>/dev/null || \
        warn "SET GLOBAL time_zone 失败，请手动确认数据库时区配置"
    local tz
    tz=$(mysql -u root -N -e "SELECT @@global.time_zone;" 2>/dev/null || echo "?")
    if [ "$tz" = "+00:00" ]; then
        success "数据库会话时区已固定为 UTC（+00:00）"
    else
        warn "数据库全局时区当前为 '$tz'（期望 +00:00），请检查 $conf_dir"
    fi
}

install_mysql() {
    if command -v mysql &>/dev/null; then
        MYSQL_VER=$(mysql --version 2>/dev/null | grep -oE '[0-9]+\.[0-9]+' | head -1)
        success "MySQL 已安装 (v$MYSQL_VER)"
        # 确保数据目录存在
        if [ ! -d /var/lib/mysql/mysql ]; then
            info "初始化数据库..."
            mysql_install_db --user=mysql 2>/dev/null || mariadb-install-db --user=mysql 2>/dev/null || true
        fi
        # 确保服务运行
        systemctl start mariadb 2>/dev/null || systemctl start mysql 2>/dev/null || true
        # 已安装的机器也要强制时区（老部署可能在非 UTC 主机上，历史遗留会偏 8h）
        ensure_mysql_utc_timezone
        return 0
    fi

    info "安装 MySQL..."

    case $PKG_MANAGER in
        yum)
            dnf install -y mysql mysql-server 2>/dev/null || \
                yum install -y mysql mysql-server
            systemctl enable mysqld 2>/dev/null || systemctl enable mysql 2>/dev/null || true
            systemctl start mysqld 2>/dev/null || systemctl start mysql 2>/dev/null || true
            ;;
        apt)
            # Debian 10+ / Ubuntu 官方仓库没有 mysql-server 包，dry-run 必失败；
            # 先试 MySQL 再兜底 MariaDB 只会白耗 1-2 分钟（下载官方 repo 也大概率超时）。
            # MariaDB 与本项目的 SQL（schema/seed/Go 驱动）完全兼容，直接作为首选。
            info "安装 MariaDB（Debian/Ubuntu 首选，与 MySQL 完全兼容）..."
            DEBIAN_FRONTEND=noninteractive apt-get install -y mariadb-server
            systemctl enable mariadb 2>/dev/null || systemctl enable mysql 2>/dev/null || true
            systemctl start mariadb 2>/dev/null || systemctl start mysql 2>/dev/null || true
            ;;
    esac

    # 安全初始化（设置 root 空密码，允许 TCP 连接）
    info "配置数据库认证..."
    # 兼容 MySQL 和 MariaDB 的认证方式
    mysql -u root -e "ALTER USER 'root'@'localhost' IDENTIFIED WITH mysql_native_password BY ''; FLUSH PRIVILEGES;" 2>/dev/null || \
        mysql -u root -e "ALTER USER 'root'@'localhost' IDENTIFIED VIA mysql_native_password USING ''; FLUSH PRIVILEGES;" 2>/dev/null || \
        mysql -u root -e "SET PASSWORD FOR 'root'@'localhost' = PASSWORD(''); FLUSH PRIVILEGES;" 2>/dev/null || true

    if ! command -v mysql &>/dev/null; then
        error_exit "MySQL 安装失败"
    fi

    # Debian 10+ 的 MariaDB 走 systemd socket 激活：端口由 mariadb.socket 单元声明
    # （ListenStream=3306 裸数字 = 所有地址双栈通配），my.cnf 的 bind-address 被旁路，
    # 3306 实际公网可达（v4-mapped），只靠 host ACL 挡。写 override 把监听钉死回环。
    # 幂等：override.conf 已存在时直接覆盖为同一内容。
    if systemctl list-unit-files mariadb.socket &>/dev/null; then
        info "收口 MariaDB 3306 监听（systemd socket override → 127.0.0.1）..."
        mkdir -p /etc/systemd/system/mariadb.socket.d
        cat > /etc/systemd/system/mariadb.socket.d/override.conf <<'EOF'
[Socket]
ListenStream=127.0.0.1:3306
ListenStream=[::1]:3306
EOF
        systemctl daemon-reload
        systemctl restart mariadb.socket 2>/dev/null || systemctl restart mariadb 2>/dev/null || true
    fi

    # 新装机器：强制会话时区 UTC（不依赖宿主机时区）
    ensure_mysql_utc_timezone

    success "MySQL 安装完成"
}

# 安装 Redis（可选增强：地区功能的调度锁 + 节点实时负载缓存）
#
# **装不上不阻断安装**：面板其余功能一律不依赖 Redis，后端启动时会打一行
# 「Redis 不可用，调度功能降级」并改用进程内锁（单实例部署照样能用）。
# 所以这里任何一步失败都只告警、继续装面板 —— 绝不能让一个可选组件把整台面板卡死。
install_redis() {
    if command -v redis-cli &>/dev/null && redis-cli ping 2>/dev/null | grep -q PONG; then
        success "Redis 已安装并运行"
        systemctl enable redis-server 2>/dev/null || systemctl enable redis 2>/dev/null || true
        return 0
    fi

    if ! command -v redis-server &>/dev/null; then
        info "安装 Redis..."
        case $PKG_MANAGER in
            yum)
                dnf install -y redis 2>/dev/null || \
                    yum install -y redis 2>/dev/null || \
                    (dnf install -y epel-release 2>/dev/null; dnf install -y redis 2>/dev/null) || true
                ;;
            apt)
                DEBIAN_FRONTEND=noninteractive apt-get install -y redis-server || true
                ;;
        esac
    fi

    if ! command -v redis-server &>/dev/null; then
        warn "Redis 安装失败，面板仍可正常安装使用（地区调度退化为进程内锁）"
        return 0
    fi

    systemctl enable redis-server 2>/dev/null || systemctl enable redis 2>/dev/null || true
    systemctl start redis-server 2>/dev/null || systemctl start redis 2>/dev/null || true

    if command -v redis-cli &>/dev/null && redis-cli ping 2>/dev/null | grep -q PONG; then
        success "Redis 安装完成并已启动"
    else
        warn "Redis 已安装但未能启动，面板仍可正常使用（地区调度退化为进程内锁）"
    fi
    return 0
}

# 部署项目
deploy_project() {
    info "部署项目..."

    # 创建目录
    mkdir -p "$INSTALL_DIR"

    # 克隆项目（国内镜像加速 + 浅克隆）
    if [ -d "$INSTALL_DIR/.git" ]; then
        info "更新现有项目..."
        cd "$INSTALL_DIR"
        git pull 2>&1 | tee -a "$LOG_FILE"
    else
        info "下载项目（浅克隆，体积最小化）..."

        # 国内镜像列表，按优先级尝试
        MIRRORS=(
            "https://ghfast.top/https://github.com/YouzSpace/3xui-hub.git"
            "https://ghproxy.net/https://github.com/YouzSpace/3xui-hub.git"
            "https://github.com/YouzSpace/3xui-hub.git"
        )

        CLONED=false
        for MIRROR_URL in "${MIRRORS[@]}"; do
            info "尝试: ${MIRROR_URL%%://*}..."
            if git clone --depth 1 --single-branch --branch main "$MIRROR_URL" "$INSTALL_DIR" 2>&1 | tee -a "$LOG_FILE"; then
                # PIPESTATUS 兜底：git clone 失败时 tee 恒 0，直接 if 会让 fallback 失效
                if [ "${PIPESTATUS[0]}" -eq 0 ]; then
                    CLONED=true
                    break
                fi
            fi
            warn "失败，尝试下一个..."
            rm -rf "$INSTALL_DIR" 2>/dev/null
        done

        if [ "$CLONED" = false ]; then
            error_exit "所有下载源均失败，请检查网络"
        fi
    fi

    cd "$INSTALL_DIR"

    # 检查必要文件（Go 后端源码）
    if [ ! -f "server/go.mod" ]; then
        error_exit "项目文件不完整，请检查网络"
    fi

    success "项目部署完成"
}

# 配置环境
setup_env() {
    info "配置环境..."

    cd "$INSTALL_DIR"

    # 老版本把 .env 放在 backend/（PHP 时代位置），Go 后端读仓库根 .env：先就位搬迁。
    # 幂等：根 .env 已存在时不动它。
    if [ ! -f .env ] && [ -f backend/.env ]; then
        mv -f backend/.env .env
        info "环境文件已迁移: backend/.env → .env"
    fi

    # 生成 .env（APP_KEY 用 openssl 生成 base64:32字节，Go 后端用同一个 APP_KEY 解
    # AES-256-CBC 密文）。已存在则不覆盖（重跑/升级幂等）。
    if [ ! -f .env ]; then
        info "生成 .env..."
        APP_KEY="base64:$(openssl rand -base64 32)"
        cat > .env << EOF
APP_NAME=ControlHub
APP_ENV=production
APP_KEY=${APP_KEY}
APP_DEBUG=false
APP_URL=http://localhost

DB_CONNECTION=mysql
DB_HOST=127.0.0.1
DB_PORT=3306
DB_DATABASE=controlhub
DB_USERNAME=root
DB_PASSWORD=

# Redis（地区功能的调度分配锁 / 节点负载缓存）；不装则调度降级为进程内锁
REDIS_ADDR=127.0.0.1:6379

SESSION_DRIVER=database
SESSION_LIFETIME=120
EOF
        chmod 640 .env
    else
        info ".env 已存在，跳过生成"
    fi

    # 本次升级前生成的 .env 没有 REDIS_ADDR：补一行（幂等）。
    # 不补也能启动（后端按 127.0.0.1:6379 默认探测），显式写出来是为了运维一眼能看到。
    if [ -f .env ] && ! grep -q '^REDIS_ADDR=' .env 2>/dev/null; then
        printf '\n# Redis（地区功能的调度分配锁 / 节点负载缓存）；不装则调度降级为进程内锁\nREDIS_ADDR=127.0.0.1:6379\n' >> .env
        info ".env 已补充 REDIS_ADDR=127.0.0.1:6379"
    fi

    # 面板监听端口写进 .env（幂等）：与 systemd unit 的 LISTEN_ADDR 同源，都是 PANEL_PORT。
    # 已有该行就就地改成回环 + 当前端口 —— 顺带把用户手写的 :8080 / 0.0.0.0:8080 收敛回
    # 127.0.0.1（对外直连会绕过 nginx、可自带 X-Forwarded-For 伪造来源 IP），端口本身跟着
    # unit 走，老用户升级不会被改成别的端口。没有该行才追加（带注释，运维一眼能看懂）。
    if [ -f .env ]; then
        if grep -q '^LISTEN_ADDR=' .env 2>/dev/null; then
            sed -i "s|^LISTEN_ADDR=.*|LISTEN_ADDR=127.0.0.1:${PANEL_PORT}|" .env
        else
            printf '\n# 面板监听地址（只回环；对外由 nginx 反代，改端口用 3hub port <新端口>）\nLISTEN_ADDR=127.0.0.1:%s\n' "${PANEL_PORT}" >> .env
            info ".env 已写入 LISTEN_ADDR=127.0.0.1:${PANEL_PORT}"
        fi
    fi

    # 创建 MySQL 数据库
    if command -v mysql &>/dev/null; then
        mysql -u root -e "CREATE DATABASE IF NOT EXISTS controlhub CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;" 2>&1 | tee -a "$LOG_FILE"
        [ "${PIPESTATUS[0]}" -eq 0 ] || warn "MySQL 数据库创建失败，请手动创建"
    else
        warn "mysql 命令不可用，请手动创建 MySQL 数据库: controlhub"
    fi

    # 建表 + 填充默认管理员（Go 后端直连 MySQL，不跑 Laravel migrate）。
    # schema.sql/seed.sql 由 PHP 迁移最终状态导出，随 server/ 一起发布。
    TABLE_COUNT=$(mysql -u root -N -e "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='controlhub'" 2>/dev/null || echo 0)
    if [ "$TABLE_COUNT" -gt 0 ]; then
        info "数据库已有 ${TABLE_COUNT} 张表，跳过建表"
    else
        info "初始化数据库表结构..."
        if [ -f "$INSTALL_DIR/server/schema/schema.sql" ]; then
            mysql -u root controlhub < "$INSTALL_DIR/server/schema/schema.sql" 2>&1 | tee -a "$LOG_FILE"
            [ "${PIPESTATUS[0]}" -eq 0 ] || error_exit "建表失败"
            mysql -u root controlhub < "$INSTALL_DIR/server/schema/seed.sql" 2>&1 | tee -a "$LOG_FILE"
            [ "${PIPESTATUS[0]}" -eq 0 ] || error_exit "默认管理员填充失败"
        else
            error_exit "缺少 server/schema/schema.sql"
        fi
    fi

    success "环境配置完成"
}

# 备好 acme.sh：装（若缺）+ 默认 CA 固定 Let's Encrypt（幂等）+ 有邮箱时注册账户。
#
# 背景：acme.sh 装完默认 CA 是 ZeroSSL，第一次签发报「No EAB credentials found」
# 并要求先注册 ZeroSSL 账号，线上出现过因此把私钥落成 0 字节。
# 证书实际由 `3hub ssl` 申请（那里同样会钉默认 CA），这里提前对齐，避免首次签发踩坑。
# 失败只告警、不中断安装：证书是后置步骤，面板本身不依赖它。
setup_acme() {
    local acme_bin="$HOME/.acme.sh/acme.sh"

    if [ ! -f "$acme_bin" ]; then
        info "安装 acme.sh（默认 CA 将固定为 Let's Encrypt）..."
        curl -s https://get.acme.sh | sh 2>&1 | tail -1 || true
    fi
    if [ ! -f "$acme_bin" ]; then
        warn "acme.sh 未安装成功；后续可执行 3hub ssl 时自动补装"
        return 0
    fi

    # 默认 CA 固定 Let's Encrypt（幂等）
    "$acme_bin" --set-default-ca --server letsencrypt >/dev/null 2>&1 \
        || warn "acme.sh 默认 CA 设置失败（签发时仍会显式 --server letsencrypt）"

    if [ -n "$ACME_EMAIL" ]; then
        # 已注册时 acme.sh 返回非 0（already registered），属正常
        "$acme_bin" --register-account -m "$ACME_EMAIL" --server letsencrypt >/dev/null 2>&1 \
            || warn "acme.sh 账户已存在或注册跳过（${ACME_EMAIL}），继续"
        success "acme.sh 账户就绪（Let's Encrypt，${ACME_EMAIL}）"
    else
        info "未提供 ACME_EMAIL，跳过账户注册（首次 3hub ssl 会自动处理）"
    fi
    return 0
}

# 检测 PHP-FPM socket 路径

# 检测 nginx 环境（宝塔 vs 标准），设置 conf 目录变量
# 宝塔：/www/server/panel 或 /www/server/nginx 存在 → vhost 目录
# 标准：否则 → /etc/nginx/conf.d/
detect_nginx_env() {
    if [ -d /www/server/panel ] || [ -d /www/server/nginx ]; then
        NGINX_ENV_TYPE="bt"
        NGINX_CONF_DIR="${NGINX_CONF_DIR:-/www/server/panel/vhost/nginx/}"
    else
        NGINX_ENV_TYPE="standard"
        NGINX_CONF_DIR="${NGINX_CONF_DIR:-/etc/nginx/conf.d/}"
    fi
    info "Nginx 环境: ${NGINX_ENV_TYPE} (conf 目录: ${NGINX_CONF_DIR})"
}

# 配置 Nginx
setup_nginx() {
    info "配置 Nginx..."

    detect_nginx_env

    # IPv6 双栈 listen：机器有公网 v6 时必须写，否则 Cloudflare 回源优先走 v6 →
    # 连不上 → 525。无 v6 的机器不能写（nginx -t 会因 bind 失败报错），所以按实际地址探测。
    # 与 3hub-domain 的多域名模板保持一致（那边一直是双栈）。
    LISTEN6_80=""
    LISTEN6_443=""
    if ip -6 addr show scope global 2>/dev/null | grep -q 'inet6'; then
        LISTEN6_80="    listen [::]:80;"
        LISTEN6_443="    listen [::]:443 ssl http2;"
        info "检测到公网 IPv6，nginx 将同时监听 v4/v6"
    fi

    # 检查是否已有 Nginx 配置（避免覆盖用户的 SSL 配置）
    NGINX_CONF="${NGINX_CONF_DIR}3xui-hub.conf"
    if [ -f "$NGINX_CONF" ]; then
        # 检查是否已有 SSL 配置
        if grep -q "listen 443 ssl" "$NGINX_CONF" 2>/dev/null; then
            info "检测到已有 SSL 配置，跳过 Nginx 配置覆盖"
            # 只更新 APP_URL（保留域名）
            DOMAIN=$(grep -oP 'server_name \K[^;]+' "$NGINX_CONF" | head -1)
            if [ -n "$DOMAIN" ] && [ "$DOMAIN" != "_" ]; then
                PROTO="https"
                sed -i "s|APP_URL=.*|APP_URL=${PROTO}://${DOMAIN}|" "$INSTALL_DIR/.env"
                info "APP_URL 已更新为: ${PROTO}://${DOMAIN}"
            fi
            # 把现有 nginx server_name 回填 domains 表（多域名：第一个设主域）
            backfill_domains_from_nginx "$NGINX_CONF"
            return 0
        fi
    fi

    # 默认使用 IP
    DOMAIN=$(curl -s --connect-timeout 5 ifconfig.me 2>/dev/null || hostname -I 2>/dev/null | awk '{print $1}' || echo "localhost")
    info "使用 IP: $DOMAIN"

    # 设置 APP_URL
    sed -i "s|APP_URL=.*|APP_URL=http://${DOMAIN}|" "$INSTALL_DIR/.env"

    # 生成 Nginx 配置
    NGINX_CONF="${NGINX_CONF_DIR}3xui-hub.conf"
    mkdir -p "$NGINX_CONF_DIR"
    # ACME 挑战目录（3hub ssl / acme.sh --webroot 落盘处，必须真实存在）
    # 全机统一 /var/www/acme：与 3hub 的 ACME_WEBROOT、以及 nginx 各站点的
    # location 保持一致（用 frontend/dist 会在前端产物被清空后续期失败）。
    mkdir -p "${ACME_WEBROOT}/.well-known/acme-challenge"
    chmod 755 /var/www "${ACME_WEBROOT}" 2>/dev/null || true

    # 真实客户端 IP 还原（set_real_ip_from 只对 CF 来源生效）
    # 前面挂着 Cloudflare 时 $remote_addr 是 CF 边缘节点，真客户端在 CF-Connecting-IP。
    # 只在来源确实落在 CF 网段时才还原；别家来源伪造 CF 头不会被采信。
    # 网段清单见 https://www.cloudflare.com/ips/ —— CF 加段后这条不会放大伪造面，
    # 只会让新段来的请求退化成按 CF 边缘 IP 计数。
    SET_REAL_IP_BLOCK='# controlhub: 还原 Cloudflare 后的真实客户端 IP（网段来源 https://www.cloudflare.com/ips/）
set_real_ip_from 173.245.48.0/20;
set_real_ip_from 103.21.244.0/22;
set_real_ip_from 103.22.200.0/22;
set_real_ip_from 103.31.4.0/22;
set_real_ip_from 141.101.64.0/18;
set_real_ip_from 108.162.192.0/18;
set_real_ip_from 190.93.240.0/20;
set_real_ip_from 188.114.96.0/20;
set_real_ip_from 197.234.240.0/22;
set_real_ip_from 198.41.128.0/17;
set_real_ip_from 162.158.0.0/15;
set_real_ip_from 104.16.0.0/13;
set_real_ip_from 104.24.0.0/14;
set_real_ip_from 172.64.0.0/13;
set_real_ip_from 131.0.72.0/22;
set_real_ip_from 2400:cb00::/32;
set_real_ip_from 2606:4700::/32;
set_real_ip_from 2803:f800::/32;
set_real_ip_from 2405:b500::/32;
set_real_ip_from 2405:8100::/32;
set_real_ip_from 2a06:98c0::/29;
set_real_ip_from 2c0f:f248::/32;
real_ip_header CF-Connecting-IP;
real_ip_recursive on;'
    # 单独放一个 conf.d 文件：set_real_ip_from / real_ip_header 是 http/server/location 级指令，
    # 放在这里让整机所有站点都受益（ws 的 /node-ws 与本面板共用）。zz- 前缀只是让它在列表里靠后，
    # 指令本身不受加载顺序影响。
    REAL_IP_CONF="${REAL_IP_CONF:-${NGINX_CONF_DIR}zz-cloudflare-realip.conf}"
    printf '%s\n' "$SET_REAL_IP_BLOCK" > "$REAL_IP_CONF"
    # 面板登录限流（独立文件 + 由 nginx.conf include：主 conf 不含任何 limit_req，
    # 因此本文件缺失时主站照常工作，不会出现 zone 未定义导致 nginx 起不来的情况）。
    # 只对两个精确路径生效，绝不波及 /api/node-api/* 等节点/App 请求。
    cat > "${NGINX_CONF_DIR}zz-panel-login-guard.conf" <<'GUARD'
# controlhub: 面板登录限流（本文件由安装脚本/3hub 受管）
limit_req_zone $binary_remote_addr zone=panel_login:10m rate=20r/m;
limit_req_status 429;

# 用 map 把「是否需要限流」落到变量，再在主 conf 的两个精确 location 里使用
GUARD
    # 两个精确 location 由本脚本的 nginx 模板直接写入（上面两个分支都含），
    # 老机器由 `3hub fix-nginx` / `3hub update` 按同一模板收敛。

    if [ "$SSL_ENABLED" = true ]; then
        cat > "$NGINX_CONF" << NGINX
# controlhub: nginx 仅反代（前端 / 接口 / 节点资产全部由 Go 内置服务提供）
# 前端已 go:embed 进 Go 二进制：nginx 不再持有静态 root，缓存头也由 Go 输出
#（assets 长缓存、index.html no-cache）。
# Go 后端连接池（keepalive 复用，消除短连接 TIME_WAIT 堆积）
upstream controlhub_backend {
    server 127.0.0.1:${PANEL_PORT};
    keepalive 32;
}

server {
    listen 80;
${LISTEN6_80}
    server_name ${DOMAIN};

    # ACME HTTP-01 挑战（acme.sh --webroot 落盘目录；3hub ssl 续期靠它，别删）
    location /.well-known/acme-challenge/ {
        root ${ACME_WEBROOT};
    }

    location / {
        return 301 https://\$host\$request_uri;
    }
}

server {
    listen 443 ssl http2;
${LISTEN6_443}
    server_name ${DOMAIN};

    # 文本资源 gzip：Go 不压缩，由 nginx 压代理回来的响应
    gzip on;
    gzip_types text/plain text/css application/json application/javascript application/xml text/xml application/xml+rss text/javascript image/svg+xml font/ttf font/otf font/woff2;
    gzip_min_length 1024;
    gzip_vary on;
    gzip_proxied any;

    ssl_certificate /etc/nginx/ssl/${DOMAIN}.pem;
    ssl_certificate_key /etc/nginx/ssl/${DOMAIN}.key;
    ssl_protocols TLSv1.2 TLSv1.3;

    # ACME HTTP-01 挑战（同 80 段）
    location /.well-known/acme-challenge/ {
        root ${ACME_WEBROOT};
    }

    # xray 节点 WS 长连接（agent 主通道；Go 内置，必须保留 Upgrade 头）
    location /node-ws {
        proxy_pass http://controlhub_backend;
        proxy_http_version 1.1;
        proxy_set_header Upgrade \$http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_set_header Host \$host;
        # XFF 覆盖语义：整条由 nginx 重写，丢弃客户端自带值。
        # 用 $proxy_add_x_forwarded_for 会把伪造地址留在首位，后端取「第一个不可信段」
        # 就拿到伪造 IP，按 IP 的限流（登录/发码/试码/注册/兑换码）可被清零重算。
        proxy_set_header X-Forwarded-For \$remote_addr;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-Proto \$scheme;
        proxy_read_timeout 300s;
        proxy_send_timeout 300s;
    }

    # 面板登录限流（边缘层）：只挂两个精确路径，绝不波及 /api/node-api/* 等节点/App 请求。
    # 依赖 zz-panel-login-guard.conf 里的 panel_login zone（本脚本在上面已写入）。
    location = /admin-api/login {
        limit_req zone=panel_login burst=10 nodelay;
        proxy_pass http://controlhub_backend;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host \$host;
        proxy_set_header X-Forwarded-For \$remote_addr;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-Proto \$scheme;
    }

    location = /admin-api/google2fa/enable {
        limit_req zone=panel_login burst=10 nodelay;
        proxy_pass http://controlhub_backend;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host \$host;
        proxy_set_header X-Forwarded-For \$remote_addr;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-Proto \$scheme;
    }

    # 其余全部交给 Go：SPA 路由、/api、/admin-api、节点脚本与资产
    location / {
        proxy_pass http://controlhub_backend;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host \$host;
        # XFF 覆盖语义：整条由 nginx 重写，丢弃客户端自带值。
        # 用 $proxy_add_x_forwarded_for 会把伪造地址留在首位，后端取「第一个不可信段」
        # 就拿到伪造 IP，按 IP 的限流（登录/发码/试码/注册/兑换码）可被清零重算。
        proxy_set_header X-Forwarded-For \$remote_addr;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-Proto \$scheme;
    }

    location ~* \\.(env|git) {
        return 404;
    }
}
NGINX
    else
        cat > "$NGINX_CONF" << NGINX
# controlhub: nginx 仅反代（前端 / 接口 / 节点资产全部由 Go 内置服务提供）
# 前端已 go:embed 进 Go 二进制：nginx 不再持有静态 root，缓存头由 Go 输出。
# Go 后端连接池（keepalive 复用，消除短连接 TIME_WAIT 堆积）
upstream controlhub_backend {
    server 127.0.0.1:${PANEL_PORT};
    keepalive 32;
}

server {
    listen 80;
${LISTEN6_80}
    server_name ${DOMAIN};

    # 文本资源 gzip：Go 不压缩，由 nginx 压代理回来的响应
    gzip on;
    gzip_types text/plain text/css application/json application/javascript application/xml text/xml application/xml+rss text/javascript image/svg+xml font/ttf font/otf font/woff2;
    gzip_min_length 1024;
    gzip_vary on;
    gzip_proxied any;

    # ACME HTTP-01 挑战（acme.sh --webroot 落盘目录；3hub ssl 续期靠它，别删）
    location /.well-known/acme-challenge/ {
        root ${ACME_WEBROOT};
    }

    # xray 节点 WS 长连接（agent 主通道；Go 内置，必须保留 Upgrade 头）
    location /node-ws {
        proxy_pass http://controlhub_backend;
        proxy_http_version 1.1;
        proxy_set_header Upgrade \$http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_set_header Host \$host;
        # XFF 覆盖语义：整条由 nginx 重写，丢弃客户端自带值。
        # 用 $proxy_add_x_forwarded_for 会把伪造地址留在首位，后端取「第一个不可信段」
        # 就拿到伪造 IP，按 IP 的限流（登录/发码/试码/注册/兑换码）可被清零重算。
        proxy_set_header X-Forwarded-For \$remote_addr;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-Proto \$scheme;
        proxy_read_timeout 300s;
        proxy_send_timeout 300s;
    }

    # 面板登录限流（边缘层）：只挂两个精确路径，绝不波及 /api/node-api/* 等节点/App 请求。
    # 依赖 zz-panel-login-guard.conf 里的 panel_login zone（本脚本在上面已写入）。
    location = /admin-api/login {
        limit_req zone=panel_login burst=10 nodelay;
        proxy_pass http://controlhub_backend;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host \$host;
        proxy_set_header X-Forwarded-For \$remote_addr;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-Proto \$scheme;
    }

    location = /admin-api/google2fa/enable {
        limit_req zone=panel_login burst=10 nodelay;
        proxy_pass http://controlhub_backend;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host \$host;
        proxy_set_header X-Forwarded-For \$remote_addr;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-Proto \$scheme;
    }

    # 其余全部交给 Go：SPA 路由、/api、/admin-api、节点脚本与资产
    location / {
        proxy_pass http://controlhub_backend;
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host \$host;
        # XFF 覆盖语义：整条由 nginx 重写，丢弃客户端自带值。
        # 用 $proxy_add_x_forwarded_for 会把伪造地址留在首位，后端取「第一个不可信段」
        # 就拿到伪造 IP，按 IP 的限流（登录/发码/试码/注册/兑换码）可被清零重算。
        proxy_set_header X-Forwarded-For \$remote_addr;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-Proto \$scheme;
    }

    location ~* \\.(env|git) {
        return 404;
    }
}
NGINX
    fi

    # 删除默认站点（避免冲突）
    rm -f /etc/nginx/sites-enabled/default 2>/dev/null || true

    # 旧 worker 退出兜底（写系统 nginx.conf 的 main 上下文）。
    # nginx reload 是优雅换代：旧 worker 要等手头连接结束才退，而 WebSocket
    # （/node-ws、Komari /api/rpc2）永不结束；worker_shutdown_timeout 默认 0
    # 表示无限等待，于是每 reload 一次就攒一个僵尸 worker（实测挂过一天多）。
    # 必须写在 main 上下文，放 http/server 段会报 directive is not allowed here。
    local MAIN_CONF="/etc/nginx/nginx.conf"
    [ -d /www/server/nginx ] && MAIN_CONF="/www/server/nginx/conf/nginx.conf"
    if [ -f "$MAIN_CONF" ] && ! grep -qE '^[[:space:]]*worker_shutdown_timeout[[:space:]]' "$MAIN_CONF"; then
        cp -f "$MAIN_CONF" "${MAIN_CONF}.bak-shutdown"
        awk '
            inserted == 0 && /^[[:space:]]*pid[[:space:]]/ {
                print
                print ""
                print "# 旧 worker 优雅退出兜底：reload 后最多等 30s 就强制退出。"
                print "# 不设（默认 0）时持有 WebSocket / 长轮询的旧 worker 会永久滞留。"
                print "worker_shutdown_timeout 30s;"
                inserted = 1; next
            }
            inserted == 0 && /^events[[:space:]]*\{/ {
                print "# 旧 worker 优雅退出兜底：reload 后最多等 30s 就强制退出。"
                print "# 不设（默认 0）时持有 WebSocket / 长轮询的旧 worker 会永久滞留。"
                print "worker_shutdown_timeout 30s;"
                print ""
                inserted = 1
            }
            { print }
        ' "$MAIN_CONF" > "${MAIN_CONF}.new" && mv -f "${MAIN_CONF}.new" "$MAIN_CONF" \
            && info "已为 nginx 补 worker_shutdown_timeout 30s（旧 worker 不再无限滞留）"
    fi

    # 测试并重载 Nginx（管道里 tee 的退出码会吞掉 nginx 的真实失败，必须用 PIPESTATUS 判）
    nginx -t 2>&1 | tee -a "$LOG_FILE"
    [ "${PIPESTATUS[0]}" -eq 0 ] || error_exit "Nginx 配置错误"
    systemctl reload nginx 2>/dev/null || systemctl start nginx 2>/dev/null || true

    # reload 可能没生效（首次安装时 nginx 刚被拉起、或 reload 与 conf 落盘有竞态），
    # 以 nginx -T 的**实际生效配置**为准：不一致就 restart 一次再验；仍不一致直接报错。
    # 不验的话用户装完访问到的是旧端口（502 / 串站），而日志里全是「Nginx 配置完成」。
    if ! nginx -T 2>/dev/null | grep -q "server 127.0.0.1:${PANEL_PORT};"; then
        systemctl restart nginx 2>/dev/null || true
        sleep 1
    fi
    nginx -T 2>/dev/null | grep -q "server 127.0.0.1:${PANEL_PORT};" \
        || error_exit "Nginx 已写入 ${PANEL_PORT}，但 nginx -T 的生效配置里没有该 upstream，请执行 nginx -t 查看原因"

    success "Nginx 配置完成"
}

# ── node-ops worker 实例数：自适应小机器 ────────────────────────────────
#
# 实例数按机器内存自适应，而不是写死 2 个：
#   1 核 / 937MB 这类小机器上，每个常驻 PHP worker ≈ 40~80MB，两个 node-ops worker
#   再加 default / mail / WS 很容易把 MySQL 挤到 OOM。规则：MemTotal < 1024MB → 1 个实例，
#   否则 2 个。管理员可用覆盖文件 /etc/3xui-hub/node-queue-instances 显式指定（空格分隔）。
#
# 纯函数（入参 mem_mb，只回显实例列表）便于脚本级单独测试 —— 不读任何环境。

# node-ops 实例的单元目录（软链来源）与覆盖文件路径，集中成常量便于测试/复用
NODE_QUEUE_UNIT_DIR="/etc/systemd/system/multi-user.target.wants"
NODE_QUEUE_INSTANCES_FILE="/etc/3xui-hub/node-queue-instances"

# 解析本机该开几个 node-ops 实例：覆盖文件优先（须含数字，空格分隔），否则按 MemTotal 自适应

# 关闭「已 enabled 但不在名单内」的 node-ops 实例（老 937MB 机器升级后 2→1，残留 @2 必须停掉）。
# 来源是 multi-user.target.wants 下的软链，不写死 1..N —— 人工 enable 过 @3 也能被收敛。

# 历史遗留（已随 Go 化移除，仅留档）：
#   - node-ops / mail 两条独立队列 worker（setup_queue_worker / configure_queue_worker）：
#     PHP 时代 queue:work 是单线程，节点任务和群发会堵住定时任务，所以拆了三条队列。
#     Go 后端用内置 worker 池（cmd/server 里 queue workers=4），不需要 systemd 队列单元。
#   - xray 节点 WS 长连接服务（3xui-hub-node-ws.service，Workerman 常驻进程）：
#     Go 单进程内已内置 WS 通道（server/internal/ws），不再单独起服务。
#   上面两个常量仍被下面「清理老版本遗留 systemd 单元」用到，故保留。

# 安装 3hub 命令
install_3hub() {
    info "安装 3hub 管理命令..."

    cp "$INSTALL_DIR/3hub" /usr/local/bin/3hub
    chmod +x /usr/local/bin/3hub
    # 安装目录里那份也补 x 位：仓库里 3hub 存的是 644（git ls-files -s 3hub 可查），
    # clone 下来不可执行，用户直接敲 ./3hub 会 Permission denied
    chmod +x "$INSTALL_DIR/3hub"

    success "3hub 命令安装完成"
}

# 备份目录（幂等）：调度器每天 03:30 以网站运行用户跑 backup:run，
# 目录不存在或属主为 root 会在凌晨静默失败，所以安装收尾就保障一次。
ensure_backup_dir() {
    local NGINX_USER

    # 与 fix_storage_ownership / run_artisan 同一套用户判定
    NGINX_USER=$(ps -eo user,comm 2>/dev/null | grep nginx | awk '{print $1}' | grep -v root | head -1)
    NGINX_USER=${NGINX_USER:-www-data}

    if [ ! -d "$BACKUP_DIR" ]; then
        mkdir -p "$BACKUP_DIR" 2>/dev/null || true
    fi

    if [ ! -d "$BACKUP_DIR" ]; then
        warn "备份目录创建失败（请手工执行: mkdir -p ${BACKUP_DIR}）"
        return 0
    fi

    if chown "$NGINX_USER":"$NGINX_USER" "$BACKUP_DIR" 2>/dev/null; then
        info "备份目录就绪（${BACKUP_DIR} → ${NGINX_USER}）"
    else
        warn "备份目录属主未修正（如非 root 可忽略；root 下请手工 chown ${NGINX_USER}:${NGINX_USER} ${BACKUP_DIR}）"
    fi
    return 0
}

# 解析 nginx conf 的 server_name → 逐个 INSERT IGNORE 进 domains 表（第一个设主域）
# 与本脚本其它 DB 访问一致：mysql -u root controlhub
# conf 来源按环境检测：宝塔 vhost 目录 / 标准 conf.d，不再写死单一文件路径
# 可选参数 $1：指定 conf 文件；缺省扫描 ${NGINX_CONF_DIR} 下所有 *.conf
backfill_domains_from_nginx() {
    local SRC_FILE="${1:-}"
    local CONF_DOMAINS FIRST IS_PRIMARY d SCAN_DESC

    if ! command -v mysql &>/dev/null; then
        warn "mysql 命令不可用，跳过 domains 表回填"
        return 0
    fi

    if [ -z "$NGINX_CONF_DIR" ]; then
        detect_nginx_env
    fi

    # server_name 可能一行多个；去掉空值与默认占位 "_"，统一小写去重
    if [ -n "$SRC_FILE" ] && [ -f "$SRC_FILE" ]; then
        SCAN_DESC="$SRC_FILE"
        CONF_DOMAINS=$(grep -oP 'server_name \K[^;]+' "$SRC_FILE" 2>/dev/null \
            | tr ' ,\t' '\n' \
            | sed 's/;$//' \
            | tr '[:upper:]' '[:lower:]' \
            | grep -Ev '^$|^_$' \
            | awk '!seen[$0]++' || true)
    else
        SCAN_DESC="${NGINX_CONF_DIR}*.conf"
        CONF_DOMAINS=$(grep -h -oP 'server_name \K[^;]+' "${NGINX_CONF_DIR}"*.conf 2>/dev/null \
            | tr ' ,\t' '\n' \
            | sed 's/;$//' \
            | tr '[:upper:]' '[:lower:]' \
            | grep -Ev '^$|^_$' \
            | awk '!seen[$0]++' || true)
    fi

    if [ -z "$CONF_DOMAINS" ]; then
        info "nginx conf 中未解析到 server_name，跳过 domains 表回填"
        return 0
    fi

    info "回填 domains 表（来源: ${SCAN_DESC} 的 server_name）..."
    FIRST=1
    for d in $CONF_DOMAINS; do
        if [ "$FIRST" = "1" ]; then
            IS_PRIMARY=1
            FIRST=0
        else
            IS_PRIMARY=0
        fi
        mysql -u root controlhub -e \
            "INSERT IGNORE INTO domains (domain, is_primary, enabled, ssl_status, created_at, updated_at) VALUES ('${d}', ${IS_PRIMARY}, 1, 'ok', NOW(), NOW());" \
            2>/dev/null || warn "domains 回填失败: ${d}"
    done
    success "domains 表回填完成"
}

# 确保 sudo / visudo 可用。
# 背景：Debian 13 / Ubuntu cloud image 等最小化镜像默认不带 sudo 包，visudo 也跟着缺。
# 缺了它，「多域名助手」这一步必然装不上（www-data 拿不到 NOPASSWD 权限），
# 而旧逻辑只打一行 ERROR 就继续，装完照样打印「安装完成！」——用户以为装好了，
# 实际后台「添加域名」是坏的（issue #172 缺口 4）。
ensure_sudo() {
    if command -v sudo &>/dev/null && command -v visudo &>/dev/null; then
        return 0
    fi

    info "未检测到 sudo/visudo，安装 sudo（多域名助手依赖它做受限提权）..."
    case $PKG_MANAGER in
        yum) yum install -y sudo ;;
        apt) DEBIAN_FRONTEND=noninteractive apt-get install -y sudo ;;
        *)   warn "未知包管理器，无法自动安装 sudo" ;;
    esac

    if command -v sudo &>/dev/null && command -v visudo &>/dev/null; then
        success "sudo 安装完成"
        return 0
    fi

    # 装不上就是致命前置条件缺失：继续往下装只会得到一台「看着装好、加域名用不了」的机器。
    error_exit "sudo/visudo 安装失败，多域名助手无法工作。请先手工安装后重跑安装脚本：
  Debian/Ubuntu:  apt-get install -y sudo
  RHEL/CentOS:    yum install -y sudo"
}

# 安装多域名助手（3hub-domain + 受限 sudoers）
# 幂等：已存在则覆盖更新。装 sudoers 前必须 visudo 校验，失败则不装（防止锁死服务器）
#
# 失败策略（issue #172 缺口 4）：这一步失败 = 「加域名/自动签证书」功能不可用。
# 不再只打一行 ERROR 就放过，而是记进 DOMAIN_SUPPORT_FAILED 并置 FAILED_ITEMS，
# 由 show_result 在结尾以醒目错误列出，且安装脚本以非 0 退出码结束。
install_domain_support() {
    info "安装多域名助手 (3hub-domain)..."

    if [ ! -f "$INSTALL_DIR/3hub-domain" ] || [ ! -f "$INSTALL_DIR/sudoers-3xui-hub" ]; then
        error "未找到 3hub-domain / sudoers-3xui-hub，多域名助手未安装"
        DOMAIN_SUPPORT_FAILED=1
        FAILED_ITEMS+=("多域名助手：安装包内缺 3hub-domain / sudoers-3xui-hub")
        return 0
    fi

    ensure_sudo

    cp "$INSTALL_DIR/3hub-domain" /usr/local/bin/3hub-domain
    chmod +x /usr/local/bin/3hub-domain
    chown root:root /usr/local/bin/3hub-domain

    # 装 sudoers 前先校验语法，失败则不装（防止写坏 sudoers 锁死服务器）
    if ! visudo -cf "$INSTALL_DIR/sudoers-3xui-hub" >/dev/null 2>&1; then
        error "sudoers-3xui-hub 校验失败，未安装 /etc/sudoers.d/3xui-hub（防止写坏 sudoers 锁死服务器）"
        error "请人工检查: $INSTALL_DIR/sudoers-3xui-hub"
        DOMAIN_SUPPORT_FAILED=1
        FAILED_ITEMS+=("多域名助手：sudoers 校验失败，/etc/sudoers.d/3xui-hub 未安装")
        return 0
    fi

    cp "$INSTALL_DIR/sudoers-3xui-hub" /etc/sudoers.d/3xui-hub
    chmod 0440 /etc/sudoers.d/3xui-hub
    chown root:root /etc/sudoers.d/3xui-hub

    # 装完立刻验一次真实权限：sudoers 文件存在 ≠ www-data 真能免密跑。
    # 用 sudo -n -l 以 www-data 身份检查，能列出 3hub-domain 才算成功。
    if command -v su &>/dev/null && id -u www-data &>/dev/null; then
        if ! su -s /bin/sh www-data -c "sudo -n -l /usr/local/bin/3hub-domain" >/dev/null 2>&1; then
            error "sudoers 已写入，但 www-data 仍无法免密执行 3hub-domain"
            DOMAIN_SUPPORT_FAILED=1
            FAILED_ITEMS+=("多域名助手：www-data 免密提权未生效（sudo -n -l 校验失败）")
            return 0
        fi
    fi

    success "多域名助手安装完成 (3hub-domain + sudoers)"
}

# 输出安装结果
show_result() {
    PROTOCOL="http"
    if [ "$SSL_ENABLED" = true ]; then
        PROTOCOL="https"
    fi

    echo ""
    echo -e "${GREEN}============================================================${NC}"
    echo -e "${GREEN}  安装完成！${NC}"
    echo -e "${GREEN}============================================================${NC}"
    echo ""
    echo -e "  访问地址:  ${BLUE}${PROTOCOL}://${DOMAIN}/${NC}"
    echo -e "  管理后台:  ${BLUE}${PROTOCOL}://${DOMAIN}/admin/login${NC}"
    echo ""
    echo -e "  管理员账号:  ${YELLOW}admin${NC}"
    echo -e "  管理员密码:  ${YELLOW}admin123${NC}"
    echo ""
    echo -e "  ${RED}首次登录后请立即修改密码！${NC}"
    echo ""
    echo -e "  绑定域名/IP + SSL:  ${BLUE}3hub ssl${NC}"
    echo -e "  管理命令:  ${BLUE}3hub${NC} 查看所有可用命令"
    echo ""
    echo -e "${GREEN}============================================================${NC}"

    # 有「装完不能用」的项时，必须在结尾醒目列出，不能让用户以为全装好了。
    if [ ${#FAILED_ITEMS[@]} -gt 0 ]; then
        echo ""
        echo -e "${RED}============================================================${NC}"
        echo -e "${RED}  注意：以下功能未装好，面板其余部分可正常使用${NC}"
        echo -e "${RED}============================================================${NC}"
        for item in "${FAILED_ITEMS[@]}"; do
            echo -e "  ${RED}✗${NC} $item"
        done
        echo ""
        if [ "$DOMAIN_SUPPORT_FAILED" = "1" ]; then
            echo -e "  ${YELLOW}影响${NC}：后台「添加域名」与自动签证书会失败。"
            echo -e "  ${YELLOW}修复${NC}：确认 sudo 已装（apt-get install -y sudo），再执行"
            echo -e "         ${BLUE}cp ${INSTALL_DIR}/sudoers-3xui-hub /etc/sudoers.d/3xui-hub${NC}"
            echo -e "         ${BLUE}chmod 0440 /etc/sudoers.d/3xui-hub && visudo -c${NC}"
            echo -e "         然后重跑安装脚本。"
        fi
        echo ""
        echo -e "  ${YELLOW}完整日志${NC}: ${LOG_FILE}"
        echo -e "${RED}============================================================${NC}"
    fi
}

# 主流程
main() {
    echo -e "${BLUE}"
    echo "  ____  _____ _   _ ____  _   _ _   _ __  __ _____   ____  _   _ "
    echo " / ___|| ____| \\ | |  _ \\| | | | \\ | |  \\/  | ____| | __ )| | | |"
    echo " \\___ \\|  _| |  \\| | |_) | | | |  \\| | |\\/| |  _|   |  _ \\| | | |"
    echo "  ___) | |___| |\\  |  __/| |_| | |\\  | |  | | |___  | |_) | |_| |"
    echo " |____/|_____|_| \\_|_|    \\___/|_| \\_|_|  |_|_____| |____/ \\___/ "
    echo -e "${NC}"
    echo "  3x-ui 订阅管理中枢 · 一键安装脚本 v${VERSION}"
    echo ""

    # 初始化日志
    echo "=== 3xui-hub 安装日志 $(date) ===" > "$LOG_FILE"

    # 检查 root
    check_root

    # 检测系统
    detect_os
    detect_arch

    # 安装依赖（Nginx；不再装 Go 工具链/PHP —— Go 后端走预编译二进制下载）
    install_nginx

    # 确保 git 可用
    if ! command -v git &>/dev/null; then
        info "安装 Git..."
        case $PKG_MANAGER in
            yum) yum install -y git ;;
            apt) apt-get install -y git ;;
        esac
    fi

    # 确保 unzip 可用：节点安装脚本（node-install.sh）把 unzip 列为硬依赖，
    # 而那是节点侧脚本、用户装完面板后才会用到；面板这一步顺带装上，
    # 免得用户去装节点时才发现缺依赖。
    if ! command -v unzip &>/dev/null; then
        info "安装 unzip..."
        case $PKG_MANAGER in
            yum) yum install -y unzip ;;
            apt) apt-get install -y unzip ;;
        esac
    fi

    # 安装 MySQL
    install_mysql

    # 安装 Redis（可选：地区调度的分配锁与节点负载缓存）。
    # 失败只告警不中断 —— 后端会自动降级为进程内锁，面板功能不受影响。
    install_redis

    # 部署项目
    deploy_project

    # 确定面板端口（必须早于 setup_env：.env、systemd unit、nginx upstream 都要用同一个值）。
    # 老用户升级时 unit 里已有端口 → 原样沿用；端口确实被占时向上顺延，避免装到
    # systemctl restart 才失败（8080 常被 1Panel 之类的面板先占掉）。
    #
    # 先停旧服务再探测：升级时旧 controlhub 还占着 unit 里的端口，不停就会把「自己」判成
    # 占用者而顺延换端口 —— 老用户端口必须一个字节都不变。download_binary 里还会再 stop
    # 一次，重复无害。
    systemctl stop controlhub 2>/dev/null || true
    if resolve_listen_port; then
        info "面板监听端口: 127.0.0.1:${PANEL_PORT}"
        local UNIT_PORT
        UNIT_PORT=$(unit_listen_port)
        if [ -n "$UNIT_PORT" ] && [ "$UNIT_PORT" != "$PANEL_PORT" ]; then
            warn "原端口 ${UNIT_PORT} 已被占用，本次改用 ${PANEL_PORT}"
        fi
    else
        error_exit "找不到空闲端口（已从 8080 起连续探测 100 个），请释放端口后重试"
    fi

    # 配置环境（.env + 建库 + 导入 schema/seed）
    setup_env

    # 获取 Go 后端（默认下载预编译二进制；FROM_SOURCE=1 时源码编译）
    fetch_backend_binary

    # 启动 Go 后端服务（systemd 单进程：HTTP + scheduler + WS 内置）
    setup_go_service

    # 备好 acme.sh（默认 CA 固定 Let's Encrypt + 可选账户注册）
    setup_acme

    # 配置 Nginx（纯反代到 127.0.0.1:${PANEL_PORT}）
    setup_nginx

    # 安装 3hub 命令
    install_3hub

    # 安装多域名助手（3hub-domain + sudoers）
    install_domain_support

    # 备份目录（数据库每日 03:30 定时备份的落盘位置）
    ensure_backup_dir

    # 输出结果
    show_result

    # 有「装完不能用」的项时以非 0 退出，避免自动化脚本把残废安装当成功。
    if [ ${#FAILED_ITEMS[@]} -gt 0 ]; then
        exit 2
    fi
}

main "$@"
