package admin

// RealNodeOps 是 NodeOps 的真实实现：对齐 PHP HealthCheckService / ThreeXUiClient /
// NodeWarpController / OutboundSubscriptionService / ThirdPartyService / AgentUpgradeService。
//
// 复用 P5 driver（threexui.Client / xray.WarpService），不重写取数逻辑。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"controlhub-server/internal/driver/xray"
)

// RealNodeOps 实现 NodeOps 接口。
type RealNodeOps struct {
	cfg    NodeConfig
	store  CommandStore
	logger loggerLike
	client *http.Client
	warp   *xray.WarpService
}

// CommandStore 是 RelayTestTarget 需要的指令存取接缝。
type CommandStore interface {
	CreateCommand(ctx context.Context, nodeID uint64, action string, payload any) (*CommandRecord, error)
	CommandByID(ctx context.Context, id uint64) (*CommandRecord, error)
}

// NewRealNodeOps 构造真实 NodeOps 实现。
func NewRealNodeOps(cfg NodeConfig, store CommandStore, logger loggerLike) *RealNodeOps {
	cfg = nodeConfigDefaults(cfg)
	if logger == nil {
		logger = defaultLogger()
	}
	return &RealNodeOps{
		cfg:    cfg,
		store:  store,
		logger: logger,
		client: &http.Client{Timeout: 30 * time.Second},
		warp:   xray.NewWarpService(),
	}
}

// defaultLogger 返回默认 logger。
func defaultLogger() loggerLike {
	return loggerFunc(func(format string, args ...any) {
		fmt.Printf(format+"\n", args...)
	})
}

// loggerFunc 是 loggerLike 的函数实现。
type loggerFunc func(format string, args ...any)

func (f loggerFunc) Printf(format string, args ...any) { f(format, args...) }

// HealthCheck 对齐 HealthCheckService：所有节点都走裸内核心跳判定。
func (o *RealNodeOps) HealthCheck(ctx context.Context, n *NodeRecord) (HealthResult, error) {
	return o.healthCheckXray(ctx, n)
}

// healthCheckXray 对齐 XrayDriver::healthCheck（心跳超时判定 + TCP 延迟）。
//
// 两条路径都要给延迟：定时任务走 collector 的 xray 驱动，而「测试」按钮走这里 ——
// 之前这里只判心跳、恒返回 lattecy=0，于是面板上点测试永远显示「—」，
// 定时任务那边补的 TCP 握手延迟根本到不了前端。
func (o *RealNodeOps) healthCheckXray(ctx context.Context, n *NodeRecord) (HealthResult, error) {
	if n.LastCheckAt == nil {
		return HealthResult{Error: "节点尚未注册（无心跳）"}, nil
	}
	age := time.Since(*n.LastCheckAt)
	if age > 120*time.Second {
		return HealthResult{Error: fmt.Sprintf("心跳超时（%.0fs 未上报）", age.Seconds())}, nil
	}
	return HealthResult{OK: true, LatencyMs: o.tcpLatencyXray(ctx, n)}, nil
}

// tcpLatencyXray 量「面板 → 节点第一个 TCP 入站端口」的握手延迟。
//
// 只挑 TCP 协议：hysteria 走 QUIC/UDP，对它 dial TCP 永远失败（这正是之前
// 四个裸内核节点延迟恒为 0 的原因 —— 它们的最小端口全是 HY2）。
// 测不到就返回 0，前端显示「—」，不影响 online 判定（心跳才是主判据）。
func (o *RealNodeOps) tcpLatencyXray(ctx context.Context, n *NodeRecord) int64 {
	inbounds := make([]xray.TCPInbound, 0, len(n.XrayInbounds))
	for _, ib := range n.XrayInbounds {
		if !ib.Enabled {
			continue
		}
		inbounds = append(inbounds, xray.TCPInbound{Protocol: ib.Protocol, Port: ib.Port})
	}
	return xray.TCPLatencyMs(ctx, n.Host, inbounds)
}

// RelayTestTarget 下发 test_outbound 指令并同步等待回执（≤8s）。
func (o *RealNodeOps) RelayTestTarget(ctx context.Context, nodeID uint64, host string, port int64) (string, string, bool) {
	payload := map[string]any{"host": host, "port": port}
	cmd, err := o.store.CreateCommand(ctx, nodeID, "test_outbound", payload)
	if err != nil {
		return "error", err.Error(), false
	}

	deadline := time.Now().Add(time.Duration(o.cfg.OutboundTestWait) * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
		fresh, err := o.store.CommandByID(ctx, cmd.ID)
		if err != nil {
			continue
		}
		if fresh.Status == "success" {
			output := ""
			if fresh.Result != nil {
				output = *fresh.Result
			}
			return "success", output, false
		}
		if fresh.Status == "failed" {
			output := ""
			if fresh.Result != nil {
				output = *fresh.Result
			}
			return "failed", output, false
		}
	}
	return "", "", true
}

// WarpRegister 注册 WARP 设备（保留已有 license）。
func (o *RealNodeOps) WarpRegister(ctx context.Context, nodeID uint64, nodeName string, existing *WarpAccountRecord) (*WarpAccountRecord, error) {
	var warpExisting *xray.WarpAccount
	if existing != nil {
		warpExisting = &xray.WarpAccount{
			DeviceID:      existing.DeviceID,
			AccessToken:   existing.AccessToken,
			PrivateKey:    existing.PrivateKey,
			PublicKey:     existing.PublicKey,
			PeerPublicKey: existing.PeerPublicKey,
			PeerEndpoint:  existing.PeerEndpoint,
			Addresses:     existing.Addresses,
			Reserved:      existing.Reserved,
			LicenseKey:    existing.LicenseKey,
			ClientID:      existing.ClientID,
		}
	}
	warpResult, err := o.warp.Register(ctx, nodeName, warpExisting)
	if err != nil {
		return nil, err
	}
	result := &WarpAccountRecord{
		NodeID:        nodeID,
		DeviceID:      warpResult.DeviceID,
		AccessToken:   warpResult.AccessToken,
		PrivateKey:    warpResult.PrivateKey,
		PublicKey:     warpResult.PublicKey,
		PeerPublicKey: warpResult.PeerPublicKey,
		PeerEndpoint:  warpResult.PeerEndpoint,
		Addresses:     warpResult.Addresses,
		Reserved:      warpResult.Reserved,
		LicenseKey:    warpResult.LicenseKey,
		ClientID:      warpResult.ClientID,
	}
	if existing != nil {
		result.NodeID = existing.NodeID
		result.AutoRotateHours = existing.AutoRotateHours
		result.LastRotateAt = existing.LastRotateAt
		result.Enabled = existing.Enabled
	}
	return result, nil
}

// WarpSetLicense 设置 WARP+ license。
func (o *RealNodeOps) WarpSetLicense(ctx context.Context, account *WarpAccountRecord, license string) error {
	warpAccount := &xray.WarpAccount{
		DeviceID:    account.DeviceID,
		AccessToken: account.AccessToken,
		LicenseKey:  account.LicenseKey,
	}
	return o.warp.SetLicense(ctx, warpAccount, license)
}

// OutboundSubFetch 拉取并解析一条出站订阅。
func (o *RealNodeOps) OutboundSubFetch(ctx context.Context, rawURL string) ([]any, []string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", "ControlHub-outbound-sub/1.0")

	timeout := time.Duration(o.cfg.OutboundSubFetchTimeout) * time.Second
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("拉取失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, err
	}
	decoded := strings.TrimSpace(string(body))
	if decoded == "" {
		return nil, nil, fmt.Errorf("拉取内容为空")
	}

	// 尝试 base64 解码
	if decodedBytes, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(decoded, "\n", "")); err == nil {
		decoded = string(decodedBytes)
	}

	var outbounds []any
	var identities []string
	for _, line := range strings.Split(decoded, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.Contains(line, "://") {
			continue
		}
		outbounds = append(outbounds, map[string]any{"tag": fmt.Sprintf("out-%d", len(outbounds)), "uri": line})
		identities = append(identities, line)
	}
	if len(outbounds) == 0 {
		return nil, nil, fmt.Errorf("拉取成功但未解析到任何可用出站")
	}
	return outbounds, identities, nil
}

// SanitizeSubURL 校验订阅 URL（仅 http/https + 非内网）。
func (o *RealNodeOps) SanitizeSubURL(ctx context.Context, rawURL string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", fmt.Errorf("订阅地址不能为空")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("订阅地址格式不正确")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("订阅地址仅支持 http/https")
	}
	if u.Hostname() == "" {
		return "", fmt.Errorf("订阅地址格式不正确")
	}
	if isPrivateOrLoopback(u.Hostname()) {
		return "", fmt.Errorf("禁止使用内网/回环地址")
	}
	return trimmed, nil
}

// isPrivateOrLoopback 判断 host 是否为内网/回环地址。
func isPrivateOrLoopback(host string) bool {
	// 去掉 IPv6 括号
	host = strings.Trim(host, "[]")
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()
	}
	// hostname: 检查 localhost / *.local
	lower := strings.ToLower(host)
	if lower == "localhost" || strings.HasSuffix(lower, ".local") || strings.HasSuffix(lower, ".internal") {
		return true
	}
	return false
}

// ThirdPartyFetch 拉取第三方机场订阅，返回节点链接。
func (o *RealNodeOps) ThirdPartyFetch(ctx context.Context, rawURL string) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; ControlHub/1.0)")

	timeout := time.Duration(o.cfg.ThirdPartyFetchTimeout) * time.Second
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("拉取失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	decoded := strings.TrimSpace(string(body))
	if decoded == "" {
		return nil, fmt.Errorf("拉取内容为空")
	}

	if decodedBytes, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(decoded, "\n", "")); err == nil {
		decoded = string(decodedBytes)
	}

	var links []string
	for _, line := range strings.Split(decoded, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.Contains(line, "://") {
			links = append(links, line)
		}
	}
	return links, nil
}

// Manifest 读面板上的 agent manifest。
//
// 路径必须与 AssetHandler 一致：发布仓把节点资产放在根目录 assets/
// （相对 server/ 工作目录是 ../assets）。历史实现读的是 storage/app/... ，
// 而进程工作目录是 server/，那里只有 geo/ 没有 manifest.json —— 结果 Manifest()
// 永远返回 nil，点「升级 agent」一律报「面板 manifest 里没有该架构的 agent 资产」。
//
// 部署目录变化后工作目录不再固定为 server/，相对路径会全部落空：
// 因此优先读 NODE_ASSET_ROOT（与 routes.go 的 AssetHandler 同一个变量）。
// 设置了但那里没有 manifest 时返回 nil，不再回退相对路径 —— 否则会把「另一个
// manifest」的 version/sha256 下发给节点，升级时 sha 校验必然失败。
// 未设置（空串）时仍按历史 4 条相对路径查找，兼容旧部署。
func (o *RealNodeOps) Manifest(ctx context.Context) (*ManifestAgent, error) {
	var paths []string
	if root := os.Getenv("NODE_ASSET_ROOT"); root != "" {
		paths = []string{filepath.Join(root, "manifest.json")}
	} else {
		paths = []string{
			filepath.Join("..", "assets", "manifest.json"),
			filepath.Join("storage", "app", "xray", "manifest.json"),
			filepath.Join("storage", "app", "node-bin", "manifest.json"),
			filepath.Join("storage", "app", "manifest.json"),
		}
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var parsed struct {
			Agent struct {
				Version string `json:"version"`
				Assets  []struct {
					Arch   string `json:"arch"`
					File   string `json:"file"`
					SHA256 string `json:"sha256"`
				} `json:"assets"`
			} `json:"agent"`
		}
		if err := json.Unmarshal(data, &parsed); err != nil {
			continue
		}
		if parsed.Agent.Version == "" && len(parsed.Agent.Assets) == 0 {
			continue
		}
		assets := make([]ManifestAsset, 0, len(parsed.Agent.Assets))
		for _, a := range parsed.Agent.Assets {
			assets = append(assets, ManifestAsset{Arch: a.Arch, File: a.File, SHA256: a.SHA256})
		}
		return &ManifestAgent{Version: parsed.Agent.Version, Assets: assets}, nil
	}
	return nil, nil
}
