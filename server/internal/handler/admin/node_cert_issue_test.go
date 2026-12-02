package admin

// 证书签发的边缘逻辑测试：等待上限、老 agent 报错翻译、staging 开关。
// 不连节点、不连 ACME。

import (
	"strings"
	"testing"
)

func TestCertIssueWaitFor(t *testing.T) {
	cases := []struct {
		method string
		cfg    int
		want   int
	}{
		// HTTP-01 用配置值（0 时回落默认 120）
		{"http-01", 120, 120},
		{"http-01", 0, defaultCertIssueWait},
		{"http-01", 200, 200},
		// DNS-01 有 300 秒下限：TXT 传播常要 1-2 分钟
		{"dns-01", 120, certIssueWaitDNS01},
		{"dns-01", 0, certIssueWaitDNS01},
		// 显式配置更大时以配置为准
		{"dns-01", 600, 600},
		// 负数按未配置处理
		{"dns-01", -5, certIssueWaitDNS01},
		{"http-01", -5, defaultCertIssueWait},
	}
	for _, c := range cases {
		if got := certIssueWaitFor(c.method, c.cfg); got != c.want {
			t.Fatalf("certIssueWaitFor(%q, %d) = %d, want %d", c.method, c.cfg, got, c.want)
		}
	}
}

func TestTranslateCertErr(t *testing.T) {
	// 老 agent 只认 http-01：必须补上「升级 agent」的指引，否则管理员以为面板坏了
	got := translateCertErr("method 只支持 http-01，收到: dns-01")
	if !strings.Contains(got, "升级 agent") {
		t.Fatalf("翻译结果应提示升级 agent: %q", got)
	}

	// agent 完全不认识 action
	got = translateCertErr("unknown action: cert_issue")
	if !strings.Contains(got, "升级 agent") {
		t.Fatalf("unknown action 应提示升级: %q", got)
	}

	// 其它错误原样透传（比如 DNS token 权限不足，原因在原文里）
	raw := "lego 签发失败: cloudflare: Invalid API Token"
	if got := translateCertErr(raw); got != raw {
		t.Fatalf("普通错误应原样返回, got %q", got)
	}
}

func TestAcmeDirForIssue(t *testing.T) {
	for _, v := range []string{"1", "true", "TRUE", " yes ", "on"} {
		t.Setenv(acmeStagingEnv, v)
		if got := acmeDirForIssue(); got != "staging" {
			t.Fatalf("%s=%q 时应返回 staging, got %q", acmeStagingEnv, v, got)
		}
	}
	for _, v := range []string{"", "0", "false", "no"} {
		t.Setenv(acmeStagingEnv, v)
		if got := acmeDirForIssue(); got != "" {
			t.Fatalf("%s=%q 时应返回空, got %q", acmeStagingEnv, v, got)
		}
	}
}
