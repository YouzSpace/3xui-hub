package domainops

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeIssuer 记录被签发过的域名，并可选返回错误。
type fakeIssuer struct {
	called []string
	fail   map[string]bool
}

func (f *fakeIssuer) Issue(domain string) (IssueResult, error) {
	f.called = append(f.called, domain)
	if f.fail[domain] {
		return IssueResult{}, errors.New("boom")
	}
	return IssueResult{CertPath: "/x"}, nil
}

func TestRenewerRenewsDueAndRebuilds(t *testing.T) {
	certDir := t.TempDir()
	now := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	// due.example 20 天后到期 → 续；fresh.example 60 天后 → 不续。
	writeLeaf(t, certDir, "due.example", now.Add(20*24*time.Hour))
	writeLeaf(t, certDir, "fresh.example", now.Add(60*24*time.Hour))

	confDir := t.TempDir()
	var reloaded int
	r := &Renewer{
		Renderer: Renderer{Config: Config{
			Env:         Environment{Kind: KindStandard, ConfDir: filepath.ToSlash(confDir), CertDir: filepath.ToSlash(certDir)},
			WebRoot:     DefaultWebRoot,
			BackendPort: 8080,
		}},
		Issuer:   &fakeIssuer{},
		Reloader: func(context.Context) error { reloaded++; return nil },
		Now:      func() time.Time { return now },
	}
	sum, err := r.RenewDue(context.Background(), []string{"due.example", "fresh.example"})
	if err != nil {
		t.Fatalf("RenewDue: %v", err)
	}
	fi := r.Issuer.(*fakeIssuer)
	if len(fi.called) != 1 || fi.called[0] != "due.example" {
		t.Errorf("应只续 due.example，实际签发 %v", fi.called)
	}
	if sum.Checked != 2 || sum.Due != 1 || sum.Renewed != 1 || sum.Skipped != 1 {
		t.Errorf("汇总不符: %+v", sum)
	}
	if !sum.ConfOK {
		t.Errorf("续签后应重建 conf（ConfOK=true）")
	}
	if reloaded != 1 {
		t.Errorf("应 reload 1 次，实际 %d", reloaded)
	}
	// conf 文件应已生成。
	if _, err := os.Stat(filepath.Join(confDir, OwnConfName)); err != nil {
		t.Errorf("conf 未生成: %v", err)
	}
}

func TestRenewerNoChangeNoRebuild(t *testing.T) {
	certDir := t.TempDir()
	now := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	writeLeaf(t, certDir, "fresh.example", now.Add(60*24*time.Hour))

	confDir := t.TempDir()
	var reloaded int
	r := &Renewer{
		Renderer: Renderer{Config: Config{
			Env: Environment{Kind: KindStandard, ConfDir: filepath.ToSlash(confDir), CertDir: filepath.ToSlash(certDir)},
		}},
		Issuer:   &fakeIssuer{},
		Reloader: func(context.Context) error { reloaded++; return nil },
		Now:      func() time.Time { return now },
	}
	sum, err := r.RenewDue(context.Background(), []string{"fresh.example"})
	if err != nil {
		t.Fatalf("RenewDue: %v", err)
	}
	if len(r.Issuer.(*fakeIssuer).called) != 0 {
		t.Errorf("未到期不该续签")
	}
	if sum.ConfOK || reloaded != 0 {
		t.Errorf("无改动不应重建/reload: ConfOK=%v reloaded=%d", sum.ConfOK, reloaded)
	}
	if _, err := os.Stat(filepath.Join(confDir, OwnConfName)); !os.IsNotExist(err) {
		t.Errorf("无改动不应生成 conf")
	}
}

func TestRenewerContinuesAfterSingleFailure(t *testing.T) {
	certDir := t.TempDir()
	now := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	writeLeaf(t, certDir, "a.example", now.Add(10*24*time.Hour))
	writeLeaf(t, certDir, "b.example", now.Add(10*24*time.Hour))

	r := &Renewer{
		Renderer: Renderer{Config: Config{
			Env: Environment{Kind: KindStandard, ConfDir: filepath.ToSlash(t.TempDir()), CertDir: filepath.ToSlash(certDir)},
		}},
		Issuer: &fakeIssuer{fail: map[string]bool{"a.example": true}},
		Now:    func() time.Time { return now },
	}
	sum, err := r.RenewDue(context.Background(), []string{"a.example", "b.example"})
	if err != nil {
		t.Fatalf("单域失败不应中断整轮: %v", err)
	}
	if sum.Failed != 1 || sum.Renewed != 1 || len(sum.Reasons) == 0 {
		t.Errorf("应 1 失败 1 成功且带原因: %+v", sum)
	}
}

func TestRenewerSkipsInvalidDomain(t *testing.T) {
	r := &Renewer{
		Renderer: Renderer{Config: Config{Env: Environment{Kind: KindStandard, ConfDir: filepath.ToSlash(t.TempDir())}}},
		Issuer:   &fakeIssuer{},
		Now:      time.Now,
	}
	sum, _ := r.RenewDue(context.Background(), []string{"bad..domain", ""})
	if sum.Checked != 0 || sum.Failed != 0 {
		t.Errorf("非法域名不该计入检查: %+v", sum)
	}
	if len(r.Issuer.(*fakeIssuer).called) != 0 {
		t.Errorf("非法域名不该签发")
	}
}
