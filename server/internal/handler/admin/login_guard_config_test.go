package admin

// 管理端登录限流的「参数来自 site_configs」用例（安全改造 2026-12，任务 A3/A6）。
//
// 覆盖：
//  1. site_configs 的阈值覆盖 env/默认值，且立即生效；
//  2. 60 秒内存缓存：窗口内不重复查库，过期后重查；
//  3. rate_admin_login_enabled=0 时跳过全部锁定（仍记录失败审计）；
//  4. PUT /admin-api/rate-limits 保存后（版本号推进）缓存立即失效。
//
// 变异锚点：删掉 Login 里的 refreshFromConfig 调用 → 本文件的「阈值生效」用例变红。

import (
	"context"
	"testing"
	"time"

	"controlhub-server/internal/httpx"
)

// cfgLoaderCounter 记录 loader 被调用的次数，并可返回指定配置。
type cfgLoaderCounter struct {
	calls int
	cfg   map[string]string
}

func (l *cfgLoaderCounter) load(context.Context) (map[string]string, error) {
	l.calls++
	return l.cfg, nil
}

// TestLoginGuardReadsThresholdsFromSiteConfigs：库里的 2 次上限覆盖默认 5 次。
func TestLoginGuardReadsThresholdsFromSiteConfigs(t *testing.T) {
	// 每个用例都从干净的版本号语义出发（版本号只增不减，但 refreshFromConfig 记录的是
	// 「上次见到的版本」，跨用例不影响：新 fixture 的 cfgFetched=false）。
	f := newLoginFixture(t, 5, 900*time.Second,
		testAccounts(t, map[string]string{"admin": "pw"}))
	loader := &cfgLoaderCounter{cfg: map[string]string{
		"rate_admin_login_max_attempts": "2",
		"rate_admin_login_lock_seconds": "60",
	}}
	f.h.rateConfigLoader = loader.load

	const ip = "203.0.113.10"
	// 第 1、2 次失败 → 第 3 次被锁（默认 5 次的话第 3 次仍 401）。
	postLogin(t, f.h, ip, "admin", "bad", "")
	postLogin(t, f.h, ip, "admin", "bad", "")
	code, body := postLogin(t, f.h, ip, "admin", "pw", "")
	if code != 429 {
		t.Fatalf("阈值 2 生效后第 3 次即使密码正确也应 429，得到 %d body=%s", code, body)
	}
	if loader.calls != 1 {
		t.Fatalf("60 秒内应只查库 1 次，实际 %d 次", loader.calls)
	}
}

// TestLoginGuardConfigCacheTTL：窗口内不重复查库；过期后重查并生效新值。
func TestLoginGuardConfigCacheTTL(t *testing.T) {
	f := newLoginFixture(t, 5, 900*time.Second,
		testAccounts(t, map[string]string{"admin": "pw"}))
	loader := &cfgLoaderCounter{cfg: map[string]string{"rate_admin_login_max_attempts": "5"}}
	f.h.rateConfigLoader = loader.load

	const ip = "203.0.113.11"
	postLogin(t, f.h, ip, "admin", "bad", "")
	if loader.calls != 1 {
		t.Fatalf("首次应查库，实际 %d", loader.calls)
	}
	postLogin(t, f.h, ip, "admin", "bad", "")
	if loader.calls != 1 {
		t.Fatalf("60 秒内不应重复查库，实际 %d", loader.calls)
	}

	// 改库 + 推进 60 秒 → 下次请求重查，新阈值立即生效。
	loader.cfg["rate_admin_login_max_attempts"] = "1"
	f.clock.advance(61 * time.Second)
	// 上一窗口的失败在锁定窗口里仍算（lock 900s），先换个用户名避免受旧计数影响。
	postLogin(t, f.h, ip, "admin", "bad", "")
	if loader.calls != 2 {
		t.Fatalf("缓存过期后应重查，实际 %d 次", loader.calls)
	}
	code, body := postLogin(t, f.h, ip, "admin", "pw", "")
	if code != 429 {
		t.Fatalf("新阈值 1 生效后第 2 次应 429，得到 %d body=%s", code, body)
	}
}

// TestLoginGuardToggleOffSkipsLocks：开关关闭时账号/IP/全站全部不锁，但失败审计照记。
func TestLoginGuardToggleOffSkipsLocks(t *testing.T) {
	f := newLoginFixture(t, 1, 900*time.Second,
		testAccounts(t, map[string]string{"admin": "pw"}))
	f.h.rateConfigLoader = (&cfgLoaderCounter{cfg: map[string]string{
		"rate_admin_login_enabled": "0",
	}}).load

	// 记录审计是否被触发（不落库，只数次数）。
	audits := 0
	f.h.auditLogin = func(context.Context, *loginAuditEvent) error {
		audits++
		return nil
	}
	f.h.auth.ipFailMax = 1 // 没关开关时第 2 次必然被锁

	const ip = "203.0.113.12"
	// 连续失败 5 次都不该被锁（账号维度阈值 1 也不生效）。
	for i := 0; i < 5; i++ {
		code, body := postLogin(t, f.h, ip, "admin", "bad", "")
		if code == 429 {
			t.Fatalf("开关关闭时第 %d 次不该被锁，body=%s", i+1, body)
		}
	}
	// 正确密码仍可登录。
	if code, body := postLogin(t, f.h, ip, "admin", "pw", ""); code != 200 {
		t.Fatalf("开关关闭时应能正常登录，得到 %d body=%s", code, body)
	}
	if audits == 0 {
		t.Fatal("开关关闭仍应记录失败审计")
	}
}

// TestLoginGuardConfigVersionInvalidatesCache：保存配置（版本号推进）后立即重读，
// 不用等 60 秒 —— 这正是 PUT /admin-api/rate-limits 之后「改动立即生效」的机制。
func TestLoginGuardConfigVersionInvalidatesCache(t *testing.T) {
	f := newLoginFixture(t, 5, 900*time.Second,
		testAccounts(t, map[string]string{"admin": "pw"}))
	loader := &cfgLoaderCounter{cfg: map[string]string{"rate_admin_login_max_attempts": "5"}}
	f.h.rateConfigLoader = loader.load

	postLogin(t, f.h, "203.0.113.13", "admin", "bad", "")
	if loader.calls != 1 {
		t.Fatalf("首次应查库，实际 %d", loader.calls)
	}
	// 模拟保存：改库 + 推进版本号。
	loader.cfg["rate_admin_login_max_attempts"] = "1"
	httpx.BumpRateConfigVersion()

	postLogin(t, f.h, "203.0.113.13", "admin", "bad", "")
	if loader.calls != 2 {
		t.Fatalf("版本号变化后应立即重查，实际 %d 次", loader.calls)
	}
}
