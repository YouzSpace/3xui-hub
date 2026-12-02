package main

// 证书签发的纯逻辑测试：不连 ACME、不碰真实节点（certRootDir 换成临时目录）。
//
// 真实验签（HTTP-01 / DNS-01 走一遍 Let's Encrypt）不在这里做 —— 那需要公网域名
// 和 Cloudflare token，属于人工验证；这里守住的是「输入校验 / 路径 / 落盘 / 环境选择」，
// 这些坏了会在真实签发时变成难排查的 500。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-acme/lego/v4/lego"
)

// withTempCertRoot 把证书根目录与账户密钥指到临时目录，测试结束恢复。
func withTempCertRoot(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	oldRoot, oldKey := certRootDir, legoAccountKey
	certRootDir = filepath.Join(dir, "cert")
	legoAccountKey = filepath.Join(certRootDir, ".lego-account.key")
	t.Cleanup(func() { certRootDir, legoAccountKey = oldRoot, oldKey })
}

func TestNormalizeDomain(t *testing.T) {
	good := map[string]string{
		"a.example.com":            "a.example.com",
		"  A.Example.COM  ":        "a.example.com",
		"node-1.sub.example.com":   "node-1.sub.example.com",
		"x.y":                      "x.y",
	}
	for in, want := range good {
		got, err := normalizeDomain(in)
		if err != nil {
			t.Fatalf("normalizeDomain(%q) 报错: %v", in, err)
		}
		if got != want {
			t.Fatalf("normalizeDomain(%q) = %q, want %q", in, got, want)
		}
	}

	bad := []string{
		"",                 // 空
		"localhost",        // 没有点
		"1.2.3.4",          // IP 不做证书
		"*.example.com",    // 通配符不放行（面板没做 dns-01 通配流程）
		"../etc/passwd",    // 目录穿越
		"a..b",             // 空级
		"a b.example.com",  // 空格
		"-a.example.com",   // 首字符非字母数字
		"a.example.com/xx", // 路径
	}
	for _, in := range bad {
		if _, err := normalizeDomain(in); err == nil {
			t.Fatalf("normalizeDomain(%q) 应报错但通过了", in)
		}
	}
}

func TestCertPathsFixedLayout(t *testing.T) {
	withTempCertRoot(t)
	certPath, keyPath := certPaths("a.example.com")
	dir := filepath.Join(certRootDir, "a.example.com")
	if filepath.Dir(certPath) != dir || filepath.Dir(keyPath) != dir {
		t.Fatalf("证书目录 = %q / %q, want %q", filepath.Dir(certPath), filepath.Dir(keyPath), dir)
	}
	if filepath.Base(certPath) != "fullchain.pem" || filepath.Base(keyPath) != "privkey.pem" {
		t.Fatalf("文件名 = %q / %q（面板按这两个名字读，不能改）",
			filepath.Base(certPath), filepath.Base(keyPath))
	}
}

func TestRemainingDays(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if got := remainingDays(now.Add(72*time.Hour), now); got != 3 {
		t.Fatalf("72 小时后 = %d 天, want 3", got)
	}
	if got := remainingDays(now.Add(25*time.Hour), now); got != 1 {
		t.Fatalf("25 小时后 = %d 天, want 1（向下取整）", got)
	}
	if got := remainingDays(now.Add(-2*time.Hour), now); got >= 0 {
		t.Fatalf("已过期应为负数, got %d", got)
	}
}

func TestAtomicWriteThenLoadPEM(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "fullchain.pem")
	keyPath := filepath.Join(dir, "privkey.pem")
	if err := atomicWrite(certPath, []byte("CERT-PEM"), 0o644); err != nil {
		t.Fatalf("atomicWrite cert: %v", err)
	}
	if err := atomicWrite(keyPath, []byte("KEY-PEM"), 0o600); err != nil {
		t.Fatalf("atomicWrite key: %v", err)
	}
	// 原子写不应留下 .tmp 残file
	if _, err := os.Stat(certPath + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("atomicWrite 留下了 .tmp 文件")
	}
	certPEM, keyPEM, reason := loadCertPEM(certPath, keyPath)
	if certPEM != "CERT-PEM" || keyPEM != "KEY-PEM" || reason != "" {
		t.Fatalf("loadCertPEM = %q / %q / %q", certPEM, keyPEM, reason)
	}
}

func TestLoadCertPEMMissingFilesKeepReason(t *testing.T) {
	dir := t.TempDir()
	certPEM, keyPEM, reason := loadCertPEM(filepath.Join(dir, "no.pem"), filepath.Join(dir, "no.key"))
	if certPEM != "" || keyPEM != "" {
		t.Fatalf("读不到时应收空串: %q / %q", certPEM, keyPEM)
	}
	if !strings.Contains(reason, "读取失败") {
		t.Fatalf("reason 应说明读取失败: %q", reason)
	}
}

func TestAcmeDirectory(t *testing.T) {
	cases := map[string]string{
		"":          lego.LEDirectoryProduction,
		"staging":   lego.LEDirectoryStaging,
		" STAGING ": lego.LEDirectoryStaging,
		"Staging":   lego.LEDirectoryStaging,
		"prod":      lego.LEDirectoryProduction,
		"anything":  lego.LEDirectoryProduction,
	}
	for in, want := range cases {
		if got := acmeDirectory(in); got != want {
			t.Fatalf("acmeDirectory(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRunCertIssueRejectsBadInput(t *testing.T) {
	withTempCertRoot(t)
	cases := []struct {
		payload string
		wantSub string
	}{
		// method 白名单：agent 只认 http-01 / dns-01
		{`{"domain":"a.example.com","method":"tls-alpn-01"}`, "method 只支持"},
		// IP 不做证书（面板侧也会拦，这里防线不能少）
		{`{"domain":"1.2.3.4","method":"http-01"}`, "只处理域名"},
		// dns-01 必须带 token
		{`{"domain":"a.example.com","method":"dns-01"}`, "dns_token"},
		// 载荷不是 JSON
		{`not-json`, "载荷解析失败"},
	}
	for _, c := range cases {
		res := runCertIssue(Paths{}, Command{ID: 7, Payload: []byte(c.payload)})
		if res.Success {
			t.Fatalf("payload %s 应失败但成功了: %s", c.payload, res.Output)
		}
		if !strings.Contains(res.Output, c.wantSub) {
			t.Fatalf("payload %s 回执 %q 不含 %q", c.payload, res.Output, c.wantSub)
		}
	}
}

// 证书不存在时 cert_status 必须如实回 exists=false（面板据此显示「未签发」）。
func TestRunCertStatusMissing(t *testing.T) {
	withTempCertRoot(t)
	res := runCertStatus(Paths{}, Command{ID: 9, Payload: []byte(`{"domain":"none.example.com"}`)})
	if !res.Success {
		t.Fatalf("cert_status 不该失败: %s", res.Output)
	}
	if !strings.Contains(res.Output, `"exists":false`) {
		t.Fatalf("回执 = %s, want exists=false", res.Output)
	}
}
