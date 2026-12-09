package admin

// payload → XrayInboundInput 的构造（对齐 fillFromPayload）：协议组合约束、
// 传输层/安全层整形、客户端地址。从 xray_inbound.go 按职责拆出（issue #137）。

import (
	"strings"

	"controlhub-server/internal/clientmatrix"
	"controlhub-server/internal/driver/xray"

	"github.com/gin-gonic/gin"
)

// buildInboundInput 对齐 fillFromPayload()（含全部业务校验）。
//
// REALITY 备用目标的拨测结果（哪些被丢弃、为什么）放在 gin.Context 里，
// 由 handler 取出来回给前端 —— 见 realitySpareRejectedKey。
func (d *NodeDomain) buildInboundInput(c *gin.Context, node *NodeRecord, input map[string]any, existing *XrayInboundRecord) (XrayInboundInput, bool) {
	protocol := nodeStringField(input, "protocol")
	// 协议行来自能力表（protocol_registry.go）：支持项、组合限制、传输层归一、
	// settings 渲染入口都在表里，这里不再按协议写分支。
	spec := inboundProtocolOf(protocol)
	network := "tcp"
	if s, ok := inputString(input["network"]); ok && s != "" {
		network = s
	}
	security := "none"
	if s, ok := inputString(input["security"]); ok && s != "" {
		security = s
	}

	// 组合合法性（前后端同守）。
	if security == "reality" && len(spec.RealityTransports) == 0 {
		d.fail(c, "Reality 仅支持 VLESS 协议", 500)
		return XrayInboundInput{}, false
	}
	if security == "reality" && !phpInArray(network, spec.RealityTransports) {
		d.fail(c, "Reality 仅支持 tcp / xhttp / grpc 传输", 500)
		return XrayInboundInput{}, false
	}
	if spec.RejectMessage != "" && (!phpInArray(network, spec.Transports) || !phpInArray(security, spec.Securities)) {
		d.fail(c, spec.RejectMessage, 500)
		return XrayInboundInput{}, false
	}
	if spec.Normalize {
		// hysteria：传输层固定 hysteria + 强制 TLS（QUIC 自带加密），前端不选传输/安全层；
		// wireguard：自带加密、固定 UDP，传输层与安全层都不存在，归一成空
		// （后面按空值跳过所有传输分支，stream_settings 落库就是 {}）。
		// 两行都只是把能力表里的归一取值套上去，避免历史负载带进非法组合。
		network = spec.ForcedNetwork
		security = spec.ForcedSecurity
	}

	// Reality 后量子：seed 与 verify 成对。
	if security == "reality" {
		seed := strings.TrimSpace(nodeStringField(input, "mldsa65_seed"))
		verify := strings.TrimSpace(nodeStringField(input, "mldsa65_verify"))
		if (seed == "") != (verify == "") {
			d.fail(c, "mldsa65Seed 与 mldsa65Verify 必须成对设置（同时填写或同时留空）", 500)
			return XrayInboundInput{}, false
		}
	}

	// tag：缺省自动建议；唯一性预检（同节点内唯一）。
	var excludeID *uint64
	if existing != nil {
		excludeID = ptrUintOf(existing.ID)
	}
	tag := nodeStringField(input, "tag")
	if tag == "" {
		suggested, ok := d.suggestInboundTag(c, node, protocol, security, network, excludeID)
		if !ok {
			return XrayInboundInput{}, false
		}
		tag = suggested
	}
	dup, err := d.store.XrayInboundTagTaken(ctxOf(c), node.ID, tag, excludeID)
	if err != nil {
		d.failServer(c, "检查入站标识", err)
		return XrayInboundInput{}, false
	}
	if dup {
		d.fail(c, "标识 "+tag+" 已存在", 500)
		return XrayInboundInput{}, false
	}

	// 端口冲突：同节点启用入站不可复用端口（xray 会启动失败）。
	// 按传输族比对：tunnel 的 L4 网络在 settings.network（tcp / udp / tcp,udp），
	// 其余协议看协议本身（wireguard / hysteria 是 UDP）。
	port := inputInt(input["port"])
	// tunnel 的 L4 网络非法时这里按缺省算，真正的报错留给 settings 构造（文案更具体）。
	tunNetwork, _ := tunnelNetwork(input)
	portTaken, err := d.store.XrayInboundPortTaken(ctxOf(c), node.ID, port, inboundFamiliesOf(protocol, tunNetwork), excludeID)
	if err != nil {
		d.failServer(c, "检查入站端口", err)
		return XrayInboundInput{}, false
	}
	willEnable := true
	if existing != nil {
		willEnable = existing.Enabled
	}
	if v, present := input["enabled"]; present {
		willEnable = inputBool(v)
	}
	if willEnable && portTaken {
		d.fail(c, "端口已被该节点其他启用入站占用", 500)
		return XrayInboundInput{}, false
	}

	// settings：渲染入口在能力表里（一行一个协议，见 protocol_registry.go 与
	// xray_inbound_settings.go），这里不再按协议写 switch。
	settings, ok := spec.Build(&inboundBuild{domain: d, c: c, input: input, existing: existing, spec: spec})
	if !ok {
		return XrayInboundInput{}, false
	}

	// stream_settings
	//
	// wireguard 自带加密、固定 UDP，没有可选的传输层与安全层：整段不写
	// （写入 network 虽然会被内核忽略，但列表页会把它显示成 TCP 入站，误导管理员）。
	var stream *jsObj
	if spec.Stream {
		stream = jo("network", network, "security", security)
	} else {
		stream = jo()
	}

	in := XrayInboundInput{
		NodeID:   node.ID,
		Tag:      tag,
		Protocol: protocol,
		Port:     port,
		Settings: phpEncode(settings),
		Sniffing: sniffingSettings(input),
	}

	if security == "reality" {
		privateKey := nodeStringField(input, "private_key")
		publicKey := nodeStringField(input, "public_key")
		if privateKey == "" {
			// 新建且未提供材料 → 面板自动生成完整一套。
			keypair, err := xray.GenerateKeypair()
			if err != nil {
				d.failServer(c, "生成 Reality 密钥", err)
				return XrayInboundInput{}, false
			}
			privateKey, publicKey = keypair[0], keypair[1]
		}
		if publicKey == "" && existing != nil {
			prev, _ := parseOrderedJS(existing.StreamSettings)
			publicKey = jsonGetString(prev, "realitySettings", "publicKey")
		}

		settings, rejected := d.realitySettings(input, publicKey, existing)
		stream.put("realitySettings", settings)
		if len(rejected) > 0 {
			c.Set(realitySpareRejectedKey, rejected)
		}
		in.RealityPrivateKey = &privateKey
		in.RealityKeySet = true
	} else if existing != nil {
		// 从 reality 改成别的安全层：清掉旧私钥（对齐 setRealityPrivateKey(null)）。
		in.RealityKeySet = true
	}

	// certPickReason 是「自动挑证书为什么没挑到」的原因（"" = 挑到了，或压根没走自动挑）。
	// 只用来把下面的报错文案说准：证书库空 / 全过期，用户要做的操作不一样。
	certPickReason := ""
	if protocol == "hysteria" {
		var prevStream any
		if existing != nil {
			prevStream, _ = parseOrderedJS(existing.StreamSettings)
		}
		// 证书自动引用：请求没带 tls_cert_id、编辑时原配置也没引用时，从证书库挑一张，
		// 免得「建一个 HY2 入站先去手抄一个证书 id」。必须放在 buildHysteriaStream 之前
		// ——它读的就是 input 里的 tls_cert_id。
		certPickReason = d.autoPickHysteriaCert(c, node, input, prevStream)
		if !d.buildHysteriaStream(c, input, stream, prevStream) {
			return XrayInboundInput{}, false
		}
		// salamander 混淆密码：密码写独立加密列，stream_settings 只留 {"type":"salamander"} 占位
		// （issue #94 硬指标：库里不允许出现密码原文）。
		applyHysteriaSalamander(input, stream, prevStream, existing, &in)
	} else if existing != nil && existing.SalamanderPassword != nil {
		// 协议从 hysteria 改走别的：清掉遗留的混淆密码，别把密文留在没人读的列里。
		in.SalamanderPasswordSet = true
	}

	if network == "ws" {
		// PHP: array_filter(['path'=>..., 'host'=>...], fn($v) => $v !== '')
		// → path 恒在，host 为空时被删掉。
		ws := jo()
		path := nodeStringField(input, "ws_path")
		if path == "" {
			path = "/"
		}
		ws.put("path", path)
		if host := nodeStringField(input, "ws_host"); host != "" {
			ws.put("host", host)
		}
		stream.put("wsSettings", ws)
	} else if network == "xhttp" {
		stream.put("xhttpSettings", xhttpSettings(input))
	} else if network == "httpupgrade" {
		hu := jo()
		path := nodeStringField(input, "httpupgrade_path")
		if path == "" {
			path = "/"
		}
		hu.put("path", path)
		if host := nodeStringField(input, "httpupgrade_host"); host != "" {
			hu.put("host", host)
		}
		stream.put("httpupgradeSettings", hu)
	}

	// TCP header 伪装（type=http 时构造 request；响应段用内核默认）。
	if network == "tcp" && nodeStringField(input, "tcp_header_type") == "http" {
		reqPath := nodeStringField(input, "tcp_header_path")
		if reqPath == "" {
			reqPath = "/"
		}
		request := jo("version", "1.1", "method", "GET", "path", jsArr{reqPath})
		if host := nodeStringField(input, "tcp_header_host"); host != "" {
			request.put("headers", jo("Host", jsArr{host}))
		}
		stream.put("tcpSettings", jo("header", jo("type", "http", "request", request)))
	}

	// hysteria 的 tlsSettings 已在 buildHysteriaStream 里按证书引用写好
	// （只存 tlsCertId，私钥留在证书库），不能再走下面这段内联 PEM 分支。
	//
	// TLS 入站（vless/vmess/trojan…）一律走证书库（与 HY2 同一条引用链）：
	//   - 选了证书库条目 → 校验存在 + 域名覆盖 serverName，只存 tlsCertId；
	//   - 只贴了 PEM → 按内容匹配库里同一张（匹配不到就新建一条），同样存 tlsCertId；
	//   - 两者都没有 → 报错。
	// 存了 tlsCertId，续签任务才能通过引用找到这台节点并自动刷新；内联 PEM 可留空，
	// 写了也会在续签后自动更新（见 xray_certificates_renew.go）。
	if security == "tls" && protocol != "hysteria" {
		tls := jo()
		sni := strings.ToLower(strings.TrimSpace(nodeStringField(input, "tls_server_name")))
		if sni != "" {
			tls.put("serverName", sni)
		}
		// TLS 版本与 ALPN（对齐 3x-ui TlsStreamSettingsSchema）：表单协商自动填充，
		// 保存时表单里有什么就落什么。请求没带时沿用落库旧值，都没有 → 表单默认
		// （min 1.2 / max 1.3 / alpn [h2]；h2 即 HTTP/2，不再默认 http/1.1）。
		var prevTLS any
		if existing != nil {
			if prev, err := parseOrderedJS(existing.StreamSettings); err == nil {
				prevTLS = jsonGet(prev, "tlsSettings")
			}
		}
		if v := tlsVersionField(input, "tls_min_version", prevTLS, "minVersion", "1.2"); v != "" {
			tls.put("minVersion", v)
		}
		if v := tlsVersionField(input, "tls_max_version", prevTLS, "maxVersion", "1.3"); v != "" {
			tls.put("maxVersion", v)
		}
		tls.put("alpn", tlsALPNField(input, prevTLS))
		// 开关三件套：请求带了就按请求，没带沿用旧值，都没有 → false（内核默认）。
		tls.put("rejectUnknownSni", tlsBoolField(input, "tls_reject_unknown_sni", prevTLS, "rejectUnknownSni"))
		tls.put("disableSystemRoot", tlsBoolField(input, "tls_disable_system_root", prevTLS, "disableSystemRoot"))
		tls.put("enableSessionResumption", tlsBoolField(input, "tls_session_resumption", prevTLS, "enableSessionResumption"))
		// 高级可选：留空不落键（内核默认）。echServerKeys 只在直连场景有效。
		if v := strings.TrimSpace(nodeStringField(input, "tls_cipher_suites")); v != "" {
			tls.put("cipherSuites", v)
		} else if old := jsonDefaultString(prevTLS, "", "cipherSuites"); old != "" {
			tls.put("cipherSuites", old)
		}
		if v := strings.TrimSpace(nodeStringField(input, "tls_ech_server_keys")); v != "" {
			tls.put("echServerKeys", v)
		} else if old := jsonDefaultString(prevTLS, "", "echServerKeys"); old != "" {
			tls.put("echServerKeys", old)
		}
		if v := strings.TrimSpace(nodeStringField(input, "tls_master_key_log")); v != "" {
			tls.put("masterKeyLog", v)
		} else if old := jsonDefaultString(prevTLS, "", "masterKeyLog"); old != "" {
			tls.put("masterKeyLog", old)
		}
		// curvePreferences：多选，空数组/缺省 = 不落键（内核按默认偏好）。
		if curves := stringListInput(input["tls_curve_preferences"], nil); len(curves) > 0 {
			tls.put("curvePreferences", stringsToJSArr(curves))
		} else if old := jsonArrayLen(jsonGet(prevTLS, "curvePreferences")); old > 0 {
			if arr, ok := jsonGet(prevTLS, "curvePreferences").(jsArr); ok {
				tls.put("curvePreferences", arr)
			}
		}
		// 客户端半边 settings（分享链接/订阅用，3x-ui 同构）：留空不落键。
		tlsClient := jo()
		if fp := strings.TrimSpace(nodeStringField(input, "tls_fingerprint")); fp != "" {
			tlsClient.put("fingerprint", fp)
		} else if old := jsonDefaultString(jsonGet(prevTLS, "settings"), "", "fingerprint"); old != "" {
			tlsClient.put("fingerprint", old)
		}
		if v := strings.TrimSpace(nodeStringField(input, "tls_ech_config_list")); v != "" {
			tlsClient.put("echConfigList", v)
		} else if old := jsonDefaultString(jsonGet(prevTLS, "settings"), "", "echConfigList"); old != "" {
			tlsClient.put("echConfigList", old)
		}
		if pins := pinnedSha256Field(input["tls_pinned_peer_cert_sha256"]); len(pins) > 0 {
			tlsClient.put("pinnedPeerCertSha256", stringsToJSArr(pins))
		} else if jsonGet(prevTLS, "settings", "pinnedPeerCertSha256") != nil {
			if arr, ok := jsonGet(prevTLS, "settings", "pinnedPeerCertSha256").(jsArr); ok && len(arr) > 0 {
				tlsClient.put("pinnedPeerCertSha256", arr)
			}
		}
		if v := strings.TrimSpace(nodeStringField(input, "tls_verify_peer_cert_by_name")); v != "" {
			tlsClient.put("verifyPeerCertByName", v)
		} else if old := jsonDefaultString(jsonGet(prevTLS, "settings"), "", "verifyPeerCertByName"); old != "" {
			tlsClient.put("verifyPeerCertByName", old)
		}
		if len(tlsClient.keys) > 0 {
			tls.put("settings", tlsClient)
		}
		cert := nodeStringField(input, "tls_certificate")
		key := nodeStringField(input, "tls_key")
		certID := inputInt(input["tls_cert_id"])
		if certID <= 0 && cert != "" && key != "" {
			id, ok := d.certificateIDForPEM(c, cert, key, sni)
			if !ok {
				return XrayInboundInput{}, false
			}
			certID = int64(id)
		}
		if certID <= 0 {
			d.fail(c, "TLS 入站需要引用一张证书库证书（推荐），或手填证书与私钥", 500)
			return XrayInboundInput{}, false
		}
		ref, err := d.store.XrayCertificatePEM(ctxOf(c), uint64(certID))
		if err != nil {
			d.fail(c, "证书库条目不存在（id="+itoaInt64(certID)+"），请重新选择", 500)
			return XrayInboundInput{}, false
		}
		if sni != "" && ref.Domain != nil {
			if domain := strings.ToLower(strings.TrimSpace(*ref.Domain)); domain != "" && !certDomainMatches(domain, sni) {
				d.fail(c, "选中的证书（"+domain+"）覆盖不到 serverName "+sni, 500)
				return XrayInboundInput{}, false
			}
		}
		tls.put(xray.CertRefKey, certID)
		if cert != "" && key != "" {
			tls.put("certificates", jsArr{jo("certificate", jsArr{cert}, "key", jsArr{key})})
		}
		stream.put("tlsSettings", tls)
	}

	if protocol == "hysteria" {
		// HY2 强制 TLS：没引用证书时内核起不来（与 TLS 入站同理）。
		// 自动挑证书没成功（库空 / 全过期）时，文案要直接指向用户下一步该做什么。
		if jsonGet(stream, "tlsSettings", xray.CertRefKey) == nil {
			d.fail(c, hysteriaCertMissingMessage(certPickReason), 500)
			return XrayInboundInput{}, false
		}
	}
	in.StreamSettings = phpEncode(stream)

	remark := strings.TrimSpace(nodeStringField(input, "remark"))
	if remark != "" {
		in.Remark = &remark
	}
	listen := nodeStringField(input, "listen")
	if listen == "" {
		listen = "0.0.0.0"
	}
	in.Listen = listen

	// 客户端连接地址（CDN 场景）：订阅链接里用它替换节点地址，端口仍用本入站端口。
	// 留空 = 维持原行为（节点 host / host_v6 按地址族选）。
	if ch := normalizeClientHost(nodeStringField(input, "client_host")); ch != "" {
		in.ClientHost = &ch
	}

	// 对外端口（入口网关 / CDN 前置端口）：
	//   - 不带字段 = 保持原值（老客户端 / 未改造的表单不受影响）；
	//   - null / 0 = 清空 → 下发入站自己的 port（与升级前行为一致）；
	//   - 1..65535 = 订阅链接下发这个端口，节点侧仍监听真实 port。
	if raw, present := input["client_port"]; present {
		in.ClientPortSet = true
		if raw != nil {
			if port := inputInt(raw); port > 0 {
				v := port
				in.ClientPort = &v
			}
		}
	}

	// 入站归属地区（#入站级分组）：
	//   - 不带字段 = 保持原值（老客户端 / 未改造的表单不受影响）；
	//   - null   = 清空 → 跟随节点地区；
	//   - 数字   = 该入站属于这个地区，必须真实存在（exists:regions,id），
	//              且**必须是严格组**（见下方说明）。
	if raw, present := input["region_id"]; present {
		in.RegionIDSet = true
		if raw != nil {
			regionID := inputInt(raw)
			ok, err := d.store.RegionExists(ctxOf(c), uint64(regionID))
			if err != nil {
				d.failServer(c, "校验入站归属地区", err)
				return XrayInboundInput{}, false
			}
			if !ok {
				d.fail(c, "所选地区不存在（id="+itoaInt64(regionID)+"），请重新选择", 500)
				return XrayInboundInput{}, false
			}
			// 组级下发模型：**单个入站只能归进严格组**。
			//
			// 默认组是「按整台均衡、每人分 1 台」的，绑定/容量/迁移都以整台为单位；
			// 把一个端口单独塞进默认组，会让「这台机器算不算他的一台」变得无法回答
			// （订阅里多出一个入口，但均衡统计里没有对应席位），所以直接拦下。
			// 想这么用，先把该组设成严格组（严格组是「勾多少给多少」，端口粒度是合法的）。
			strict, serr := d.store.RegionStrict(ctxOf(c), uint64(regionID))
			if serr != nil {
				d.failServer(c, "校验入站归属分组类型", serr)
				return XrayInboundInput{}, false
			}
			if !strict {
				d.fail(c, "这个分组不是严格组，不能只把单个入站划进去："+
					"默认组按整台均衡（每人 1 台），掺进单个端口会让分配口径说不清。"+
					"请先到「地区」页把该组设为严格组，或保持「跟随节点」。", 422)
				return XrayInboundInput{}, false
			}
			v := uint64(regionID)
			in.RegionID = &v
		}
	}

	// 下发客户端（issue #152）：
	//   - 不带字段 = 保持原值；
	//   - 空数组   = 公共组（三家都发，清空限制）；
	//   - 非空     = 只发给列出的客户端，且必须都在矩阵里。
	//
	// 这里还要校验「协议/传输 与所选客户端是否相容」：前端下拉已经按交集收窄，
	// 但直接调 API 的调用方绕得过 —— 让非法组合落库等于把问题推到用户拉订阅时。
	//
	// **老数据豁免**：存量入站可能是「公共组 + xhttp」这种今天不推荐的组合
	// （升级前根本没有客户端维度）。管理员只改备注也要能保存，所以当「协议/传输/目标
	// 三者都没变」时跳过相容性校验 —— 不因为一次无关编辑把人挡在门外。
	if raw, present := input["client_targets"]; present {
		targets := clientTargetsInput(raw)
		if !clientTargetsValid(targets) {
			d.fail(c, "下发客户端取值非法（只认 xray / clash / singbox）", 500)
			return XrayInboundInput{}, false
		}
		if !legacyComboUnchanged(existing, targets, protocol, network) {
			if msg := checkClientCompat(targets, protocol, network); msg != "" {
				d.fail(c, msg, 500)
				return XrayInboundInput{}, false
			}
		}
		in.ClientTargetsSet = true
		in.ClientTargets = clientmatrix.Normalize(targets)
	}

	if v, present := input["enabled"]; present {
		b := inputBool(v)
		in.Enabled = &b
	}
	if v, present := input["sort"]; present && v != nil {
		n := inputInt(v)
		in.Sort = &n
	}
	return in, true
}

// ---- 下发客户端（issue #152）----

// legacyComboUnchanged 判断本次提交是否「原样保存一条老入站」。
//
// 存量入站可能是升级前就存在的「公共组 + xhttp」这类组合（那时根本没有客户端维度）。
// 管理员改个备注、调个端口时，协议/传输/目标三者都没变 —— 这种提交必须放行，
// 否则一次无关编辑就把人挡在门外，等于逼他改掉一个本来在跑着的配置。
//
// 判据刻意从严：只有「编辑已有入站」且「三项全部与库中一致」才豁免。
// 只要动过其中任何一项，就走正常的相容性校验。
func legacyComboUnchanged(existing *XrayInboundRecord, targets []string, protocol, network string) bool {
	if existing == nil {
		return false
	}
	if existing.Protocol != protocol {
		return false
	}
	// 库里的传输层：wireguard 这类没有 streamSettings.network，按 tcp 兜底比较。
	prevNetwork := "tcp"
	if stream, err := parseOrderedJS(existing.StreamSettings); err == nil {
		if v := jsonGetString(stream, "network"); v != "" {
			prevNetwork = v
		}
	}
	if prevNetwork != network {
		return false
	}
	return sameTargets(existing.ClientTargets, clientmatrix.Normalize(targets))
}

// sameTargets 判断两组下发客户端是否等价（都归一化后逐项比较）。
func sameTargets(a, b []string) bool {
	x, y := clientmatrix.Normalize(a), clientmatrix.Normalize(b)
	if len(x) != len(y) {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}

// clientTargetsInput 把负载里的 client_targets 读成字符串列表。
//
// 接受两种写法：JSON 数组，或单个字符串（表单只选一个客户端时容易这么传）。
// 非数组非字符串一律按空处理 —— 空 = 公共组，是安全侧的默认值。
func clientTargetsInput(raw any) []string {
	switch v := raw.(type) {
	case nil:
		return nil
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		return []string{v}
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case jsArr:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// clientTargetsValid 判断每个取值都是合法客户端名（空列表合法 = 公共组）。
func clientTargetsValid(targets []string) bool {
	for _, t := range targets {
		if !clientmatrix.IsClient(t) {
			return false
		}
	}
	return true
}

// checkClientCompat 校验「协议 + 传输」是否被所选客户端共同支持，返回报错文案（空 = 通过）。
//
// 与前端下拉交集用同一张表（clientmatrix），所以前端能选的这里一定通过；
// 直接调 API 传非法组合时在这里被拦下，不会落库变成用户侧的一条死节点。
func checkClientCompat(targets []string, protocol, network string) string {
	// HY2 的传输层是它自己的 QUIC 协议栈，不是可选的 V2Ray 传输：
	// 三家内核全支持 HY2，这里一律放行，绝不能让「公共组」把 HY2 判成不支持。
	if clientmatrix.IsHysteriaTransport(protocol, network) {
		return ""
	}
	if len(clientmatrix.Normalize(targets)) == 0 {
		// 公共组：三家都支持才叫公共组。xhttp 这类只有部分客户端认的传输，
		// 公共组不该出现 —— 否则「公共」到 sing-box 用户手里就静默消失了。
		if !clientmatrix.Supports(clientmatrix.SingBox, clientmatrix.Node{Protocol: protocol, Transport: network}).Supported {
			return "公共组（不限客户端）只能用三家都支持的组合：" + clientmatrixUnsupportedHint(protocol, network)
		}
		return ""
	}
	for _, t := range targets {
		c := clientmatrix.Client(strings.ToLower(strings.TrimSpace(t)))
		if v := clientmatrix.Supports(c, clientmatrix.Node{Protocol: protocol, Transport: network}); !v.Supported {
			return clientmatrix.ClientLabel(c) + " 不支持 " + protocol + " + " + network + " 传输"
		}
	}
	return ""
}

// clientmatrixUnsupportedHint 给公共组的报错补一句「该组合只有哪些客户端支持」。
func clientmatrixUnsupportedHint(protocol, network string) string {
	ok := []string{}
	for _, c := range clientmatrix.AllClients {
		if clientmatrix.Supports(c, clientmatrix.Node{Protocol: protocol, Transport: network}).Supported {
			ok = append(ok, clientmatrix.ClientLabel(c))
		}
	}
	if len(ok) == 0 {
		return protocol + " + " + network + " 没有任何客户端支持"
	}
	return protocol + " + " + network + " 只有 " + strings.Join(ok, " / ") + " 支持，请改为只发给它们"
}

// ---- hysteria 的 TLS 证书自动引用 ----

// normalizeClientHost 归一化「客户端连接地址」（CDN 域名 / 另一个 IP）：
// 允许直接粘 URL，会去掉协议头、路径、查询串和末尾斜杠；带端口的会去掉端口
// （端口始终用入站端口，避免拼出 host:443:443）。IPv6 字面量保持原样。
func normalizeClientHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	if strings.Count(s, ":") == 1 {
		s = s[:strings.LastIndex(s, ":")]
	}
	if len(s) > 255 {
		s = s[:255]
	}
	return s
}

// sniffingSettings 对齐 sniffingSettings()：未提交时保持现状默认；默认值不落库。
func sniffingSettings(input map[string]any) []byte {
	raw, present := input["sniffing"]
	s, isObj := raw.(map[string]any)
	if !present || !isObj {
		return phpEncode(jo("enabled", true, "destOverride", jsArr{"http", "tls", "quic"}))
	}

	// `$s['enabled'] ?? true`：缺失与显式 null 都回落 true。
	enabled := true
	if v, ok := s["enabled"]; ok && v != nil {
		enabled = inputBool(v)
	}
	// `array_values(array_filter((array) ($s['destOverride'] ?? [...]), 'is_string'))`
	// —— (array) 把标量包成单元素数组，array_filter 只保留字符串（含空串）。
	destOverride := jsArr{"http", "tls", "quic"}
	if v, ok := s["destOverride"]; ok && v != nil {
		destOverride = jsArr{}
		for _, item := range phpArrayCast(v) {
			if str, isStr := item.(string); isStr {
				destOverride = append(destOverride, str)
			}
		}
	}
	config := jo("enabled", enabled, "destOverride", destOverride)
	if v, ok := s["routeOnly"]; ok && inputBool(v) {
		config.put("routeOnly", true)
	}
	return phpEncode(config)
}

// ---- TLS 入站新字段的小工具（对齐 3x-ui TlsStreamSettingsSchema）----

// tlsAllowedVersions 是 minVersion / maxVersion 的合法枚举（内核 TLS 1.0–1.3）。
var tlsAllowedVersions = []string{"1.0", "1.1", "1.2", "1.3"}

// tlsAllowedALPN 是 alpn 多选的合法枚举。
var tlsAllowedALPN = []string{"h3", "h2", "http/1.1"}

// tlsAllowedCurves 是 curvePreferences 多选的合法枚举（内核 CurvePreferences）。
var tlsAllowedCurves = []string{"X25519", "X25519MLKEM768", "CurveP256", "CurveP384", "CurveP521"}

// tlsVersionField 取 TLS 版本字段：请求带了合法值就按请求；没带/非法沿用落库旧值；
// 都没有 → def（表单协商自动填充的默认，1.2 / 1.3）。返回 "" 表示不值得落键（不可能，
// def 恒非空 —— 保留以便未来把 def 语义改成「不落键」时不用改调用方）。
func tlsVersionField(input map[string]any, key string, prev any, wireKey, def string) string {
	if v, present := input[key]; present && v != nil {
		s := strings.TrimSpace(nodeScalarString(v))
		if phpInArray(s, tlsAllowedVersions) {
			return s
		}
	}
	if old := jsonDefaultString(prev, "", wireKey); phpInArray(old, tlsAllowedVersions) {
		return old
	}
	return def
}

// tlsALPNField 取 alpn 多选：请求带了（含显式空数组=清空）就按请求过滤非法项；
// 没带沿用落库旧值；都没有 → 表单默认 [h2]（http/1.1 已淘汰，不再默认）。结果恒落键（与 3x-ui 一致，
// alpn 是「显示出来的配置」而非内核隐式行为）。
func tlsALPNField(input map[string]any, prev any) jsArr {
	if raw, present := input["tls_alpn"]; present && raw != nil {
		out := jsArr{}
		seen := map[string]bool{}
		for _, item := range stringListInput(raw, nil) {
			if phpInArray(item, tlsAllowedALPN) && !seen[item] {
				seen[item] = true
				out = append(out, item)
			}
		}
		return out
	}
	if arr, ok := jsonGet(prev, "alpn").(jsArr); ok {
		out := jsArr{}
		seen := map[string]bool{}
		for _, v := range arr {
			if s, isStr := v.(string); isStr && phpInArray(s, tlsAllowedALPN) && !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
		return out
	}
	return jsArr{"h2"}
}

// tlsBoolField 对齐 hyBoolField：请求带了就按请求；没带沿用落库旧值；都没有 → false。
func tlsBoolField(input map[string]any, key string, prev any, wireKey string) bool {
	if v, present := input[key]; present && v != nil {
		return inputBool(v)
	}
	return nodeTruthy(jsonGet(prev, wireKey))
}

// pinnedSha256Field 取固定对端证书 SHA-256：前端提交逗号分隔串或字符串数组，
// 过滤空项与非 hex 项（只留 64 位 hex，转小写）。全非法 → nil（不落键）。
func pinnedSha256Field(raw any) []string {
	if raw == nil {
		return nil
	}
	items := phpArrayCast(raw)
	// 逗号分隔串：拆开逐段过滤（PHP 同口径，前端文本框提交单串）。
	if len(items) == 1 {
		if s, isStr := items[0].(string); isStr && strings.Contains(s, ",") {
			items = nil
			for _, part := range strings.Split(s, ",") {
				items = append(items, part)
			}
		}
	}
	out := []string{}
	for _, item := range items {
		s := strings.ToLower(strings.TrimSpace(nodeScalarString(item)))
		if len(s) == 64 && isHexASCII(s) {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// isHexASCII 判断字符串是否全为十六进制字符（空串 → false）。
func isHexASCII(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
