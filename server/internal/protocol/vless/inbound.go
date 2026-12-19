package vless

import (
	"strings"

	p "controlhub-server/internal/protocol"
)

// buildInbound vless 入站：decryption 给服务端，encryption 给客户端分享链接。
// 客户端凭据在用户维度（RelayKey=id），不在入站 settings 里。
//
// Xray 内核的入站只认 settings.decryption，顶层 settings.encryption 只是面板
// 保存给订阅/出站使用的客户端参数，渲染节点配置时会由渲染层剥离。encryption
// 为空或 none 时不落键，保持老入站输出逐字节不变。
func buildInbound(c *p.InboundCtx) (*p.Object, bool) {
	decryption := strings.TrimSpace(c.Input("decryption"))
	if decryption == "" {
		decryption = c.DefaultStr("decryption")
	}
	if decryption == "" {
		decryption = "none"
	}
	out := p.New("decryption", decryption)

	encryption := strings.TrimSpace(c.Input("encryption"))
	if encryption == "" {
		encryption = c.DefaultStr("encryption")
	}
	if encryption != "" && encryption != "none" {
		out.Put("encryption", encryption)
	}
	return out, true
}
