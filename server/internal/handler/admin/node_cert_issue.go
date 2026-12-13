package admin

// 远程证书签发：面板对裸内核节点下发 cert_issue，成功后把 PEM 写进 TLS 证书库。
//
//	POST /admin-api/xray-certificates/issue
//	body {node_id: 3, domain?: "node.example.com", method?: "http-01",
//	      email?: "ops@example.com", name?: "证书库里的名字"}
//	→ {code:0,data:{certificate:{id,name,domain,not_after}, mode:"created|updated",
//	                cert_path:"...", key_path:"..."}}
//
// 为什么要面板来触发：裸内核节点的证书是节点本机 acme 申请的（也支持手动），
// 面板这边只存「引用」。签发动作放在节点上（它有 80/443、也在目标域名解析上），
// 面板只负责发指令 + 把结果收进证书库 —— 这样入站仍然只写 tlsCertId，
// 私钥永远不进 xray_inbounds.stream_settings。
//
// 通道复用 node_api_commands（与 firewall_hop_apply / sysctl_apply 同一条），不另开队列。
// 老 agent 不认识这个 action 时只会回 `unknown action: ...`，runNodeCommandSync 已把它
// 翻成「请先升级 agent」的可读文案，所以这里不做版本门槛（版本号未知，硬卡会误伤）。

import (
	"os"
	"strings"

	"controlhub-server/internal/nodeapi"

	"github.com/gin-gonic/gin"
)

const (
	// certIssueMethodDefault 是签发方式的默认值（HTTP-01：节点上 80 端口可直接验证）。
	certIssueMethodDefault = "http-01"
	// certNameMaxLen 与 xray_certificates.name varchar(190) 对齐。
	certNameMaxLen = 190
	// certIssueWaitDNS01 是 DNS-01 的最短等待上限（秒）。
	//
	// 比 HTTP-01 的 120 秒长得多：DNS-01 要等 Cloudflare 的 TXT 记录传播到公共 DNS，
	// 实测常见 1-2 分钟，lego 自己还会轮询确认。只看 120 秒会频繁出现
	// 「面板报失败、节点随后签成功」—— 管理员重复点，直接撞 LE 的重复签发限流。
	certIssueWaitDNS01 = 300
	// acmeStagingEnv 设为 1/true 时所有签发走 Let's Encrypt staging（测试用）。
	// staging 签出来的证书浏览器不信任，只用来验证签发链路，验完必须关掉。
	acmeStagingEnv = "PANEL_ACME_STAGING"
)

// certIssueMethods 是允许下发的 ACME 验证方式（白名单：面板只转发它认识的方式）。
// tls-alpn-01 曾经列在这里但 agent 从未实现，支持它会让面板把请求转给一个必然失败的分支。
var certIssueMethods = map[string]bool{
	"http-01": true,
	"dns-01":  true,
}

// certIssue 对裸内核节点签发证书，并把回执里的 PEM 写进证书库。
//
// 节点用请求体里的 node_id 指定（而不是路由里的 :node）：这个接口挂在证书库路径下，
// 前端「签发证书」按钮在入站表单里就能直接调，不必再套一层节点路由。
func (d *NodeDomain) certIssue(c *gin.Context) {
	input := jsonInput(c)
	v := newNodeValidator(ctxOf(c), input)
	v.field("node_id", "required", "integer", "min:1", "max:2000000000")
	v.field("domain", "nullable", "string", "max:190")
	v.field("method", "nullable", "string", "max:16")
	v.field("email", "nullable", "string", "max:190")
	v.field("name", "nullable", "string", "max:190")
	// dns_token：DNS-01 用的 Cloudflare API Token。首次填写后存 site_configs，
	// 以后签发留空即自动复用（面板从库里读），前端只显示掩码。
	v.field("dns_token", "nullable", "string", "max:500")
	if !v.passes() {
		d.failNodeValidation(c, v)
		return
	}

	node, err := d.store.NodeByID(ctxOf(c), uint64(inputInt(input["node_id"])))
	if err != nil {
		if d.noRowsToNotFound(c, err) {
			return
		}
		d.failServer(c, "查询节点", err)
		return
	}
	if node == nil {
		d.notFound(c)
		return
	}
	if !node.IsXray() {
		d.abort422(c, "仅裸内核（xray）节点支持面板签发证书：3x-ui 节点的证书请在 3x-ui 面板里配置")
		return
	}

	// 域名默认取节点 host：证书签给节点自己的域名，入站的 serverName 也就对得上。
	domain := normalizeCertDomain(nodeStringField(input, "domain"))
	if domain == "" {
		domain = normalizeCertDomain(node.Host)
	}
	if !validCertDomain(domain) {
		d.abort422(c, "域名不合法："+domain+"（应为 a.example.com 这样的纯域名，不带协议/端口/路径）")
		return
	}

	method := strings.ToLower(strings.TrimSpace(nodeStringField(input, "method")))
	if method == "" {
		method = certIssueMethodDefault
	}
	if !certIssueMethods[method] {
		d.abort422(c, "不支持的验证方式："+method+"（只接受 http-01 / dns-01）")
		return
	}

	// 证书库里的名字默认用域名：同一个域名重复签发就覆盖同一行，
	// 入站的 tlsCertId 不会因为重建行而悬空。
	name := strings.TrimSpace(nodeStringField(input, "name"))
	if name == "" {
		name = domain
	}
	if len([]rune(name)) > certNameMaxLen {
		d.abort422(c, "证书名称过长（上限 190 字）")
		return
	}

	// DNS-01 需要 Cloudflare API Token。token **按证书**加密保存（xray_certificates.
	// dns_token_enc），不再是 site_configs 里一份全局明文：一份全局 token 会让任意
	// 节点在签发自己那张证书时顺便拿到全站 DNS 权限。
	// 首次为某个证书名签发必须填写；之后同名的续签留空即可复用这张证书自己的 token。
	var (
		dnsToken         string
		dnsTokenProvided bool
	)
	if method == "dns-01" {
		dnsToken = strings.TrimSpace(nodeStringField(input, "dns_token"))
		dnsTokenProvided = dnsToken != ""
		if !dnsTokenProvided {
			if existing, err := d.store.XrayCertificates(ctxOf(c)); err == nil {
				for i := range existing {
					if existing[i].Name != name {
						continue
					}
					if tok, err := d.store.XrayCertificateDNSToken(ctxOf(c), existing[i].ID); err == nil {
						dnsToken = strings.TrimSpace(tok)
					}
					break
				}
			}
		}
		if dnsToken == "" {
			d.abort422(c, "DNS-01 需要 Cloudflare API Token：首次为该证书签发时必须填写（之后按证书加密保存，续签自动复用）")
			return
		}
	}

	payload := jo("domain", domain, "method", method)
	if dnsToken != "" {
		payload.put("dns_token", dnsToken)
	}
	if acmeDir := acmeDirForIssue(); acmeDir != "" {
		payload.put("acme_dir", acmeDir)
	}
	if inputBool(input["force"]) {
		// 立即重签：lego 每次 Obtain 都走完整签发流程，这个标记只用于面板语义与日志。
		payload.put("force", true)
	}
	if email := strings.TrimSpace(nodeStringField(input, "email")); email != "" {
		payload.put("email", email)
	}
	wait := certIssueWaitFor(method, d.cfg.CertIssueWait)
	out := d.runNodeCommandSync(c, node, nodeapi.ActionCertIssue, payload, wait)
	switch {
	case out.FailErr != nil:
		d.failServer(c, out.FailOp, out.FailErr)
		return
	case out.Pending:
		d.fail(c, "节点未在 "+itoaInt(wait)+" 秒内回执（签发还在跑或节点离线）：稍后刷新证书库确认，别连续重点（会撞重复签发限流）", 500)
		return
	case out.ErrMsg != "":
		d.fail(c, "证书签发失败："+translateCertErr(out.ErrMsg), 500)
		return
	}

	certPath := strings.TrimSpace(jsonGetString(out.Result, "cert_path"))
	keyPath := strings.TrimSpace(jsonGetString(out.Result, "key_path"))
	certPEM := strings.TrimSpace(jsonGetString(out.Result, "cert_pem"))
	keyPEM := strings.TrimSpace(jsonGetString(out.Result, "key_pem"))
	if !strings.Contains(certPEM, "BEGIN CERTIFICATE") || !strings.Contains(keyPEM, "PRIVATE KEY") {
		// 协议里回执只有 cert_path / key_path（节点上的文件路径），面板读不到节点磁盘。
		// 没有 PEM 就写不了证书库 —— 明确说出来，不要存一条只有路径的假记录
		// （入站按 tlsCertId 引用它，渲染时会拿不到证书，hysteria 直接起不来）。
		d.fail(c, "节点已签发但回执里没有 PEM（只回了路径：cert="+orDash(certPath)+" key="+orDash(keyPath)+
			"）。面板读不到节点磁盘，需要 agent 的 cert_issue 回执带上 cert_pem / key_pem 才能写入证书库", 500)
		return
	}

	// 同名行已存在 = 续签：就地覆盖 PEM（与「本机目录同步」同一套语义），
	// 不删了重建 —— 入站的 tlsCertId 指着这一行的 id。
	existing, err := d.store.XrayCertificates(ctxOf(c))
	if err != nil {
		d.failServer(c, "查询证书库", err)
		return
	}
	var hit *XrayCertificate
	for i := range existing {
		if existing[i].Name == name {
			hit = &existing[i]
			break
		}
	}
	in := XrayCertificateInput{Name: name, Method: method, CertPEM: certPEM, KeyPEM: keyPEM}
	if domain != "" {
		dm := domain
		in.Domain = &dm
	}

	mode := "created"
	var saved *XrayCertificatePEM
	if hit != nil {
		if err := d.store.UpdateXrayCertificate(ctxOf(c), hit.ID, in); err != nil {
			d.failServer(c, "更新证书", err)
			return
		}
		mode = "updated"
		saved, err = d.store.XrayCertificatePEM(ctxOf(c), hit.ID)
	} else {
		var created *XrayCertificate
		created, err = d.store.CreateXrayCertificate(ctxOf(c), in)
		if err == nil {
			saved, err = d.store.XrayCertificatePEM(ctxOf(c), created.ID)
		}
	}
	if err != nil {
		d.failServer(c, "保存证书", err)
		return
	}

	// Token 只跟着这张证书走：本次填了就加密存到这一行；换成 HTTP-01 签发时清掉，
	// 避免一张不再走 DNS-01 的证书记着用不到的 CF 凭据。
	switch {
	case method == "dns-01" && dnsTokenProvided:
		if err := d.store.SetXrayCertificateDNSToken(ctxOf(c), saved.ID, &dnsToken); err != nil {
			d.failServer(c, "保存 DNS Token", err)
			return
		}
	case method != "dns-01":
		if err := d.store.SetXrayCertificateDNSToken(ctxOf(c), saved.ID, nil); err != nil {
			d.failServer(c, "清除 DNS Token", err)
			return
		}
	}

	// certificate 是给前端直接用的（id → 填进入站的 tls_cert_id；not_after → 提示文案）。
	resp := jo(
		"certificate", jo(
			"id", saved.ID,
			"name", saved.Name,
			"domain", nullableStr(saved.Domain),
			"not_after", nullableISO(saved.NotAfter),
		),
		"mode", mode,
		"cert_path", certPath,
		"key_path", keyPath,
	)
	if env := acmeDirForIssue(); env != "" {
		// PANEL_ACME_STAGING 开着：明确标记这是一张测试证书，别被误用到线上。
		resp.put("acme_env", env)
		if d.logger != nil {
			d.logger.Printf("⚠ 证书签发走了 %s 环境（PANEL_ACME_STAGING 开着）：%s 签出的是测试证书，浏览器不信任，切勿用于线上", env, domain)
		}
	}
	d.success(c, resp)
}

// normalizeCertDomain 去掉管理员常粘进来的协议前缀与末尾斜杠（https://a.example.com/ → a.example.com）。
//
// 只做这一种归一化：其它形态（带端口、带路径）一律交给 validCertDomain 判非法报错 ——
// 静默改写一个带 :443 的串可能签出一张错域名的证书，代价远大于让管理员改一次输入。
func normalizeCertDomain(raw string) string {
	s := strings.TrimSpace(raw)
	for _, prefix := range []string{"https://", "http://"} {
		if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
			s = s[len(prefix):]
			break
		}
	}
	return strings.TrimRight(s, "/")
}

// validCertDomain 判定「纯域名」：允许 * 通配与 - / . ，不允许协议、端口、路径。
//
// 刻意不做到 RFC 级校验：证书签发失败时 agent 会回具体原因，面板这一层只需要挡住
// 明显是粘错东西的输入（带 https:// 或 :443 的 host 会被签成错域名）。
func validCertDomain(domain string) bool {
	if domain == "" || len(domain) > 190 {
		return false
	}
	if strings.ContainsAny(domain, "/ \\:@?#") {
		return false
	}
	if !strings.Contains(domain, ".") {
		return false
	}
	for _, r := range domain {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.' || r == '-' || r == '*':
		default:
			return false
		}
	}
	return true
}

// orDash 是回执/日志里「空值显示成 -」的小工具。
func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

// certIssueWaitFor 按验证方式决定等待上限（秒）。
//
// DNS-01 要等 TXT 记录传播到公共 DNS（Cloudflare 实测常见 1-2 分钟），固定 120 秒
// 会频繁出现「面板报失败、节点随后签成功」—— 管理员重试就撞 LE 的重复签发限流。
// 配置值比下限大时以配置为准（PANEL_CERT_ISSUE_WAIT 可以显式调更大）。
func certIssueWaitFor(method string, cfgWait int) int {
	if cfgWait <= 0 {
		cfgWait = defaultCertIssueWait
	}
	if method == "dns-01" && cfgWait < certIssueWaitDNS01 {
		return certIssueWaitDNS01
	}
	return cfgWait
}

// translateCertErr 把老 agent 的能力不足报错翻成可操作提示。
//
// 老 agent（acme.sh 版）只认 http-01，收到 dns-01 会回「method 只支持 http-01」；
// 直接透传会让管理员以为面板出 bug，实际是节点 agent 太旧。
func translateCertErr(msg string) string {
	switch {
	case strings.Contains(msg, "只支持 http-01"):
		return msg + "（该节点的 agent 版本过旧，不支持 DNS-01：请先在「节点」页升级 agent 后重试）"
	case strings.Contains(msg, "unknown action"):
		return "该节点的 agent 版本过旧，请先在「节点」页升级 agent 后重试"
	}
	return msg
}

// acmeDirForIssue 读 PANEL_ACME_STAGING，为 1/true 时让 agent 走 Let's Encrypt staging。
//
// 只用于验证签发链路（staging 证书不被浏览器信任），验完必须把开关关掉重启面板。
func acmeDirForIssue() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(acmeStagingEnv))) {
	case "1", "true", "yes", "on":
		return "staging"
	}
	return ""
}
