package admin

import (
	"errors"
	"net"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

func subRelayEffectiveCertMode(mode string) string {
	if strings.TrimSpace(mode) == "" {
		return subRelayCertModeACME
	}
	return strings.TrimSpace(mode)
}

func subRelayConnectHostInput(raw any) (string, bool) {
	if raw == nil {
		return "", true
	}
	var s string
	switch t := raw.(type) {
	case string:
		s = t
	case jsonNumber:
		s = string(t)
	default:
		return "", false
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return "", true
	}
	return s, subRelayBareHostValid(s)
}

func subRelayPortInput(raw any) (string, bool) {
	if raw == nil {
		return "", true
	}
	var rawPort string
	switch t := raw.(type) {
	case string:
		rawPort = strings.TrimSpace(t)
	case jsonNumber:
		if !t.isIntLiteral() {
			return "", false
		}
		rawPort = string(t)
	default:
		return "", false
	}
	if rawPort == "" {
		return "", true
	}
	port, err := strconv.ParseInt(rawPort, 10, 64)
	if err != nil || port < 1 || port > 65535 {
		return "", false
	}
	return strconv.FormatInt(port, 10), true
}

func subRelayRequiredPortInput(raw any) (int, bool) {
	s, ok := subRelayPortInput(raw)
	if !ok || s == "" {
		return 0, false
	}
	port, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return port, true
}

func subRelayOptionalPortInput(raw any) (int, bool) {
	s, ok := subRelayPortInput(raw)
	if !ok {
		return 0, false
	}
	if s == "" {
		return 0, true
	}
	port, err := strconv.Atoi(s)
	if err != nil {
		return 0, false
	}
	return port, true
}

func subRelayOptionalConnectHost(raw any) (string, bool) {
	if raw == nil {
		return "", true
	}
	host, ok := subRelayConnectHostInput(raw)
	if !ok {
		return "", false
	}
	if host == "" {
		return "", true
	}
	return strings.TrimSpace(host), true
}

func subRelayBareHostValid(host string) bool {
	if host == "" || len(host) > 253 || strings.ContainsAny(host, " \t\r\n/?#@[]") {
		return false
	}
	if net.ParseIP(host) != nil {
		return true
	}
	hasLetter := false
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		for i, r := range label {
			switch {
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
				hasLetter = true
			case r >= '0' && r <= '9':
			case r == '-' && i > 0 && i < len(label)-1:
			default:
				return false
			}
		}
	}
	return hasLetter
}

func subRelayRelayAddrValid(addr string) bool {
	if net.ParseIP(addr) != nil {
		return true
	}
	if strings.Contains(addr, "://") || strings.ContainsAny(addr, "/:") {
		return false
	}
	return subRelayAddrCharsetValid(addr)
}

func subRelaySelfSignedAddrValid(addr string) bool {
	return net.ParseIP(addr) == nil && subRelayBareHostValid(addr)
}

func subRelayCertModeValue(raw any) (string, bool) {
	s, ok := inputString(raw)
	if !ok {
		return "", false
	}
	s = strings.TrimSpace(s)
	if s != subRelayCertModeACME && s != subRelayCertModeSelfSigned {
		return "", false
	}
	return s, true
}

// updateRelay 对齐 PUT /sub-relays/:id：未传字段保留原值，传了则完整校验后整体更新。
func (d *SubRelayDomain) updateRelay(c *gin.Context) {
	row, ok := d.loadRelay(c)
	if !ok {
		return
	}
	input := jsonInput(c)
	updated := *row

	if raw, present := input["addr"]; present {
		if raw == nil {
			d.fail(c, "请填写前置机地址", 400)
			return
		}
		s, ok := inputString(raw)
		if !ok {
			d.fail(c, "地址格式不正确", 400)
			return
		}
		updated.Addr = strings.TrimSpace(s)
	}
	if updated.Addr == "" {
		d.fail(c, "请填写前置机地址", 400)
		return
	}
	if len(updated.Addr) > subRelayMaxAddrLen {
		d.fail(c, "地址不能超过 128 个字符", 400)
		return
	}
	if !subRelayRelayAddrValid(updated.Addr) {
		d.fail(c, "地址只填 IP 或域名（不要带 http://、路径或端口）", 400)
		return
	}

	if raw, present := input["mode"]; present {
		if raw == nil {
			d.fail(c, "模式只支持 direct 或 tunnel", 400)
			return
		}
		s, ok := inputString(raw)
		if !ok {
			d.fail(c, "模式只支持 direct 或 tunnel", 400)
			return
		}
		updated.Mode = strings.TrimSpace(s)
	}
	if updated.Mode == "" {
		updated.Mode = subRelayModeDirect
	}
	if updated.Mode != subRelayModeDirect && updated.Mode != subRelayModeTunnel {
		d.fail(c, "模式只支持 direct 或 tunnel", 400)
		return
	}

	if raw, present := input["port"]; present {
		if raw == nil {
			d.fail(c, "端口必须在 1 ~ 65535 之间", 400)
			return
		}
		port, ok := subRelayRequiredPortInput(raw)
		if !ok {
			d.fail(c, "端口必须在 1 ~ 65535 之间", 400)
			return
		}
		updated.Port = port
	}
	if updated.Port < 1 || updated.Port > 65535 {
		d.fail(c, "端口必须在 1 ~ 65535 之间", 400)
		return
	}

	if raw, present := input["tunnel_connect_host"]; present {
		host, ok := subRelayOptionalConnectHost(raw)
		if !ok {
			d.fail(c, "CNIX 入口地址只接受裸域名或 IP（不要带协议、路径或端口）", 400)
			return
		}
		updated.TunnelConnectHost = host
	}
	if raw, present := input["tunnel_connect_port"]; present {
		port, ok := subRelayOptionalPortInput(raw)
		if !ok {
			d.fail(c, "CNIX 入口端口必须在 1 ~ 65535 之间，或留空沿用全局", 400)
			return
		}
		updated.TunnelConnectPort = port
	}
	if raw, present := input["tunnel_origin_host"]; present {
		host, ok := subRelayOptionalConnectHost(raw)
		if !ok {
			d.fail(c, "回源目标地址只接受裸域名或 IP（不要带协议、路径或端口）", 400)
			return
		}
		updated.TunnelOriginHost = host
	}

	if raw, present := input["cert_mode"]; present {
		if raw == nil {
			d.fail(c, "证书模式只支持 acme 或 selfsigned", 400)
			return
		}
		mode, ok := subRelayCertModeValue(raw)
		if !ok {
			d.fail(c, "证书模式只支持 acme 或 selfsigned", 400)
			return
		}
		updated.CertMode = mode
	}
	updated.CertMode = subRelayEffectiveCertMode(updated.CertMode)
	if updated.CertMode != subRelayCertModeACME && updated.CertMode != subRelayCertModeSelfSigned {
		d.fail(c, "证书模式只支持 acme 或 selfsigned", 400)
		return
	}

	if raw, present := input["note"]; present {
		if raw == nil {
			updated.Note = ""
		} else {
			s, ok := inputString(raw)
			if !ok {
				d.fail(c, "备注格式不正确", 400)
				return
			}
			updated.Note = strings.TrimSpace(s)
		}
	}
	if phpMbStrlen(updated.Note) > subRelayMaxNoteLen {
		d.fail(c, "备注不能超过 128 个字符", 400)
		return
	}

	if updated.CertMode == subRelayCertModeSelfSigned && !subRelaySelfSignedAddrValid(updated.Addr) {
		d.fail(c, "只有域名才可使用自签证书", 400)
		return
	}

	updated.Status = subRelayStatusNew
	updated.ConfigVersion = ""
	updated.LastError = ""
	updated.LastCheckAt = nil
	updated.LastHeartbeatAt = nil
	if err := d.store.Update(ctxOf(c), updated, d.clock()); err != nil {
		switch {
		case errors.Is(err, errSubRelayAddrExists):
			d.fail(c, "该地址已存在", 400)
		case NoRows(err), errors.Is(err, errSubRelayNotFound):
			d.fail(c, "前置机不存在", 404)
		default:
			d.failServer(c, "更新前置机", err)
		}
		return
	}
	latest, err := d.store.Get(ctxOf(c), row.ID)
	if err != nil {
		if NoRows(err) || errors.Is(err, errSubRelayNotFound) {
			d.fail(c, "前置机不存在", 404)
			return
		}
		d.failServer(c, "读取更新后的前置机", err)
		return
	}
	if latest == nil {
		d.fail(c, "前置机不存在", 404)
		return
	}
	d.success(c, subRelayPresent(latest), "更新成功")
}
