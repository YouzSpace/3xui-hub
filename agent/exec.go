package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// runCommand 执行一条面板指令（adu / rmu / test_outbound / reality_scan / upgrade /
// geodata_sync / port_probe / firewall_hop_* / sysctl_apply / client_list /
// cert_status / cert_issue）。
//
// 这里刻意不提供通用 exec：面板密钥一旦泄露，任意 shell 等于全部节点的 root 后门。
// 每个 action 都是窄接口 + 参数白名单（issue #94 R6）。
func runCommand(p Paths, cmd Command) AckResult {
	switch cmd.Action {
	case "adu":
		return runAdu(p, cmd)
	case "rmu":
		return runRmu(p, cmd)
	case "test_outbound":
		return runTestOutbound(p, cmd)
	case "reality_scan":
		return runRealityScan(p, cmd)
	case "upgrade":
		return runUpgrade(p, cmd)
	case "geodata_sync":
		return runGeodataSync(p, cmd)
	case "port_probe":
		return runPortProbe(p, cmd)
	case "firewall_hop_apply":
		return runFirewallHopApply(p, cmd)
	case "firewall_hop_remove":
		return runFirewallHopRemove(p, cmd)
	case "firewall_hop_status":
		return runFirewallHopStatus(p, cmd)
	case "sysctl_apply":
		return runSysctlApply(p, cmd)
	case "client_list":
		return runClientList(p, cmd)
	case "cert_status":
		return runCertStatus(p, cmd)
	case "cert_issue":
		return runCertIssue(p, cmd)
	default:
		return AckResult{ID: cmd.ID, Success: false, Output: "unknown action: " + cmd.Action}
	}
}

// runAdu 新增/更新用户：载荷即完整入站片段 JSON，落盘后喂 `xray api adu`。
//
// hysteria 入站不支持 adu（内核回 "unsupported inbound type ... Added 0 user(s)"），
// 此时退化为整条入站 rmi+adi 热替换（见 hotReloadInbound），不重启内核。
func runAdu(p Paths, cmd Command) AckResult {
	path := filepath.Join(p.Tmp, fmt.Sprintf("adu_%d.json", cmd.ID))
	if err := os.WriteFile(path, cmd.Payload, 0o600); err != nil {
		return AckResult{ID: cmd.ID, Success: false, Output: "写入载荷失败: " + err.Error()}
	}
	out, err := xrayAPI(p, 30*time.Second, "adu", apiServerFlag(), path)
	if err != nil {
		return AckResult{ID: cmd.ID, Success: false, Output: truncate(out, 1500)}
	}
	low := strings.ToLower(out)
	// xray api adu 构建失败时退出码仍是 0，只把错误打在输出里（实测 v26.3.27：
	// "processing inbound: ... failed to build config: ..."）。必须按输出判失败，
	// 否则面板把「用户根本没加进内核」当成功，热应用静默失效、用户直接断连。
	if strings.Contains(low, "failed") {
		return AckResult{ID: cmd.ID, Success: false, Output: truncate(out, 1500)}
	}
	// hysteria 的 adu 是"不支持"而不是"失败"，同样不能当成功：改成整条入站热替换。
	if strings.Contains(low, "unsupported inbound type") {
		return hotReloadInbound(p, cmd)
	}
	return AckResult{ID: cmd.ID, Success: true, Output: truncate(out, 1500)}
}

// hotReloadMu 串行化 rmi+adi：并发两条会把同一入站互相删掉。
var hotReloadMu sync.Mutex

// hotReloadInbound 是 adu 对 hysteria 不可用时的兜底：把 config.json 里同 tag 的
// **全量**入站取出来，合并本条 adu 载荷里的 client（按 email 替换/追加），再用
// `rmi` + `adi` 在运行中的内核里整条替换。
//
// 为什么不能直接用 adu 载荷：那里只有当前这一个用户，拿去 adi 会把同入站的别人一起删掉。
// 代价：该入站上的 hysteria 连接瞬断（vless 等其它入站不受影响、内核不重启）。
func hotReloadInbound(p Paths, cmd Command) AckResult {
	var frag struct {
		Inbounds []json.RawMessage `json:"inbounds"`
	}
	if err := json.Unmarshal(cmd.Payload, &frag); err != nil || len(frag.Inbounds) == 0 {
		return AckResult{ID: cmd.ID, Success: false, Output: "adu 不支持该入站，且载荷无法解析"}
	}
	var one struct {
		Tag      string `json:"tag"`
		Settings struct {
			Clients []map[string]any `json:"clients"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(frag.Inbounds[0], &one); err != nil || one.Tag == "" {
		return AckResult{ID: cmd.ID, Success: false, Output: "adu 不支持该入站，且载荷缺少 tag"}
	}

	hotReloadMu.Lock()
	defer hotReloadMu.Unlock()

	raw, err := os.ReadFile(p.Config)
	if err != nil {
		return AckResult{ID: cmd.ID, Success: false, Output: "读取 config.json 失败: " + err.Error()}
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return AckResult{ID: cmd.ID, Success: false, Output: "config.json 解析失败: " + err.Error()}
	}
	full := findInbound(cfg, one.Tag)
	if full == nil {
		return AckResult{ID: cmd.ID, Success: false, Output: "config.json 里没有入站 " + one.Tag + "，无法热替换"}
	}
	mergeInboundClients(full, one.Settings.Clients)

	payload, err := json.Marshal(map[string]any{"inbounds": []any{full}})
	if err != nil {
		return AckResult{ID: cmd.ID, Success: false, Output: "构造热替换载荷失败: " + err.Error()}
	}
	tmp := filepath.Join(p.Tmp, fmt.Sprintf("hot_%d.json", cmd.ID))
	if err := os.WriteFile(tmp, payload, 0o600); err != nil {
		return AckResult{ID: cmd.ID, Success: false, Output: "写入热替换载荷失败: " + err.Error()}
	}
	defer os.Remove(tmp)

	// 旧入站可能不存在（首次加人），rmi 失败不阻断。
	_, _ = xrayAPI(p, 15*time.Second, "rmi", apiServerFlag(), one.Tag)
	out, err := xrayAPI(p, 30*time.Second, "adi", apiServerFlag(), tmp)
	low := strings.ToLower(out)
	if err != nil || strings.Contains(low, "failed") || strings.Contains(low, "no valid inbound") {
		// 热替换失败就重启内核兜底（config.json 是冷启动的权威副本，重启一定回到正确状态）。
		restartKernel(p)
		return AckResult{ID: cmd.ID, Success: false, Output: "热替换失败，已重启内核兜底: " + truncate(out, 1400)}
	}
	return AckResult{ID: cmd.ID, Success: true, Output: "adu unsupported → 入站 " + one.Tag + " 热替换成功"}
}

// findInbound 在 xray 配置里按 tag 找入站对象。
func findInbound(cfg map[string]any, tag string) map[string]any {
	list, _ := cfg["inbounds"].([]any)
	for _, item := range list {
		if m, ok := item.(map[string]any); ok && m["tag"] == tag {
			return m
		}
	}
	return nil
}

// mergeInboundClients 把新 client 合并进入站的 settings.clients：
// 同 email 替换、否则追加（与面板"按 email 定位用户"的口径一致）。
func mergeInboundClients(inbound map[string]any, add []map[string]any) {
	settings, _ := inbound["settings"].(map[string]any)
	if settings == nil {
		settings = map[string]any{}
		inbound["settings"] = settings
	}
	existing, _ := settings["clients"].([]any)
	byEmail := make(map[string]int, len(existing))
	for i, item := range existing {
		if m, ok := item.(map[string]any); ok {
			if e, ok := m["email"].(string); ok {
				byEmail[e] = i
			}
		}
	}
	for _, c := range add {
		email, _ := c["email"].(string)
		if email != "" {
			if i, ok := byEmail[email]; ok {
				existing[i] = c
				continue
			}
		}
		existing = append(existing, c)
	}
	settings["clients"] = existing
}

// runRmu 移除用户：payload = {tag, emails[]}。
func runRmu(p Paths, cmd Command) AckResult {
	var payload struct {
		Tag    string   `json:"tag"`
		Emails []string `json:"emails"`
	}
	if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
		return AckResult{ID: cmd.ID, Success: false, Output: "载荷解析失败: " + err.Error()}
	}
	if payload.Tag == "" {
		payload.Tag = "vless-reality"
	}
	if len(payload.Emails) == 0 {
		return AckResult{ID: cmd.ID, Success: true, Output: "no emails"}
	}
	// 这些值会直接进 xray 的 argv：以 '-' 开头会被 flag 解析当成选项
	// （例如 email 传 "--server=1.2.3.4:1" 能把 rmu 打到别的实例上，
	// 面板侧还收到 success）。tag 同理，这里一并挡掉。
	if strings.HasPrefix(payload.Tag, "-") {
		return AckResult{ID: cmd.ID, Success: false, Output: "非法的 tag: " + payload.Tag}
	}
	for _, e := range payload.Emails {
		if strings.HasPrefix(e, "-") {
			return AckResult{ID: cmd.ID, Success: false, Output: "非法的 email: " + e}
		}
	}

	args := append([]string{"rmu", apiServerFlag(), "-tag=" + payload.Tag}, payload.Emails...)
	out, err := xrayAPI(p, 30*time.Second, args...)
	if err != nil {
		return AckResult{ID: cmd.ID, Success: false, Output: truncate(out, 1500)}
	}
	low := strings.ToLower(out)
	if strings.Contains(low, "failed") {
		return AckResult{ID: cmd.ID, Success: false, Output: truncate(out, 1500)}
	}
	// hysteria 的 rmu 返回 unsupported 但退出码仍为 0，且实际是 Removed 0 user(s)。
	// 不能把它当成功，否则磁盘配置已删而运行内核仍保留旧 client。
	if strings.Contains(low, "unsupported inbound type") {
		return hotRemoveInbound(p, cmd, payload.Tag, payload.Emails)
	}
	return AckResult{ID: cmd.ID, Success: true, Output: truncate(out, 1500)}
}

// hotRemoveInbound 是 rmu 对 hysteria 不可用时的兜底：从 config.json 中同 tag
// 入站的全量 client 里删除目标 email，再 `rmi` + `adi` 热替换该入站。
//
// 即使 config.json 已经不含目标 email，也必须执行热替换：全量配置可能已经落盘，
// 但运行内核仍是旧状态，跳过会让残留 client 永远无法回收。
func hotRemoveInbound(p Paths, cmd Command, tag string, emails []string) AckResult {
	hotReloadMu.Lock()
	defer hotReloadMu.Unlock()

	raw, err := os.ReadFile(p.Config)
	if err != nil {
		return AckResult{ID: cmd.ID, Success: false, Output: "读取 config.json 失败: " + err.Error()}
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return AckResult{ID: cmd.ID, Success: false, Output: "config.json 解析失败: " + err.Error()}
	}
	full := findInbound(cfg, tag)
	if full == nil {
		return AckResult{ID: cmd.ID, Success: false, Output: "config.json 里没有入站 " + tag + "，无法热移除"}
	}
	removed, err := removeInboundClients(full, emails)
	if err != nil {
		return AckResult{ID: cmd.ID, Success: false, Output: "解析入站 client 失败: " + err.Error()}
	}

	payload, err := json.Marshal(map[string]any{"inbounds": []any{full}})
	if err != nil {
		return AckResult{ID: cmd.ID, Success: false, Output: "构造热替换载荷失败: " + err.Error()}
	}
	tmp := filepath.Join(p.Tmp, fmt.Sprintf("hot_%d.json", cmd.ID))
	if err := os.WriteFile(tmp, payload, 0o600); err != nil {
		return AckResult{ID: cmd.ID, Success: false, Output: "写入热替换载荷失败: " + err.Error()}
	}
	defer os.Remove(tmp)

	if out, err := xrayAPI(p, 15*time.Second, "rmi", apiServerFlag(), tag); err != nil {
		restartKernel(p)
		return AckResult{ID: cmd.ID, Success: false, Output: "热移除 rmi 失败，已重启内核兜底: " + truncate(out, 1400)}
	}
	out, err := xrayAPI(p, 30*time.Second, "adi", apiServerFlag(), tmp)
	low := strings.ToLower(out)
	if err != nil || strings.Contains(low, "failed") || strings.Contains(low, "no valid inbound") {
		restartKernel(p)
		return AckResult{ID: cmd.ID, Success: false, Output: "热移除 adi 失败，已重启内核兜底: " + truncate(out, 1400)}
	}
	return AckResult{
		ID:      cmd.ID,
		Success: true,
		Output:  fmt.Sprintf("rmu unsupported → 入站 %s 热移除成功（配置删除 %d 个 client）", tag, removed),
	}
}

// removeInboundClients 从入站 settings.clients 中按 email 删除目标 client。
// 未命中的用户与没有 email 的中转凭据原样保留。
func removeInboundClients(inbound map[string]any, emails []string) (int, error) {
	settings, ok := inbound["settings"].(map[string]any)
	if !ok {
		return 0, fmt.Errorf("settings 不是对象")
	}
	rawClients, exists := settings["clients"]
	if !exists || rawClients == nil {
		return 0, nil
	}
	existing, ok := rawClients.([]any)
	if !ok {
		return 0, fmt.Errorf("settings.clients 不是数组")
	}
	remove := make(map[string]bool, len(emails))
	for _, email := range emails {
		remove[email] = true
	}
	kept := make([]any, 0, len(existing))
	removed := 0
	for _, item := range existing {
		client, _ := item.(map[string]any)
		if client != nil {
			if email, ok := client["email"].(string); ok && remove[email] {
				removed++
				continue
			}
		}
		kept = append(kept, item)
	}
	settings["clients"] = kept
	return removed, nil
}

// runTestOutbound 出站连通性延时测试。
//
// 载荷（面板 #3.1.x）：{"targets":[{"tag":"美国","server":"1.2.3.4","port":6336}, ...]}
// 回执：JSON 数组 [{"tag":"美国","ok":true,"latency_ms":35}, {"tag":"x","ok":false,"error":"..."}]
// 面板 mergeOutboundTestResults 按 tag 对齐结果；一次指令测多条，别逐条下发。
//
// 兼容旧的单目标载荷 {"host":..., "port":...}（老面板 + 新 agent 的滚动升级）。
func runTestOutbound(p Paths, cmd Command) AckResult {
	var payload struct {
		Targets []struct {
			Tag    string `json:"tag"`
			Server string `json:"server"`
			Port   int    `json:"port"`
		} `json:"targets"`
		Host string `json:"host"`
		Port int    `json:"port"`
	}
	if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
		return AckResult{ID: cmd.ID, Success: false, Output: "载荷解析失败: " + err.Error()}
	}

	targets := payload.Targets
	if len(targets) == 0 && payload.Host != "" && payload.Port > 0 {
		targets = append(targets, struct {
			Tag    string `json:"tag"`
			Server string `json:"server"`
			Port   int    `json:"port"`
		}{Tag: payload.Host, Server: payload.Host, Port: payload.Port})
	}
	if len(targets) == 0 {
		return AckResult{ID: cmd.ID, Success: false, Output: "targets 缺失"}
	}

	type result struct {
		Tag       string `json:"tag"`
		OK        bool   `json:"ok"`
		LatencyMS int64  `json:"latency_ms,omitempty"`
		Error     string `json:"error,omitempty"`
	}
	out := make([]result, 0, len(targets))
	for _, t := range targets {
		if t.Server == "" || t.Port <= 0 {
			out = append(out, result{Tag: t.Tag, Error: "host/port 缺失"})
			continue
		}
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		dialer := netDialer()
		conn, err := dialer.DialContext(ctx, "tcp", fmt.Sprintf("%s:%d", t.Server, t.Port))
		elapsed := time.Since(start).Milliseconds()
		// 回环/同机目标握手常 <1ms，整数毫秒会得 0；面板把 0ms 当「回执异常」
		// （normalizeOutboundTestResult 不认 0 延迟），这里向上取到 1ms。
		if elapsed == 0 {
			elapsed = 1
		}
		cancel()
		if err != nil {
			out = append(out, result{Tag: t.Tag, Error: fmt.Sprintf("不可达（%dms）: %v", elapsed, err)})
			continue
		}
		_ = conn.Close()
		out = append(out, result{Tag: t.Tag, OK: true, LatencyMS: elapsed})
	}

	body, err := json.Marshal(out)
	if err != nil {
		return AckResult{ID: cmd.ID, Success: false, Output: "回执序列化失败: " + err.Error()}
	}
	return AckResult{ID: cmd.ID, Success: true, Output: string(body)}
}

// xrayAPI 是可替换的 `xray api` 执行入口（测试注入桩，避免真起内核）。
var xrayAPI = execXrayAPI

// execXrayAPI 运行 xray api 子命令，返回合并输出。
func execXrayAPI(p Paths, timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, p.XrayBin, append([]string{"api"}, args...)...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// netDialer TCP 拨号器（出站测试用）。
func netDialer() *net.Dialer {
	return &net.Dialer{Timeout: 8 * time.Second}
}

// cleanTmpAduFiles 清理 10 分钟前的指令载荷文件（保留近期供排查）。
func cleanTmpAduFiles(p Paths) {
	entries, err := os.ReadDir(p.Tmp)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-10 * time.Minute)
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "adu_") {
			continue
		}
		info, err := e.Info()
		if err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(p.Tmp, e.Name()))
		}
	}
}
