package nodeapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// 节点资产分发：逐行对齐 backend/app/Http/Controllers/Api/NodeAssetController.php。
//
// 全部公开端点（节点安装/注册前无凭据可鉴权）：
//   GET /node-bin/manifest.json         版本+架构清单（sha256 在此下发）
//   GET /node-bin/agent/{arch}          节点 agent 二进制（白名单 + sha256 复验）
//   GET /node-bin/gost-linux-{amd64,arm64}  gost 二进制（前置机隧道模式；manifest 的 gost 段取 default 版本）
//   GET /node-bin/{version}/{arch}.zip  内核二进制（白名单 + sha256 复验；本地缺失按 manifest url 拉取）
//   GET /node-bin/geo/{file}            geo 数据（geoip.dat / geosite.dat）
//   GET /node-install.sh                节点安装脚本
//   GET /node-agent.sh                  节点 agent 脚本
//
// 目录布局（与 PHP 的 storage_path('app/xray/…') 一致）：
//   <AssetRoot>/manifest.json
//   <AssetRoot>/node-bin/agent/<file>
//   <AssetRoot>/node-bin/<version>/<file>
//   <AssetRoot>/gost/<file>             （gost 缓存目录，不入库，见 assets/.gitignore）
//   <AssetRoot>/geo/<file>              （GeodataService::dir()）
//   <AssetRoot>/node-install.sh / node-agent.sh

// AssetHandler 提供节点资产端点。
type AssetHandler struct {
	// Root 是资产目录（发布仓根目录 assets/）的绝对路径。
	Root string
	// GeoRoot 是 geo 数据目录（PANEL_GEODATA_DIR；空则 <Root>/geo）。
	GeoRoot string
	// httpClient 是 agent 二进制远端兜底下载用的客户端（NewAssetHandler 按 env 初始化；测试可替换）。
	httpClient *http.Client
}

// assetDownloadTimeoutEnv 覆盖远端兜底下载超时（秒），默认 60s。
const (
	assetDownloadTimeoutEnv     = "NODE_ASSET_DOWNLOAD_TIMEOUT"
	defaultAssetDownloadTimeout = 60 * time.Second
)

// newAssetHTTPClient 按 NODE_ASSET_DOWNLOAD_TIMEOUT（秒）构造下载客户端。
func newAssetHTTPClient() *http.Client {
	timeout := defaultAssetDownloadTimeout
	if raw := strings.TrimSpace(os.Getenv(assetDownloadTimeoutEnv)); raw != "" {
		if secs, err := strconv.Atoi(raw); err == nil && secs > 0 {
			timeout = time.Duration(secs) * time.Second
		}
	}
	return &http.Client{Timeout: timeout}
}

// NewAssetHandler 构造 AssetHandler；root 为空时用 ../assets（发布仓根目录资产）。
func NewAssetHandler(root, geoRoot string) *AssetHandler {
	if strings.TrimSpace(root) == "" {
		root = filepath.Join("..", "assets")
	}
	return &AssetHandler{Root: root, GeoRoot: geoRoot, httpClient: newAssetHTTPClient()}
}

// assetArchMap 是内核二进制白名单（对齐 ARCH_MAP）。
var assetArchMap = map[string]string{
	"linux-64": "Xray-linux-64.zip",
}

// gostArchMap 是 gost 路由短名 → manifest arch 键的映射。
//
// 路由对外用 `gost-linux-<arch>`（amd64/arm64，与 GitHub Release 的文件名一致），
// manifest 的 arch 键沿用 xray 那套 linux-64 / linux-arm64，两者在这里对齐。
var gostArchMap = map[string]string{
	"amd64": "linux-64",
	"arm64": "linux-arm64",
}

// geoFilePattern 复刻 PHP 路由的 `->where('file', '[a-zA-Z0-9._-]+\.dat')`。
var geoFilePattern = regexp.MustCompile(`^[a-zA-Z0-9._-]+\.dat$`)

// geoFiles 是 geo 分发白名单（对齐 GeodataService::FILES 的键）。
var geoFiles = map[string]bool{
	"geoip.dat":   true,
	"geosite.dat": true,
}

// jsonError 复刻 NodeAssetController 的 `response()->json(['code'=>N,'msg'=>…], N)`。
//
// 注意：这组端点的 http status 就是 code（与 node-api 的「http 200 信封」不同），
// 因为它们是文件下载语义，安装脚本按 http status 判成败。
func jsonError(c *gin.Context, status int, message string) {
	writePHPJSON(c, status, Object{
		{Key: "code", Value: status},
		{Key: "msg", Value: message},
	})
}

// Manifest 复刻 manifest()：原样返回 manifest.json（不套 {code,data} 信封）。
func (h *AssetHandler) Manifest(c *gin.Context) {
	p := filepath.Join(h.Root, "manifest.json")
	f, err := os.Open(p)
	if err != nil {
		jsonError(c, http.StatusNotFound, "asset manifest not found")
		return
	}
	defer f.Close()

	data, err := io.ReadAll(f)
	if err != nil {
		jsonError(c, http.StatusNotFound, "asset manifest not found")
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", data)
}

// AgentBinary 复刻 agentBinary($arch)：白名单架构 + manifest 查表 + sha256 复验后下发。
//
// agent 二进制不进 git 仓库，只放 GitHub Release 附件（#116）：
//   - 本地文件存在且 sha256 一致 → 直接下发（离线/内网部署照旧，不联网）；
//   - 本地缺失/被污染且 manifest 带 url → 从 Release 下载 → sha256 复验 → 落盘缓存 → 下发，
//     后续请求命中本地，不再重复下载；
//   - 本地缺失/被污染且无 url → 维持原有报错（missing / checksum mismatch）。
func (h *AssetHandler) AgentBinary(c *gin.Context) {
	arch := c.Param("arch")
	if _, ok := assetArchMap[arch]; !ok {
		jsonError(c, http.StatusNotFound, "unknown arch: "+arch)
		return
	}

	manifest, ok := h.readManifest(c)
	if !ok {
		return
	}

	asset := findAsset(manifest, "agent", "", arch)
	if asset == nil {
		jsonError(c, http.StatusNotFound, "agent asset missing: "+arch)
		return
	}

	p := filepath.Join(h.Root, "node-bin", "agent", asset.File)

	// 本地可用（含离线/内网）→ 维持现状；否则按 manifest 的 url 拉取。
	if !h.ensureRemoteAsset(c, p, asset) {
		return
	}

	h.serveVerified(c, p, asset, "application/octet-stream",
		"agent asset missing on panel", "agent checksum mismatch, refusing to serve")
}

// GostBinary 分发 gost 二进制（前置机隧道模式）：
//   - 路由段是静态的 `gost-linux-<arch>`，arch 短名由 RegisterRoutes 写回 Params；
//   - 版本由 manifest 的 gost.default 决定（不像内核那样对外暴露版本段）；
//   - 本地 <Root>/gost/<file> 缺失或被改且 manifest 带 url → ensureRemoteAsset 现拉 + 校验 + 缓存，
//     缓存命中后不再联网（与 agent / 内核共用同一套下载逻辑）。
func (h *AssetHandler) GostBinary(c *gin.Context) {
	arch := c.Param("arch")
	manifestArch, ok := gostArchMap[arch]
	if !ok {
		jsonError(c, http.StatusNotFound, "gost asset missing: "+arch)
		return
	}

	manifest, ok := h.readManifest(c)
	if !ok {
		return
	}

	asset := findGostAsset(manifest, manifestArch)
	if asset == nil {
		// manifest 无 gost 段 / 无 default 版本 / 该 arch 不存在，对外统一 404（报请求方用的短名）。
		jsonError(c, http.StatusNotFound, "gost asset missing: "+arch)
		return
	}

	p := filepath.Join(h.Root, "gost", asset.File)

	if !h.ensureRemoteAsset(c, p, asset) {
		return
	}

	// gost Release 发的是 .tar.gz 打包件，安装脚本原样落盘后 tar 解开。
	h.serveVerified(c, p, asset, "application/gzip",
		"gost asset missing on panel", "gost checksum mismatch, refusing to serve")
}

// Binary 复刻 binary($version, $arch)：arch 兼容短名与 `Xray-linux-64` 两种写法。
func (h *AssetHandler) Binary(c *gin.Context) {
	version := c.Param("version")
	// 路由捕获的是 `<arch>.zip` 的 arch 段（gin 的 :arch 不带扩展名，见 Routes）。
	arch := strings.TrimSuffix(c.Param("arch"), ".zip")
	arch = strings.TrimPrefix(arch, "Xray-")

	if _, ok := assetArchMap[arch]; !ok {
		jsonError(c, http.StatusNotFound, "unknown arch: "+arch)
		return
	}

	manifest, ok := h.readManifest(c)
	if !ok {
		return
	}

	asset := findAsset(manifest, "versions", version, arch)
	if asset == nil {
		jsonError(c, http.StatusNotFound, fmt.Sprintf("unknown version/arch: %s/%s", version, arch))
		return
	}

	p := filepath.Join(h.Root, "node-bin", version, asset.File)

	// 内核 zip 同样不进 git（20MB+，issue #138）：本地可用就直接下发（离线/内网照旧）；
	// 缺失/被污染且 manifest 带 url → 从上游下载 → sha256 复验 → 落盘缓存。
	if !h.ensureRemoteAsset(c, p, asset) {
		return
	}

	h.serveVerified(c, p, asset, "application/zip",
		"asset missing on panel", "asset checksum mismatch, refusing to serve")
}

// Geo 复刻 geo($file)：白名单文件名 + 存在性检查后下发（带 X-SHA256）。
func (h *AssetHandler) Geo(c *gin.Context) {
	name := c.Param("file")
	if !geoFiles[name] {
		// PHP 侧对不在白名单的文件直接 404（路由 where 已限 .dat，但内容仍需白名单）。
		jsonError(c, http.StatusNotFound, "unknown geo file: "+name)
		return
	}

	p := filepath.Join(h.geoRoot(), name)
	info, err := os.Stat(p)
	if err != nil || info.IsDir() {
		jsonError(c, http.StatusNotFound, "geo file not downloaded yet")
		return
	}

	sum, err := sha256File(p)
	if err != nil {
		jsonError(c, http.StatusNotFound, "geo file not downloaded yet")
		return
	}
	// 头必须在写响应体之前设置（http.ServeFile 之后写的头不会生效）。
	c.Header("X-SHA256", sum)
	c.Header("Content-Type", "application/octet-stream")
	c.FileAttachment(p, name)
}

// NodeInstall 复刻 nodeInstall()：assets/node-install.sh。
func (h *AssetHandler) NodeInstall(c *gin.Context) { h.serveScript(c, "node-install.sh") }

// NodeAgent 复刻 nodeAgent()：assets/node-agent.sh。
func (h *AssetHandler) NodeAgent(c *gin.Context) { h.serveScript(c, "node-agent.sh") }

func (h *AssetHandler) serveScript(c *gin.Context, name string) {
	p := filepath.Join(h.Root, name)
	if info, err := os.Stat(p); err != nil || info.IsDir() {
		jsonError(c, http.StatusInternalServerError, name+" missing on panel")
		return
	}
	// 与 PHP 的 response()->file($path, ['Content-Type' => 'text/plain; charset=utf-8']) 一致。
	// 注意头必须在 ServeFile 之前设置。
	c.Header("Content-Type", "text/plain; charset=utf-8")
	c.File(p)
}

func (h *AssetHandler) geoRoot() string {
	if strings.TrimSpace(h.GeoRoot) != "" {
		return h.GeoRoot
	}
	return filepath.Join(h.Root, "geo")
}

// manifestAsset 是 manifest 里的一条资产。
type manifestAsset struct {
	Arch   string `json:"arch"`
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	// URL 是面板本地缺文件时的远端兜底地址（agent 二进制放 GitHub Release 附件，不进 git）。
	// 空表示只能走本地（旧 manifest 无此字段 → 行为不变）。
	URL string `json:"url,omitempty"`
}

type manifestSection struct {
	Assets []manifestAsset `json:"assets"`
}

func (h *AssetHandler) readManifest(c *gin.Context) (map[string]json.RawMessage, bool) {
	p := filepath.Join(h.Root, "manifest.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "asset manifest missing on panel")
		return nil, false
	}
	var manifest map[string]json.RawMessage
	if err := json.Unmarshal(raw, &manifest); err != nil {
		// PHP 的 json_decode(…, true) ?? [] 会把损坏的清单当空数组 →
		// 后续 firstWhere 找不到 → 404 "asset missing"。
		return map[string]json.RawMessage{}, true
	}
	return manifest, true
}

// findAsset 复刻 collect($manifest[$section][$key]['assets'] ?? [])->firstWhere('arch', $arch)。
// section="agent" 时 key 忽略（agent 段是平铺的 {"assets":[…]}）。
func findAsset(manifest map[string]json.RawMessage, section, key, arch string) *manifestAsset {
	raw, ok := manifest[section]
	if !ok {
		return nil
	}

	var sectionRaw = raw
	if key != "" {
		var versions map[string]json.RawMessage
		if err := json.Unmarshal(raw, &versions); err != nil {
			return nil
		}
		entry, ok := versions[key]
		if !ok {
			return nil
		}
		sectionRaw = entry
	}

	var sec manifestSection
	if err := json.Unmarshal(sectionRaw, &sec); err != nil {
		return nil
	}
	for i := range sec.Assets {
		if sec.Assets[i].Arch == arch {
			return &sec.Assets[i]
		}
	}
	return nil
}

// gostManifestSection 是 manifest 的 gost 段：
// {"default":"3.3.3","versions":{"3.3.3":{"assets":[…]}}}。
//
// 比 xray 多一层：xray 的 versions 在顶层，gost 的 versions 嵌在 gost 段里，
// 所以不能直接复用 findAsset(manifest, "versions", …)。
type gostManifestSection struct {
	Default  string                     `json:"default"`
	Versions map[string]manifestSection `json:"versions"`
}

// findGostAsset 在 gost.default 指明的那个版本里按 manifest arch 键取资产。
// 无 gost 段 / default 指向的版本不存在 / 该 arch 没有条目 → nil（调用方统一 404）。
func findGostAsset(manifest map[string]json.RawMessage, arch string) *manifestAsset {
	raw, ok := manifest["gost"]
	if !ok {
		return nil
	}
	var sec gostManifestSection
	if err := json.Unmarshal(raw, &sec); err != nil {
		return nil
	}
	version, ok := sec.Versions[sec.Default]
	if !ok {
		return nil
	}
	for i := range version.Assets {
		if version.Assets[i].Arch == arch {
			return &version.Assets[i]
		}
	}
	return nil
}

// GostAsset 是 gost 分发条目（manifest gost 段的一行）的导出视图。
//
// 面板侧的 gost 服务端托管（subscription 包）与 /node-bin/gost-linux-<arch> 共用同一份
// 清单解析：格式只有一处实现，不会出现「分发按新格式、托管还读旧格式」的漂移。
type GostAsset struct {
	Arch   string
	File   string
	SHA256 string
	Size   int64
	URL    string
}

// GostManifestArch 把运行时 GOARCH 映射成 manifest 的 arch 键
// （amd64 → linux-64，arm64 → linux-arm64）。
func GostManifestArch(goarch string) (string, bool) {
	arch, ok := gostArchMap[goarch]
	return arch, ok
}

// LoadGostAsset 读 manifest.json，返回 gost.default 版本下 goarch 对应的条目。
//
// 出错一律返回 error（调用方只记日志、下轮重试）：清单缺失/损坏/没有该 arch 都不能
// 当作「不需要 gost」静默跳过。
func LoadGostAsset(manifestPath, goarch string) (*GostAsset, error) {
	arch, ok := GostManifestArch(goarch)
	if !ok {
		return nil, fmt.Errorf("不支持的 CPU 架构 %q（gost 只有 amd64 / arm64）", goarch)
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("读取资产清单失败: %w", err)
	}
	var manifest map[string]json.RawMessage
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, fmt.Errorf("资产清单格式错误: %w", err)
	}
	asset := findGostAsset(manifest, arch)
	if asset == nil {
		return nil, fmt.Errorf("资产清单缺 gost 条目（arch=%s）", arch)
	}
	if strings.TrimSpace(asset.SHA256) == "" {
		return nil, fmt.Errorf("资产清单的 gost 条目缺 sha256（arch=%s）", arch)
	}
	return &GostAsset{
		Arch:   asset.Arch,
		File:   asset.File,
		SHA256: asset.SHA256,
		Size:   asset.Size,
		URL:    asset.URL,
	}, nil
}

// serveVerified 复刻「文件存在 + sha256 复验」后再下发。
func (h *AssetHandler) serveVerified(c *gin.Context, filePath string, asset *manifestAsset, contentType, missingMsg, checksumMsg string) {
	if info, err := os.Stat(filePath); err != nil || info.IsDir() {
		jsonError(c, http.StatusInternalServerError, missingMsg)
		return
	}

	sum, err := sha256File(filePath)
	if err != nil {
		jsonError(c, http.StatusInternalServerError, missingMsg)
		return
	}
	if !strings.EqualFold(sum, asset.SHA256) {
		// 面板侧最后一道校验：仓库被误改/污染时拒发（别把坏文件推给节点）。
		jsonError(c, http.StatusInternalServerError, checksumMsg)
		return
	}

	// 头必须在 ServeFile 之前设置。PHP 用 response()->download() 下发，带
	// Content-Disposition: attachment + 明确 Content-Type。
	c.Header("X-SHA256", asset.SHA256)
	c.Header("Content-Type", contentType)
	c.FileAttachment(filePath, path.Base(asset.File))
}

// errAssetChecksum 表示下载内容与 manifest 的 sha256 不符（防投毒，绝不落盘/下发）。
var errAssetChecksum = errors.New("asset checksum mismatch, refusing to serve")

// ensureRemoteAsset 保证 filePath 处有一份 sha256 对得上的资产：
// 本地已一致 → 直接用（离线/内网部署不联网）；本地缺失/被污染且 manifest 带 url →
// 下载 + 复验 + 落盘缓存，后续请求命中本地不再重复下载。
// 返回 false 表示失败，响应已由本函数写好（agent 二进制与内核 zip 共用这套逻辑）。
func (h *AssetHandler) ensureRemoteAsset(c *gin.Context, filePath string, asset *manifestAsset) bool {
	if localAssetMatches(filePath, asset.SHA256) || strings.TrimSpace(asset.URL) == "" {
		return true
	}
	if err := h.fetchRemoteAsset(asset, filePath); err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, errAssetChecksum) {
			status = http.StatusInternalServerError
		}
		jsonError(c, status, err.Error())
		return false
	}
	return true
}

// localAssetMatches 判断本地文件存在且 sha256 与 manifest 一致。
func localAssetMatches(filePath, wantSHA string) bool {
	info, err := os.Stat(filePath)
	if err != nil || info.IsDir() {
		return false
	}
	sum, err := sha256File(filePath)
	if err != nil {
		return false
	}
	return wantSHA != "" && strings.EqualFold(sum, wantSHA)
}

// fetchRemoteAsset 从 asset.URL 下载资产（agent 二进制 / 内核 zip / gost 压缩包共用）
// 并缓存到本地原路径。
func (h *AssetHandler) fetchRemoteAsset(asset *manifestAsset, target string) error {
	return FetchRemoteAsset(h.httpClient, asset.URL, asset.SHA256, target)
}

// FetchRemoteAsset 下载 url 到 target 并校验 sha256，失败不落盘。
//
// 边下边算 sha256，只有与期望值一致才写盘：临时文件 + 原子 rename，
// 中途失败或内容不符都不会留下半截缓存（后续请求照旧走本地 serveVerified）。
//
// 导出原因：面板自身作为客户端时也要下载资产 —— 托管 gost 服务端（subscription 包）
// 必须和分发走同一套「校验不过绝不落盘」的实现，不能各写一份。
func FetchRemoteAsset(client *http.Client, url, wantSHA, target string) error {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("download asset from upstream failed: %w", err)
	}
	req.Header.Set("User-Agent", "ControlHub-Asset/1.0")

	cli := client
	if cli == nil {
		cli = newAssetHTTPClient()
	}
	resp, err := cli.Do(req)
	if err != nil {
		return fmt.Errorf("download asset from upstream failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("download asset from upstream failed: HTTP %d", resp.StatusCode)
	}

	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("cache asset failed: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".asset-download-*")
	if err != nil {
		return fmt.Errorf("cache asset failed: %w", err)
	}
	tmpPath := tmp.Name()
	discard := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}

	hash := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, hash), resp.Body); err != nil {
		return discard(fmt.Errorf("download asset from upstream failed: %w", err))
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("cache asset failed: %w", err)
	}
	if sum := hex.EncodeToString(hash.Sum(nil)); !strings.EqualFold(sum, wantSHA) {
		_ = os.Remove(tmpPath)
		return errAssetChecksum
	}
	// 与仓库里原有的 0644 保持一致（CreateTemp 默认 0600）。
	_ = os.Chmod(tmpPath, 0o644)
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("cache asset failed: %w", err)
	}
	return nil
}

func sha256File(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// RegisterAssetRoutes 把资产端点挂到 r 上（公开，无鉴权）。
//
// 路由顺序对齐 PHP：agent 段必须排在 {version}/{arch}.zip 之前，
// 但 gin 的静态段优先于参数段，两者不会互相吞（已用真实注册验证）。
func (h *AssetHandler) RegisterRoutes(r gin.IRouter) {
	r.GET("/node-install.sh", h.NodeInstall)
	r.GET("/node-agent.sh", h.NodeAgent)
	r.GET("/node-bin/manifest.json", h.Manifest)
	r.GET("/node-bin/agent/:arch", h.AgentBinary)
	// gost 二进制（前置机隧道模式）：两段静态路由，与静态的 manifest.json 不冲突，
	// 也不与下面 `:version/:arch` 两段参数路由重叠（这里是 /node-bin 后仅一段）。
	// 静态段没有参数，按既有写法把 arch 短名写回 Params 再交给同一个 handler。
	r.GET("/node-bin/gost-linux-amd64", func(c *gin.Context) {
		c.Params = append(c.Params[:0], gin.Param{Key: "arch", Value: "amd64"})
		h.GostBinary(c)
	})
	r.GET("/node-bin/gost-linux-arm64", func(c *gin.Context) {
		c.Params = append(c.Params[:0], gin.Param{Key: "arch", Value: "arm64"})
		h.GostBinary(c)
	})
	// PHP 侧对 geo 路由有 `->where('file', '[a-zA-Z0-9._-]+\.dat')` 约束：
	// 非 .dat 直接不命中路由（框架级 404），不会走到「未知 geo 文件」分支。
	r.GET("/node-bin/geo/:file", func(c *gin.Context) {
		if !geoFilePattern.MatchString(c.Param("file")) {
			c.Status(http.StatusNotFound)
			return
		}
		h.Geo(c)
	})
	// PHP 的路由是 `/node-bin/{version}/{arch}.zip`：后缀是路由的一部分。
	// gin 不允许「参数段内嵌静态后缀」，因此这里把 `.zip` 拆成独立段再校验，
	// 效果等价（缺后缀/错后缀都不命中 → 404，不会进到 handler）。
	r.GET("/node-bin/:version/:arch", func(c *gin.Context) {
		arch := c.Param("arch")
		if !strings.HasSuffix(arch, ".zip") {
			c.Status(http.StatusNotFound)
			return
		}
		// 把去掉后缀的 arch 写回参数，handler 内的 TrimSuffix 逻辑因此可以简化。
		c.Params = append(c.Params[:0], gin.Param{Key: "version", Value: c.Param("version")},
			gin.Param{Key: "arch", Value: arch})
		h.Binary(c)
	})
}

// RegisterNodeAPIRoutes 把六端点挂到 r 上（node.auth 鉴权）。
func (h *Handler) RegisterRoutes(r gin.IRouter) {
	group := r.Group("/api/node-api", h.NodeAuth())
	group.POST("/register", h.Register)
	group.GET("/config", h.Config)
	group.POST("/push", h.Push)
	group.POST("/alive", h.Alive)
	group.POST("/execute", h.Execute)
	group.POST("/ack", h.Ack)
}
