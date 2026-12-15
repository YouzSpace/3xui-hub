#!/usr/bin/env bash
# 在 GoReleaser 打包前构建节点 agent，并把 sha256/size/url 回写进 assets/manifest.json。
#
# 为什么必须放在打包之前：
#   旧流程是「goreleaser 打包 → 另一个 job 下载产物回写 manifest」，于是 tar.gz 里
#   带的永远是上一版的 manifest（sha256/size/url 全滞后）。后果两种：
#     - 全新安装：面板按旧 url 拉到旧 agent，sha 恰好对上旧清单 → 装上的是旧 agent，
#       版本号却显示已 bump，安全修复静默不生效；
#     - 升级安装：shared/assets/node-bin/agent 里留着旧文件，与新 manifest 的 sha
#       不符 → ensureRemoteAsset 重下也对不上 → 节点安装报 checksum mismatch。
#   把构建挪到打包前，包内清单与包内二进制天然一致，不依赖任何二次回写。
#
# agent 只编译这一次：.goreleaser.yaml 里已删掉 agent 的 builds，改由本脚本产出，
# 再经 archives.files 打进部署整包、经 release.extra_files 作为独立 Release 资产上传。
# 一次编译 = 不可能出现两份不同的字节。
#
# 环境变量：
#   TAG           必填，v 开头（goreleaser 的 hook 里由 GORELEASER_CURRENT_TAG 提供）
#   AGENT_VERSION 可选，缺省读 manifest 的 agent.version（本地只在 agent 源码真变时 bump）
#   OUT_DIR       可选，默认 <repo>/build/agent
#   GITHUB_REPOSITORY 可选，CI 自动注入；本地从 git remote 推断，用于拼 url
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

MANIFEST="assets/manifest.json"
OUT_DIR="${OUT_DIR:-$ROOT/build/agent}"
ASSET_NAME="controlhub-agent-linux-64"

TAG="${TAG:-${GORELEASER_CURRENT_TAG:-}}"
if [ -z "$TAG" ]; then
    echo "prepare-agent: 缺少 TAG（只允许在 release 流程里跑）" >&2
    exit 1
fi

if [ -z "${AGENT_VERSION:-}" ]; then
    AGENT_VERSION="$(python3 -c "import json;print(json.load(open('$MANIFEST'))['agent']['version'])")"
fi

REPO="${GITHUB_REPOSITORY:-}"
if [ -z "$REPO" ]; then
    REPO="$(git config --get remote.origin.url | sed -E 's#.*github\.com[:/](.+)\.git$#\1#')"
fi

echo "prepare-agent: 构建 ${ASSET_NAME}（agent v${AGENT_VERSION}，tag ${TAG}，repo ${REPO}）"

mkdir -p "$OUT_DIR"
(
    cd agent
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
        go build -trimpath -buildvcs=false \
        -ldflags "-s -w -buildid= -X main.agentVersion=${AGENT_VERSION}" \
        -o "$OUT_DIR/$ASSET_NAME" .
)

# 哈希与大小在 shell 里算，python 只负责改 JSON（避免把 MSYS 路径传给原生 Windows python）。
SHA="$(sha256sum "$OUT_DIR/$ASSET_NAME" | cut -d' ' -f1)"
SIZE="$(wc -c < "$OUT_DIR/$ASSET_NAME" | tr -d ' \r\n')"

python3 - "$MANIFEST" "$SHA" "$SIZE" "$AGENT_VERSION" "$TAG" "$REPO" <<'PY'
import json, sys

manifest_path, sha, size, version, tag, repo = sys.argv[1:7]
with open(manifest_path, encoding="utf-8") as f:
    m = json.load(f)

m.setdefault("agent", {})["version"] = version
m["agent"]["assets"] = [{
    "arch": "linux-64",
    "file": "controlhub-agent-linux-64",
    "sha256": sha,
    "size": int(size),
    "url": f"https://github.com/{repo}/releases/download/{tag}/controlhub-agent-linux-64",
}]

with open(manifest_path, "w", encoding="utf-8") as f:
    json.dump(m, f, indent=2, ensure_ascii=False)
    f.write("\n")

print(f"prepare-agent: manifest 已更新（version={version}，sha256={sha[:16]}…，size={size}）")
PY
