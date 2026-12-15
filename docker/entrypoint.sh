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

# ── 建表 + 默认管理员（Go 直连 MySQL，不跑 Laravel migrate）──
# schema.sql 是全新安装形态：若上次建表中途失败只建了部分表，按「表数量 > 0」
# 判断会永远跳过补建。这里检查关键表是否齐全：缺任何一张就补建 schema.sql 中
# 尚不存在的表（跳过已存在表的 CREATE TABLE 语句，避免重复建表报错），并补跑
# 幂等的 seed.sql；仍失败直接退出，不带着半截库启动。
CORE_TABLES="admins users nodes orders xray_inbounds site_configs"
MISSING_TABLES=""
for t in $CORE_TABLES; do
    EXISTS=$(mysql -u root -N -e "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='controlhub' AND table_name='$t'" 2>/dev/null || echo 0)
    if [ "$EXISTS" -eq 0 ]; then
        MISSING_TABLES="$MISSING_TABLES $t"
    fi
done
if [ -z "$MISSING_TABLES" ]; then
    echo "  关键表已存在，跳过建表"
else
    echo "[5/5] 初始化数据库表结构（缺少:$MISSING_TABLES）..."
    declare -A TABLE_EXISTS=()
    while IFS= read -r tbl; do
        [ -n "$tbl" ] && TABLE_EXISTS["$tbl"]=1
    done < <(mysql -u root -N -e "SELECT table_name FROM information_schema.tables WHERE table_schema='controlhub'" 2>/dev/null || true)

    PATCH_SQL=$(mktemp)
    skip_table=0
    while IFS= read -r line || [ -n "$line" ]; do
        if [ "$skip_table" -eq 0 ] && [[ "$line" == 'CREATE TABLE `'* ]]; then
            tbl="${line#CREATE TABLE \`}"
            tbl="${tbl%%\`*}"
            if [ -n "${TABLE_EXISTS[$tbl]:-}" ]; then
                skip_table=1
                continue
            fi
        fi
        if [ "$skip_table" -eq 1 ]; then
            [[ "$line" == ')'*';' ]] && skip_table=0
            continue
        fi
        printf '%s\n' "$line" >> "$PATCH_SQL"
    done < /var/www/html/server/schema/schema.sql

    mysql -u root controlhub < "$PATCH_SQL" \
        || { rm -f "$PATCH_SQL"; echo "schema.sql 执行失败，请检查数据库状态后重试"; exit 1; }
    rm -f "$PATCH_SQL"
    mysql -u root controlhub < /var/www/html/server/schema/seed.sql \
        || { echo "seed.sql 执行失败，请检查数据库状态后重试"; exit 1; }
fi

echo "=========================================="
echo " 启动完成！"
echo " 访问: ${APP_URL:-http://localhost:${CONTROLHUB_PORT:-8080}}"
echo "=========================================="

exec /usr/bin/supervisord -c /etc/supervisor/conf.d/supervisord.conf
