package main

// cert_status / cert_issue（issue #98）：节点侧证书的「看一眼」和「签一张」。
//
// 固定落地路径 /root/cert/<domain>/{fullchain.pem,privkey.pem}（面板按同一约定读，
// 别改）。签发用 lego（Go 的 ACME 库，Traefik 同款），两种验证方式：
//
//   - http-01：占 80 端口自证（不依赖外部 acme.sh，节点自带完整能力）
//   - dns-01：Cloudflare API Token，加/删 TXT 记录（域名挂 CF 小黄云也能签、能续）
//
// 为什么从 acme.sh 换成 lego：acme.sh 要节点预装（#168 的 500 报错就是它缺失），
// lego 是纯 Go 库静态编进 agent，节点零外部依赖；错误也是结构化 Go error 而不是解析文本。
//
// 面板侧契约（字段名一字不差）：
//
//	cert_status 入参 {"domain":"..."}                         回执 {"exists":true,"not_after":"...","remaining_days":N}
//	cert_issue  入参 {"domain":"...","method":"http-01|dns-01","email":"...","dns_token":"..."}
//	            回执 {"ok":true,"not_after":"...","cert_path":"...","key_path":"...","cert_pem":"...","key_pem":"..."}
//
// cert_pem / key_pem 是刚装好的 certFileName / keyFileName 的原文（面板读不到节点磁盘，
// 证书库里的 PEM 只能从这里来）。读不回来时给空串，ok 仍为 true —— 签发/落盘本身已成功。
//
// 失败一律 false + reason，不静默。

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/go-acme/lego/v4/certcrypto"
	"github.com/go-acme/lego/v4/certificate"
	"github.com/go-acme/lego/v4/challenge/http01"
	"github.com/go-acme/lego/v4/lego"
	"github.com/go-acme/lego/v4/providers/dns/cloudflare"
	"github.com/go-acme/lego/v4/registration"
)

// 证书目录与账户密钥位置做成包级变量：单测改成临时目录，不碰真实节点、不跑真 ACME。
var (
	// certRootDir 证书落地根目录（面板按 /root/cert/<domain>/ 读）。
	certRootDir = "/root/cert"
	// legoAccountKey lego 的 ACME 账户私钥（持久化，避免每次签发重新注册）。
	legoAccountKey = "/root/cert/.lego-account.key"
)

const (
	certFileName = "fullchain.pem"
	keyFileName  = "privkey.pem"
)

// readCertFile 读证书文件的缝：单测换成必定失败，验证「PEM 读不回来」不会把
// 已经成功的签发拖成失败回执。
var readCertFile = os.ReadFile

// certStatusResult cert_status 回执。字段名即面板契约。
type certStatusResult struct {
	Exists bool `json:"exists"`
	// NotAfter RFC3339（UTC）。文件读不出到期日时为空，原因在 reason。
	NotAfter string `json:"not_after,omitempty"`
	// RemainingDays 剩余整天数；已过期给负数（-1 = 已过期），面板据此标「已过期」。
	RemainingDays int    `json:"remaining_days"`
	Reason        string `json:"reason,omitempty"`
}

// certIssueResult cert_issue 回执。字段名即面板契约。
type certIssueResult struct {
	OK       bool   `json:"ok"`
	NotAfter string `json:"not_after,omitempty"`
	CertPath string `json:"cert_path,omitempty"`
	KeyPath  string `json:"key_path,omitempty"`
	// CertPEM / KeyPEM 是刚装好的两个文件的原文：面板读不到节点磁盘，证书库里的 PEM
	// 只能从这里来。刻意不带 omitempty —— 读不回来也明确回空串（且 ok 仍为 true），
	// 面板据此报「回执里没有 PEM」，而不是猜这个字段为什么不见了。
	CertPEM string `json:"cert_pem"`
	KeyPEM  string `json:"key_pem"`
	Reason  string `json:"reason,omitempty"`
}

// domainRe 只放行正常域名（至少一个点、各级 1-63、不允许通配符/斜杠/空格）。
// 域名直接拼进 /root/cert/<domain>/ 当目录名，必须先过白名单，否则 ../ 就能出逃。
var domainRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)

// normalizeDomain 校验并归一化域名。
func normalizeDomain(raw string) (string, error) {
	d := strings.ToLower(strings.TrimSpace(raw))
	if d == "" {
		return "", fmt.Errorf("domain 缺失")
	}
	if len(d) > 253 {
		return "", fmt.Errorf("domain 过长（>253）")
	}
	if net.ParseIP(d) != nil {
		return "", fmt.Errorf("cert_issue/cert_status 只处理域名，不做 IP 证书: %s", d)
	}
	if !domainRe.MatchString(d) {
		return "", fmt.Errorf("domain 非法: %q", raw)
	}
	return d, nil
}

// certPaths 固定落地路径。<domain> 已过白名单，可安全拼接。
func certPaths(domain string) (certPath, keyPath string) {
	dir := filepath.Join(certRootDir, domain)
	return filepath.Join(dir, certFileName), filepath.Join(dir, keyFileName)
}

// readCertNotAfter 读 PEM 证书的到期时间（取第一个 CERTIFICATE 块）。
func readCertNotAfter(path string) (time.Time, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}, err
	}
	for {
		var block *pem.Block
		block, raw = pem.Decode(raw)
		if block == nil {
			return time.Time{}, fmt.Errorf("PEM 里没有 CERTIFICATE 块: %s", path)
		}
		if block.Type != "CERTIFICATE" {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return time.Time{}, fmt.Errorf("证书解析失败: %w", err)
		}
		return cert.NotAfter, nil
	}
}

// remainingDays 剩余整天数（向下取整；已过期返回负数）。
func remainingDays(notAfter time.Time, now time.Time) int {
	return int(math.Floor(notAfter.Sub(now).Hours() / 24))
}

// loadCertPEM 读回刚装好的 cert/key 原文（原样，不做裁剪）。
//
// 读失败不返回 error：签发和落盘都已经成功，只是这次回执带不回去 —— 调用方仍报
// ok=true，原因拼进 reason，面板看到空 PEM 会明确提示「回执里没有 PEM」。
func loadCertPEM(certPath, keyPath string) (certPEM, keyPEM, reason string) {
	var problems []string
	if raw, err := readCertFile(certPath); err != nil {
		problems = append(problems, certFileName+" 读取失败: "+err.Error())
	} else {
		certPEM = string(raw)
	}
	if raw, err := readCertFile(keyPath); err != nil {
		problems = append(problems, keyFileName+" 读取失败: "+err.Error())
	} else {
		keyPEM = string(raw)
	}
	return certPEM, keyPEM, strings.Join(problems, "；")
}

// runCertStatus 只读：报节点上有没有这张证书、什么时候到期。
func runCertStatus(_ Paths, cmd Command) AckResult {
	var payload struct {
		Domain string `json:"domain"`
	}
	if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
		return AckResult{ID: cmd.ID, Success: false, Output: "载荷解析失败: " + err.Error()}
	}
	domain, err := normalizeDomain(payload.Domain)
	if err != nil {
		return AckResult{ID: cmd.ID, Success: false, Output: err.Error()}
	}

	certPath, keyPath := certPaths(domain)
	var missing []string
	if !fileExists(certPath) {
		missing = append(missing, certFileName)
	}
	if !fileExists(keyPath) {
		missing = append(missing, keyFileName)
	}
	if len(missing) > 0 {
		res := certStatusResult{
			Exists: false,
			Reason: fmt.Sprintf("证书不存在：%s 下缺少 %s", filepath.Dir(certPath), strings.Join(missing, " / ")),
		}
		return marshalCertAck(cmd.ID, true, res)
	}

	notAfter, err := readCertNotAfter(certPath)
	if err != nil {
		// 文件在但读不出来：如实说「在」，到期日留空 + 原因，别假装没有证书。
		res := certStatusResult{Exists: true, Reason: err.Error()}
		return marshalCertAck(cmd.ID, true, res)
	}

	res := certStatusResult{
		Exists:        true,
		NotAfter:      notAfter.UTC().Format(time.RFC3339),
		RemainingDays: remainingDays(notAfter, time.Now()),
	}
	return marshalCertAck(cmd.ID, true, res)
}

// legoUser 实现 lego 的 registration.User 接口（ACME 账户身份）。
type legoUser struct {
	Email        string
	key          crypto.PrivateKey
	registration *registration.Resource
}

func (u *legoUser) GetEmail() string                        { return u.Email }
func (u *legoUser) GetPrivateKey() crypto.PrivateKey        { return u.key }
func (u *legoUser) GetRegistration() *registration.Resource { return u.registration }

// loadOrCreateAccountKey 读/生成 lego 的 ACME 账户密钥（EC P-256）。
// 持久化到 legoAccountKey：复用同一账户可以避免每次签发都重新注册（LE 有注册频率限制）。
func loadOrCreateAccountKey() (crypto.PrivateKey, error) {
	if raw, err := os.ReadFile(legoAccountKey); err == nil {
		block, _ := pem.Decode(raw)
		if block == nil {
			return nil, fmt.Errorf("账户密钥 PEM 解析失败: %s", legoAccountKey)
		}
		key, err := x509.ParseECPrivateKey(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("账户密钥解析失败: %w", err)
		}
		return key, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("生成账户密钥失败: %w", err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("序列化账户密钥失败: %w", err)
	}
	raw := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
	if err := atomicWrite(legoAccountKey, raw, 0o600); err != nil {
		return nil, fmt.Errorf("保存账户密钥失败: %w", err)
	}
	return key, nil
}

// legoIssue 用 lego 签发（http-01 / dns-01），返回证书链与私钥 PEM。
//
// acmeDir 只认 "staging"（其余一律正式环境）：测试签发时切到 LE staging，
// 签出来的证书浏览器不信任，但不会消耗正式环境的每周签发限额。
func legoIssue(domain, method, dnsToken, email, acmeDir string) (certPEM, keyPEM []byte, err error) {
	accountKey, err := loadOrCreateAccountKey()
	if err != nil {
		return nil, nil, err
	}
	user := &legoUser{Email: email, key: accountKey}
	config := lego.NewConfig(user)
	config.CADirURL = acmeDirectory(acmeDir)
	config.Certificate.KeyType = certcrypto.EC256

	client, err := lego.NewClient(config)
	if err != nil {
		return nil, nil, fmt.Errorf("lego 客户端初始化失败: %w", err)
	}

	switch method {
	case "dns-01":
		token := strings.TrimSpace(dnsToken)
		if token == "" {
			return nil, nil, fmt.Errorf("dns-01 需要 dns_token（Cloudflare API Token）")
		}
		cfg := cloudflare.NewDefaultConfig()
		cfg.AuthToken = token
		provider, err := cloudflare.NewDNSProviderConfig(cfg)
		if err != nil {
			return nil, nil, fmt.Errorf("Cloudflare DNS provider 初始化失败: %w", err)
		}
		if err := client.Challenge.SetDNS01Provider(provider); err != nil {
			return nil, nil, fmt.Errorf("设置 DNS-01 失败: %w", err)
		}
	default: // http-01：lego 内置 HTTP 服务器临时占 80 端口
		if err := client.Challenge.SetHTTP01Provider(http01.NewProviderServer("", "80")); err != nil {
			return nil, nil, fmt.Errorf("设置 HTTP-01 失败: %w", err)
		}
	}

	// 注册（或复用）账户。TermsOfServiceAgreed 是 LE 的硬要求。
	reg, err := client.Registration.Register(registration.RegisterOptions{TermsOfServiceAgreed: true})
	if err != nil {
		return nil, nil, fmt.Errorf("ACME 账户注册失败: %w", err)
	}
	user.registration = reg

	request := certificate.ObtainRequest{
		Domains: []string{domain},
		Bundle:  true, // 带完整链（fullchain）
	}
	certs, err := client.Certificate.Obtain(request)
	if err != nil {
		return nil, nil, fmt.Errorf("签发失败: %w", err)
	}
	return certs.Certificate, certs.PrivateKey, nil
}

// acmeDirectory 把面板下发的 acme_dir 折成 LE 目录 URL。
// 只认 "staging"（大小写与空白不敏感），其余一律正式环境 —— 不认识的取值
// 宁可签正式证书，也不要静默切到一个会签出无效证书的环境。
func acmeDirectory(acmeDir string) string {
	if strings.EqualFold(strings.TrimSpace(acmeDir), "staging") {
		return lego.LEDirectoryStaging
	}
	return lego.LEDirectoryProduction
}

// atomicWrite 原子写（tmp + rename）：并发读方（nginx / xray）不会读到半截文件。
func atomicWrite(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// runCertIssue 用 lego 签发，成功后原子落盘到固定路径。
//
// net/http 的 client 内部已有超时；lego 的 Obtain 也会在 ACME 轮询上限内返回，
// 这里不再套额外 context（套了反而会让 DNS-01 的长传播等待被截断）。
func runCertIssue(_ Paths, cmd Command) AckResult {
	var payload struct {
		Domain string `json:"domain"`
		Method string `json:"method"`
		Email  string `json:"email"`
		// DNSToken Cloudflare API Token（method=dns-01 时必填）。
		// 由面板从 site_configs 解密后随命令下发，agent 不在本地落盘。
		DNSToken string `json:"dns_token"`
		// AcmeDir 为空 = Let's Encrypt 正式环境；"staging" = 测试环境。
		// 由面板的 PANEL_ACME_STAGING 开关决定，用于验证签发链路而不消耗正式限额。
		AcmeDir string `json:"acme_dir"`
		// Force = 面板要求「立即重签」。lego 的 Obtain 每次都走完整签发流程，
		// 这个字段目前只用于面板语义（是否来自手工触发），agent 侧不需要分支。
		Force bool `json:"force"`
	}
	if err := json.Unmarshal(cmd.Payload, &payload); err != nil {
		return AckResult{ID: cmd.ID, Success: false, Output: "载荷解析失败: " + err.Error()}
	}

	domain, err := normalizeDomain(payload.Domain)
	if err != nil {
		return AckResult{ID: cmd.ID, Success: false, Output: err.Error()}
	}

	method := strings.ToLower(strings.TrimSpace(payload.Method))
	if method == "" {
		method = "http-01"
	}
	if method != "http-01" && method != "dns-01" {
		return AckResult{ID: cmd.ID, Success: false, Output: "method 只支持 http-01 / dns-01，收到: " + payload.Method}
	}

	email := strings.TrimSpace(payload.Email)
	if email != "" && !strings.Contains(email, "@") {
		return AckResult{ID: cmd.ID, Success: false, Output: "email 非法: " + email}
	}

	certPath, keyPath := certPaths(domain)
	if err := os.MkdirAll(filepath.Dir(certPath), 0o700); err != nil {
		return marshalCertAck(cmd.ID, false, certIssueResult{Reason: "创建证书目录失败: " + err.Error()})
	}

	certPEM, keyPEM, err := legoIssue(domain, method, payload.DNSToken, email, payload.AcmeDir)
	if err != nil {
		return marshalCertAck(cmd.ID, false, certIssueResult{Reason: "lego 签发失败: " + err.Error()})
	}

	// 原子写：nginx / xray 可能同时在读，rename 保证不会读到半截。
	if err := atomicWrite(certPath, certPEM, 0o644); err != nil {
		return marshalCertAck(cmd.ID, false, certIssueResult{Reason: "写入证书失败: " + err.Error()})
	}
	if err := atomicWrite(keyPath, keyPEM, 0o600); err != nil {
		return marshalCertAck(cmd.ID, false, certIssueResult{Reason: "写入私钥失败: " + err.Error()})
	}

	res := certIssueResult{
		OK:       true,
		CertPath: certPath,
		KeyPath:  keyPath,
		CertPEM:  string(certPEM),
		KeyPEM:   string(keyPEM),
	}
	if notAfter, err := readCertNotAfter(certPath); err == nil {
		res.NotAfter = notAfter.UTC().Format(time.RFC3339)
	} else {
		res.Reason = "证书已安装，但读取到期日失败: " + err.Error()
	}
	return marshalCertAck(cmd.ID, true, res)
}

// marshalCertAck 把证书回执序列化进 ack output（与 port_probe 同一写法）。
func marshalCertAck(id int64, success bool, res any) AckResult {
	raw, err := json.Marshal(res)
	if err != nil {
		return AckResult{ID: id, Success: false, Output: "结果序列化失败: " + err.Error()}
	}
	return AckResult{ID: id, Success: success, Output: string(raw)}
}
