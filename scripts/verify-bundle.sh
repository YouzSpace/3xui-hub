#!/usr/bin/env bash
# 验收发布包：解压 tar.gz，核对包内 manifest 与 Release 上的 agent 资产是否一致。
#
# 为什么需要这个脚本：
#   build/test/lint 全绿也证明不了「发出去的包是对的」—— 它们只看源码，不看 tar.gz。
#   v4.0.0 就是这样漏的：仓库里的 manifest 已回写成新 sha，但包里那份还是旧的，
#   而打包与回写是两个独立 job，谁都没去解压包看一眼。
#
# 设计前提（别改错）：
#   agent 历来不随部署包分发，它是独立 Release 资产，面板按 manifest 的 url 现拉。
#   所以本脚本校验的是「包内 manifest 声明的 sha256 == Release 上那个 agent 文件的 sha256」。
#
# 用法：
#   bash scripts/verify-bundle.sh <controlhub-x.y.z-linux-amd64.tar.gz>
#   bash scripts/verify-bundle.sh --release v4.0.0     # 从 GitHub Release 下载后校验
set -uo pipefail

fail() { echo "FAIL: $*" >&2; exit 1; }
ok()   { echo "  ok  $*"; }

BUNDLE=""
TAG=""

case "${1:-}" in
    --release) TAG="${2:-}"; [ -n "$TAG" ] || fail "用法: $0 --release vX.Y.Z" ;;
    "")        fail "用法: $0 <包路径.tar.gz> | --release vX.Y.Z" ;;
    *)         BUNDLE="$1" ;;
esac

TMP="$(mktemp -d "${TMPDIR:-/tmp}/vhb.XXXXXX")"
trap 'rm -rf "$TMP"' EXIT

# Windows 上 MSYS 的 /tmp 与原生 python 看到的不是同一处：
# tar/curl 用 MSYS 路径，python 用原生路径，两边分开传。
TMP_NATIVE="$TMP"
if command -v cygpath >/dev/null 2>&1; then
    TMP_NATIVE="$(cygpath -w "$TMP")"
fi

# curl 在 Windows 上是原生 exe，只认 C:/ 或 C:\ 形态的路径；tar 是 MSYS 版，
# 只认 /e/... 形态（给它 E:/... 会被当成 rsh 主机报 "Cannot connect to E:"）。
# 所以给 curl 的输出文件单独转原生路径，其余继续用 MSYS 路径。
curl_path() {
    if command -v cygpath >/dev/null 2>&1; then
        cygpath -w "$1"
    else
        printf '%s' "$1"
    fi
}

REPO="${GITHUB_REPOSITORY:-YouzSpace/3xui-hub}"

if [ -n "$TAG" ]; then
    VER="${TAG#v}"
    BUNDLE="$TMP/controlhub-${VER}-linux-amd64.tar.gz"
    echo "下载 Release $TAG 的部署包…"
    curl -fsSL -o "$(curl_path "$BUNDLE")" \
        "https://github.com/${REPO}/releases/download/${TAG}/controlhub-${VER}-linux-amd64.tar.gz" \
        || fail "下载失败（Release 不存在或资产缺失）"
else
    # 版本从包名推断；推断不出就从包内清单的 url 反解（重命名过的包也能校验）。
    VER="$(basename "$BUNDLE" | sed -nE 's/^controlhub-(.+-)?linux-amd64\.tar\.gz$/\1/p')"
    VER="${VER%-}"
fi

[ -f "$BUNDLE" ] || fail "找不到包：$BUNDLE"
echo "校验发布包：$(basename "$BUNDLE")（版本 ${VER:-待定}）"

EX="$TMP/x"
mkdir -p "$EX"
tar xzf "$BUNDLE" -C "$EX" || fail "解压失败"

# ── 1. 必需文件齐全（agent 不在此列：它不随包分发）────────────────
for f in controlhub-server 3hub schema/schema.sql schema/seed.sql \
         assets/manifest.json assets/node-install.sh assets/node-agent.sh \
         assets/sub-relay-install.sh.tmpl; do
    [ -f "$EX/$f" ] || fail "包内缺文件：$f"
done
ok "包内文件齐全"

# ── 2. 读包内 manifest ─────────────────────────────────────────
read -r M_VER M_SHA M_SIZE M_URL <<EOF
$(MANIFEST_PATH="$TMP_NATIVE/x/assets/manifest.json" python3 - <<'PY'
import json, os
m = json.load(open(os.environ["MANIFEST_PATH"], encoding="utf-8"))["agent"]
a = m["assets"][0]
print(m["version"], a["sha256"], a["size"], a["url"])
PY
)
EOF

[ -n "$M_SHA" ] || fail "包内 manifest 的 agent.sha256 为空"

# 版本仍未知（包被重命名）就从清单 url 里取 /download/vX.Y.Z/
if [ -z "${VER:-}" ]; then
    VER="$(printf '%s' "$M_URL" | sed -nE 's#.*/download/v([^/]+)/.*#\1#p')"
    [ -n "$VER" ] || fail "无法确定版本：包名无版本号，清单 url 也解析不出 tag"
    echo "  --  版本从清单 url 推断：$VER"
fi

echo "  包内清单：version=$M_VER sha256=${M_SHA:0:16}… size=$M_SIZE"

# ── 3. 清单 url 必须指向本次发布的 tag（旧值说明打包用了旧快照）──
if [ -n "${VER:-}" ]; then
    case "$M_URL" in
        */download/v"$VER"/*) ok "manifest.url 指向本次 tag v$VER" ;;
        *) fail "manifest.url=$M_URL 未指向 v$VER —— 包内清单是旧版本快照" ;;
    esac
fi

# ── 4. 清单声明的 sha256 必须等于 Release 上那个 agent 文件 ──────
AGENT="$TMP/controlhub-agent-linux-64"
if [ -n "${VER:-}" ]; then
    echo "下载 Release 上的 agent 资产…"
    curl -fsSL -o "$(curl_path "$AGENT")" \
        "https://github.com/${REPO}/releases/download/v${VER}/controlhub-agent-linux-64" \
        || fail "下载 agent 资产失败（manifest 指向的文件不存在）"
    ACTUAL_SHA="$(sha256sum "$AGENT" | cut -d' ' -f1)"
    ACTUAL_SIZE="$(wc -c < "$AGENT" | tr -d ' \r\n')"

    [ "$M_SHA" = "$ACTUAL_SHA" ] \
        || fail "manifest.sha256=${M_SHA:0:16}… 与 Release 上的 agent ${ACTUAL_SHA:0:16}… 不符"
    ok "manifest.sha256 与 Release 上的 agent 一致（${ACTUAL_SHA:0:16}…）"

    [ "$M_SIZE" = "$ACTUAL_SIZE" ] \
        || fail "manifest.size=$M_SIZE 与实际 $ACTUAL_SIZE 不符"
    ok "manifest.size 与实际大小一致（$ACTUAL_SIZE）"

    # 二进制自报版本（只在能执行的环境里做）
    BIN_VER=""
    if command -v qemu-x86_64 >/dev/null 2>&1; then
        BIN_VER="$(qemu-x86_64 "$AGENT" --version 2>/dev/null | head -1 | tr -d '\r')"
    elif [ "$(uname -s)" = "Linux" ] && [ "$(uname -m)" = "x86_64" ]; then
        BIN_VER="$("$AGENT" --version 2>/dev/null | head -1 | tr -d '\r')"
    fi
    if [ -n "$BIN_VER" ]; then
        [ "$BIN_VER" = "$M_VER" ] || fail "manifest.version=$M_VER 与二进制自报 $BIN_VER 不符"
        ok "manifest.version 与二进制自报版本一致（$M_VER）"
    else
        echo "  --  跳过二进制版本核对（当前平台执行不了 linux 二进制）"
    fi
else
    echo "  --  只给了本地包，跳过与 Release 资产的比对（用 --release 可全量校验）"
fi

echo "PASS: 发布包自洽（$(basename "$BUNDLE")）"
