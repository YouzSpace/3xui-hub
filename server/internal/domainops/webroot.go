package domainops

// HTTP-01 的 webroot 挑战提供者。
//
// 面板机的 80 端口归 nginx，lego 的 http01.NewProviderServer 会去抢 80 → 绑定失败。
// 因此这里实现 lego 的 challenge.Provider 接口：把 keyAuth 写到 nginx 已经在对外提供的
// <webroot>/.well-known/acme-challenge/<token>，LE 的校验请求由 nginx 原样回给 lego。

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
)

// challengePathPrefix 与 lego 的 http01.PathPrefix 保持一致。
const challengePathPrefix = "/.well-known/acme-challenge/"

// WebRootProvider 是写文件式的 http-01 挑战提供者。
type WebRootProvider struct {
	// WebRoot 是 nginx 对外暴露的 ACME 挑战根目录（如 /var/www/acme）。
	WebRoot string
}

// NewWebRootProvider 构造基于 webroot 的挑战提供者。
func NewWebRootProvider(webRoot string) *WebRootProvider {
	if webRoot == "" {
		webRoot = DefaultWebRoot
	}
	return &WebRootProvider{WebRoot: webRoot}
}

// Present 写挑战文件（内容 keyAuth，0644）。token 由 ACME 服务器下发，但落盘前仍校验，
// 防止被拼进路径造成目录穿越。
func (p *WebRootProvider) Present(domain, token, keyAuth string) error {
	full, err := p.challengeFile(token)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return fmt.Errorf("创建挑战目录: %w", err)
	}
	if err := os.WriteFile(full, []byte(keyAuth), 0o644); err != nil {
		return fmt.Errorf("写挑战文件 %s: %w", full, err)
	}
	return nil
}

// CleanUp 删除该 token 的挑战文件。文件不存在不算错误（幂等）。
func (p *WebRootProvider) CleanUp(domain, token, keyAuth string) error {
	full, err := p.challengeFile(token)
	if err != nil {
		return err
	}
	if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("删除挑战文件 %s: %w", full, err)
	}
	return nil
}

// challengeFile 拼出挑战文件的磁盘路径。token 只允许 base64url 字符集，其余一律拒绝。
func (p *WebRootProvider) challengeFile(token string) (string, error) {
	if token == "" {
		return "", fmt.Errorf("ACME token 为空")
	}
	for _, r := range token {
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return "", fmt.Errorf("ACME token 含非法字符: %q", token)
		}
	}
	rel := path.Join(challengePathPrefix, token)
	return filepath.Join(filepath.FromSlash(p.WebRoot), filepath.FromSlash(rel)), nil
}
