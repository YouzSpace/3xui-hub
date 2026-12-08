// Package security 是安全层公共组装：tls / reality 段（map/值 进、JSON 出）。
package security

import (
	"strings"

	p "controlhub-server/internal/protocol"
)

// OutboundTLSExtra 是出站 TLS 的可选附加参数（对齐 3x-ui 出站表单，C2 批）。
// 零值字段不落键 —— 与「留空 = 内核默认」口径一致。
type OutboundTLSExtra struct {
	Fingerprint          string
	ALPN                 []string // 合法枚举由调用方过滤
	MinVersion           string
	MaxVersion           string
	ECHConfigList        string
	PinnedPeerCertSha256 []string
	VerifyPeerCertByName string
	DisableSystemRoot    bool
}

// TLS 返回 tlsSettings 段 JSON（alpnH3 = HY2 强制 h3；extra 为出站可选字段）。
func TLS(serverName string, alpnH3 bool, extra ...OutboundTLSExtra) []byte {
	t := p.New()
	if v := strings.TrimSpace(serverName); v != "" { t.Put("serverName", v) }
	if alpnH3 {
		t.Put("alpn", p.Array{"h3"})
	} else if len(extra) > 0 && len(extra[0].ALPN) > 0 {
		arr := p.Array{}
		for _, s := range extra[0].ALPN {
			arr = append(arr, s)
		}
		t.Put("alpn", arr)
	}
	if len(extra) > 0 {
		e := extra[0]
		if v := strings.TrimSpace(e.Fingerprint); v != "" { t.Put("fingerprint", v) }
		if v := strings.TrimSpace(e.MinVersion); v != "" { t.Put("minVersion", v) }
		if v := strings.TrimSpace(e.MaxVersion); v != "" { t.Put("maxVersion", v) }
		if v := strings.TrimSpace(e.ECHConfigList); v != "" {
			t.Put("settings", p.New("echConfigList", v))
		}
		if len(e.PinnedPeerCertSha256) > 0 {
			var settings any = t
			// settings 段可能已由 ECH 建过：取出来补键，否则新建
			if raw, ok := t.Get("settings"); ok {
				if obj, isObj := raw.(*p.Object); isObj {
					settings = obj
				}
			}
			if so, ok := settings.(*p.Object); ok {
				arr := p.Array{}
				for _, s := range e.PinnedPeerCertSha256 {
					arr = append(arr, s)
				}
				so.Put("pinnedPeerCertSha256", arr)
			}
		}
		if v := strings.TrimSpace(e.VerifyPeerCertByName); v != "" {
			var settings any = t
			if raw, ok := t.Get("settings"); ok {
				if obj, isObj := raw.(*p.Object); isObj {
					settings = obj
				}
			}
			if so, ok := settings.(*p.Object); ok {
				so.Put("verifyPeerCertByName", v)
			}
		}
		if e.DisableSystemRoot {
			t.Put("disableSystemRoot", true)
		}
	}
	return p.Encode(p.New("tlsSettings", t))
}

// Reality 返回 realitySettings 段 JSON。
func Reality(serverName, publicKey, shortID, fingerprint, spiderX string) []byte {
	r := p.New()
	if v := strings.TrimSpace(serverName); v != "" { r.Put("serverName", v) }
	if v := strings.TrimSpace(publicKey); v != "" { r.Put("publicKey", v) }
	if v := strings.TrimSpace(shortID); v != "" { r.Put("shortId", v) }
	fp := strings.TrimSpace(fingerprint); if fp == "" { fp = "chrome" }
	r.Put("fingerprint", fp)
	if v := strings.TrimSpace(spiderX); v != "" { r.Put("spiderX", v) }
	return p.Encode(p.New("realitySettings", r))
}
