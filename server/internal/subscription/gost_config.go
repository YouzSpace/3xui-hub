package subscription

// gost 隧道服务端的配置文件生成、原子落盘与 TLS 可用性判定。
//
// gost 3.3.3 配置写法来源：
//   - relay handler / forwarder / listener / tls：gost.run 官方文档（protocols/relay、protocols/ws、tutorials/tls、reference/configuration/file）；
//   - 防跳板：本机 gost 3.3.3（Windows amd64）实测，relay handler 配 forwarder 固定目标后，
//     客户端请求任意目标（example.com:1919、example.com:13081、127.0.0.1:13081）都被转到
//     forwarder 指定的本机目标；不配 forwarder 时 relay 可当通用代理（实测连接任意目标）。
//   - 注意：服务级 bypass（whitelist）在 gost 3.3.3 的 relay handler 上实测不生效（配置了仍放行/照常转发），
//     所以不靠 bypass，改用 forwarder 固定到面板本机 1919 + handler.metadata.bind=false（官方文档默认 false，关闭远程 BIND）。
//   - listener type wss + listener.tls.certFile/keyFile 实测可用（自签证书，relay+wss 客户端连通、明文 ws 握手中断）。

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"controlhub-server/internal/domainops"
)

const (
	// gostConfigName 是 gost -C 使用的配置文件名（<资产根>/gost/config.yaml）。
	gostConfigName = "config.yaml"
	// gostConfigFilePerm 含隧道认证密钥，只允许属主读写。
	gostConfigFilePerm = 0o600
	// gostForwardTarget 是面板本机订阅中继 1919 的固定转发目标。
	// 用回环地址：无论客户端在 relay 请求里填什么目标，服务端都只拨这里（不像 bypass 会被 gost 3.3.3 忽略）。
	gostForwardTarget = "127.0.0.1:1919"
)

// gostConfigSpec 是生成 config.yaml 所需的运行参数。
type gostConfigSpec struct {
	Port     int
	Key      string
	TLS      bool
	CertFile string
	KeyFile  string
}

// yamlQuote 把字符串安全地写成 YAML 标量。
//
// 用单引号标量（单引号自身写成两个）而不是双引号：Windows 证书路径含反斜杠，
// 实测 gost 3.3.3 的 YAML 解析器对双引号里的 `\\` 会报 unknown escape character；
// 单引号不做反斜杠转义，路径/URL 安全字符原样保留。含换行/制表等控制字符才退回双引号。
func yamlQuote(s string) string {
	if !strings.ContainsAny(s, "\r\n	") {
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}
	b, err := json.Marshal(s)
	if err != nil {
		return strconv.Quote(s)
	}
	return string(b)
}

// buildGostConfig 生成 gost 3.3.3 的 YAML 配置内容。
//
// 固定项：
//   - handler.type=relay，auth 用 relay/<隧道密钥>（与前置机 -F 同一对凭据）；
//   - handler.metadata.bind=false：关闭 Relay BIND（远程端口转发），避免被拿来在面板上开监听；
//   - 不写服务级 bypass（gost 3.3.3 的 relay handler 不执行它，写了反而误以为有防护）；
//   - forwarder 只有一个固定节点，地址是面板本机 1919：relay 处理器带 forwarder 时忽略客户端请求的目标地址，
//     只转发到这里（实测）。因此即使客户端拿 relay 当通用代理，也拨不到别的地址；
//   - listener.type 按证书判定为 wss（带 tls.certFile/keyFile）或回退明文 ws。
func buildGostConfig(spec gostConfigSpec) []byte {
	var b strings.Builder
	b.WriteString("# ControlHub 面板自动生成的 gost 隧道服务端配置；每次启动/重启会覆盖，请勿手改。\n")
	b.WriteString("# 安全限制：forwarder 固定转发到面板本机 1919（忽略客户端目标）；bind=false 关闭远程 BIND。\n")
	b.WriteString("services:\n")
	b.WriteString("- name: tunnel\n")
	fmt.Fprintf(&b, "  addr: %s\n", yamlQuote(fmt.Sprintf("0.0.0.0:%d", spec.Port)))
	b.WriteString("  handler:\n")
	b.WriteString("    type: relay\n")
	b.WriteString("    auth:\n")
	fmt.Fprintf(&b, "      username: %s\n", yamlQuote(gostRelayUser))
	fmt.Fprintf(&b, "      password: %s\n", yamlQuote(spec.Key))
	b.WriteString("    metadata:\n")
	b.WriteString("      bind: false\n")
	b.WriteString("  listener:\n")
	if spec.TLS {
		b.WriteString("    type: wss\n")
		b.WriteString("    tls:\n")
		fmt.Fprintf(&b, "      certFile: %s\n", yamlQuote(spec.CertFile))
		fmt.Fprintf(&b, "      keyFile: %s\n", yamlQuote(spec.KeyFile))
	} else {
		b.WriteString("    type: ws\n")
	}
	b.WriteString("  forwarder:\n")
	b.WriteString("    nodes:\n")
	b.WriteString("    - name: target-0\n")
	fmt.Fprintf(&b, "      addr: %s\n", yamlQuote(gostForwardTarget))
	return []byte(b.String())
}

// writeGostConfigFile 以 0600 原子写入配置文件：同目录临时文件 → chmod → fsync → close → rename。
// 临时文件与目标同目录，rename 是同一文件系统内的原子替换，不会留下半截配置。
func writeGostConfigFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建 gost 配置目录失败: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".gost-config-*.tmp")
	if err != nil {
		return fmt.Errorf("创建 gost 临时配置失败: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if err := tmp.Chmod(gostConfigFilePerm); err != nil {
		cleanup()
		return fmt.Errorf("设置 gost 配置权限失败: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("写 gost 配置失败: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("同步 gost 配置失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("关闭 gost 临时配置失败: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("替换 gost 配置失败: %w", err)
	}
	return nil
}

// tunnelHostname 从隧道主机参数里剥出主机名并判定是不是 IP。
//
// 支持：example.com、example.com:443、1.2.3.4、1.2.3.4:443、[::1]、[::1]:443、::1。
// 返回的 host 已去掉端口和 IPv6 方括号；isIP 用 net.ParseIP 判定。
func tunnelHostname(raw string) (host string, isIP bool) {
	h := strings.TrimSpace(raw)
	if h == "" {
		return "", false
	}
	if hostPart, _, err := net.SplitHostPort(h); err == nil {
		h = hostPart
	}
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	h = strings.TrimSpace(h)
	if h == "" {
		return "", false
	}
	return h, net.ParseIP(h) != nil
}

// isNonEmptyFile 判断路径存在、不是目录、且大小大于 0（证书/私钥都可能是指向真实文件的符号链接）。
func isNonEmptyFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() <= 0 {
		return false
	}
	return true
}

// ResolveTunnelTLS 判定隧道主机能否启用 wss，并返回面板该域名的证书与私钥路径。
//
// 规则（domainops 证书布局）：
//   - 空 host 或 host 是 IP（含 [IPv6] 写法）→ false（域名证书无法匹配 IP，不启用 wss）；
//   - 否则用 domainops.DetectFromEnv().CertFiles(host) 取面板证书路径（标准 /etc/nginx/ssl/<domain>.pem+.key，
//     宝塔 <certDir>/<domain>/fullchain.pem+privkey.pem，CONF_DIR/CERT_DIR 可覆盖）；
//   - 两个文件都存在且非空 → 返回路径与 true；否则 false。
//
// 供 admin 渲染前置机安装脚本（客户端用 relay+wss:// 还是 relay+ws://）与监督器共用，判定必须一致。
func ResolveTunnelTLS(host string) (certFile, keyFile string, ok bool) {
	h, isIP := tunnelHostname(host)
	if h == "" || isIP {
		return "", "", false
	}
	// 域名只允许常规主机名字符，避免 CertFiles 拼出证书目录之外的路径。
	if strings.ContainsAny(h, `/\`) || strings.Contains(h, "..") {
		return "", "", false
	}
	cert, key := domainops.DetectFromEnv().CertFiles(h)
	if strings.TrimSpace(cert) == "" || strings.TrimSpace(key) == "" {
		return "", "", false
	}
	if !isNonEmptyFile(cert) || !isNonEmptyFile(key) {
		return "", "", false
	}
	return cert, key, true
}
