package admin

// 前置机安装脚本渲染与公开下载端点（B2.3）。
//
// 流程：管理员在后台点「安装命令」→ 面板生成
//
//	curl -fsSL <panel>/sub-relay/install.sh?t=<install_token> | sudo bash
//
// 前置机执行时带着 token 来拉本端点的脚本；脚本里的面板地址、共享密钥、模式、
// 上游、端口、域名都在渲染时替换好（模板 assets/sub-relay-install.sh.tmpl）。
//
// 安全：token 是 40 位随机 hex，只用于「拿到这份不含用户数据的安装脚本」；
// 脚本本身不包含任何用户/订阅信息。token 不匹配一律 404，不区分「没这个 token」
// 与「token 传错」，避免被枚举。

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"controlhub-server/internal/subscription"

	"github.com/gin-gonic/gin"
)

// subRelayInstallTemplate 是脚本模板文件名（相对 AssetRoot）。
const subRelayInstallTemplate = "sub-relay-install.sh.tmpl"

// RegisterPublic 挂公开端点（不带管理端鉴权，由调用方挂在根路由上）。
func (d *SubRelayDomain) RegisterPublic(r gin.IRouter) {
	r.GET("/sub-relay/install.sh", d.installScript)
}

// installScript 处理 GET /sub-relay/install.sh?t=<token>。
func (d *SubRelayDomain) installScript(c *gin.Context) {
	token := strings.TrimSpace(c.Query("t"))
	if token == "" {
		d.installScriptNotFound(c)
		return
	}

	relay, err := d.store.GetByToken(ctxOf(c), token)
	if err != nil {
		if NoRows(err) {
			d.installScriptNotFound(c)
			return
		}
		d.logger.Printf("admin 读取前置机安装 token 失败: %v", err)
		d.installScriptError(c)
		return
	}
	if relay == nil {
		d.installScriptNotFound(c)
		return
	}

	script, err := d.renderInstallScript(ctxOf(c), c, relay)
	if err != nil {
		d.logger.Printf("admin 渲染前置机安装脚本失败（id=%d）: %v", relay.ID, err)
		d.installScriptError(c)
		return
	}

	// 脚本里含共享密钥：不让 CDN/浏览器缓存（token 泄露时至少没有历史副本）。
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "text/x-shellscript; charset=utf-8", []byte(script))
}

// installScriptNotFound 统一 404：token 不存在 / 传错 / 为空。
func (d *SubRelayDomain) installScriptNotFound(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusNotFound, "text/plain; charset=utf-8", []byte("[404] not found"))
}

// installScriptError 模板缺失等服务器侧问题（不含 token 信息）。
func (d *SubRelayDomain) installScriptError(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusInternalServerError, "text/plain; charset=utf-8", []byte("[500] install script unavailable"))
}

// readInstallTemplate 定位并读取安装脚本模板。
//
// 资产根（NODE_ASSET_ROOT，生产指向 shared/assets）是第一顺位；找不到再退回
// ../assets（源码树里 go run ./cmd/server 的工作目录是 server/）。
// 模板随发布包分发，由 3hub 升级时同步进 shared/assets；任一位置缺失就是部署残缺，
// 该端点只能 500，不能静默返回半截脚本。
func readInstallTemplate(assetRoot string) ([]byte, error) {
	var tried []string
	for _, root := range []string{strings.TrimSpace(assetRoot), filepath.Join("..", "assets")} {
		if root == "" {
			continue
		}
		path := filepath.Join(root, subRelayInstallTemplate)
		raw, err := os.ReadFile(path)
		if err == nil {
			return raw, nil
		}
		tried = append(tried, path)
	}
	return nil, fmt.Errorf("读取安装脚本模板失败（已尝试 %s）", strings.Join(tried, ", "))
}

// renderInstallScript 读模板并替换全部占位符。
func (d *SubRelayDomain) renderInstallScript(ctx context.Context, c *gin.Context, relay *SubRelay) (string, error) {
	raw, err := readInstallTemplate(d.assetRoot)
	if err != nil {
		return "", err
	}

	relayKey := d.ensureRelayKey(ctx)
	if relayKey == "" {
		return "", errors.New("订阅分发共享密钥未配置")
	}

	mode := relay.Mode
	if mode == "" {
		mode = subRelayModeDirect
	}

	// 面板域名/证书始终用于服务端 TLS 判定；CNIX 公网连接地址只给前置机回连用。
	host := d.upstreamHost()
	// 直连：前置机 nginx 直接回源面板 1919；隧道：回源本机 gost:9919。
	upstream := "http://" + net.JoinHostPort(host, strconv.Itoa(d.panelListenPort(ctx)))
	tunnelHost, tunnelPort := "", ""
	// 隧道 gost 客户端连接方式：面板侧服务端在有该域名证书时用 wss 监听，
	// 客户端也必须用 relay+wss://（并校验证书，?secure=true），否则明文 ws 握手中断（实测）。
	// 直连模式也替换成 ws / 空串，不留未替换占位符。
	tunnelScheme, tunnelTLSQuery := "ws", ""
	if mode == subRelayModeTunnel {
		upstream = "http://" + net.JoinHostPort("127.0.0.1", "9919")
		connectHost := strings.TrimSpace(relay.TunnelConnectHost)
		if connectHost == "" {
			connectHost = d.effectiveTunnelConnectHost(ctx)
		}
		tunnelHost = subRelayTunnelAuthorityHost(connectHost)
		port := relay.TunnelConnectPort
		if port < 1 || port > 65535 {
			port = 11919
			if d.settings != nil {
				port = d.settings.TunnelConnectPort(ctx)
			}
		}
		tunnelPort = strconv.Itoa(port)
		if _, _, ok := subscription.ResolveTunnelTLS(host); ok {
			tunnelScheme = "wss"
			tunnelTLSQuery = "?secure=true&serverName=" + url.QueryEscape(host) + "&host=" + url.QueryEscape(host)
		}
	}

	// IP 地址没有证书可签（certbot 只认域名）：地址是 IP 时 DOMAIN 留空，
	// 脚本走「直接 listen 对外端口」；是域名时 DOMAIN=地址，脚本走 443 + certbot。
	domain := ""
	if net.ParseIP(relay.Addr) == nil {
		domain = relay.Addr
	}
	certMode := subRelayEffectiveCertMode(relay.CertMode)
	if certMode != subRelayCertModeACME && certMode != subRelayCertModeSelfSigned {
		return "", errors.New("前置机证书模式无效")
	}
	if certMode == subRelayCertModeSelfSigned && !subRelaySelfSignedAddrValid(relay.Addr) {
		return "", errors.New("只有域名才可使用自签证书")
	}

	dnsToken := ""
	if mode == subRelayModeTunnel && certMode == subRelayCertModeACME && domain != "" {
		dnsToken = d.dnsCFToken(ctx)
	}

	replacer := strings.NewReplacer(
		"{{PANEL_URL}}", subRelayShellQuote(d.panelBase(c)),
		"{{RELAY_KEY}}", subRelayShellQuote(relayKey),
		"{{MODE}}", subRelayShellQuote(mode),
		"{{UPSTREAM}}", subRelayShellQuote(upstream),
		"{{LISTEN_PORT}}", subRelayShellQuote(strconv.Itoa(relay.Port)),
		"{{DOMAIN}}", subRelayShellQuote(domain),
		"{{RELAY_ADDR}}", subRelayShellQuote(relay.Addr),
		"{{CERT_MODE}}", subRelayShellQuote(certMode),
		"{{CONFIG_VERSION}}", subRelayShellQuote(subRelayConfigVersion),
		"{{TUNNEL_HOST}}", subRelayShellQuote(tunnelHost),
		"{{TUNNEL_PORT}}", subRelayShellQuote(tunnelPort),
		// 隧道认证密码 = 共享密钥：面板侧 gost 服务端启动参数是 relay:<key>@…，
		// 前置机 gost 客户端必须带同一对凭据，否则服务端回 unauthorized（实测）。
		"{{TUNNEL_SECRET}}", subRelayShellQuote(relayKey),
		"{{TUNNEL_SCHEME}}", subRelayShellQuote(tunnelScheme),
		"{{TUNNEL_TLS_QUERY}}", subRelayShellQuote(tunnelTLSQuery),
		"{{DNS_CF_TOKEN}}", subRelayShellQuote(dnsToken),
	)
	out := replacer.Replace(string(raw))
	if strings.Contains(out, "{{") {
		return "", errors.New("安装脚本模板存在未替换的占位符")
	}
	return out, nil
}

// effectiveTunnelConnectHost 返回前置机实际回连的主机：显式 CNIX 地址优先，
// 留空时保持旧行为，回退面板 upstreamHost()。
func (d *SubRelayDomain) effectiveTunnelConnectHost(ctx context.Context) string {
	if d.settings != nil {
		if host := d.settings.TunnelConnectHost(ctx); host != "" {
			return host
		}
	}
	return d.upstreamHost()
}

// subRelayTunnelAuthorityHost 把裸 IPv6（含 IPv4-mapped IPv6）写成 URL/authority
// 所需的方括号形式；域名和 IPv4 保持原样。模板随后按 ${TUNNEL_HOST}:${TUNNEL_PORT} 拼连接地址。
func subRelayTunnelAuthorityHost(host string) string {
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

// ensureRelayKey 取共享密钥；缺失时让 RelaySettings 生成一次（与 GET 设置同口径）。
func (d *SubRelayDomain) ensureRelayKey(ctx context.Context) string {
	if d.settings == nil {
		return ""
	}
	key, err := d.settings.EnsureRelayKey(ctx)
	if err != nil {
		d.logger.Printf("admin 生成订阅分发密钥失败: %v", err)
	}
	if key == "" {
		key = d.settings.RelayKey(ctx)
	}
	return strings.TrimSpace(key)
}

// upstreamHost 返回直连模式上游主机（面板 IP/域名）。
//
// 优先级：SUB_RELAY_UPSTREAM_HOST（显式配置，适合面板在内网/DNAT 后）→ PanelURL 主机名
// → 127.0.0.1（本机面板）。
func (d *SubRelayDomain) upstreamHost() string {
	if h := strings.TrimSpace(d.relayUpstreamHost); h != "" {
		if strings.Contains(h, "://") {
			if u, err := url.Parse(h); err == nil && u.Hostname() != "" {
				return u.Hostname()
			}
		}
		if host, _, err := net.SplitHostPort(h); err == nil && host != "" {
			return host
		}
		return h
	}
	if base := strings.TrimSpace(d.panelURL); base != "" {
		if u, err := url.Parse(base); err == nil && u.Hostname() != "" {
			return u.Hostname()
		}
	}
	return "127.0.0.1"
}

// panelListenPort 返回面板 1919 的端口（从 sub_relay_listen 解析，失败回 1919）。
func (d *SubRelayDomain) panelListenPort(ctx context.Context) int {
	addr := "0.0.0.0:1919"
	if d.settings != nil {
		addr = d.settings.ListenAddr(ctx)
	}
	if _, port, err := net.SplitHostPort(addr); err == nil {
		if n, err := strconv.Atoi(port); err == nil && n > 0 && n <= 65535 {
			return n
		}
	}
	return subRelayDefaultListenPort
}

// subRelayShellQuote 转义单引号内的内容（模板里占位符都写在单引号中）。
//
// 单引号按 POSIX shell 的「结束-转义-重开」写法处理，避免注入把脚本截断。
func subRelayShellQuote(s string) string {
	return strings.ReplaceAll(s, "'", `'\''`)
}
