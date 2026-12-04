package domainops

import (
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// 证书状态，与 domains.ssl_status 列取值一致。
const (
	SSLNone     = "none"     // 无证书文件
	SSLOK       = "ok"       // 有证书且未临期
	SSLExpiring = "expiring" // 有证书但剩余天数 < 阈值
	SSLFailed   = "failed"   // 证书文件存在但无法解析（损坏/格式错误）
)

// ExpiringDays 是判定「临期」的剩余天数阈值（旧助手 EXPIRING_DAYS=14）。
const ExpiringDays = 14

// CertStatus 是单个域名的证书状态。
type CertStatus struct {
	Domain    string
	Status    string    // none | ok | expiring | failed
	ExpiresAt time.Time // 解析到 NotAfter 时有效；zero 表示未知
	Path      string    // fullchain 路径
	Err       error     // 解析失败原因（仅在 Status==failed 时非 nil）
}

// CertStatusFor 读取该域名的 fullchain 证书并判定状态。
//
//   - 文件不存在 → none
//   - 无法解析 → failed（附 Err）
//   - NotAfter 距今 < ExpiringDays → expiring，否则 → ok
func (e Environment) CertStatusFor(domain string, now time.Time) CertStatus {
	fullchain, _ := e.CertFiles(domain)
	fsPath := filepath.FromSlash(fullchain) // 诊断/测试口径用本机路径，对外报告用 POSIX 路径
	st := CertStatus{Domain: domain, Path: fullchain}

	raw, err := os.ReadFile(fsPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			st.Status = SSLNone
			return st
		}
		st.Status = SSLFailed
		st.Err = fmt.Errorf("读取证书 %s: %w", fullchain, err)
		return st
	}

	leaf, err := parseLeaf(raw)
	if err != nil {
		st.Status = SSLFailed
		st.Err = fmt.Errorf("解析证书 %s: %w", fullchain, err)
		return st
	}
	st.ExpiresAt = leaf.NotAfter.UTC()

	// 与旧助手 `openssl x509 -checkend` 一致：距到期不足阈值视为临期。
	if leaf.NotAfter.Sub(now) < time.Duration(ExpiringDays)*24*time.Hour {
		st.Status = SSLExpiring
	} else {
		st.Status = SSLOK
	}
	return st
}

// CertNotAfter 读 PEM 证书文件（首块即叶证书）的到期时间。
func CertNotAfter(file string) (time.Time, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return time.Time{}, err
	}
	leaf, err := parseLeaf(raw)
	if err != nil {
		return time.Time{}, err
	}
	return leaf.NotAfter.UTC(), nil
}

// RenewDue 判断证书是否进入续签窗口：now + withinDays 已越过 NotAfter。
//
// 沿用旧规则（openssl -checkend N*86400）：剩余不足 withinDays 天、或已过期，都算需要续。
// withinDays <= 0 时视为「只要过期才续」。无证书（none/failed）也算到期。
func RenewDue(st CertStatus, now time.Time, withinDays int) bool {
	if st.Status == SSLNone || st.Status == SSLFailed || st.ExpiresAt.IsZero() {
		return true
	}
	return !st.ExpiresAt.After(now.Add(time.Duration(withinDays) * 24 * time.Hour))
}

// parseLeaf 解析 PEM（可取 fullchain，首块即叶证书）。无证书时返回错误。
func parseLeaf(raw []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, errors.New("未找到 PEM 证书块")
	}
	return x509.ParseCertificate(block.Bytes)
}
