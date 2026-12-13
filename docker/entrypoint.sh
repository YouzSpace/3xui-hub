#!/bin/bash
set -e

echo "=========================================="
echo " ControlHub - Docker 启动（Go 后端）"
echo "=========================================="

mkdir -p /var/log/supervisor /var/log/nginx

# ── 初始化 MySQL ──
if [ ! -d "/var/lib/mysql/mysql" ]; then
    echo "[1/5] 初始化 MySQL 数据库..."
    mysqld --initialize-insecure --user=mysql
fi

echo "[2/5] 启动 MySQL..."
# 强制数据库会话时区为 UTC：本项目的所有时间列按 UTC 存，MySQL 的 TIMESTAMP 读写受会话时区影响。
# 容器内时区可能是任意值，不钉死会让时间整体偏移（今日/到期/重置统计错乱）。
mysqld --user=mysql --default-time-zone='+00:00' &
sleep 5
for i in $(seq 1 30); do
    if mysqladmin ping -h 127.0.0.1 --silent 2>/dev/null; then break; fi
    echo "  等待 MySQL 启动... ($i/30)"
    sleep 1
done

# 兜底：即便上面的启动参数未生效，也把全局时区设成 UTC（只影响新建连接）
mysql -u root -e "SET GLOBAL time_zone = '+00:00';" 2>/dev/null || true

echo "[3/5] 创建数据库..."
mysql -u root -e "CREATE DATABASE IF NOT EXISTS controlhub CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;"

# ── 生成 .env（Go 后端复用；APP_KEY base64:32字节，与 Laravel 同格式）──
# 路径与 Go 的默认一致：工作目录 /var/www/html/server，配置读 ../.env
ENV_FILE="/var/www/html/.env"
if [ ! -f "$ENV_FILE" ]; then
    echo "[4/5] 生成 .env..."
    # APP_KEY 必须跨容器重建保持不变：一旦换值，库里加密过的节点密码 / CF token 全部解不开。
    # 存在 app_key volume 里（/var/lib/controlhub 由 compose 挂载），与容器生命周期解耦。
    KEY_STORE="/var/lib/controlhub/app_key"
    if [ -f "$KEY_STORE" ]; then
        APP_KEY_GEN="$(cat "$KEY_STORE")"
    else
        APP_KEY_GEN="base64:$(openssl rand -base64 32)"
        mkdir -p "$(dirname "$KEY_STORE")"
        printf '%s' "$APP_KEY_GEN" > "$KEY_STORE"
        chmod 600 "$KEY_STORE"
    fi
    cat > "$ENV_FILE" << EOF
APP_NAME=ControlHub
APP_ENV=production
APP_KEY=${APP_KEY:-${APP_KEY_GEN}}
APP_DEBUG=false
APP_URL=${APP_URL:-http://localhost:${CONTROLHUB_PORT:-8080}}

DB_CONNECTION=mysql
DB_HOST=127.0.0.1
DB_PORT=3306
DB_DATABASE=controlhub
DB_USERNAME=root
DB_PASSWORD=

SESSION_DRIVER=database
SESSION_LIFETIME=120
EOF
fi
# 收紧 .env 权限：无条件执行，修复旧容器遗留的 0644（内含 APP_KEY）。
# 放在 if 块外保证幂等：无论本次是否新建都会重设为 600。
chmod 600 "$ENV_FILE" 2>/dev/null || true

# ── 建表 + 默认管理员（Go 直连 MySQL，不跑 Laravel migrate）──
TABLE_COUNT=$(mysql -u root -N -e "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='controlhub'" 2>/dev/null || echo 0)
if [ "$TABLE_COUNT" -gt 0 ]; then
    echo "  数据库已有 ${TABLE_COUNT} 张表，跳过建表"
else
    echo "[5/5] 初始化数据库表结构..."
    mysql -u root controlhub < /var/www/html/server/schema/schema.sql
    mysql -u root controlhub < /var/www/html/server/schema/seed.sql

    # 初始管理员随机口令：不再固定 admin/admin123（公网扫描器一撞就中）。
    # 用后端二进制的 hash-password 子命令生成 bcrypt，不额外依赖 htpasswd。
    ADMIN_PASS="$(openssl rand -hex 8 2>/dev/null || true)"
    ADMIN_HASH="$(printf '%s' "$ADMIN_PASS" | /var/www/html/server/controlhub-server hash-password 2>/dev/null || true)"
    if [ -n "$ADMIN_HASH" ] && mysql -u root controlhub -e \
        "UPDATE admins SET password='${ADMIN_HASH}', must_change_password=1 WHERE username='admin'"; then
        echo "  初始管理员: admin / ${ADMIN_PASS}（首次登录必须修改）"
    else
        echo "  初始管理员: admin / admin123（首次登录必须修改）"
    fi
fi

echo "=========================================="
echo " 启动完成！"
echo " 访问: ${APP_URL:-http://localhost:${CONTROLHUB_PORT:-8080}}"
echo "=========================================="

exec /usr/bin/supervisord -c /etc/supervisor/conf.d/supervisord.conf
