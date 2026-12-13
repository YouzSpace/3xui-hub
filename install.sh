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

# ── 部署布局 ────────────────────────────────────────────────────────────────
# 全新安装不再 clone 源码：从 Release 下载 controlhub-<ver>-linux-<arch>.tar.gz，
# 解压到 releases/<ver>/，current 指向它；.env / assets / storage 放 shared/，
# 升级只换链接，运行时数据（节点资产、geo、日志）不跟着版本目录走。
#
#   /opt/controlhub/releases/<ver>/  解压产物（controlhub-server、3hub、schema/、assets/）
#   /opt/controlhub/current          -> releases/<ver>
#   /opt/controlhub/shared/.env
#   /opt/controlhub/shared/assets/   manifest / 节点脚本 / geo / node-bin
#   /opt/controlhub/shared/storage/
#
# 可调项一律走环境变量（不写死）：
#   CONTROLHUB_ROOT         安装根目录，默认 /opt/controlhub
#   CONTROLHUB_INSTANCE     多实例后缀（旁路/测试部署），空 = 主实例
#   CONTROLHUB_VERSION      指定版本，空 = 跟随 GitHub releases/latest
#   CONTROLHUB_BUNDLE_URL   安装包直链（离线/自建镜像），空 = GitHub + 镜像站
#   CONTROLHUB_CHECKSUMS_URL 校验文件直链，空 = 与安装包同一个 tag
#   CONTROLHUB_ALLOW_UNVERIFIED 1 = 允许在校验文件缺失时继续（仅离线/自建镜像调试；生产禁止）
#   CONTROLHUB_NGINX        1 = 写 nginx 站点，0 = 跳过；主实例默认 1，旁路实例默认 0
#   PANEL_DOMAIN            覆盖 nginx server_name，空 = 自动探测公网 IP
#   PANEL_TLS_CERT          已有证书的 fullchain.pem 路径；与 PANEL_TLS_KEY 同时给 = 直接启用 HTTPS
#   PANEL_TLS_KEY           已有证书的私钥路径
#   REQUIRE_HTTPS           1 = 没有 TLS 时直接中止安装（生产环境建议开启）
#   HUB_BIN_DIR             3hub 安装目录，空 = 主实例 /usr/local/bin、旁路实例 <root>/bin
ROOT_DIR="${CONTROLHUB_ROOT:-/opt/controlhub}"
INSTANCE="${CONTROLHUB_INSTANCE:-}"
RELEASES_DIR="${ROOT_DIR}/releases"
CURRENT_LINK="${ROOT_DIR}/current"
SHARED_DIR="${ROOT_DIR}/shared"
ENV_FILE="${SHARED_DIR}/.env"
ASSET_DIR="${SHARED_DIR}/assets"
STORAGE_DIR="${SHARED_DIR}/storage"
# 非主实例的 systemd / 数据库 / nginx / 备份 / 日志名都带后缀，避免与主实例串台
SERVICE_NAME="controlhub${INSTANCE:+-${INSTANCE}}"
UNIT_FILE="/etc/systemd/system/${SERVICE_NAME}.service"
DB_NAME="controlhub${INSTANCE:+_${INSTANCE}}"
DB_USER="controlhub${INSTANCE:+_${INSTANCE}}"
NGINX_CONF_NAME="3xui-hub${INSTANCE:+-${INSTANCE}}.conf"
# 数据库备份目录：与 Go 调度器的 BACKUP_DIR 一致（unit 里显式传入，见 setup_go_service）
BACKUP_DIR="/var/backups/3xui-hub${INSTANCE:+-${INSTANCE}}"
# 安装日志走 mktemp：固定路径在 /tmp 可被抢占/软链劫持。保留 3xui-hub*-install*.log
# 形状（随机段在扩展名前），错误报告与卸载脚本都按这个 glob 找它。
LOG_FILE="$(mktemp "/tmp/3xui-hub${INSTANCE:+-${INSTANCE}}-install.XXXXXX.log")"
# 主实例装 /usr/local/bin；旁路实例装在自己的 bin 目录，不覆盖主实例的命令
if [ -n "$INSTANCE" ]; then
    HUB_BIN_DIR="${HUB_BIN_DIR:-${ROOT_DIR}/bin}"
else
    HUB_BIN_DIR="${HUB_BIN_DIR:-/usr/local/bin}"
fi
# FROM_SOURCE=1 时的源码目录（本脚本不再 clone；源码由用户自行放到这里）
FROM_SOURCE_DIR="${FROM_SOURCE_DIR:-${ROOT_DIR}/src}"
# 旁路实例默认不写 nginx：同机已有主站，多出一份 server_name 会让请求串台。
# 需要时显式 CONTROLHUB_NGINX=1 + PANEL_DOMAIN=<独立域名>。
if [ -n "$INSTANCE" ]; then
    NGINX_ENABLED="${CONTROLHUB_NGINX:-0}"
else
    NGINX_ENABLED="${CONTROLHUB_NGINX:-1}"
fi
VERSION="1.0.0"
# nginx 环境（detect_nginx_env 填充）：bt | standard
NGINX_ENV_TYPE=""
NGINX_CONF_DIR=""
# 面板监听端口（resolve_listen_port 填充）：.env / systemd unit / nginx upstream 三处都按它生成
PANEL_PORT=""
# 是否启用 HTTPS：PANEL_TLS_CERT/KEY 同时给出时置 true；否则走 HTTP 引导。
# 旧版这个变量从未赋值，导致 443 模板是死代码、全新安装固定明文。
SSL_ENABLED="${SSL_ENABLED:-false}"
# 初始管理员随机口令（set_initial_admin_password 填充；只在本次安装输出一次）
ADMIN_INITIAL_PASS=""
ADMIN_PASSWORD_KEPT=""
# ACME HTTP-01 挑战目录：全机统一标准 = /var/www/acme。
# 与 3hub 的 ACME_WEBROOT、面板内 domainops 的 webroot 一致；签发（lego --webroot）
# 与续期（面板启动的 lego 续期任务）必须同一目录，否则挑战文件落错地方 → 续期静默失败。
# 不用 frontend/dist：那是前端产物目录，会被构建/更新清空。
ACME_WEBROOT="/var/www/acme"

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
    local unit="${1:-$UNIT_FILE}"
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
    local unit="${1:-$UNIT_FILE}"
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
# 记录「本次安装脚本自己装上的」运行环境，供卸载 --all 判断是否该 purge。
# 安装前机器上已有 Nginx/MySQL/Redis 时不写记录 —— 卸载不能把别站的运行环境带走。
mark_runtime_installed() {
    local f=/etc/3xui-hub/runtime-installed
    mkdir -p "$(dirname "$f")" 2>/dev/null || true
    touch "$f" 2>/dev/null || true
    grep -qx "$1" "$f" 2>/dev/null || printf '%s\n' "$1" >> "$f"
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
    command -v nginx >/dev/null 2>&1 && mark_runtime_installed nginx

    systemctl enable nginx
    systemctl start nginx

    success "Nginx 安装完成"
}

# 安装 Go 工具链（源码编译路径用，需与 server/go.mod 的 go 指令对齐，
# 否则老机器上的旧 toolchain 会直接报 needs go >= 1.26.12）。优先国内镜像，失败退回官方。
GO_VERSION="1.26.12"

# 比较两个 Go 版本号：$1 >= $2 返回 0，否则返回 1。纯函数，不读任何环境。
# 入参允许带前导 v（go version 输出或手写都行），缺位的段不补（1.26 与 1.26.12 比较时
# 短的一方按 0 补齐，即 1.26.0 < 1.26.12）。非数字段一律视为 0，避免旧格式输出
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
    # 就跳过，否则 go.mod 要求 1.26.12、机器上是旧版本，编译必然失败。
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
    # 官方 sha256（go.dev/dl 的 .sha256 文件）。镜像站只做加速，校验锚必须来自官方。
    # 升级 GO_VERSION 时必须同步更新这里，否则安装会 fail-closed。
    local GO_SHA
    case "$GO_ARCH" in
        amd64) GO_SHA="625e6b3f7170876645a980a9c5813c1bba8b3182ba2d06f002b8dcbb599b9f1f" ;;
        arm64) GO_SHA="f9d17b1a3568a74cf5ff519f43de64dd6b90460fb0fc875324b3df8aba991428" ;;
        *) error_exit "不支持的 Go 架构: $GO_ARCH" ;;
    esac
    local GO_URLS=(
        "https://mirrors.aliyun.com/golang/${GO_TAR}"
        "https://golang.google.cn/dl/${GO_TAR}"
        "https://go.dev/dl/${GO_TAR}"
    )

    local downloaded="" go_pkg
    go_pkg="$(mktemp "/tmp/${GO_TAR}.XXXXXX")"
    for url in "${GO_URLS[@]}"; do
        info "下载 $url"
        if curl --proto '=https,http' --proto-redir '=https' -fL --connect-timeout 15 --max-time 300 -o "$go_pkg" "$url" 2>&1 | tee -a "$LOG_FILE"; then
            # PIPESTATUS 兜底：管道里 tee 恒 0，直接 if 会吞掉 curl 的下载失败 → fallback 失效
            if [ "${PIPESTATUS[0]}" -eq 0 ]; then
                downloaded="$go_pkg"
                break
            fi
        fi
        warn "下载失败，尝试下一个镜像..."
    done

    if [ -z "$downloaded" ]; then
        error_exit "Go 下载失败（已尝试所有镜像）"
    fi

    local GO_ACTUAL
    GO_ACTUAL=$(sha256sum "$downloaded" 2>/dev/null | awk '{print $1}')
    if [ "$GO_ACTUAL" != "$GO_SHA" ]; then
        rm -f "$downloaded"
        error_exit "Go 安装包 sha256 校验失败（期望 ${GO_SHA}，实际 ${GO_ACTUAL:-空}），已中止"
    fi
    info "Go 安装包 sha256 校验通过"

    rm -rf /usr/local/go
    tar -C /usr/local -xzf "$downloaded"
    export PATH="/usr/local/go/bin:$PATH"
    rm -f "$downloaded"

    success "Go 安装完成: $(go version)"
}

# 编译 Go 后端（静态链接，无 CGO 依赖）—— 仅 --from-source 源码编译路径使用
# 前端构建需要 Node（>= 20.12：vite 依赖 node:util 的 styleText）。
#
# 为什么必须有这一步：前端产物 server/internal/web/dist/* 是 gitignore 的（不入 Git），
# 只在 CI 发布前用 npm run build 现做、再 go build -tags=embed 打进去。源码编译安装
# 如果不构建前端就直接 go build（不带 -tags=embed），编出来的二进制里没有网页，
# 装完服务能起、/api/ping 也通，但浏览器打开全是 404 —— 装出了一个「没有界面」的面板。
#
# 为什么不用发行版仓库：Debian 12 的 nodejs 是 18.x，构建直接报
# 「node:util does not provide an export named 'styleText'」，所以装官方 LTS 二进制，
# 与 install_go 同一思路（不依赖发行版版本）。
ensure_node() {
    local NEED=20
    if command -v node &>/dev/null; then
        local v
        v=$(node -v 2>/dev/null | sed 's/^v//' | cut -d. -f1)
        if [ "${v:-0}" -ge "$NEED" ] 2>/dev/null; then
            success "Node.js 已安装 ($(node -v 2>/dev/null))"
            return 0
        fi
        warn "Node.js 版本过低（$(node -v 2>/dev/null)，构建前端需 >= v${NEED}），改装官方 LTS"
    fi

    local NV="20.19.0"
    local NARCH
    case "$(uname -m)" in
        x86_64|amd64) NARCH="linux-x64" ;;
        aarch64|arm64) NARCH="linux-arm64" ;;
        *) error_exit "不支持的架构: $(uname -m)" ;;
    esac
    local PKG="node-v${NV}-${NARCH}.tar.xz"
    # 官方 SHASUMS256.txt（nodejs.org/dist）里的 sha256。镜像站只做加速，校验锚来自官方。
    # 升级 NV 时必须同步更新这里，否则安装会 fail-closed。
    local NODE_SHA
    case "$NARCH" in
        linux-x64) NODE_SHA="b4e336584d62abefad31baecff7af167268be9bb7dd11f1297112e6eed3ca0d5" ;;
        linux-arm64) NODE_SHA="dbe339e55eb393955a213e6b872066880bb9feceaa494f4d44c7aac205ec2ab9" ;;
        *) error_exit "不支持的 Node 架构: $NARCH" ;;
    esac
    local URLS=(
        "https://npmmirror.com/mirrors/node/v${NV}/${PKG}"
        "https://nodejs.org/dist/v${NV}/${PKG}"
    )
    local TMPN
    TMPN="$(mktemp "/tmp/${PKG}.XXXXXX")"
    local got=""
    for u in "${URLS[@]}"; do
        info "下载 $u"
        if curl --proto '=https,http' --proto-redir '=https' -fL --connect-timeout 15 --max-time 300 -o "$TMPN" "$u" 2>&1 | tee -a "$LOG_FILE"; then
            if [ "${PIPESTATUS[0]}" -eq 0 ]; then got="ok"; break; fi
        fi
        warn "下载失败，尝试下一个..."
    done
    [ -n "$got" ] || error_exit "Node.js 下载失败（源码编译必须构建前端；也可改用预编译二进制安装）"

    local NODE_ACTUAL
    NODE_ACTUAL=$(sha256sum "$TMPN" 2>/dev/null | awk '{print $1}')
    if [ "$NODE_ACTUAL" != "$NODE_SHA" ]; then
        rm -f "$TMPN"
        error_exit "Node.js 安装包 sha256 校验失败（期望 ${NODE_SHA}，实际 ${NODE_ACTUAL:-空}），已中止"
    fi
    info "Node.js 安装包 sha256 校验通过"

    mkdir -p /usr/local/lib/nodejs
    tar -xJf "$TMPN" -C /usr/local/lib/nodejs || error_exit "Node.js 解压失败"
    local NDIR="/usr/local/lib/nodejs/node-v${NV}-${NARCH}"
    local b
    for b in node npm npx; do
        ln -sf "${NDIR}/bin/${b}" "/usr/local/bin/${b}"
    done
    hash -r 2>/dev/null || true
    command -v npm &>/dev/null || error_exit "Node.js 安装后仍找不到 npm"
    success "Node.js 就绪 ($(node -v 2>/dev/null))"
}

build_go() {
    info "编译 Go 后端（源码目录 ${FROM_SOURCE_DIR}）..."

    # 本次全新安装的产物走 Release 整包，源码编译只服务 <root>/src 里的源码树。
    # 先解一份安装包垫底（schema/、3hub、assets/ 的来源），再把编出来的二进制覆盖进去：
    # current 永远指向完整的 release 目录，不会出现「有二进制没 schema」的半成品。
    local SRC="$FROM_SOURCE_DIR"

    # 前端产物缺失 → 现场构建（产物不入 Git，见 ensure_node 的注释）
    if [ ! -f "$SRC/server/internal/web/dist/index.html" ]; then
        ensure_node
        info "构建前端（产物将被打进二进制）..."
        # 供应链收紧：NPM_IGNORE_SCRIPTS=1 时不跑依赖包的 pre/postinstall 生命周期脚本
        local npm_ci=(npm ci --no-audit --no-fund)
        local npm_install=(npm install --no-audit --no-fund)
        if [ "${NPM_IGNORE_SCRIPTS:-0}" = "1" ]; then
            npm_ci+=(--ignore-scripts)
            npm_install+=(--ignore-scripts)
        fi
        ( cd "$SRC/frontend" && "${npm_ci[@]}" >>"$LOG_FILE" 2>&1 ) \
            || ( cd "$SRC/frontend" && "${npm_install[@]}" >>"$LOG_FILE" 2>&1 ) \
            || error_exit "前端依赖安装失败"
        ( cd "$SRC/frontend" && npm run build >>"$LOG_FILE" 2>&1 ) \
            || error_exit "前端构建失败"
        [ -f "$SRC/server/internal/web/dist/index.html" ] \
            || error_exit "前端构建完成但产物仍缺失（检查 frontend/vite.config.* 的 outDir）"
    fi
    # 用 PATH 上的 go：install_go 校验的就是它（可能是 /usr/local/go，也可能是机器上
    # 已有的达标版本）。写死 /usr/local/go/bin/go 会绕过校验，PATH 上版本够新而
    # /usr/local/go 是旧版时，编译照样报 requires go >= 1.26.12。
    # -tags=embed：把上面构建好的前端产物打进二进制（缺这个 tag 就是「没有界面」的面板）
    ( cd "$SRC/server" && CGO_ENABLED=0 go build -tags=embed -o "${CURRENT_LINK}/controlhub-server" ./cmd/server ) \
        2>&1 | tee -a "$LOG_FILE"
    [ "${PIPESTATUS[0]}" -eq 0 ] || error_exit "Go 编译失败"
    success "Go 后端编译完成"
}

# 获取 Go 后端：默认用安装包里预编译的 controlhub-server（见 deploy_project）；
# FROM_SOURCE=1 仅为专业用户保留 —— 服务器上没有源码，只能 <root>/src 存在时才编译。
fetch_backend_binary() {
    if [ "${FROM_SOURCE:-0}" = "1" ]; then
        [ -f "${FROM_SOURCE_DIR}/server/go.mod" ] \
            || error_exit "FROM_SOURCE=1 需要源码目录（${FROM_SOURCE_DIR}/server/go.mod），本轮安装不含源码"
        install_go
        build_go
    fi
}

# 写 systemd 服务并启动 Go 后端（单进程：HTTP + scheduler + WS 内置）
#
# 路径全部用绝对路径注入 env，不依赖工作目录（B 任务已把 Manifest() 改成优先读
# NODE_ASSET_ROOT）：version 目录可随时被 current 切走，运行时数据只认 shared/。
setup_go_service() {
    info "配置 Go 后端服务..."
    # 旁路实例标记：3hub 被用户直接调用（<root>/bin/3hub update）时没有
    # CONTROLHUB_INSTANCE 环境变量，靠这个文件恢复实例名 —— 否则 update 会把
    # systemd unit 写到主实例的 controlhub.service 上（2026-12 踩过：测试实例
    # 覆盖主实例 unit，面板连到空库）。
    if [ -n "$INSTANCE" ]; then
        mkdir -p "$SHARED_DIR"
        printf '%s\n' "$INSTANCE" > "${SHARED_DIR}/.instance"
    fi
    cat > "$UNIT_FILE" << EOF
[Unit]
Description=ControlHub Go 后端（面板 API + 定时调度 + 节点 WS 通道）${INSTANCE:+（实例 ${INSTANCE}）}
After=network.target mysqld.service mariadb.service mysql.service
# 拉起失败上限：端口被占这类持续性错误 5 次内就停手，而不是每 3 秒重拉、日志刷几百遍
# 同一条错把根因埋掉（restart 计数器 60 秒内不清零）。
StartLimitIntervalSec=60
StartLimitBurst=5

[Service]
Type=simple
User=root
# 沙箱：即使面板被 RCE，也收窄提权面。保留 User=root（证书/备份要读 /root/.acme.sh），
# ProtectSystem=true 只读 /usr /boot（/etc 仍需可写以管理 nginx/证书），ProtectHome=read-only
# 允许读 .acme.sh 但阻止写家目录。
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=true
ProtectHome=read-only
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes
LockPersonality=yes
# current 是软链：升级只换链接，进程下次启动就跑到新版本目录
WorkingDirectory=${CURRENT_LINK}
Environment=CONFIG_ENV=${ENV_FILE}
# 节点资产 / geo 全指 shared/：面板运行时会往这里下载缓存，不能随版本目录被替换
Environment=NODE_ASSET_ROOT=${ASSET_DIR}
Environment=NODE_GEO_ROOT=${ASSET_DIR}/geo
Environment=GEODATA_DIR=${ASSET_DIR}/geo
# 数据库备份落点（Go 调度器按 BACKUP_DIR 读；与 3hub backup 同一处）
Environment=BACKUP_DIR=${BACKUP_DIR}
# 只听本机：nginx 与本服务同机，反代走 127.0.0.1:${PANEL_PORT}（端口由 resolve_listen_port 确定）。
# 写成 :${PANEL_PORT} 等于把端口暴露到公网，攻击者可绕过 nginx 直连并自带 X-Forwarded-For 伪造来源 IP。
# 确有必要对外直连时再显式改成 0.0.0.0:${PANEL_PORT}（注意此时务必同时设置 TRUSTED_PROXIES）。
Environment=LISTEN_ADDR=127.0.0.1:${PANEL_PORT}
ExecStart=${CURRENT_LINK}/controlhub-server
Restart=always
RestartSec=3
TimeoutStopSec=20
StandardOutput=journal
StandardError=journal

[Install]
WantedBy=multi-user.target
EOF
    systemctl daemon-reload
    systemctl enable "$SERVICE_NAME" 2>/dev/null || true
    systemctl restart "$SERVICE_NAME"
    sleep 1
    if systemctl is-active --quiet "$SERVICE_NAME"; then
        success "Go 后端服务已启动（127.0.0.1:${PANEL_PORT}）"
    else
        # 失败时直接把根因摆出来：最近日志 + 端口占用者。否则用户只能看到
        # 「启动失败」和一堆重复的 Restart=always 日志，根本不知道是端口被占了。
        error "Go 后端服务启动失败，最近日志:"
        journalctl -u "$SERVICE_NAME" -n 10 --no-pager 2>/dev/null || true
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
    command -v mysql >/dev/null 2>&1 && mark_runtime_installed mysql

    # 数据库认证：**不动 root**。
    #
    # 历史行为是「把 root 改成 mysql_native_password + 空密码」让 Go 走 TCP 直连。
    # 在 Debian/Ubuntu 的 MariaDB 上这一步必失败且有毒：MariaDB 不接受空密码，
    # `ALTER USER ... IDENTIFIED ... BY ''` 会把 authentication_string 落成字面量
    # "invalid"，root 从此既不能密码登录（报 1698）也不能 socket 登录，数据库被锁死。
    # 正确做法是给面板建专用账号（见 ensure_db_account），root 保持发行版默认的
    # unix_socket 认证，本脚本后续所有 mysql -u root 调用也都走 socket。
    info "数据库认证：保留 root 的发行版默认认证；面板使用专用账号（建库时创建）"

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

    local redis_fresh=0
    if ! command -v redis-server &>/dev/null; then
        redis_fresh=1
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
    [ "$redis_fresh" -eq 1 ] && mark_runtime_installed redis

    systemctl enable redis-server 2>/dev/null || systemctl enable redis 2>/dev/null || true
    systemctl start redis-server 2>/dev/null || systemctl start redis 2>/dev/null || true

    if command -v redis-cli &>/dev/null && redis-cli ping 2>/dev/null | grep -q PONG; then
        success "Redis 安装完成并已启动"
    else
        warn "Redis 已安装但未能启动，面板仍可正常使用（地区调度退化为进程内锁）"
    fi
    return 0
}

# 最新稳定版本号（GitHub releases/latest 的 tag_name，去掉 v 前缀）。
# 为什么不用 git tag / package.json：服务器上没有源码了，版本只能从 Release API 拿。
latest_release_version() {
    local api="https://api.github.com/repos/YouzSpace/3xui-hub/releases/latest" json tag
    json=$(curl --proto '=https,http' --proto-redir '=https' -fsSL --connect-timeout 10 --max-time 30 \
        -H 'Accept: application/vnd.github+json' "$api" 2>/dev/null) || return 1
    tag=$(printf '%s' "$json" \
        | grep -oE '"tag_name"[[:space:]]*:[[:space:]]*"v?[0-9]+\.[0-9]+\.[0-9]+"' \
        | head -1 | grep -oE '"v?[0-9]+\.[0-9]+\.[0-9]+"' | tr -d '"')
    [ -n "$tag" ] || return 1
    printf '%s\n' "${tag#v}"
}

# 下载部署整包（controlhub-<ver>-linux-<arch>.tar.gz）并按 Release 的 checksums.txt 校验。
# 版本来源：CONTROLHUB_VERSION → releases/latest；架构由 uname -m 检测。
# 下载源按序回退：GitHub Release → gh-proxy → ghfast.top（国内镜像加速）。
# 参数：$1 = 解压目录（不存在），成功后写全局 BUNDLE_VERSION。
# 校验失败一律中止：包内是后端二进制，镜像站是第三方中转，坏包不能装上去。
download_bundle() {
    local dest="$1"
    local ver="${CONTROLHUB_VERSION:-}"
    if [ -z "$ver" ]; then
        ver=$(latest_release_version) \
            || error_exit "无法确定最新版本（GitHub API 不通）；可设置 CONTROLHUB_VERSION=x.y.z 或 CONTROLHUB_BUNDLE_URL 后重试"
    fi
    ver="${ver#v}"

    local arch
    case "$(uname -m)" in
        x86_64|amd64) arch="amd64" ;;
        aarch64|arm64) arch="arm64" ;;
        *) error_exit "不支持的架构: $(uname -m)" ;;
    esac

    local pkg="controlhub-${ver}-linux-${arch}.tar.gz"
    local tmp_pkg
    tmp_pkg="$(mktemp "/tmp/${pkg%.tar.gz}.XXXXXX.tar.gz")"
    local urls=()
    if [ -n "${CONTROLHUB_BUNDLE_URL:-}" ]; then
        urls=("${CONTROLHUB_BUNDLE_URL}")
    else
        local rel="https://github.com/YouzSpace/3xui-hub/releases/download/v${ver}/${pkg}"
        urls=(
            "$rel"
            "https://gh-proxy.com/${rel}"
            "https://ghfast.top/${rel}"
        )
    fi

    local url downloaded=""
    for url in "${urls[@]}"; do
        info "下载 $url"
        if curl --proto '=https,http' --proto-redir '=https' -fL --connect-timeout 15 --max-time 300 -o "$tmp_pkg" "$url" 2>&1 | tee -a "$LOG_FILE"; then
            # PIPESTATUS 兜底：管道里 tee 恒 0，直接 if 会吞掉 curl 的失败 → fallback 失效
            if [ "${PIPESTATUS[0]}" -eq 0 ]; then
                downloaded="ok"
                break
            fi
        fi
        warn "下载失败，尝试下一个镜像..."
    done
    [ -n "$downloaded" ] || error_exit "安装包下载失败（已尝试 ${#urls[@]} 个源）"

    # sha256 校验：优先用显式给的校验文件；否则与安装包同一个 Release 的 checksums.txt。
    # 默认 fail-closed：拿不到校验文件、文件里没有本包、或本地算不出哈希，一律中止。
    # 只有显式 CONTROLHUB_ALLOW_UNVERIFIED=1（离线/自建镜像调试）才允许放行。
    local sum_file sum_url=""
    sum_file="$(mktemp /tmp/.controlhub-checksums.XXXXXX)"
    if [ -n "${CONTROLHUB_CHECKSUMS_URL:-}" ]; then
        sum_url="${CONTROLHUB_CHECKSUMS_URL}"
    elif [ -z "${CONTROLHUB_BUNDLE_URL:-}" ]; then
        sum_url="https://github.com/YouzSpace/3xui-hub/releases/download/v${ver}/checksums.txt"
    fi
    local sum_ok=""
    if [ -n "$sum_url" ]; then
        if [ -f "$sum_url" ]; then
            cp -f "$sum_url" "$sum_file" 2>/dev/null && sum_ok=1
        elif curl --proto '=https,http' --proto-redir '=https' -fsSL --connect-timeout 10 --max-time 60 -o "$sum_file" "$sum_url" 2>/dev/null; then
            sum_ok=1
        fi
    fi
    if [ -n "$sum_ok" ]; then
        local expect actual
        # 先去掉行尾 CR：GoReleaser 产出的是 LF，但手工镜像/Windows 中转经常变 CRLF，
        # 带着 \r 精确比较不上就会「静默跳过校验」——那是安全校验绝不能出现的降级。
        # 用 awk 精确比较第二列（不用 grep 行尾锚点）：文件名互相是前缀也不会误匹配。
        expect=$(tr -d '\r' < "$sum_file" 2>/dev/null | awk -v p="$pkg" '$2 == p {print $1}' | head -1)
        actual=$(sha256sum "$tmp_pkg" 2>/dev/null | awk '{print $1}')
        if [ -z "$expect" ] || [ -z "$actual" ]; then
            if [ "${CONTROLHUB_ALLOW_UNVERIFIED:-0}" != "1" ]; then
                rm -f "$sum_file" "$tmp_pkg"
                error_exit "无法校验安装包（checksums.txt 缺少 ${pkg} 或本地 sha256 失败），已中止；离线调试可设 CONTROLHUB_ALLOW_UNVERIFIED=1"
            fi
            warn "无法校验安装包（allow-unverified=1），继续"
        elif [ "$expect" != "$actual" ]; then
            rm -f "$sum_file" "$tmp_pkg"
            error_exit "安装包校验失败（期望 ${expect}，实际 ${actual}），已中止"
        else
            info "安装包 sha256 校验通过"
        fi
    else
        if [ "${CONTROLHUB_ALLOW_UNVERIFIED:-0}" != "1" ]; then
            rm -f "$tmp_pkg"
            error_exit "未取到 checksums.txt，无法校验安装包，已中止；离线调试可设 CONTROLHUB_ALLOW_UNVERIFIED=1"
        fi
        warn "未取到 checksums.txt（allow-unverified=1），继续"
    fi
    rm -f "$sum_file"

    mkdir -p "$dest"
    # --no-same-owner：包内 uid/gid 是构建机的（CI runner 1000 等），解压后必须归 root，
    # 否则 /opt 下会出现非 root 属主的可执行文件，后续 3hub update 以 root 覆盖也会留隐患。
    tar --no-same-owner -xzf "$tmp_pkg" -C "$dest" 2>&1 | tee -a "$LOG_FILE"
    [ "${PIPESTATUS[0]}" -eq 0 ] || { rm -f "$tmp_pkg"; error_exit "安装包解压失败"; }
    rm -f "$tmp_pkg"

    [ -f "${dest}/controlhub-server" ] || error_exit "安装包内容不完整（缺 controlhub-server）"
    [ -f "${dest}/3hub" ] || error_exit "安装包内容不完整（缺 3hub）"
    [ -f "${dest}/schema/schema.sql" ] || error_exit "安装包内容不完整（缺 schema/schema.sql）"
    chmod +x "${dest}/controlhub-server" "${dest}/3hub"

    BUNDLE_VERSION="$ver"
    success "安装包就绪（v${ver} / linux-${arch}）"
}

# 部署项目：全新安装只下整包解压，不碰 git。
# 已存在 current（升级/重跑）时保持旧版本链接不动 —— 升级由 3hub update 负责，
# 本脚本只保证共享目录、节点资产与运行数据就位（全部幂等）。
deploy_project() {
    info "部署项目（Release 安装包 → ${RELEASES_DIR}/）..."

    mkdir -p "$ROOT_DIR" "$SHARED_DIR" "$RELEASES_DIR"

    # 目标版本：显式指定 → 已装版本（重跑不变）→ Release 最新
    local ver="${CONTROLHUB_VERSION:-}"
    ver="${ver#v}"
    if [ -z "$ver" ] && [ -L "$CURRENT_LINK" ]; then
        ver=$(basename "$(readlink -f "$CURRENT_LINK")")
    fi
    if [ -z "$ver" ]; then
        ver=$(latest_release_version) \
            || error_exit "无法确定最新版本（GitHub API 不通）；可设置 CONTROLHUB_VERSION=x.y.z 后重试"
    fi
    ver="${ver#v}"

    local rel="${RELEASES_DIR}/${ver}"
    if [ -d "$rel" ] && [ -x "${rel}/controlhub-server" ]; then
        info "releases/${ver} 已存在，复用"
        BUNDLE_VERSION="$ver"
    else
        # 先解压到临时目录再整体改名：半截解压不会被 current 指到
        local tmp_rel="${RELEASES_DIR}/.${ver}.tmp.$$"
        rm -rf "$tmp_rel"
        CONTROLHUB_VERSION="$ver"
        download_bundle "$tmp_rel"
        rm -rf "$rel"
        mv "$tmp_rel" "$rel"
        ver="$BUNDLE_VERSION"
    fi

    ln -sfn "releases/${ver}" "$CURRENT_LINK"
    info "current -> releases/${ver}"

    # 节点资产放 shared/assets：go 后端按 NODE_ASSET_ROOT 读，升级换版本不丢
    # （运行时会往 geo/、node-bin/ 里下载缓存，绝不能放在 releases/<ver>/ 里）
    mkdir -p "$ASSET_DIR/geo" "$ASSET_DIR/node-bin" "$STORAGE_DIR"
    local f
    for f in manifest.json node-install.sh node-agent.sh; do
        [ -f "${rel}/assets/${f}" ] || error_exit "安装包内容不完整（缺 assets/${f}）"
        cp -f "${rel}/assets/${f}" "${ASSET_DIR}/${f}"
    done
    chmod +x "${ASSET_DIR}/node-install.sh" "${ASSET_DIR}/node-agent.sh"

    success "项目部署完成（v${ver}）"
}

# 配置环境
# ensure_db_account：给面板建专用数据库账号，并把 .env 的 DB 账号切过去。
#
# 为什么不用 root：Debian/Ubuntu 的 MariaDB root 走 unix_socket 认证（只有 root 系统用户
# 经 socket 能连），Go 走 TCP 必然 1698；而 MariaDB 不允许空密码，没法像 MySQL 那样给
# root 设空密码直连（`IDENTIFIED BY ''` 会落成 authentication_string="invalid"）。
#
# 幂等：
#   - .env 已是非 root 账号 → 只补授权，不重置密码（避免与既有部署/其它节点脱节）
#   - .env 是 root 或空密码（新装、老版本升级）→ 生成随机密码、建账号、回写 .env
ensure_db_account() {
    command -v mysql &>/dev/null || { warn "mysql 命令不可用，跳过专用账号创建"; return 0; }
    [ -f "$ENV_FILE" ] || return 0

    local db_user db_pass
    db_user=$(grep -E '^DB_USERNAME=' "$ENV_FILE" 2>/dev/null | head -1 | cut -d= -f2-)
    db_pass=$(grep -E '^DB_PASSWORD=' "$ENV_FILE" 2>/dev/null | head -1 | cut -d= -f2-)

    # 密码必须非空：MariaDB 不接受空密码，IDENTIFIED BY '' 会把 authentication_string
    # 落成字面量 invalid，账号既不能密码登录也不能 socket 登录。
    if [ -n "${db_user}" ] && [ "${db_user}" != "root" ] && [ -n "${db_pass}" ]; then
        if mysql -u root -e "CREATE USER IF NOT EXISTS '${db_user}'@'127.0.0.1' IDENTIFIED BY '${db_pass}'; GRANT ALL PRIVILEGES ON \`${DB_NAME}\`.* TO '${db_user}'@'127.0.0.1'; FLUSH PRIVILEGES;" 2>>"$LOG_FILE"; then
            info "数据库专用账号 ${db_user} 已就绪（沿用 .env 中的密码）"
        else
            warn "数据库账号 ${db_user} 授权失败，请检查 MySQL root 权限；日志见 $LOG_FILE"
        fi
        return 0
    fi

    db_user="$DB_USER"
    db_pass="$(openssl rand -hex 16)"
    if mysql -u root -e "CREATE USER IF NOT EXISTS '${db_user}'@'127.0.0.1' IDENTIFIED BY '${db_pass}'; ALTER USER '${db_user}'@'127.0.0.1' IDENTIFIED BY '${db_pass}'; GRANT ALL PRIVILEGES ON \`${DB_NAME}\`.* TO '${db_user}'@'127.0.0.1'; FLUSH PRIVILEGES;" 2>>"$LOG_FILE"; then
        sed -i "s|^DB_USERNAME=.*|DB_USERNAME=${db_user}|; s|^DB_PASSWORD=.*|DB_PASSWORD=${db_pass}|" "$ENV_FILE"
        info "已创建专用数据库账号 ${db_user}（root 为发行版默认 socket 认证，Go 无法走 TCP 直连）"
    else
        warn "创建专用数据库账号失败，请检查 MySQL root 权限；日志见 $LOG_FILE"
    fi
}

setup_env() {
    info "配置环境..."

    # .env 只放 shared/：升级换 releases/<ver> 时配置和 APP_KEY 一动不动
    mkdir -p "$SHARED_DIR"

    # 生成 .env（APP_KEY 用 openssl 生成 base64:32字节，Go 后端用同一个 APP_KEY 解
    # AES-256-CBC 密文）。已存在则不覆盖（重跑/升级幂等）。
    if [ ! -f "$ENV_FILE" ]; then
        info "生成 .env..."
        APP_KEY="base64:$(openssl rand -base64 32)"
        cat > "$ENV_FILE" << EOF
APP_NAME=ControlHub
APP_ENV=production
APP_KEY=${APP_KEY}
APP_DEBUG=false
APP_URL=http://localhost

DB_CONNECTION=mysql
DB_HOST=127.0.0.1
DB_PORT=3306
DB_DATABASE=${DB_NAME}
DB_USERNAME=root
DB_PASSWORD=

# Redis（地区功能的调度分配锁 / 节点负载缓存）；不装则调度降级为进程内锁
REDIS_ADDR=127.0.0.1:6379

SESSION_DRIVER=database
SESSION_LIFETIME=120
EOF
        chmod 640 "$ENV_FILE"
    else
        info ".env 已存在，跳过生成"
    fi

    # 本次升级前生成的 .env 没有 REDIS_ADDR：补一行（幂等）。
    # 不补也能启动（后端按 127.0.0.1:6379 默认探测），显式写出来是为了运维一眼能看到。
    if [ -f "$ENV_FILE" ] && ! grep -q '^REDIS_ADDR=' "$ENV_FILE" 2>/dev/null; then
        printf '\n# Redis（地区功能的调度分配锁 / 节点负载缓存）；不装则调度降级为进程内锁\nREDIS_ADDR=127.0.0.1:6379\n' >> "$ENV_FILE"
        info ".env 已补充 REDIS_ADDR=127.0.0.1:6379"
    fi

    # 面板监听端口写进 .env（幂等）：与 systemd unit 的 LISTEN_ADDR 同源，都是 PANEL_PORT。
    # 已有该行就就地改成回环 + 当前端口 —— 顺带把用户手写的 :8080 / 0.0.0.0:8080 收敛回
    # 127.0.0.1（对外直连会绕过 nginx、可自带 X-Forwarded-For 伪造来源 IP），端口本身跟着
    # unit 走，老用户升级不会被改成别的端口。没有该行才追加（带注释，运维一眼能看懂）。
    if [ -f "$ENV_FILE" ]; then
        if grep -q '^LISTEN_ADDR=' "$ENV_FILE" 2>/dev/null; then
            sed -i "s|^LISTEN_ADDR=.*|LISTEN_ADDR=127.0.0.1:${PANEL_PORT}|" "$ENV_FILE"
        else
            printf '\n# 面板监听地址（只回环；对外由 nginx 反代，改端口用 3hub port <新端口>）\nLISTEN_ADDR=127.0.0.1:%s\n' "${PANEL_PORT}" >> "$ENV_FILE"
            info ".env 已写入 LISTEN_ADDR=127.0.0.1:${PANEL_PORT}"
        fi
    fi

    # 建库前先确保面板专用账号存在并写进 .env（root 在 Debian/Ubuntu MariaDB 上是 socket 认证）
    ensure_db_account

    # 创建 MySQL 数据库
    if command -v mysql &>/dev/null; then
        mysql -u root -e "CREATE DATABASE IF NOT EXISTS \`${DB_NAME}\` CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;" 2>&1 | tee -a "$LOG_FILE"
        [ "${PIPESTATUS[0]}" -eq 0 ] || warn "MySQL 数据库创建失败，请手动创建"
    else
        warn "mysql 命令不可用，请手动创建 MySQL 数据库: ${DB_NAME}"
    fi

    # 建表 + 填充默认管理员（Go 后端直连 MySQL，不跑 Laravel migrate）。
    # schema.sql/seed.sql 随安装包发布，位于 current/schema/。
    # SQL 里的库名是默认的 controlhub：非主实例用 USE 切换，不手改发布产物。
    TABLE_COUNT=$(mysql -u root -N -e "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='${DB_NAME}'" 2>/dev/null || echo 0)
    if [ "$TABLE_COUNT" -gt 0 ]; then
        info "数据库已有 ${TABLE_COUNT} 张表，跳过建表"
    else
        info "初始化数据库表结构..."
        local SCHEMA_DIR="${CURRENT_LINK}/schema"
        [ -f "${SCHEMA_DIR}/schema.sql" ] || error_exit "缺少 ${SCHEMA_DIR}/schema.sql"
        { [ -n "$INSTANCE" ] && echo "USE \`${DB_NAME}\`;"; cat "${SCHEMA_DIR}/schema.sql"; } \
            | mysql -u root "$DB_NAME" 2>&1 | tee -a "$LOG_FILE"
        [ "${PIPESTATUS[1]}" -eq 0 ] || error_exit "建表失败"
        { [ -n "$INSTANCE" ] && echo "USE \`${DB_NAME}\`;"; cat "${SCHEMA_DIR}/seed.sql"; } \
            | mysql -u root "$DB_NAME" 2>&1 | tee -a "$LOG_FILE"
        [ "${PIPESTATUS[1]}" -eq 0 ] || error_exit "默认管理员填充失败"
        TABLE_COUNT=$(mysql -u root -N -e "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='${DB_NAME}'" 2>/dev/null || echo 0)
        info "数据库已建 ${TABLE_COUNT} 张表"
    fi

    success "环境配置完成"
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
    # 旁路/测试实例默认跳过（见 CONTROLHUB_NGINX）；后端仍只听回环，不影响主站
    if [ "$NGINX_ENABLED" != "1" ]; then
        info "已跳过 Nginx 站点配置（CONTROLHUB_NGINX=${NGINX_ENABLED}）；面板直接走 127.0.0.1:${PANEL_PORT}"
        return 0
    fi
    info "配置 Nginx..."

    detect_nginx_env

    # IPv6 双栈 listen：机器有公网 v6 时必须写，否则 Cloudflare 回源优先走 v6 →
    # 连不上 → 525。无 v6 的机器不能写（nginx -t 会因 bind 失败报错），所以按实际地址探测。
    # 与内部 domainops 的多域名模板保持一致（那边一直是双栈）。
    LISTEN6_80=""
    LISTEN6_443=""
    if ip -6 addr show scope global 2>/dev/null | grep -q 'inet6'; then
        LISTEN6_80="    listen [::]:80;"
        LISTEN6_443="    listen [::]:443 ssl http2;"
        info "检测到公网 IPv6，nginx 将同时监听 v4/v6"
    fi

    # 检查是否已有 Nginx 配置（避免覆盖用户的 SSL 配置）
    NGINX_CONF="${NGINX_CONF_DIR}${NGINX_CONF_NAME}"
    if [ -f "$NGINX_CONF" ]; then
        # 检查是否已有 SSL 配置
        if grep -q "listen 443 ssl" "$NGINX_CONF" 2>/dev/null; then
            info "检测到已有 SSL 配置，跳过 Nginx 配置覆盖"
            # 只更新 APP_URL（保留域名）
            DOMAIN=$(grep -oP 'server_name \K[^;]+' "$NGINX_CONF" | head -1)
            if [ -n "$DOMAIN" ] && [ "$DOMAIN" != "_" ]; then
                PROTO="https"
                SSL_ENABLED=true
                sed -i "s|APP_URL=.*|APP_URL=${PROTO}://${DOMAIN}|" "$ENV_FILE"
                info "APP_URL 已更新为: ${PROTO}://${DOMAIN}"
            fi
            # 把现有 nginx server_name 回填 domains 表（多域名：第一个设主域）
            backfill_domains_from_nginx "$NGINX_CONF"
            return 0
        fi
    fi

    # 默认使用 IP（PANEL_DOMAIN 可显式覆盖，旁路安装/内网环境用）
    DOMAIN="${PANEL_DOMAIN:-}"
    if [ -z "$DOMAIN" ]; then
        # 用 HTTPS 取公网 IP：明文 http 探测在安装期可被同链路篡改，结果会写进
        # nginx server_name / APP_URL。
        DOMAIN=$(curl --proto '=https,http' --proto-redir '=https' -fsS --connect-timeout 5 --max-time 10 https://ifconfig.me 2>/dev/null \
            || curl --proto '=https,http' --proto-redir '=https' -fsS --connect-timeout 5 --max-time 10 https://api.ipify.org 2>/dev/null \
            || hostname -I 2>/dev/null | awk '{print $1}' || echo "localhost")
    fi
    # 校验 DOMAIN：它会落进 nginx server_name、APP_URL 和证书路径，带空白/; { } 等会把配置写坏。
    # 先去掉空白，再只允许字母、数字和 . : _ -（保留 IPv6 的冒号）。
    DOMAIN=$(printf '%s' "$DOMAIN" | tr -d '[:space:]')
    if [ -z "$DOMAIN" ]; then
        error_exit "无法确定面板域名/IP（PANEL_DOMAIN 为空且探测失败），请显式设置 PANEL_DOMAIN"
    fi
    case "$DOMAIN" in
        *[!A-Za-z0-9.:_-]*)
            error_exit "PANEL_DOMAIN 含非法字符（只允许字母、数字和 . : _ -）: $DOMAIN"
            ;;
    esac
    info "使用地址: $DOMAIN"

    # 已有证书：PANEL_TLS_CERT/KEY 同时给出 → 直接启用 HTTPS。
    if [ -n "${PANEL_TLS_CERT:-}" ] || [ -n "${PANEL_TLS_KEY:-}" ]; then
        [ -n "${PANEL_TLS_CERT:-}" ] && [ -n "${PANEL_TLS_KEY:-}" ] \
            || error_exit "PANEL_TLS_CERT 与 PANEL_TLS_KEY 必须同时提供"
        [ -n "${PANEL_DOMAIN:-}" ] \
            || error_exit "提供 PANEL_TLS_CERT/KEY 时必须同时设置 PANEL_DOMAIN（证书域名）"
        mkdir -p /etc/nginx/ssl
        install -m 600 "$PANEL_TLS_CERT" "/etc/nginx/ssl/${DOMAIN}.pem" \
            || error_exit "复制证书失败: $PANEL_TLS_CERT"
        install -m 600 "$PANEL_TLS_KEY" "/etc/nginx/ssl/${DOMAIN}.key" \
            || error_exit "复制私钥失败: $PANEL_TLS_KEY"
        SSL_ENABLED=true
        info "已启用 HTTPS（证书: /etc/nginx/ssl/${DOMAIN}.pem）"
    fi

    if [ "$SSL_ENABLED" = true ]; then
        if [ ! -f "/etc/nginx/ssl/${DOMAIN}.pem" ] || [ ! -f "/etc/nginx/ssl/${DOMAIN}.key" ]; then
            error_exit "SSL_ENABLED=true 但缺少 /etc/nginx/ssl/${DOMAIN}.pem 或 .key；请提供 PANEL_TLS_CERT/PANEL_TLS_KEY"
        fi
        sed -i "s|APP_URL=.*|APP_URL=https://${DOMAIN}|" "$ENV_FILE"
        info "APP_URL=https://${DOMAIN}"
    else
        sed -i "s|APP_URL=.*|APP_URL=http://${DOMAIN}|" "$ENV_FILE"
        warn "面板将以 HTTP 明文暴露：登录凭据、节点密钥、订阅 token 可被同链路读取。"
        warn "生产环境请设置 PANEL_DOMAIN + PANEL_TLS_CERT/KEY，或安装后在面板「域名管理」签发证书，"
        warn "并把 APP_URL 改成 https://${DOMAIN}；要求强制 HTTPS 可设 REQUIRE_HTTPS=1。"
        warn "节点通道默认要求 HTTPS/WSS：纯 HTTP 部署下节点会拒绝注册（内网调试可设 ALLOW_INSECURE_NODE_CHANNEL=1）。"
    fi

    if [ "${REQUIRE_HTTPS:-0}" = "1" ] && [ "$SSL_ENABLED" != true ]; then
        error_exit "REQUIRE_HTTPS=1 但未配置 TLS：请提供 PANEL_DOMAIN + PANEL_TLS_CERT/PANEL_TLS_KEY"
    fi

    # 生成 Nginx 配置
    NGINX_CONF="${NGINX_CONF_DIR}${NGINX_CONF_NAME}"
    mkdir -p "$NGINX_CONF_DIR"
    # ACME 挑战目录（面板 lego --webroot 落盘处，必须真实存在）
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
    # 内容一致就不重写：同机有多个 controlhub 实例时，后装的实例不能把先装的那份改掉。
    REAL_IP_CONF="${REAL_IP_CONF:-${NGINX_CONF_DIR}zz-cloudflare-realip.conf}"
    if [ -f "$REAL_IP_CONF" ] && [ "$(cat "$REAL_IP_CONF")" = "$SET_REAL_IP_BLOCK" ]; then
        info "Cloudflare 真实 IP 配置已存在且一致，跳过"
    else
        printf '%s\n' "$SET_REAL_IP_BLOCK" > "$REAL_IP_CONF"
    fi
    # 面板登录限流（独立文件 + 由 nginx.conf include：主 conf 不含任何 limit_req，
    # 因此本文件缺失时主站照常工作，不会出现 zone 未定义导致 nginx 起不来的情况）。
    # 只对两个精确路径生效，绝不波及 /api/node-api/* 等节点/App 请求。
    # zone 名全局唯一（limit_req_zone 在 http 级只能定义一次）：主实例 panel_login，
    # 旁路实例 panel_login_<instance>。
    local GUARD_ZONE="panel_login"
    [ -n "$INSTANCE" ] && GUARD_ZONE="panel_login_${INSTANCE}"
    # upstream 名同理：同机多实例写在各自的 server 块里，名字不能撞
    local UPSTREAM_NAME="controlhub_backend"
    [ -n "$INSTANCE" ] && UPSTREAM_NAME="controlhub_backend_${INSTANCE}"
    local GUARD_CONF="${NGINX_CONF_DIR}zz-panel-login-guard${INSTANCE:+-${INSTANCE}}.conf"
    cat > "$GUARD_CONF" <<GUARD
# controlhub: 面板登录限流（本文件由安装脚本/3hub 受管）
limit_req_zone \$binary_remote_addr zone=${GUARD_ZONE}:10m rate=20r/m;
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
upstream ${UPSTREAM_NAME} {
    server 127.0.0.1:${PANEL_PORT};
    keepalive 32;
}

server {
    listen 80;
${LISTEN6_80}
    server_name ${DOMAIN};

    # ACME HTTP-01 挑战（lego --webroot 落盘目录；证书续期靠它，别删）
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
        proxy_pass http://${UPSTREAM_NAME};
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
        limit_req zone=${GUARD_ZONE} burst=10 nodelay;
        proxy_pass http://${UPSTREAM_NAME};
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host \$host;
        proxy_set_header X-Forwarded-For \$remote_addr;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-Proto \$scheme;
    }

    location = /admin-api/google2fa/enable {
        limit_req zone=${GUARD_ZONE} burst=10 nodelay;
        proxy_pass http://${UPSTREAM_NAME};
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host \$host;
        proxy_set_header X-Forwarded-For \$remote_addr;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-Proto \$scheme;
    }

    # 其余全部交给 Go：SPA 路由、/api、/admin-api、节点脚本与资产
    location / {
        proxy_pass http://${UPSTREAM_NAME};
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
upstream ${UPSTREAM_NAME} {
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

    # ACME HTTP-01 挑战（lego --webroot 落盘目录；证书续期靠它，别删）
    location /.well-known/acme-challenge/ {
        root ${ACME_WEBROOT};
    }

    # xray 节点 WS 长连接（agent 主通道；Go 内置，必须保留 Upgrade 头）
    location /node-ws {
        proxy_pass http://${UPSTREAM_NAME};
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
        limit_req zone=${GUARD_ZONE} burst=10 nodelay;
        proxy_pass http://${UPSTREAM_NAME};
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host \$host;
        proxy_set_header X-Forwarded-For \$remote_addr;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-Proto \$scheme;
    }

    location = /admin-api/google2fa/enable {
        limit_req zone=${GUARD_ZONE} burst=10 nodelay;
        proxy_pass http://${UPSTREAM_NAME};
        proxy_http_version 1.1;
        proxy_set_header Connection "";
        proxy_set_header Host \$host;
        proxy_set_header X-Forwarded-For \$remote_addr;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-Proto \$scheme;
    }

    # 其余全部交给 Go：SPA 路由、/api、/admin-api、节点脚本与资产
    location / {
        proxy_pass http://${UPSTREAM_NAME};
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

    # 从 current 取：3hub 跟着版本走（升级换版本时 update 会重装这份）
    mkdir -p "$HUB_BIN_DIR"
    cp "$CURRENT_LINK/3hub" "${HUB_BIN_DIR}/3hub"
    chmod +x "${HUB_BIN_DIR}/3hub"
    # release 目录里那份也补 x 位：包内若是 644，用户直接敲 ./3hub 会 Permission denied
    chmod +x "$CURRENT_LINK/3hub"

    success "3hub 命令安装完成（${HUB_BIN_DIR}/3hub）"
}

# 域名走 Cloudflare（响应头 cf-ray）时自动还原真实客户端 IP（幂等）。
#
# 不配的话：操作审计里全是 CF 节点 IP、登录限流把全网用户当一个人、封 IP 误伤一片。
# 没域名 / 纯 IP / localhost 直接跳过（没有"真实 IP 被覆盖"的问题）。
ensure_cloudflare_realip_install() {
    [ "${CONTROLHUB_NGINX:-1}" = "1" ] || return 0
    command -v curl >/dev/null 2>&1 || return 0
    local d domains cand
    # 候选域名 = APP_URL 的域名 + nginx conf.d 所有 server_name（挨个试，任意一个走 CF 就配）
    d=$(grep -E '^APP_URL=' "$ENV_FILE" 2>/dev/null | head -1 | cut -d= -f2- \
        | sed -E 's|^[a-z]+://||; s|/.*$||; s|:.*$||')
    domains="$d $(grep -rhE '^[[:space:]]*server_name' /etc/nginx/conf.d/*.conf 2>/dev/null \
        | sed -E 's/^[[:space:]]*server_name[[:space:]]+//; s/;.*//')"
    for cand in $(printf '%s' "$domains" | tr ' ' '\n' | sort -u); do
        case "$cand" in ""|_|localhost) continue ;; esac
        printf '%s' "$cand" | grep -qE '^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$' && continue
        if curl -sI --max-time 6 "https://${cand}/" 2>/dev/null | grep -qi '^cf-ray:'; then
            info "检测到 ${cand} 走 Cloudflare，自动配置真实客户端 IP 还原（对所有域名生效）"
            "${HUB_BIN_DIR}/3hub" cf-realip --refresh >/dev/null 2>&1 \
                || warn "真实 IP 还原配置失败（可稍后手动跑 3hub cf-realip --refresh）"
            return 0
        fi
    done
    return 0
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

    # 备份 zip 里装着整库 dump + .env（APP_KEY / 数据库密码）+ acme 证书私钥，
    # 等于整机钥匙串：目录必须 700，否则同机任意用户都能读走全部凭据。
    chmod 700 "$BACKUP_DIR" 2>/dev/null || true

    # 属主必须是 root：面板以 root 运行，备份由它写；给 www-data 等于把整库 dump
    # 和证书私钥交给 nginx 的运行身份（最容易被拿下的那个），700 就白设了。
    if chown root:root "$BACKUP_DIR" 2>/dev/null; then
        info "备份目录就绪（${BACKUP_DIR} → root:root，权限 700）"
    else
        warn "备份目录属主未修正（root 下请手工 chown root:root ${BACKUP_DIR}）"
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
        mysql -u root "$DB_NAME" -e \
            "INSERT IGNORE INTO domains (domain, is_primary, enabled, ssl_status, created_at, updated_at) VALUES ('${d}', ${IS_PRIMARY}, 1, 'ok', NOW(), NOW());" \
            2>/dev/null || warn "domains 回填失败: ${d}"
    done
    success "domains 表回填完成"
}


# 给初始管理员生成随机口令（仅当库里还是 seed.sql 的默认哈希时）。
#
# 旧版固定 admin/admin123，公网扫描器一撞就中。现在新装生成一次 16 位 hex，
# 只在安装结果里输出一次；同时标记 must_change_password=1，登录后必须先改密。
# 升级/重跑安装时如果管理员已改过密码（哈希不匹配），一个字都不动。
set_initial_admin_password() {
    local bin="${CURRENT_LINK}/controlhub-server"
    command -v mysql &>/dev/null || { warn "mysql 不可用，跳过初始管理员口令生成"; return 0; }
    [ -x "$bin" ] || { warn "未找到 $bin，跳过初始管理员口令生成"; return 0; }
    command -v openssl &>/dev/null || { warn "未找到 openssl，跳过初始管理员口令生成"; return 0; }

    local default_hash
    default_hash='$2y$12$SpzsSTwyRz4OdI6afZLnS.yfrlG55y4PFJyQG5WbYbizjXQKJTnqO'
    local n
    n=$(mysql -u root -N -e \
        "SELECT COUNT(*) FROM \`${DB_NAME}\`.admins WHERE username='admin' AND password='${default_hash}'" \
        2>/dev/null || echo 0)
    if [ "$n" != "1" ]; then
        # 已经改过密码（升级或重跑安装）：不覆盖，只在结果里说“沿用原密码”
        ADMIN_PASSWORD_KEPT=1
        return 0
    fi

    local pass hash
    pass="$(openssl rand -hex 8)"
    hash="$(printf '%s' "$pass" | "$bin" hash-password 2>/dev/null)" || hash=""
    if [ -z "$hash" ]; then
        warn "生成初始口令哈希失败，保留默认口令（首次登录仍会被强制改密）"
        return 0
    fi
    if mysql -u root "$DB_NAME" -e \
        "UPDATE admins SET password='${hash}', must_change_password=1 WHERE username='admin' AND password='${default_hash}'" \
        2>>"$LOG_FILE"; then
        ADMIN_INITIAL_PASS="$pass"
        success "已生成随机管理员口令（仅本次安装输出）"
    else
        warn "写入随机管理员口令失败；默认口令仍会在首次登录时被强制修改"
    fi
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
    if [ "$NGINX_ENABLED" = "1" ]; then
        echo -e "  访问地址:  ${BLUE}${PROTOCOL}://${DOMAIN}/${NC}"
        echo -e "  管理后台:  ${BLUE}${PROTOCOL}://${DOMAIN}/admin/login${NC}"
    else
        echo -e "  访问地址:  ${BLUE}http://127.0.0.1:${PANEL_PORT}/${NC}（本实例未配置 nginx）"
    fi
    echo ""
    echo -e "  管理员账号:  ${YELLOW}admin${NC}"
    if [ -n "${ADMIN_INITIAL_PASS:-}" ]; then
        echo -e "  管理员密码:  ${YELLOW}${ADMIN_INITIAL_PASS}${NC}（仅本次安装显示一次）"
    elif [ -n "${ADMIN_PASSWORD_KEPT:-}" ]; then
        echo -e "  管理员密码:  ${YELLOW}沿用原密码${NC}"
    else
        echo -e "  管理员密码:  ${YELLOW}admin123${NC}"
    fi
    echo ""
    echo -e "  ${RED}首次登录必须修改密码后才能使用其它功能。${NC}"
    echo ""
    if [ "$NGINX_ENABLED" = "1" ]; then
        if [ "$SSL_ENABLED" = true ]; then
            echo -e "  HTTPS:  ${GREEN}已启用${NC}"
        else
            echo -e "  HTTPS:  ${RED}未启用（当前为明文 HTTP）${NC}"
            echo -e "         请在面板「域名管理」签发证书，并把 ${YELLOW}APP_URL${NC} 改成 ${BLUE}https://${DOMAIN}${NC}"
        fi
    fi
    echo -e "  管理命令:  ${BLUE}${HUB_BIN_DIR}/3hub${NC} 查看所有可用命令"
    echo ""
    echo -e "${GREEN}============================================================${NC}"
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

    # 安装依赖（Nginx；不再装 Go 工具链/PHP/git —— 后端走 Release 安装包，不碰源码）
    install_nginx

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
    # 已有本实例 unit 时沿用其中的端口（重跑/升级端口不变）；端口确实被占时向上顺延，
    # 避免装到 systemctl restart 才失败（8080 常被 1Panel 之类的面板先占掉）。
    #
    # 先停旧服务再探测：重跑时旧实例还占着 unit 里的端口，不停就会把「自己」判成
    # 占用者而顺延换端口 —— 已装实例的端口必须一个字节都不变。
    systemctl stop "$SERVICE_NAME" 2>/dev/null || true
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

    # 获取 Go 后端（安装包自带；FROM_SOURCE=1 时用 <root>/src 源码编译）
    fetch_backend_binary

    # 初始管理员随机口令（seed 的占位哈希仍在时才改；并标记首次登录必须改密）
    set_initial_admin_password

    # 启动 Go 后端服务（systemd 单进程：HTTP + scheduler + WS 内置）
    setup_go_service

    # 配置 Nginx（纯反代到 127.0.0.1:${PANEL_PORT}）
    setup_nginx

    # 安装 3hub 命令
    install_3hub

    # 域名走 Cloudflare 时自动还原真实客户端 IP（幂等；没套 CF 自动跳过）
    ensure_cloudflare_realip_install

    # 兜底 nginx server：未配过的域名断开（不暴露面板）；没证书的机器自动跳过
    CONTROLHUB_INSTANCE="$INSTANCE" "${HUB_BIN_DIR}/3hub" fix-nginx >/dev/null 2>&1 || true


    # 备份目录（数据库每日 03:30 定时备份的落盘位置）
    ensure_backup_dir

    # 输出结果
    show_result
}

main "$@"
