package admin

// xray 节点入站的 REALITY 安全层：密钥对生成、目标扫描、serverNames 守卫与
// realitySettings 落库形状。从 xray_inbound.go 按职责拆出（issue #137）。

import (
	"crypto/tls"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"

	"controlhub-server/internal/driver/xray"

	"github.com/gin-gonic/gin"
)

const (
	// realitySpareMax 是每条入站允许保存的备用目标上限（与前端一致）。
	realitySpareMax = 3
	// realitySpareProbeTimeout 是保存时单条备用目标的拨测时限（TCP 连接 + TLS 握手）。
	realitySpareProbeTimeout = 5 * time.Second
	// realitySpareRejectedKey 是本轮保存被丢弃的备用目标（响应里回给前端）。
	realitySpareRejectedKey = "admin.reality_spare_rejected"
)

// spareRejectedFromContext 取出本轮被丢弃的备用目标（没有则 nil）。
func spareRejectedFromContext(c *gin.Context) []realitySpareRejected {
	v, ok := c.Get(realitySpareRejectedKey)
	if !ok {
		return nil
	}
	rejected, _ := v.([]realitySpareRejected)
	return rejected
}

// realitySpareProbe 是拨测缝：测试替换成桩，不真连外网。
var realitySpareProbe = probeRealitySpareTarget

// realitySpareEntry 是备用目标的一条（realitySettings.targetSpares 元素）。
type realitySpareEntry struct {
	Dest       string
	ServerName string
}

// realityKeypair 对齐 realityKeypair()：生成一组 Reality 密钥材料（不落库）。
func (d *NodeDomain) realityKeypair(c *gin.Context) {
	if _, ok := d.loadXrayNode(c); !ok {
		return
	}

	keypair, err := xray.GenerateKeypair()
	if err != nil {
		d.failServer(c, "生成 Reality 密钥", err)
		return
	}
	shortID, err := xray.ShortID(4)
	if err != nil {
		d.failServer(c, "生成 shortId", err)
		return
	}

	d.success(c, jo(
		"private_key", keypair[0],
		"public_key", keypair[1],
		"short_id", shortID,
		"dest", xray.DefaultDest,
		"server_name", xray.DefaultSNI,
	))
}

// realityScan 对齐 realityScan()：探测在节点侧跑（复用 node_api_commands 指令通道）。
func (d *NodeDomain) realityScan(c *gin.Context) {
	node, ok := d.loadXrayNode(c)
	if !ok {
		return
	}
	input := jsonInput(c)
	v := newNodeValidator(ctxOf(c), input)
	v.field("targets", "nullable", "array", "max:20")
	v.field("targets.*", "nullable", "string", "max:255")
	if !v.passes() {
		d.failNodeValidation(c, v)
		return
	}

	rawTargets := []string{}
	if arr, ok := input["targets"].([]any); ok {
		for _, item := range arr {
			rawTargets = append(rawTargets, nodeScalarString(item))
		}
	}
	targets := xray.SanitizeTargets(rawTargets)
	if len(targets) == 0 {
		targets = xray.DefaultTargets()
	}

	payload := jo("targets", stringsToJSArr(targets))
	command, err := d.store.CreateCommand(ctxOf(c), node.ID, "reality_scan", payload)
	if err != nil {
		d.failServer(c, "入队 reality 扫描", err)
		return
	}

	wait := d.cfg.RealityScanWait
	deadline := d.now().Add(timeDurationSeconds(wait))
	for d.now().Before(deadline) {
		fresh, err := d.store.CommandByID(ctxOf(c), command.ID)
		if err != nil {
			d.failServer(c, "回读指令状态", err)
			return
		}
		switch fresh.Status {
		case "failed":
			output := ""
			if fresh.Result != nil {
				output = *fresh.Result
			}
			if strings.Contains(output, "unknown action") {
				output = "该节点的 agent 版本过旧，请先在「节点」页升级 agent 后重试"
			} else if output == "" {
				output = "节点执行失败"
			}
			d.success(c, jo("results", jsArr{}, "error", output))
			return
		case "success":
			raw := ""
			if fresh.Result != nil {
				raw = *fresh.Result
			}
			parsed, err := parseOrderedJS([]byte(raw))
			if err != nil {
				d.success(c, jo("results", jsArr{}, "error", "节点回执解析失败"))
				return
			}
			if arr, ok := parsed.(jsArr); ok {
				d.success(c, jo("results", arr))
				return
			}
			// 回执不是数组：PHP 的 is_array(json_decode(..., true)) 对对象也为真，
			// 此时原样塞进 results（前端按「不是数组」显示失败），这里保持同口径。
			if obj, ok := parsed.(*jsObj); ok {
				d.success(c, jo("results", obj))
				return
			}
			d.success(c, jo("results", jsArr{}, "error", "节点回执解析失败"))
			return
		}
		d.sleep(d.pollInterval)
	}

	d.success(c, jo(
		"pending", true,
		"message", "节点未在 "+strconv.Itoa(wait)+" 秒内回执（可能离线），稍后可重试",
	))
}

// ---- 内部 ----

// guardServerNames 对齐 guardServerNames()：REALITY serverNames 与 dest 的静态一致性拦截。
func (d *NodeDomain) guardServerNames(c *gin.Context, node *NodeRecord, input map[string]any, existing *XrayInboundRecord) bool {
	var prevStream any
	if existing != nil {
		prevStream, _ = parseOrderedJS(existing.StreamSettings)
	}
	security := nodeStringField(input, "security")
	if security == "" {
		security = jsonGetString(prevStream, "security")
	}
	if security != "reality" {
		return true
	}

	dest := nodeStringField(input, "dest")
	if dest == "" {
		dest = jsonGetString(prevStream, "realitySettings", "dest")
	}
	host := xray.HostOf(dest)
	if host == "" {
		return true
	}

	names := usableServerNames(stringListInput(input["server_names"], nil))
	suspect, evidence := xray.ServerNameSuspects(dest, names)

	if len(suspect) == 0 || inputBool(input["confirm_server_names"]) {
		return true
	}

	if evidence == xray.CertEvidenceSameSite {
		// 证书取不到 → 退回旧的注册域猜测，文案说明依据是「猜的」。
		d.abort422(c, "这些 serverNames 与 dest（"+host+"）不是同一站点的域名："+
			strings.Join(suspect, "、")+
			"。REALITY 会按客户端 SNI 向 dest 取证书，dest 给不出证书的域名会让被分到的用户全部连不上。"+
			"未能取到 dest 的真实证书，以上按注册域推测；若确认这些域名由 dest 的同一张证书覆盖（CDN 多 SAN），请确认后再保存。")
		return false
	}

	d.abort422(c, "这些 serverNames 不在 dest（"+host+"）出示的证书里："+
		strings.Join(suspect, "、")+
		"。REALITY 会按客户端 SNI 向 dest 取证书，dest 给不出证书的域名会让被分到的用户全部连不上。"+
		"若确认这些域名由 dest 的同一张证书覆盖（CDN 多 SAN），请确认后再保存。")
	return false
}

// realitySettings 对齐 realitySettings()：核心四字段 + 3x-ui 高级字段（显式提交才落库）。
//
// 备用目标（targetSpares）：请求不带 target_spares 时沿用库里的旧值（无关字段编辑
// 不丢配置）；带了就逐条拨测，通过的才保留，失败的丢弃并通过第二个返回值交给
// 调用方回给前端。逐条拨测是原需求「保存时拨测通过才保留」。
func (d *NodeDomain) realitySettings(input map[string]any, publicKey string, existing *XrayInboundRecord) (*jsObj, []realitySpareRejected) {
	dest := nodeStringField(input, "dest")
	if dest == "" {
		dest = xray.DefaultDest
	}
	serverNames := usableServerNames(stringListInput(input["server_names"], nil))
	shortIDs := stringListInput(input["short_ids"], nil)
	if len(shortIDs) == 0 {
		if sid, err := xray.ShortID(4); err == nil {
			shortIDs = []string{sid}
		}
	}

	settings := jo(
		"dest", dest,
		"serverNames", stringsToJSArr(serverNames),
		"shortIds", stringsToJSArr(shortIDs),
		"publicKey", publicKey,
	)

	if v, present := input["xver"]; present && inputInt(v) != 0 {
		settings.put("xver", inputInt(v))
	}
	if v, present := input["show"]; present && inputBool(v) {
		settings.put("show", true)
	}
	// minClientVer 留空时落 1.0.0（= 不限制）。留空会让内核按 26.3.27 卡客户端，
	// mihomo / sing-box 握手失败（issue #152）。
	minClientVer := strings.TrimSpace(nodeStringField(input, "min_client_ver"))
	if minClientVer == "" {
		minClientVer = "1.0.0"
	}
	settings.put("minClientVer", minClientVer)
	if v := strings.TrimSpace(nodeStringField(input, "max_client_ver")); v != "" {
		settings.put("maxClientVer", v)
	}
	if v, present := input["max_timediff"]; present && inputInt(v) != 0 {
		settings.put("maxTimediff", inputInt(v))
	}
	if v := strings.TrimSpace(nodeStringField(input, "mldsa65_seed")); v != "" {
		settings.put("mldsa65Seed", v)
	}
	if v := strings.TrimSpace(nodeStringField(input, "master_key_log")); v != "" {
		settings.put("masterKeyLog", v)
	}
	if v, ok := limitFallback(input["limit_fallback_upload"]); ok {
		settings.put("limitFallbackUpload", v)
	}
	if v, ok := limitFallback(input["limit_fallback_download"]); ok {
		settings.put("limitFallbackDownload", v)
	}

	// 备用目标：不带字段 = 保持旧值；带了（含空数组）= 以本次提交为准。
	var rejected []realitySpareRejected
	if raw, present := input["target_spares"]; present {
		var kept []realitySpareEntry
		kept, rejected = resolveRealitySpares(raw, dest)
		if len(kept) > 0 {
			settings.put("targetSpares", realitySparesToJSArr(kept))
		}
	} else if existing != nil {
		if prev := realitySparesFromStream(existing.StreamSettings); len(prev) > 0 {
			settings.put("targetSpares", realitySparesToJSArr(prev))
		}
	}

	// 客户端段（订阅链接：fp / spx / pqv）
	client := jo()
	if fp := strings.TrimSpace(nodeStringField(input, "fingerprint")); fp != "" {
		client.put("fingerprint", fp)
	}
	if spx, present := input["spider_x"]; present && nodeScalarString(spx) != "" {
		client.put("spiderX", nodeScalarString(spx))
	}
	if pqv := strings.TrimSpace(nodeStringField(input, "mldsa65_verify")); pqv != "" {
		client.put("mldsa65Verify", pqv)
	}
	if len(client.keys) > 0 {
		settings.put("settings", client)
	}
	return settings, rejected
}

// ---- 备用目标（targetSpares）----

// realitySpareRejected 是一条被丢弃的备用目标及原因。
type realitySpareRejected struct {
	Dest   string `json:"dest"`
	Reason string `json:"reason"`
}

// resolveRealitySpares 解析并拨测本轮提交的备用目标。
//
// 规则（与需求逐条对应）：
//   - 最多 3 条，多余的丢弃并说明原因；
//   - 每条 {dest, server_name}，dest 必填且不能与主 dest（或前面的备用）重复；
//   - 逐条拨测（TCP + 带 SNI 的 TLS 握手，5 秒超时），失败条目丢弃并把原因回给前端。
//
// 返回 kept 保留条目、rejected 丢弃条目（均保持提交顺序）。
func resolveRealitySpares(raw any, mainDest string) ([]realitySpareEntry, []realitySpareRejected) {
	items := sparesInputItems(raw)
	kept := make([]realitySpareEntry, 0, len(items))
	rejected := make([]realitySpareRejected, 0)
	seen := map[string]bool{strings.ToLower(strings.TrimSpace(mainDest)): true}

	for _, item := range items {
		if len(kept) >= realitySpareMax {
			rejected = append(rejected, realitySpareRejected{
				Dest:   item.Dest,
				Reason: "备用目标最多 " + strconv.Itoa(realitySpareMax) + " 条，超出部分未保存",
			})
			continue
		}
		key := strings.ToLower(item.Dest)
		if seen[key] {
			rejected = append(rejected, realitySpareRejected{
				Dest:   item.Dest,
				Reason: "与主目标或已填的备用目标重复",
			})
			continue
		}
		seen[key] = true

		host, port := splitDestHostPort(item.Dest)
		sni := item.ServerName
		if sni == "" {
			sni = host
		}
		if err := realitySpareProbe(host, port, sni); err != nil {
			rejected = append(rejected, realitySpareRejected{
				Dest:   item.Dest,
				Reason: err.Error(),
			})
			continue
		}
		kept = append(kept, item)
	}
	return kept, rejected
}

// sparesInputItems 把提交的 target_spares 读成条目列表（跳过空 dest）。
//
// 接受数组的两种元素形态：对象 {dest, server_name}，或纯字符串 dest。
func sparesInputItems(raw any) []realitySpareEntry {
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]realitySpareEntry, 0, len(arr))
	for _, item := range arr {
		var e realitySpareEntry
		switch v := item.(type) {
		case map[string]any:
			e.Dest = strings.TrimSpace(nodeScalarString(v["dest"]))
			e.ServerName = strings.TrimSpace(nodeScalarString(v["server_name"]))
		case string:
			e.Dest = strings.TrimSpace(v)
		}
		if e.Dest == "" {
			continue
		}
		out = append(out, e)
	}
	return out
}

// realitySparesToJSArr 把保留的备用目标转成落库数组形状。
func realitySparesToJSArr(spares []realitySpareEntry) jsArr {
	out := make(jsArr, 0, len(spares))
	for _, s := range spares {
		entry := jo("dest", s.Dest)
		if s.ServerName != "" {
			entry.put("serverName", s.ServerName)
		}
		out = append(out, entry)
	}
	return out
}

// realitySparesFromStream 从已落库的 stream_settings 里取出现有的 targetSpares
// （无关字段编辑时原样保留，不清掉管理员已配好的备用目标）。
func realitySparesFromStream(stream []byte) []realitySpareEntry {
	parsed, err := parseOrderedJS(stream)
	if err != nil {
		return nil
	}
	arr, ok := jsonGet(parsed, "realitySettings", "targetSpares").(jsArr)
	if !ok {
		return nil
	}
	out := make([]realitySpareEntry, 0, len(arr))
	for _, raw := range arr {
		dest := strings.TrimSpace(jsonDefaultString(raw, "", "dest"))
		if dest == "" {
			continue
		}
		out = append(out, realitySpareEntry{
			Dest:       dest,
			ServerName: strings.TrimSpace(jsonDefaultString(raw, "", "serverName")),
		})
	}
	return out
}

// splitDestHostPort 把 dest 拆成 host + port（缺省 443）；解析不出时 host 为空。
func splitDestHostPort(dest string) (string, string) {
	dest = strings.TrimSpace(dest)
	if dest == "" {
		return "", ""
	}
	if strings.HasPrefix(dest, "[") { // [v6] 或 [v6]:port
		end := strings.IndexByte(dest, ']')
		if end < 0 {
			return "", ""
		}
		host := strings.ToLower(dest[1:end])
		if rest := dest[end+1:]; strings.HasPrefix(rest, ":") && isDigitsASCII(rest[1:]) {
			return host, rest[1:]
		}
		return host, "443"
	}
	host, port := dest, "443"
	if i := strings.LastIndex(dest, ":"); i >= 0 && isDigitsASCII(dest[i+1:]) {
		host, port = dest[:i], dest[i+1:]
	}
	return strings.ToLower(strings.Trim(host, " \t\n\r\x00\x0B.")), port
}

// isDigitsASCII 判断字符串是否全为 ASCII 数字（空串 → false）。
func isDigitsASCII(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// probeRealitySpareTarget 对一条备用目标做一次拨测：TCP 连接 + 带 SNI 的 TLS 握手。
//
// 不校验信任链（备用目标就是伪装站点，自签证书也可能被管理员指定）；
// 只要连得上、能完成 TLS 握手即视为可用。失败返回可直接展示给用户的原因。
func probeRealitySpareTarget(host, port, sni string) error {
	if host == "" {
		return errors.New("目标地址为空或格式不正确")
	}
	addr := net.JoinHostPort(host, port)
	dialer := &net.Dialer{Timeout: realitySpareProbeTimeout}
	conn, err := tls.DialWithDialer(dialer, "tcp", addr, &tls.Config{
		ServerName:         sni,
		InsecureSkipVerify: true, //nolint:gosec // 只验证可达性，不做信任判定（见上）
		MinVersion:         tls.VersionTLS12,
	})
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return errors.New("连接超时（" + addr + "）")
		}
		return errors.New("TLS 握手失败：" + err.Error())
	}
	_ = conn.Close()
	return nil
}

// limitFallback 对齐 limitFallback()：三字段全 0（或未提交）→ 不落库。
func limitFallback(raw any) (*jsObj, bool) {
	block, ok := raw.(map[string]any)
	if !ok {
		return nil, false
	}
	after := inputInt(block["after_bytes"])
	rate := inputInt(block["bytes_per_sec"])
	burst := inputInt(block["burst_bytes_per_sec"])
	if after == 0 && rate == 0 && burst == 0 {
		return nil, false
	}
	return jo("afterBytes", after, "bytesPerSec", rate, "burstBytesPerSec", burst), true
}

// presentLimitFallback 对齐 presentLimitFallback()：无则三键全 0（供表单绑定）。
func presentLimitFallback(raw any) *jsObj {
	block := jsonObject(raw)
	return jo(
		"after_bytes", jsonInt(valueOrNil(block, "afterBytes")),
		"bytes_per_sec", jsonInt(valueOrNil(block, "bytesPerSec")),
		"burst_bytes_per_sec", jsonInt(valueOrNil(block, "burstBytesPerSec")),
	)
}
