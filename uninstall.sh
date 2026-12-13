#!/bin/bash
# ============================================================
# 3xui-hub 一键卸载脚本
# https://github.com/YouzSpace/3xui-hub
#
# 用法：
#   bash uninstall.sh              # 交互模式（推荐，会弹出菜单让你选）
#   bash uninstall.sh --panel      # 仅卸载面板（保留环境+数据库）
#   bash uninstall.sh --app        # 卸载面板+数据库（保留运行环境）
#   bash uninstall.sh --all        # 完全卸载（面板+数据库+Nginx/MySQL/证书）
#
# 三种卸载模式说明：
#   --panel : 最轻量。只删面板文件本身（含 shared/.env）与面板证书私钥，
#             Nginx/MySQL/数据库/备份目录都留着，适合想重装面板或临时清理的场景。
#   --app   : 中等。在 --panel 基础上额外删除 controlhub 数据库与备份目录，
#             运行环境（Nginx/MySQL）保留，适合换数据/重新初始化。
#   --all   : 最彻底。把安装脚本装的所有东西全部清掉，包括 Nginx、
#             MySQL/MariaDB、SSL 证书，服务器恢复到安装前状态。
# ============================================================

# set -u：引用未定义变量时报错（避免 $MODE 之类没赋值就被用导致空判断失误）
# 注意：不用 set -e，因为卸载脚本里很多命令可能失败（如服务已停、包已删），
#       这些都不应该让脚本中断，我们用 || true / 2>/dev/null 来兜底。
set -u

# ------------------------------------------------------------
# 颜色 & 基础输出函数
# 这些 ANSI 转义码用于在终端输出彩色文字，提升可读性
# ------------------------------------------------------------
RED='\033[0;31m'      # 红色：错误/危险操作
GREEN='\033[0;32m'    # 绿色：成功
YELLOW='\033[1;33m'   # 黄色：警告
BLUE='\033[0;34m'     # 蓝色：信息提示
CYAN='\033[0;36m'     # 青色：菜单标题
NC='\033[0m'          # No Color：重置颜色（每个彩色输出后都要接上）

# 四个日志输出函数，统一加前缀标签，方便区分信息级别
info()    { echo -e "${BLUE}[INFO]${NC} $1"; }    # 普通信息
success() { echo -e "${GREEN}[OK]${NC} $1"; }     # 成功提示
warn()    { echo -e "${YELLOW}[WARN]${NC} $1"; }  # 警告
error()   { echo -e "${RED}[ERROR]${NC} $1"; }    # 错误

# ------------------------------------------------------------
# 路径常量（与 install.sh / 3hub / 资产脚本的当前布局一致）
#
# 当前布局（Release 安装包，根目录默认 /opt/controlhub）：
#   <root>/releases/<ver>/   解压产物（controlhub-server、3hub、schema/、assets/）
#   <root>/current           -> releases/<ver>
#   <root>/shared/.env       配置（APP_KEY / 数据库密码）
#   <root>/shared/assets/    节点资产 / geo 缓存
#   <root>/shared/storage/   运行时数据
# 旁路实例用 CONTROLHUB_INSTANCE 加后缀（unit / 库名 / 备份目录 / nginx conf）。
# 旧源码树（/www/wwwroot/3xui-hub）仍按下方的 legacy 常量做兼容清理。
# ------------------------------------------------------------
DEFAULT_ROOT_DIR="/opt/controlhub"
LEGACY_INSTALL_DIR="/www/wwwroot/3xui-hub"

# 推断安装根：环境变量 > 脚本自身位置（<root>/current/uninstall.sh）> 默认根 > 旧源码树。
detect_root_dir() {
    local self_real
    if [ -n "${CONTROLHUB_ROOT:-}" ]; then
        printf '%s\n' "$CONTROLHUB_ROOT"
        return 0
    fi
    self_real=$(readlink -f "$0" 2>/dev/null || printf '%s' "$0")
    case "$self_real" in
        # %（最短匹配）而不是 %%：安装根自身路径可能含 releases 段（/srv/releases/controlhub）。
        */releases/*) printf '%s\n' "${self_real%/releases/*}"; return 0 ;;
    esac
    if [ -L "${DEFAULT_ROOT_DIR}/current" ] || [ -d "${DEFAULT_ROOT_DIR}/releases" ]; then
        printf '%s\n' "$DEFAULT_ROOT_DIR"
        return 0
    fi
    if [ -e "$LEGACY_INSTALL_DIR" ]; then
        printf '%s\n' "$LEGACY_INSTALL_DIR"
        return 0
    fi
    printf '%s\n' "$DEFAULT_ROOT_DIR"
}

ROOT_DIR="$(detect_root_dir)"

# 多实例后缀：环境变量优先；否则从 shared/.instance 恢复（3hub 直接调用时没有该 env）。
INSTANCE="${CONTROLHUB_INSTANCE:-}"
if [ -z "$INSTANCE" ] && [ -f "${ROOT_DIR}/shared/.instance" ]; then
    INSTANCE=$(tr -d '[:space:]' < "${ROOT_DIR}/shared/.instance" 2>/dev/null || true)
fi
# 实例名会拼进 systemd unit / 数据库名 / 备份目录 / SQL 标识符，只允许安全字符。
case "$INSTANCE" in
    *[!A-Za-z0-9_-]*)
        error "实例名不合法: '${INSTANCE}'（只允许字母、数字、下划线和连字符）"
        exit 1
        ;;
esac
RELEASES_DIR="${ROOT_DIR}/releases"
CURRENT_LINK="${ROOT_DIR}/current"
SHARED_DIR="${ROOT_DIR}/shared"
ENV_FILE="${SHARED_DIR}/.env"
ASSET_DIR="${SHARED_DIR}/assets"
STORAGE_DIR="${SHARED_DIR}/storage"

# systemd：主实例 controlhub.service，旁路实例 controlhub-<instance>.service
SERVICE_NAME="controlhub${INSTANCE:+-${INSTANCE}}"
UNIT_FILE="/etc/systemd/system/${SERVICE_NAME}.service"
UNIT_DROPIN_DIR="${UNIT_FILE}.d"

# 数据库 / 备份 / 日志：与 install.sh 的命名规则一致
DB_NAME="controlhub${INSTANCE:+_${INSTANCE}}"
BACKUP_DIR="/var/backups/3xui-hub${INSTANCE:+-${INSTANCE}}"
INSTALL_LOG="/tmp/3xui-hub${INSTANCE:+-${INSTANCE}}-install.log"
LOG_FILE="/tmp/3xui-hub${INSTANCE:+-${INSTANCE}}-uninstall.log"   # 卸载日志（不要与安装日志混用）

# 3hub 管理命令：主实例 /usr/local/bin，旁路实例 <root>/bin
if [ -n "$INSTANCE" ]; then
    HUB_BIN_DIR="${ROOT_DIR}/bin"
else
    HUB_BIN_DIR="/usr/local/bin"
fi
HUB_BIN="${HUB_BIN_DIR}/3hub"
HUB_DOMAIN_BIN="/usr/local/bin/3hub-domain"

# 旧版本（PHP 时代）安装/遗留常量
NGINX_SSL_DIR="/etc/nginx/ssl"
ACME_WEBROOT="/var/www/acme"
LEGO_ACCOUNT_KEY="/var/lib/controlhub/lego-account.key"

# install.sh 在真正由本脚本安装 Nginx/MySQL/Redis 时写下的标记；卸载 --all 只清这些。
RUNTIME_MARKER="/etc/3xui-hub/runtime-installed"
runtime_was_installed() {
    grep -qx "$1" "$RUNTIME_MARKER" 2>/dev/null
}

# 是否还有别的 controlhub 实例 unit（主实例 controlhub.service / 旁路 controlhub-*.service）。
# 调用时本实例 unit 已删除，命中即说明共享根/共享运行环境仍被其它实例使用。
other_instance_units() {
    local f
    for f in /etc/systemd/system/controlhub.service /etc/systemd/system/controlhub-*.service; do
        [ -e "$f" ] || continue
        [ "$(basename "$f")" = "${SERVICE_NAME}.service" ] && continue
        return 0
    done
    return 1
}

# 运行时动态检测的变量（detect_* 函数会填充）
MODE=""                  # 卸载模式：panel / app / all
PKG_MANAGER=""           # 包管理器：apt 或 yum
MYSQL_SERVICE=""         # MySQL/MariaDB 的 systemd 服务名

# ------------------------------------------------------------
# 日志函数
# 所有卸载操作都会追加记录到 LOG_FILE，方便事后排查
# ------------------------------------------------------------
log_init() {
    # 初始化日志文件（覆盖写入），记录本次卸载开始时间
    echo "=== 3xui-hub 卸载日志 $(date) ===" > "$LOG_FILE"
}
log() {
    # 追加一条带时间戳的日志
    echo "[$(date '+%Y-%m-%d %H:%M:%S')] $1" >> "$LOG_FILE"
}

# 安全递归删除：只删明确的安装产物路径，拒绝空值 / 根目录 / 关键系统目录，
# 防止变量展开出错（如 CONTROLHUB_ROOT 被设成 /）时把系统带走。
safe_rm_rf() {
    local p="${1:-}"
    case "$p" in
        ""|"/"|"/."|"/opt"|"/opt/"|"/var"|"/var/"|"/etc"|"/etc/" \
            |"/usr"|"/usr/"|"/www"|"/www/"|"/tmp"|"/tmp/"|"/root"|"${HOME:-/root}")
            warn "拒绝删除受保护路径: '${p}'"
            return 1
            ;;
    esac
    if [ ! -e "$p" ] && [ ! -L "$p" ]; then
        return 0
    fi
    rm -rf "$p"
}

# ------------------------------------------------------------
# 检测操作系统和包管理器
# 卸载 Nginx/MySQL 时需要知道用 apt 还是 yum
# ------------------------------------------------------------
detect_os() {
    if [ -f /etc/os-release ]; then
        # 读取 /etc/os-release，获取发行版 ID（如 debian/ubuntu/centos）
        . /etc/os-release
        case "$ID" in
            centos|rhel|almalinux|rocky) PKG_MANAGER="yum" ;;  # RedHat 系用 yum/dnf
            ubuntu|debian)               PKG_MANAGER="apt" ;;  # Debian 系用 apt
            *) PKG_MANAGER="apt" ;;                            # 未知系统默认 apt
        esac
    else
        # 没有 os-release 的老系统，默认 apt
        PKG_MANAGER="apt"
    fi
    log "系统包管理器: $PKG_MANAGER"
}

# ------------------------------------------------------------
# 检测 MySQL/MariaDB 的 systemd 服务名
# 不同发行版/不同数据库服务名不一样（mysql / mysqld / mariadb），
# 必须先检测才能正确 stop/disable
# ------------------------------------------------------------
detect_mysql_service() {
    # 按优先级查询 systemd 单元文件，找到第一个匹配的
    if systemctl list-unit-files 2>/dev/null | grep -q '^mariadb\.service'; then
        MYSQL_SERVICE="mariadb"        # MariaDB（Debian 默认装这个）
    elif systemctl list-unit-files 2>/dev/null | grep -q '^mysql\.service'; then
        MYSQL_SERVICE="mysql"          # MySQL（部分系统）
    elif systemctl list-unit-files 2>/dev/null | grep -q '^mysqld\.service'; then
        MYSQL_SERVICE="mysqld"         # 老版本 MySQL / CentOS
    else
        MYSQL_SERVICE=""               # 没装数据库
    fi
    log "MySQL/MariaDB 服务: ${MYSQL_SERVICE:-未检测到}"
}

# ------------------------------------------------------------
# 本面板受管的 nginx 配置文件（标准 /etc/nginx/conf.d 与宝塔 vhost 两种目录）
# 命名与 install.sh / 3hub / domainops 保持一致：
#   3xui-hub[.conf|-<instance>.conf]   主站点（纯反代 + 登录限流）
#   3xui-hub-domains.conf              面板多域名（domainops 受管）
#   zz-panel-login-guard[-<instance>].conf  登录限流 zone
# ------------------------------------------------------------
panel_nginx_confs() {
    local dir
    for dir in /etc/nginx/conf.d /www/server/panel/vhost/nginx; do
        printf '%s\n' \
            "${dir}/3xui-hub${INSTANCE:+-${INSTANCE}}.conf" \
            "${dir}/zz-panel-login-guard${INSTANCE:+-${INSTANCE}}.conf"
        # 多域名 conf 没有实例后缀：只有本目录不存在其它实例的 3xui-hub-*.conf 时才删，
        # 否则会把仍在运行的主实例/旁路实例的多域名配置一起删掉。
        if [ -z "$INSTANCE" ]; then
            if ! ls "${dir}"/3xui-hub-*.conf >/dev/null 2>&1 \
                || [ -z "$(ls "${dir}"/3xui-hub-*.conf 2>/dev/null | grep -Ev '/3xui-hub(-domains)?\.conf$' || true)" ]; then
                printf '%s\n' "${dir}/3xui-hub-domains.conf"
            fi
        fi
    done
}

# 收集本面板管理的域名：.env 的 APP_URL + 受管 nginx conf 的 server_name。
# 用于按域名精确删除证书私钥，避免误删同机其它站点复用的证书目录。
collect_panel_domains() {
    {
        if [ -f "$ENV_FILE" ]; then
            grep -E '^APP_URL=' "$ENV_FILE" 2>/dev/null | head -1 \
                | sed -E 's/^APP_URL=//; s#^[a-zA-Z]+://##; s#/.*$##; s#:.*$##'
        fi
        local f
        while IFS= read -r f; do
            [ -f "$f" ] || continue
            grep -hoE '^[[:space:]]*server_name[[:space:]]+[^;]+' "$f" 2>/dev/null \
                | sed -E 's/^[[:space:]]*server_name[[:space:]]+//; s/;.*$//'
        done < <(panel_nginx_confs)
    } | tr ' ,' '\n' | sed -E 's/^[[:space:]]+//; s/[[:space:]]+$//' \
      | grep -Ev '^$|^_$' | sort -u
}

# ------------------------------------------------------------
# 删除 Nginx 站点配置并重载
# 只删本面板受管的 conf，不动其他网站配置；zz-cloudflare-realip.conf 是整机共享
# 文件，仅当同目录已没有本面板的任何 conf 时才删除。
# 删完要 reload 让配置生效，否则 Nginx 还会按旧配置转发到已删除的项目。
# ------------------------------------------------------------
remove_nginx_conf() {
    local f dir removed=0
    while IFS= read -r f; do
        if [ -f "$f" ]; then
            info "删除 Nginx 站点配置: $f"
            rm -f "$f"
            log "已删除 $f"
            removed=1
        fi
    done < <(panel_nginx_confs)

    for dir in /etc/nginx/conf.d /www/server/panel/vhost/nginx; do
        # 共享文件只在同目录已没有本面板任何 conf 时才删（还有其它实例就保留）。
        if ! ls "${dir}"/3xui-hub*.conf >/dev/null 2>&1; then
            local shared
            for shared in zz-cloudflare-realip.conf zz-default-deny.conf zz-panel-login-guard.conf; do
                if [ -f "${dir}/${shared}" ]; then
                    info "删除 Nginx 共享配置: ${dir}/${shared}"
                    rm -f "${dir}/${shared}"
                    log "已删除 ${dir}/${shared}"
                    removed=1
                fi
            done
        fi
    done

    if [ "$removed" -eq 0 ]; then
        info "未找到 Nginx 站点配置，跳过"
        return 0
    fi

    # nginx -t 测试配置是否合法，避免残留坏配置导致 reload 失败
    # 进而让整个 Nginx 挂掉（影响其他网站）
    if command -v nginx >/dev/null 2>&1; then
        if nginx -t 2>/dev/null; then
            systemctl reload nginx 2>/dev/null && success "Nginx 已重载" || true
        else
            warn "Nginx 配置测试失败，未重载（请手动检查 nginx -t）"
        fi
    fi
}

# ------------------------------------------------------------
# 删除数据库备份目录（仅 --app / --all，且数据库确实已删除后调用）
# ------------------------------------------------------------
remove_backups() {
    if [ ! -e "$BACKUP_DIR" ]; then
        info "备份目录不存在，跳过: $BACKUP_DIR"
        return 0
    fi
    info "删除数据库备份目录: $BACKUP_DIR（含整库 dump / .env / 证书私钥）"
    if safe_rm_rf "$BACKUP_DIR"; then
        log "已删除备份目录 $BACKUP_DIR"
    fi
}

# ------------------------------------------------------------
# 证书清理说明
#
# 不整删 /etc/nginx/ssl 或 ~/.acme.sh：它们可能是整机其它站点共用的凭据目录/工具。
# 本面板域名对应的证书已由 remove_secrets 按域名精确删除；--all 卸载 Nginx 时
# /etc/nginx/ssl 会随 /etc/nginx 一起消失（仅当 Nginx 确为本脚本安装）。
# ------------------------------------------------------------

# ------------------------------------------------------------
# 清理 secrets 残留（所有模式都执行）
#   - lego ACME 账户私钥（面板签证书用；仍有其它实例时保留）
#   - 数据库备份目录在数据库真正删除后再清（见 remove_backups）
#   - 面板域名对应的证书文件（按域名精确删除，不碰同机其它站点）
# shared/.env 随安装根目录一起删除（见 remove_project）。
# ------------------------------------------------------------
remove_secrets() {
    local d file removed=0

    if ! other_instance_units && [ -f "$LEGO_ACCOUNT_KEY" ]; then
        info "删除 ACME 账户私钥: $LEGO_ACCOUNT_KEY"
        rm -f "$LEGO_ACCOUNT_KEY"
        rmdir "$(dirname "$LEGO_ACCOUNT_KEY")" 2>/dev/null || true
        removed=1
        log "已删除 $LEGO_ACCOUNT_KEY"
    fi

    while IFS= read -r d; do
        [ -n "$d" ] || continue
        for file in \
            "${NGINX_SSL_DIR}/${d}.key" \
            "${NGINX_SSL_DIR}/${d}.pem" \
            "/www/server/panel/vhost/cert/${d}/privkey.pem" \
            "/www/server/panel/vhost/cert/${d}/fullchain.pem"; do
            if [ -f "$file" ]; then
                info "删除面板证书/私钥: $file"
                rm -f "$file"
                removed=1
                log "已删除 $file"
            fi
        done
        rmdir "/www/server/panel/vhost/cert/${d}" 2>/dev/null || true
    done < <(collect_panel_domains)

    if [ "$removed" -eq 0 ]; then
        info "未发现需要额外清理的 secrets"
    fi
    log "secrets 清理完成"
}

# ------------------------------------------------------------
# 删除 3hub 管理命令
# install.sh 把 3hub 脚本 cp 到 /usr/local/bin（主实例）或 <root>/bin（旁路实例）
# ------------------------------------------------------------
remove_hub_bin() {
    if [ -f "$HUB_BIN" ]; then
        info "删除管理命令: $HUB_BIN"
        rm -f "$HUB_BIN"
        log "已删除 $HUB_BIN"
    fi
}

# ------------------------------------------------------------
# 删除多域名助手（3hub-domain + sudoers）
# 老版本 install.sh 的 install_domain_support 装过两个文件（新版已不再安装，仅为卸载老机器保留）：
#   /usr/local/bin/3hub-domain   （root 助手脚本，面板借此管理子域名）
#   /etc/sudoers.d/3xui-hub      （受限 sudoers：只放行 3hub-domain 的几个子命令）
# 卸载时一并清掉；没装过则静默跳过（幂等）。
# 注：删除 sudoers.d 下的文件不会破坏 sudoers 语法（只有写入才需要 visudo 校验）。
# ------------------------------------------------------------
remove_domain_support() {
    # 这两个是主实例（PHP 时代）的共享文件；旁路实例卸载时不能误删主实例的。
    if [ -n "$INSTANCE" ]; then
        return 0
    fi
    if [ -f "$HUB_DOMAIN_BIN" ]; then
        info "删除多域名助手: $HUB_DOMAIN_BIN"
        rm -f "$HUB_DOMAIN_BIN"
        log "已删除 $HUB_DOMAIN_BIN"
    fi
    if [ -f /etc/sudoers.d/3xui-hub ]; then
        info "删除 sudoers 配置: /etc/sudoers.d/3xui-hub"
        rm -f /etc/sudoers.d/3xui-hub
        log "已删除 /etc/sudoers.d/3xui-hub"
    fi
}

# ------------------------------------------------------------
# 清理 cron 定时任务
# 老版本（Laravel 时代）install.sh 配过 `* * * * * cd ... && php artisan schedule:run` 用于流量同步；
# 新版本 Go 后端内置调度、不再配 cron，这里保留只为老机器卸载时清理残留。
# 只删包含 "3xui-hub" 的行，保留用户其他 cron 任务
# ------------------------------------------------------------
remove_cron() {
    # Go 后端不再配 cron；只有老 PHP 机器（主实例）会残留，旁路实例不要动主实例的 crontab。
    if [ -n "$INSTANCE" ]; then
        return 0
    fi
    info "清理定时任务..."
    # 只删本项目的行：acme.sh 是整机共享工具，其它站点的续期 cron 不能一起删。
    if crontab -l 2>/dev/null | grep -q "3xui-hub"; then
        # 原理：crontab -l 输出当前任务 → grep -v 过滤掉相关行 → 重新写入 crontab
        crontab -l 2>/dev/null | grep -v "3xui-hub" | crontab - 2>/dev/null
        success "已移除 3xui-hub 相关的 cron 任务"
        log "已清理 cron"
    else
        info "未找到相关 cron 任务，跳过"
    fi
}

# ------------------------------------------------------------
# 停止并删除面板服务
# 先于删项目目录执行：服务是 Restart=always，项目目录被删后它不停重启
# 失败、刷满 journal，留下指向空目录的僵尸服务。
# ------------------------------------------------------------
remove_queue_services() {
    info "停止并删除面板服务（systemd: ${SERVICE_NAME}）..."
    systemctl stop "${SERVICE_NAME}.service" 2>/dev/null || true
    systemctl disable "${SERVICE_NAME}.service" 2>/dev/null || true
    systemctl reset-failed "${SERVICE_NAME}.service" 2>/dev/null || true

    if [ -f "$UNIT_FILE" ]; then
        info "删除 systemd unit: $UNIT_FILE"
        rm -f "$UNIT_FILE"
        log "已删除 $UNIT_FILE"
    fi
    if [ -d "$UNIT_DROPIN_DIR" ]; then
        info "删除 systemd drop-in: $UNIT_DROPIN_DIR"
        safe_rm_rf "$UNIT_DROPIN_DIR"
        log "已删除 $UNIT_DROPIN_DIR"
    fi
    rm -f "/etc/systemd/system/multi-user.target.wants/${SERVICE_NAME}.service" 2>/dev/null || true

    # 旧版本（PHP 时代）遗留单元：node-ws / node-ops 队列 worker。
    # 仅主实例清理：这些 unit 没有实例后缀，旁路实例卸载时不能停掉主实例的。
    if [ -z "$INSTANCE" ]; then
        local f unit
        for f in /etc/systemd/system/3xui-hub-*.service /etc/systemd/system/3xui-hub-queue-*@*.service; do
            [ -f "$f" ] || continue
            unit=$(basename "$f" .service)
            systemctl stop "$unit" 2>/dev/null || true
            systemctl disable "$unit" 2>/dev/null || true
            info "删除遗留 systemd unit: $f"
            rm -f "$f"
            rm -f "/etc/systemd/system/multi-user.target.wants/${unit}.service" 2>/dev/null || true
            log "已删除遗留 unit $f"
        done
    fi

    systemctl daemon-reload 2>/dev/null || true
    systemctl reset-failed 2>/dev/null || true
    success "面板服务已清理"
    log "已清理面板服务"
}

# ------------------------------------------------------------
# 删除安装目录（当前布局 + 旧源码树）
#   - <root>（/opt/controlhub）：releases/、current、shared/（.env / assets / storage）
#   - /www/wwwroot/3xui-hub（旧源码树，含 backend、frontend、.git）
# 旁路实例与主实例共用根目录时（同一 /opt/controlhub 下仍有主实例 unit），
# 只删实例级产物，不删共享根，避免把主实例一起带走。
# ------------------------------------------------------------
remove_project() {
    local removed=0
    local shared_root=0

    # 数据库还在（--panel，或 --app/--all 在删库确认处取消）时，APP_KEY 不能跟着
    # 安装根一起消失：库里节点密码/API Key 都用它加密，重装生成新 key 后就解不开了。
    # 保留到备份目录（0700/0600），并在结果里明确告知。
    preserve_env_for_reinstall() {
        local src="$1" dst="$BACKUP_DIR/shared.env"
        [ -f "$src" ] || return 0
        mkdir -p "$BACKUP_DIR" 2>/dev/null || return 0
        chmod 700 "$BACKUP_DIR" 2>/dev/null || true
        if cp -p "$src" "$dst" 2>/dev/null; then
            chmod 600 "$dst" 2>/dev/null || true
            info "保留配置到 $dst（数据库未删，重装需沿用同一 APP_KEY）"
            log "已保留 $src -> $dst"
        fi
    }
    if [ "${DB_DROPPED:-0}" -ne 1 ]; then
        preserve_env_for_reinstall "$ENV_FILE"
        [ "$LEGACY_INSTALL_DIR" != "$ROOT_DIR" ] && preserve_env_for_reinstall "${LEGACY_INSTALL_DIR}/.env"
    fi

    if [ -n "$INSTANCE" ] && [ "$ROOT_DIR" = "$DEFAULT_ROOT_DIR" ] \
        && [ -e /etc/systemd/system/controlhub.service ]; then
        shared_root=1
        warn "检测到主实例 unit 仍在，跳过删除共享安装根 $ROOT_DIR（只清理本实例的服务/配置/命令/备份）"
    fi
    # 更通用的保护：任何其它 controlhub unit 仍存在 → 安装根是共享的，不能整根删除。
    if [ "$shared_root" -eq 0 ] && other_instance_units; then
        shared_root=1
        warn "检测到其它 controlhub 实例仍在使用，跳过删除共享安装根 $ROOT_DIR"
    fi

    if [ "$shared_root" -eq 0 ] && { [ -e "$ROOT_DIR" ] || [ -L "$ROOT_DIR" ]; }; then
        # 只认明确的安装根：目录名必须是 controlhub* / 3xui-hub*，或带 releases+shared 标记。
        # CONTROLHUB_ROOT 被误设成家目录/业务目录时，绝不能 rm -rf 整个目录。
        local base
        base=$(basename "$ROOT_DIR")
        case "$base" in
            controlhub*|3xui-hub*) ;;
            *)
                if [ ! -d "${ROOT_DIR}/releases" ] || [ ! -d "${ROOT_DIR}/shared" ]; then
                    warn "安装根 $ROOT_DIR 不像面板目录（名称/标记均不匹配），拒绝删除"
                    return 0
                fi
                ;;
        esac
        info "删除安装目录: $ROOT_DIR（含 releases/current/shared、.env、storage、assets）"
        if safe_rm_rf "$ROOT_DIR"; then
            log "已删除 $ROOT_DIR"
            removed=1
        fi
    fi

    # 旧源码树只有主实例会有；旁路实例卸载时不能连带删掉主实例的旧目录。
    if [ -z "$INSTANCE" ] && [ "$LEGACY_INSTALL_DIR" != "$ROOT_DIR" ] \
        && { [ -e "$LEGACY_INSTALL_DIR" ] || [ -L "$LEGACY_INSTALL_DIR" ]; }; then
        info "删除旧版安装目录: $LEGACY_INSTALL_DIR（含 .env、backend、frontend、.git）"
        if safe_rm_rf "$LEGACY_INSTALL_DIR"; then
            log "已删除 $LEGACY_INSTALL_DIR"
            removed=1
        fi
    fi

    if [ "$removed" -eq 1 ]; then
        success "安装目录已删除"
    else
        info "安装目录不存在，跳过"
    fi
}

# ------------------------------------------------------------
# 删除数据库（仅 --app / --all 模式）
# 执行 DROP DATABASE，不可恢复，所以单独再问一次 yes
# ------------------------------------------------------------
remove_database() {
    DB_DROPPED=0
    # 先检查 mysql 命令是否存在（--all 模式下 MySQL 可能已被卸载）
    if ! command -v mysql &>/dev/null; then
        warn "mysql 命令不可用，无法删除数据库（如已卸载 MySQL 则无需处理）"
        return 0
    fi

    # 账号名以 .env 的 DB_USERNAME 为准（install.sh 会沿用已存在的非 root 账号）；
    # 只允许安全字符，避免 .env 被篡改后拼进 SQL。
    local db_user="$DB_NAME"
    if [ -f "$ENV_FILE" ]; then
        local env_user
        env_user=$(grep -E '^DB_USERNAME=' "$ENV_FILE" 2>/dev/null | tail -1 | cut -d= -f2- | tr -d '"' | xargs)
        case "$env_user" in
            ""|root|*[!A-Za-z0-9_-]*) ;;
            *) db_user="$env_user" ;;
        esac
    fi

    drop_db_account() {
        local u="$1"
        local host
        for host in 127.0.0.1 localhost '%'; do
            mysql -u root -e "DROP USER IF EXISTS '${u}'@'${host}';" 2>/dev/null || true
        done
        log "已删除数据库账号 ${u}@127.0.0.1 / localhost / %"
    }

    # 检查数据库是否存在，不存在就跳过 DROP（避免无意义提示），但账号仍要清理。
    if ! mysql -u root -e "USE \`$DB_NAME\`" 2>/dev/null; then
        info "数据库 $DB_NAME 不存在，跳过"
        drop_db_account "$db_user"
        return 0
    fi

    # 二次确认：DROP DATABASE 是高危操作
    warn "即将删除数据库: $DB_NAME（此操作不可恢复！）"
    read -r -p "确认删除数据库 $DB_NAME？输入 yes 继续: " CONFIRM
    if [ "$CONFIRM" = "yes" ]; then
        mysql -u root -e "DROP DATABASE IF EXISTS \`$DB_NAME\`;" 2>/dev/null
        success "数据库 $DB_NAME 已删除"
        log "已删除数据库 $DB_NAME"
        drop_db_account "$db_user"
        DB_DROPPED=1
    else
        warn "已取消删除数据库，保留 $DB_NAME"
    fi
}

# ------------------------------------------------------------
# 卸载 Nginx（仅 --all 模式）
# ⚠️ 警告：会删除整个 Nginx，影响服务器上所有网站
# 如果这台机器还跑着别的站，强烈建议用 --panel 或 --app 模式
# ------------------------------------------------------------
remove_nginx() {
    if ! command -v nginx &>/dev/null; then
        info "Nginx 未安装，跳过"
        return 0
    fi

    # 高危操作，单独确认
    warn "即将卸载 Nginx（会影响所有托管在该服务器上的网站）"
    read -r -p "确认卸载 Nginx？输入 yes 继续: " CONFIRM
    if [ "$CONFIRM" != "yes" ]; then
        warn "已取消卸载 Nginx"
        return 0
    fi

    # 先停服务再卸载，避免文件占用
    info "停止并禁用 Nginx..."
    systemctl stop nginx 2>/dev/null || true
    systemctl disable nginx 2>/dev/null || true

    info "卸载 Nginx..."
    case "$PKG_MANAGER" in
        apt)
            # purge nginx 全家桶：nginx（元包）、nginx-common（公共文件）、nginx-full（完整版）
            DEBIAN_FRONTEND=noninteractive apt-get purge -y nginx nginx-common nginx-full 2>&1 | tee -a "$LOG_FILE"
            apt-get autoremove -y 2>&1 | tee -a "$LOG_FILE" >/dev/null
            ;;
        yum)
            yum remove -y nginx 2>&1 | tee -a "$LOG_FILE"
            ;;
    esac

    # 清理 /etc/nginx 配置目录（purge 后可能仍有残留）
    rm -rf /etc/nginx 2>/dev/null
    success "Nginx 已卸载"
    log "Nginx 卸载完成"
}

# ------------------------------------------------------------
# 卸载 MySQL/MariaDB（仅 --all 模式）
# ⚠️ 警告：会删除所有数据库文件，不可恢复
# 自动识别是 MySQL 还是 MariaDB，分别 purge
# ------------------------------------------------------------
remove_mysql() {
    detect_mysql_service
    if [ -z "$MYSQL_SERVICE" ]; then
        info "未检测到 MySQL/MariaDB 服务，跳过"
        return 0
    fi

    # 最高危操作，双重警告
    warn "即将卸载 $MYSQL_SERVICE（所有数据库将丢失！）"
    warn "如有重要数据，请先用面板导出备份再执行此操作"
    read -r -p "确认卸载 $MYSQL_SERVICE？输入 yes 继续: " CONFIRM
    if [ "$CONFIRM" != "yes" ]; then
        warn "已取消卸载 $MYSQL_SERVICE"
        return 0
    fi

    info "停止并禁用 $MYSQL_SERVICE..."
    systemctl stop "$MYSQL_SERVICE" 2>/dev/null || true
    systemctl disable "$MYSQL_SERVICE" 2>/dev/null || true

    info "卸载 $MYSQL_SERVICE..."
    case "$PKG_MANAGER" in
        apt)
            # 区分 MySQL 和 MariaDB，包名不同
            # install.sh 现在会 fallback 到 mariadb-server，两种都要处理
            if dpkg -l 2>/dev/null | grep -qE '^ii  mysql-server'; then
                # MySQL 路线：purge server + client + common + core
                DEBIAN_FRONTEND=noninteractive apt-get purge -y \
                    mysql-server mysql-server-* mysql-client mysql-client-* \
                    mysql-common mysql-server-core-* 2>&1 | tee -a "$LOG_FILE"
            elif dpkg -l 2>/dev/null | grep -qE '^ii  mariadb-server'; then
                # MariaDB 路线：包名前缀换成 mariadb
                DEBIAN_FRONTEND=noninteractive apt-get purge -y \
                    mariadb-server mariadb-server-* mariadb-client mariadb-client-* \
                    mariadb-common 2>&1 | tee -a "$LOG_FILE"
            fi
            apt-get autoremove -y 2>&1 | tee -a "$LOG_FILE" >/dev/null
            ;;
        yum)
            # CentOS 先试 MySQL，失败再试 MariaDB
            yum remove -y mysql-server mysql mysql-server mysql-devel 2>/dev/null || \
            yum remove -y mariadb-server mariadb mariadb-devel 2>/dev/null || true
            ;;
    esac

    # 清理数据目录和配置（purge 不会删 /var/lib 下的实际数据文件）
    rm -rf /var/lib/mysql 2>/dev/null          # 数据库数据文件
    rm -rf /etc/mysql 2>/dev/null              # 配置目录
    rm -rf /etc/my.cnf 2>/dev/null             # 老版配置文件
    rm -rf /var/log/mysql 2>/dev/null          # 日志
    rm -rf /var/log/mariadb 2>/dev/null        # MariaDB 日志

    # install.sh 可能装过 mysql-apt-config 包（添加 MySQL 官方源用的），一并清掉
    case "$PKG_MANAGER" in
        apt)
            if dpkg -l 2>/dev/null | grep -q 'mysql-apt-config'; then
                DEBIAN_FRONTEND=noninteractive apt-get purge -y mysql-apt-config 2>&1 | tee -a "$LOG_FILE"
            fi
            ;;
    esac

    success "$MYSQL_SERVICE 已卸载"
    log "MySQL/MariaDB 卸载完成"
}

# ------------------------------------------------------------
# 卸载 Redis（仅 --all，且仅当 install.sh 记录为「本脚本安装」）
# ------------------------------------------------------------
remove_redis() {
    if ! command -v redis-server &>/dev/null; then
        info "Redis 未安装，跳过"
        return 0
    fi
    warn "即将卸载 Redis（install.sh 安装的那一份）"
    read -r -p "确认卸载 Redis？输入 yes 继续: " CONFIRM
    if [ "$CONFIRM" != "yes" ]; then
        warn "已取消卸载 Redis"
        return 0
    fi
    systemctl stop redis-server 2>/dev/null || systemctl stop redis 2>/dev/null || true
    systemctl disable redis-server 2>/dev/null || systemctl disable redis 2>/dev/null || true
    case "$PKG_MANAGER" in
        apt)
            DEBIAN_FRONTEND=noninteractive apt-get purge -y redis-server 2>&1 | tee -a "$LOG_FILE" || true
            ;;
        yum)
            yum remove -y redis 2>&1 | tee -a "$LOG_FILE" || true
            ;;
    esac
    rm -rf /var/lib/redis /etc/redis /var/log/redis 2>/dev/null
    success "Redis 已卸载"
    log "Redis 卸载完成"
}

# ------------------------------------------------------------
# 清理临时文件
# 删掉安装/升级/调试过程中产生的临时文件，保持系统整洁
# ------------------------------------------------------------
cleanup_tmp() {
    info "清理临时文件..."
    # node-ops 实例覆盖文件（旧 PHP 版 install.sh / 3hub 读它决定开几个 worker）：面板卸载后不再有意义。
    # 先删文件，目录为空（不只剩别的东西）时一并删掉 /etc/3xui-hub。
    if [ -z "$INSTANCE" ]; then
        rm -f /etc/3xui-hub/node-queue-instances 2>/dev/null
        rmdir /etc/3xui-hub 2>/dev/null || true
        rm -f "$INSTALL_LOG" /tmp/3xui-hub-install.log 2>/dev/null   # 安装日志
    fi
    rm -f /tmp/test1.sql /tmp/test2.sql 2>/dev/null          # 调试时手动跑 mysqldump 留下的
    rm -f /tmp/mysql-apt-config*.deb 2>/dev/null             # MySQL APT 配置包残留
    # 升级过程临时包 / 校验文件 / 阶段脚本（正常流程会自删，异常退出会残留）
    rm -f /tmp/controlhub-bundle.*.tar.gz /tmp/.controlhub-checksums.* /tmp/.3hub.stage.* 2>/dev/null

    # ACME 挑战目录：install.sh 创建，仅当已空（没有其它站点共用）时才删
    if [ -z "$INSTANCE" ]; then
        rmdir "${ACME_WEBROOT}/.well-known/acme-challenge" 2>/dev/null || true
        rmdir "${ACME_WEBROOT}/.well-known" 2>/dev/null || true
        rmdir "$ACME_WEBROOT" 2>/dev/null || true
    fi

    # 清理 mysqldump 残留的 nul 文件
    # 历史版本 BackupController.php 用了 Windows 语法 `2>nul`，在 Linux 上会创建名为 "nul" 的文件
    # 已在新版本修复，这里清理历史残留
    if [ -z "$INSTANCE" ]; then
        find /www/wwwroot -maxdepth 4 -name 'nul' -type f -delete 2>/dev/null || true
    fi
    log "已清理临时文件"
}

# ------------------------------------------------------------
# 交互模式：选择卸载模式
# 当用户不带参数运行脚本时调用，弹出菜单让用户选择
# ------------------------------------------------------------
choose_mode() {
    echo ""
    echo -e "${CYAN}请选择卸载模式：${NC}"
    # 用不同颜色区分危险等级：绿=安全，黄=中等，红=危险
    echo -e "  ${GREEN}1)${NC} 仅卸载面板         （删除面板文件/配置/密钥，保留 Nginx/MySQL + 数据库）"
    echo -e "  ${YELLOW}2)${NC} 卸载面板 + 数据库   （保留 Nginx/MySQL 运行环境）"
    echo -e "  ${RED}3)${NC} 完全卸载             （面板 + 数据库 + Nginx/MySQL 全删）"
    echo -e "  ${BLUE}0)${NC} 退出"
    echo ""
    read -r -p "请输入选项 [1/2/3/0]: " CHOICE

    case "$CHOICE" in
        1) MODE="panel" ;;
        2) MODE="app"   ;;
        3) MODE="all"   ;;
        0) echo "已取消"; exit 0 ;;
        *) error "无效选项"; exit 1 ;;
    esac
}

# ------------------------------------------------------------
# 执行卸载主流程
# 按模式调用对应的清理函数，顺序经过设计：
#   1. 先停服务（释放文件占用）
#   2. 删面板 secrets（ACME 私钥 / 面板证书；备份在数据库删除成功后再清）
#   3. 删配置（Nginx conf、3hub 命令、cron）
#   4. 删安装目录（当前布局 /opt/controlhub + 旧源码树）
#   5. 按模式决定是否删数据库
#   6. 按模式决定是否删运行环境
#   7. 最后清理临时文件
# ------------------------------------------------------------
do_uninstall() {
    echo ""
    echo -e "${BLUE}============================================================${NC}"
    echo -e "${BLUE}  开始卸载（模式: $MODE）${NC}"
    echo -e "${BLUE}============================================================${NC}"
    echo ""

    # === 所有模式都执行的基础清理 ===
    remove_queue_services # 1. 停并删面板服务（先于删目录，避免僵尸服务）
    remove_secrets        # 2. 删 ACME 私钥 / 面板证书（先于删 conf 与 .env；备份在删库成功后清）
    remove_nginx_conf     # 3. 删 Nginx 站点配置 + reload
    remove_hub_bin        # 4. 删 3hub 命令（主实例 /usr/local/bin，旁路 <root>/bin）
    remove_domain_support # 5. 删多域名助手（3hub-domain + sudoers，仅主实例）
    remove_cron           # 6. 清理 cron 定时任务（仅主实例/老机器）

    # === --app / --all：先删数据库，成功后才删备份 ===
    if [ "$MODE" = "app" ] || [ "$MODE" = "all" ]; then
        remove_database
        if [ "${DB_DROPPED:-0}" -eq 1 ]; then
            remove_backups
        else
            warn "数据库未删除，保留备份目录 $BACKUP_DIR（避免丢失唯一整库副本）"
        fi
    else
        info "保留数据库 $DB_NAME 与备份目录 $BACKUP_DIR（模式: $MODE）"
    fi

    remove_project        # 7. 删安装目录（/opt/controlhub + 旧源码树，含 shared/.env）

    # === --all：只删「本脚本安装的」运行环境 ===
    if [ "$MODE" = "all" ]; then
        if [ -n "$INSTANCE" ] || other_instance_units; then
            warn "旁路/多实例环境不删除 Nginx/MySQL/Redis（整机共享）；如需清理请停掉其它实例后用主实例执行"
        else
            if runtime_was_installed nginx; then
                remove_nginx       # Nginx 本体 + 配置目录
            else
                warn "Nginx 不是本脚本安装的（无安装标记），保留；如需清理请手动处理"
            fi
            if runtime_was_installed mysql; then
                remove_mysql       # MySQL/MariaDB + 数据目录
            else
                warn "MySQL/MariaDB 不是本脚本安装的（无安装标记），保留；如需清理请手动处理"
            fi
            if runtime_was_installed redis; then
                remove_redis
            fi
        fi
    else
        info "保留运行环境（模式: $MODE）"
    fi

    # === 清理临时文件 ===
    cleanup_tmp
}

# ------------------------------------------------------------
# 显示最终卸载结果
# 告诉用户删了什么、留了什么、日志在哪
# ------------------------------------------------------------
show_result() {
    echo ""
    echo -e "${GREEN}============================================================${NC}"
    echo -e "${GREEN}  卸载完成！${NC}"
    echo -e "${GREEN}============================================================${NC}"
    echo ""
    echo -e "  卸载模式: ${BLUE}$MODE${NC}"
    echo ""
    # 按模式分别列出已删除/已保留的内容，让用户一目了然
    case "$MODE" in
        panel)
            echo -e "  ${GREEN}已删除：${NC}安装目录（releases/current/shared，含 .env）、面板服务、Nginx 配置、3hub 命令、cron 任务、面板证书私钥"
            echo -e "  ${YELLOW}已保留：${NC}Nginx、MySQL/MariaDB、数据库 $DB_NAME、备份目录 $BACKUP_DIR（含上一份 shared/.env）"
            ;;
        app)
            echo -e "  ${GREEN}已删除：${NC}安装目录（releases/current/shared，含 .env）、面板服务、Nginx 配置、3hub 命令、cron 任务、数据库备份、面板证书私钥、数据库 $DB_NAME"
            echo -e "  ${YELLOW}已保留：${NC}Nginx、MySQL/MariaDB（运行环境）"
            ;;
        all)
            echo -e "  ${GREEN}已删除：${NC}安装目录、数据库、Nginx、MySQL/MariaDB、面板证书/数据库备份、ACME 账户私钥"
            echo -e "  ${RED}服务器已恢复到安装前状态${NC}"
            ;;
    esac
    echo ""
    echo -e "  卸载日志: ${BLUE}$LOG_FILE${NC}"
    echo -e "  查看命令: ${YELLOW}cat $LOG_FILE${NC}"
    echo ""
    echo -e "${GREEN}============================================================${NC}"
}

# ------------------------------------------------------------
# 命令行参数解析
# 支持 --panel / --app / --all / -h / --help
# 不带参数则返回，由主流程进入交互模式
# ------------------------------------------------------------
parse_args() {
    while [ $# -gt 0 ]; do
        case "$1" in
            --panel) MODE="panel" ;;   # 仅卸载面板
            --app)   MODE="app"   ;;   # 卸载面板+数据库
            --all)   MODE="all"   ;;   # 完全卸载
            -h|--help)
                # 帮助信息
                echo "用法: bash uninstall.sh [--panel|--app|--all]"
                echo ""
                echo "  --panel  仅卸载面板（保留 Nginx/MySQL 与数据库）"
                echo "  --app    卸载面板+数据库（保留运行环境）"
                echo "  --all    完全卸载（面板+数据库+Nginx/MySQL/证书）"
                echo "  无参数    进入交互模式"
                exit 0
                ;;
            *)
                error "未知参数: $1"
                exit 1
                ;;
        esac
        shift  # 处理下一个参数
    done
}

# ------------------------------------------------------------
# 主流程入口
# 顺序：检查root → 初始化日志 → 检测系统 → 解析参数/交互选择
#       → 二次确认 → 执行卸载 → 显示结果
# ------------------------------------------------------------
main() {
    # ASCII Art 横幅（UNINSTALL 字样）
    echo -e "${BLUE}"
    echo "  _   _   _   ___ _   _   ____   ___  _   _ ___ ____  "
    echo " | | | | | | | __| | | | / ___| / _ \\| | | |_ _|  _ \\ "
    echo " | |_| | | | | _|| |_| | \\___ \\| | | | | | || || |_) |"
    echo "  \\___/  |_| |___|\\___/  |___/ |_| |_| |_| |___|  __/ "
    echo "                                                |_|    "
    echo -e "${NC}"
    echo "  3x-ui 订阅管理中枢 · 一键卸载脚本"
    echo ""

    # 卸载操作需要 root 权限（rm 系统目录、systemctl、apt/yum 都要 root）
    if [ "$(id -u)" -ne 0 ]; then
        error "请使用 root 用户运行此脚本 (sudo bash uninstall.sh)"
        exit 1
    fi

    log_init       # 初始化日志文件
    detect_os      # 检测系统包管理器

    # 解析命令行参数；无参数则进入交互模式
    parse_args "$@"
    if [ -z "$MODE" ]; then
        choose_mode
    fi

    # 执行前的最终二次确认，列出将要执行的操作让用户确认
    echo ""
    warn "卸载模式: $MODE"
    info "安装根目录: ${ROOT_DIR}${INSTANCE:+（实例 ${INSTANCE}）}"
    case "$MODE" in
        panel) echo "将删除安装目录（含 shared/.env）、面板服务、Nginx 配置、3hub 命令、cron 任务、面板证书私钥（保留 Nginx/MySQL 环境、数据库与备份目录）" ;;
        app)   echo "将删除安装目录（含 shared/.env）、面板服务、Nginx 配置、3hub 命令、cron 任务、数据库备份、面板证书私钥、数据库 $DB_NAME（保留运行环境）" ;;
        all)   echo -e "${RED}将删除安装目录、数据库、Nginx、MySQL/MariaDB、面板证书、数据库备份、ACME 账户私钥（仅清理本脚本安装的运行环境）${NC}" ;;
    esac
    echo ""
    read -r -p "确认执行？输入 yes 继续，其他取消: " FINAL_CONFIRM
    if [ "$FINAL_CONFIRM" != "yes" ]; then
        echo "已取消卸载"
        exit 0
    fi

    # 正式执行卸载
    do_uninstall
    show_result

    log "卸载完成，模式: $MODE"
}

# 调用 main，把所有命令行参数透传过去
main "$@"
