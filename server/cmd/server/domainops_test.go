package main

import (
	"testing"

	"controlhub-server/internal/domainops"
)

// 只校验 domainops.SSL* 常量取值稳定 —— 它们直接写进 domains.ssl_status 列、前端据此显示状态，
// 旧值（none/ok/expiring/failed）一个都不能变。
func TestDomainSSLStatusConstants(t *testing.T) {
	want := map[string]string{
		domainops.SSLNone:     "none",
		domainops.SSLOK:       "ok",
		domainops.SSLExpiring: "expiring",
		domainops.SSLFailed:   "failed",
	}
	for got, expect := range want {
		if got != expect {
			t.Errorf("ssl_status 常量变了: %q, want %q", got, expect)
		}
	}
}
