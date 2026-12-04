// Package domainops 负责面板的多域名 nginx 配置、证书状态与 lego 签发。
//
// 它取代旧版 root 助手 3hub-domain（环境探测 / 域名列表渲染 / 证书状态 / acme.sh 签发）；
// 域名列表与库操作由调用方负责，本包不查库（签发只拿到域名与 webroot）。
//
// 与旧实现的语义对齐，有意修正两处：
//  1. 反代端口跟面板实际监听端口走（LISTEN_ADDR，默认 8080），不再写死 127.0.0.1:8080；
//  2. 443 段的 X-Forwarded-For 用 $remote_addr 覆盖，不再用 $proxy_add_x_forwarded_for
//     追加（追加语义会把客户端伪造的地址留在首位，按 IP 的限流可被绕过）。
package domainops

import (
	"os"
	"path"
	"strconv"
	"strings"
)

const (
	// OwnConfName 是本包整份重建的 conf 文件名；其它站点 conf 一律不碰。
	OwnConfName = "3xui-hub-domains.conf"

	// DefaultWebRoot 是 ACME 挑战文件目录（与 install.sh / 3hub ssl 一致）。
	DefaultWebRoot = "/var/www/acme"

	// DefaultPanelPort 是解析不出监听端口时的回落值。
	DefaultPanelPort = 8080

	// defaultBTPanelMarker / defaultBTNginxMarker 是宝塔面板的探测标记。
	defaultBTPanelMarker = "/www/server/panel"
	defaultBTNginxMarker = "/www/server/nginx"
)

// Config 是域名运维所需的运行参数。
type Config struct {
	Env         Environment
	WebRoot     string
	BackendPort int
}

// OwnConfPath 返回本包负责的 conf 完整路径。
func (c Config) OwnConfPath() string {
	return path.Join(c.Env.ConfDir, OwnConfName)
}

// LoadConfig 按默认值 + 环境变量组装运行参数。
//
// 认的环境变量：BT_PANEL_MARKER / BT_NGINX_MARKER（探测标记，测试可覆盖）、
// CONF_DIR / CERT_DIR（路径覆盖）、WEBROOT、LISTEN_ADDR。
func LoadConfig() Config {
	return Config{
		Env:         DetectFromEnv(),
		WebRoot:     envOr("WEBROOT", DefaultWebRoot),
		BackendPort: PanelPort(),
	}
}

// PanelPort 从面板实际监听地址 LISTEN_ADDR（形如 127.0.0.1:8080、:8080、[::1]:8080）
// 解析端口；未设置/无法解析时回落 8080。
//
// 不能读 PANEL_PORT：生产 systemd unit 与 .env 里都只有 LISTEN_ADDR（install.sh 写入），
// PANEL_PORT 从来不是运行时变量 —— 旧实现据此取端口永远是空、只会落回默认值。
// 旧模板把反代目标写死 127.0.0.1:8080，面板换端口（3hub port <n>）后多域名站点全部 502，
// 这里改为跟面板监听端口同源。
func PanelPort() int { return portFromListenAddr(os.Getenv("LISTEN_ADDR")) }

// portFromListenAddr 从监听地址里取端口；取不出合法端口时回落 DefaultPanelPort。
// 支持 host:port、:port、[ipv6]:port 三种写法；纯端口串（"8080"）也接受。
func portFromListenAddr(addr string) int {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		return DefaultPanelPort
	}
	// 截最后一个冒号后的部分：同时覆盖 host:port 与 [::1]:port。
	idx := strings.LastIndex(addr, ":")
	raw := addr
	if idx >= 0 {
		raw = addr[idx+1:]
	}
	if p, err := strconv.Atoi(raw); err == nil && p > 0 && p <= 65535 {
		return p
	}
	return DefaultPanelPort
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}
