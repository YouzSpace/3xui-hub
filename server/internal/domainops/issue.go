package domainops

// lego 签发（webroot / http-01）。
//
// 与 agent/certops.go 的差异：agent 在节点上用 http01.NewProviderServer 抢 80 端口；
// 面板机的 80 端口归 nginx，改用 WebRootProvider 把挑战文件写进 nginx 已暴露的 webroot。
//
// 账户密钥持久化（避免每次签发重新注册、耗尽 LE 的注册限额），证书签完原子落盘。

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-acme/lego/v4/certcrypto"
	"github.com/go-acme/lego/v4/certificate"
	"github.com/go-acme/lego/v4/lego"
	"github.com/go-acme/lego/v4/registration"
)

const (
	// DefaultAccountKeyPath 是 lego 的 ACME 账户私钥落盘位置（root 运行）。
	DefaultAccountKeyPath = "/var/lib/controlhub/lego-account.key"

	issueRetryTimes = 3
	// issueRetryBackoff 是第 i 次失败后的退避基数（实际等待 = i × 该值）。
	issueRetryBackoff = 3 * time.Second
)

// Issuer 用 lego 签发/续期证书并落盘到 nginx 读取的位置。
type Issuer struct {
	Env        Environment
	WebRoot    string
	AccountKey string
	// Email 是 ACME 账户邮箱（可空：LE 不强制）。
	Email string
	// CA 为空走 LE 正式环境；"staging" 走 LE 测试环境（不消耗正式签发限额）。
	CA string

	client *lego.Client // 仅供测试替换（nil 时按需构建）
}

// NewIssuer 按 Config + 环境变量组装签发器：
//   - LEGO_ACCOUNT_KEY 覆盖账户密钥路径（默认 DefaultAccountKeyPath）
//   - ACME_EMAIL 是账户邮箱（可空）
//   - PANEL_ACME_STAGING=1/true 走 LE 测试环境（签出的证书浏览器不信任，但不耗正式限额）
func NewIssuer(cfg Config) *Issuer {
	ca := ""
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("PANEL_ACME_STAGING"))); v == "1" || v == "true" || v == "yes" {
		ca = "staging"
	}
	return &Issuer{
		Env:        cfg.Env,
		WebRoot:    cfg.WebRoot,
		AccountKey: envOr("LEGO_ACCOUNT_KEY", DefaultAccountKeyPath),
		Email:      envOr("ACME_EMAIL", ""),
		CA:         ca,
	}
}

// IssueResult 是一次签发的结果。
type IssueResult struct {
	CertPath  string    // fullchain 落盘路径
	KeyPath   string    // 私钥落盘路径
	NotAfter  time.Time // 解析失败时为零值，见 Err
	Ambiguous bool      // true=签发可能已在 CA 侧成功，但落盘前失败（重试会重复消耗额度）
}

// Issue 签发（或续期）domain 的证书：失败按 3 次、3s×次数 退避重试，全失败返回最后一次错误。
//
// 已存在且有效期尚足的证书不会因此被覆盖：lego 的 Obtain 只走签发流程，调用方（调度）负责
// 先判断是否真的需要续。
func (i *Issuer) Issue(domain string) (IssueResult, error) {
	if !ValidDomain(domain) {
		return IssueResult{}, fmt.Errorf("域名非法: %q", domain)
	}
	var lastErr error
	for attempt := 1; attempt <= issueRetryTimes; attempt++ {
		res, err := i.issueOnce(domain)
		if err == nil {
			return res, nil
		}
		lastErr = err
		// 已拿到证书、只是落盘失败：此时已消耗一张证书，不该再重试（避免重复签发）。
		if res.Ambiguous {
			return res, fmt.Errorf("证书已签发但落盘失败（不重试）: %w", err)
		}
		if attempt < issueRetryTimes {
			time.Sleep(time.Duration(attempt) * issueRetryBackoff)
		}
	}
	return IssueResult{}, fmt.Errorf("签发 %s 失败（重试 %d 次仍失败）: %w", domain, issueRetryTimes, lastErr)
}

// issueOnce 是单次签发。返回的 IssueResult 在「证书已拿到、落盘失败」时 Ambiguous=true。
func (i *Issuer) issueOnce(domain string) (IssueResult, error) {
	client, err := i.getClient()
	if err != nil {
		return IssueResult{}, err
	}
	certs, err := client.Certificate.Obtain(certificate.ObtainRequest{
		Domains: []string{domain},
		Bundle:  true, // 带完整链（fullchain）
	})
	if err != nil {
		return IssueResult{}, fmt.Errorf("ACME 签发失败: %w", err)
	}

	fullchain, key := i.Env.CertFiles(domain)
	if err := os.MkdirAll(filepath.Dir(filepath.FromSlash(fullchain)), 0o755); err != nil {
		return IssueResult{CertPath: fullchain, KeyPath: key, Ambiguous: true}, fmt.Errorf("创建证书目录: %w", err)
	}
	// 私钥先落盘再落证书：nginx 只有在读取证书时才会连带读私钥，先保证私钥在。
	if err := atomicWriteFile(filepath.FromSlash(key), certs.PrivateKey, 0o600); err != nil {
		return IssueResult{CertPath: fullchain, KeyPath: key, Ambiguous: true}, fmt.Errorf("写入私钥: %w", err)
	}
	if err := atomicWriteFile(filepath.FromSlash(fullchain), certs.Certificate, 0o644); err != nil {
		return IssueResult{CertPath: fullchain, KeyPath: key, Ambiguous: true}, fmt.Errorf("写入证书: %w", err)
	}

	res := IssueResult{CertPath: fullchain, KeyPath: key}
	if t, err := CertNotAfter(filepath.FromSlash(fullchain)); err == nil {
		res.NotAfter = t
	}
	return res, nil
}

// getClient 构建（或复用）lego 客户端：注册 webroot 挑战提供者，并注册/复用 ACME 账户。
func (i *Issuer) getClient() (*lego.Client, error) {
	if i.client != nil {
		return i.client, nil
	}
	key, err := loadOrCreateAccountKey(i.AccountKey)
	if err != nil {
		return nil, err
	}
	user := &legoUser{email: i.Email, key: key}
	cfg := lego.NewConfig(user)
	cfg.CADirURL = legoDirectory(i.CA)
	cfg.Certificate.KeyType = certcrypto.EC256

	client, err := lego.NewClient(cfg)
	if err != nil {
		return nil, fmt.Errorf("lego 客户端初始化失败: %w", err)
	}
	if err := client.Challenge.SetHTTP01Provider(NewWebRootProvider(i.WebRoot)); err != nil {
		return nil, fmt.Errorf("设置 HTTP-01(webroot) 失败: %w", err)
	}
	// 注册（或复用）账户。TermsOfServiceAgreed 是 LE 的硬要求。
	reg, err := client.Registration.Register(registration.RegisterOptions{TermsOfServiceAgreed: true})
	if err != nil {
		return nil, fmt.Errorf("ACME 账户注册失败: %w", err)
	}
	user.registration = reg
	return client, nil
}

// legoUser 实现 lego 的 registration.User 接口。
type legoUser struct {
	email        string
	key          crypto.PrivateKey
	registration *registration.Resource
}

func (u *legoUser) GetEmail() string                        { return u.email }
func (u *legoUser) GetPrivateKey() crypto.PrivateKey        { return u.key }
func (u *legoUser) GetRegistration() *registration.Resource { return u.registration }

// loadOrCreateAccountKey 读/生成 lego 的 ACME 账户密钥（EC P-256），不存在则生成一次并持久化。
func loadOrCreateAccountKey(path string) (crypto.PrivateKey, error) {
	if path == "" {
		path = DefaultAccountKeyPath
	}
	if raw, err := os.ReadFile(filepath.FromSlash(path)); err == nil {
		block, _ := pem.Decode(raw)
		if block == nil {
			return nil, fmt.Errorf("账户密钥 PEM 解析失败: %s", path)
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
	if err := os.MkdirAll(filepath.Dir(filepath.FromSlash(path)), 0o755); err != nil {
		return nil, fmt.Errorf("创建账户密钥目录: %w", err)
	}
	if err := atomicWriteFile(filepath.FromSlash(path), raw, 0o600); err != nil {
		return nil, fmt.Errorf("保存账户密钥失败: %w", err)
	}
	return key, nil
}

// legoDirectory 把面板配置折成 LE 目录 URL：只认 "staging"，其余一律正式环境。
func legoDirectory(ca string) string {
	if strings.EqualFold(strings.TrimSpace(ca), "staging") {
		return lego.LEDirectoryStaging
	}
	return lego.LEDirectoryProduction
}

// atomicWriteFile 原子写（同目录 tmp + rename）：读方（nginx）不会读到半截文件。
func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".domainops-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		cleanup()
		return err
	}
	return nil
}
