package domainops

import (
	"os"
	"path"
)

// Kind 是 nginx 部署形态。
type Kind string

const (
	// KindBT 是宝塔面板（vhost 目录 + 按域名分目录的证书）。
	KindBT Kind = "bt"
	// KindStandard 是标准 nginx（conf.d + 扁平的 ssl 目录）。
	KindStandard Kind = "standard"
)

// Environment 是探测出的 nginx 路径布局。
type Environment struct {
	Kind    Kind
	ConfDir string // 站点 conf 目录（不以 / 结尾）
	CertDir string // 证书根目录（不以 / 结尾）
}

// Detect 按标记目录判断宝塔 / 标准环境，与旧助手 detect_env 一致：
// 存在 /www/server/panel 或 /www/server/nginx 即视为宝塔。
func Detect() Environment {
	return detect(defaultBTPanelMarker, defaultBTNginxMarker)
}

// DetectFromEnv 与 Detect 相同，但允许用 BT_PANEL_MARKER / BT_NGINX_MARKER /
// CONF_DIR / CERT_DIR 覆盖，便于本地单测与非常规部署。
func DetectFromEnv() Environment {
	env := detect(envOr("BT_PANEL_MARKER", defaultBTPanelMarker), envOr("BT_NGINX_MARKER", defaultBTNginxMarker))
	if v := envOr("CONF_DIR", ""); v != "" {
		env.ConfDir = path.Clean(v)
	}
	if v := envOr("CERT_DIR", ""); v != "" {
		env.CertDir = path.Clean(v)
	}
	return env
}

func detect(btPanelMarker, btNginxMarker string) Environment {
	if isDir(btPanelMarker) || isDir(btNginxMarker) {
		return Environment{
			Kind:    KindBT,
			ConfDir: "/www/server/panel/vhost/nginx",
			CertDir: "/www/server/panel/vhost/cert",
		}
	}
	return Environment{
		Kind:    KindStandard,
		ConfDir: "/etc/nginx/conf.d",
		CertDir: "/etc/nginx/ssl",
	}
}

func isDir(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.IsDir()
}

// CertFiles 返回该域名的 fullchain 证书与私钥路径。
//   - 宝塔：<certDir>/<域名>/fullchain.pem + privkey.pem
//   - 标准：<certDir>/<域名>.pem + <域名>.key
func (e Environment) CertFiles(domain string) (fullchain, key string) {
	if e.Kind == KindBT {
		dir := path.Join(e.CertDir, domain)
		return path.Join(dir, "fullchain.pem"), path.Join(dir, "privkey.pem")
	}
	return path.Join(e.CertDir, domain+".pem"), path.Join(e.CertDir, domain+".key")
}
