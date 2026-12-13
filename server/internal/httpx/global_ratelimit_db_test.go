package httpx

// 全局限流的 DB 配置用例（安全改造 2026-12，任务 A4/A6；2026-12 重写后更新）。
//
// 覆盖：
//  1. site_configs 的 rate_ip_per_minute 覆盖 env/默认值；
//  2. 旧键 rate_global_rps 兜底换算（per_minute = rps*60）；
//  3. rate_preset 在没有任何显式上限时提供档位值；
//  4. rate_global_enabled=0 时全部放行；
//  5. 60 秒缓存：窗口内不重复查库；
//  6. BumpRateConfigVersion 后立即重查（PUT 保存后的「立即生效」）。

import (
	"context"
	"errors"
	"testing"
	"time"
)

// cfgSourceCounter 记录 DB 源被调用次数，并可返回错误。
type cfgSourceCounter struct {
	calls int
	cfg   map[string]string
	err   error
}

func (s *cfgSourceCounter) load(_ context.Context, keys []string) (map[string]string, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = s.cfg[k]
	}
	return out, nil
}

func newCfgTestLimiter(now *time.Time) *GlobalRateLimiter {
	return NewGlobalRateLimiter(GlobalRateOptions{
		PerMinute: 1, MaxIPs: 10,
		Now: func() time.Time { return *now },
	})
}

// allowN 在同一个窗口内连续放行，返回实际放行次数。
func allowN(l *GlobalRateLimiter, ip string, n int) int {
	allowed := 0
	for i := 0; i < n; i++ {
		if l.Allow(ip) {
			allowed++
		}
	}
	return allowed
}

// TestGlobalRateLimiterDBConfigOverrides：库里的 rate_ip_per_minute=40 让 40 连发全部放行。
func TestGlobalRateLimiterDBConfigOverrides(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newCfgTestLimiter(&now)
	src := &cfgSourceCounter{cfg: map[string]string{"rate_ip_per_minute": "40"}}
	l.SetConfigSource(src.load)
	l.RefreshFromConfig(context.Background())

	if got := allowN(l, "9.9.9.9", 40); got != 40 {
		t.Fatalf("每分钟 40 次时前 40 次应全部放行，实际 %d", got)
	}
	if src.calls != 1 {
		t.Fatalf("应查库 1 次，实际 %d", src.calls)
	}
	// 缓存窗口内不再查库，但参数继续生效。
	if l.Allow("9.9.9.9") { // 第 41 次
		t.Fatal("第 41 次应超阈值")
	}
	if src.calls != 1 {
		t.Fatalf("60 秒内不应重复查库，实际 %d", src.calls)
	}
}

// TestGlobalRateLimiterLegacyRPSFallback：旧键 rate_global_rps=2 → 每分钟 120。
func TestGlobalRateLimiterLegacyRPSFallback(t *testing.T) {
	now := time.Unix(1100, 0)
	l := newCfgTestLimiter(&now)
	l.SetConfigSource((&cfgSourceCounter{cfg: map[string]string{"rate_global_rps": "2"}}).load)
	l.RefreshFromConfig(context.Background())

	if got := allowN(l, "1.2.3.4", 120); got != 120 {
		t.Fatalf("rps=2 应换算为每分钟 120，实际放行 %d", got)
	}
	if l.Allow("1.2.3.4") {
		t.Fatal("第 121 次应超阈值")
	}
}

// TestGlobalRateLimiterPresetFallback：只有 rate_preset=strict 时按 120/分钟。
func TestGlobalRateLimiterPresetFallback(t *testing.T) {
	now := time.Unix(1200, 0)
	l := newCfgTestLimiter(&now)
	l.SetConfigSource((&cfgSourceCounter{cfg: map[string]string{"rate_preset": "strict"}}).load)
	l.RefreshFromConfig(context.Background())

	if got := allowN(l, "5.6.7.8", 120); got != 120 {
		t.Fatalf("strict 档应为每分钟 120，实际放行 %d", got)
	}
	if l.Allow("5.6.7.8") {
		t.Fatal("第 121 次应超阈值")
	}
}

// TestGlobalRateLimiterToggleOff：开关关闭时全部放行（即使每分钟上限是 1）。
func TestGlobalRateLimiterToggleOff(t *testing.T) {
	now := time.Unix(2000, 0)
	l := newCfgTestLimiter(&now) // 每分钟 1
	l.SetConfigSource((&cfgSourceCounter{cfg: map[string]string{
		"rate_global_enabled": "0",
	}}).load)
	l.RefreshFromConfig(context.Background())

	for i := 0; i < 100; i++ {
		if !l.Allow("8.8.8.8") {
			t.Fatalf("开关关闭时第 %d 次不该被拒", i+1)
		}
	}
}

// TestGlobalRateLimiterConfigTTLAndVersion：60 秒缓存 + 版本号立即失效。
func TestGlobalRateLimiterConfigTTLAndVersion(t *testing.T) {
	now := time.Unix(3000, 0)
	l := newCfgTestLimiter(&now)
	src := &cfgSourceCounter{cfg: map[string]string{"rate_ip_per_minute": "5"}}
	l.SetConfigSource(src.load)
	l.RefreshFromConfig(context.Background())
	if src.calls != 1 {
		t.Fatalf("首次应查库，实际 %d", src.calls)
	}

	// 窗口内：不重查。
	now = now.Add(30 * time.Second)
	l.RefreshFromConfig(context.Background())
	if src.calls != 1 {
		t.Fatalf("30 秒内不应重查，实际 %d", src.calls)
	}

	// 过期：重查。
	now = now.Add(31 * time.Second)
	l.RefreshFromConfig(context.Background())
	if src.calls != 2 {
		t.Fatalf("60 秒后应重查，实际 %d", src.calls)
	}

	// 版本号推进：不用等 60 秒，立即重查。
	BumpRateConfigVersion()
	l.RefreshFromConfig(context.Background())
	if src.calls != 3 {
		t.Fatalf("版本号变化后应立即重查，实际 %d", src.calls)
	}
}

// TestGlobalRateLimiterDBErrorKeepsValues：读库失败保留当前参数，不清零、不放空。
func TestGlobalRateLimiterDBErrorKeepsValues(t *testing.T) {
	now := time.Unix(4000, 0)
	l := newCfgTestLimiter(&now)
	src := &cfgSourceCounter{cfg: map[string]string{"rate_ip_per_minute": "2"}}
	l.SetConfigSource(src.load)
	l.RefreshFromConfig(context.Background())

	// 让后续读库出错。
	src.err = errors.New("db down")
	now = now.Add(61 * time.Second)
	l.RefreshFromConfig(context.Background())

	// 每分钟上限仍是 2：第 3 次被拒（若错误处理把参数清零反而会全放行）。
	for i := 0; i < 2; i++ {
		if !l.Allow("6.6.6.6") {
			t.Fatalf("上限 2 的第 %d 次应放行", i+1)
		}
	}
	if l.Allow("6.6.6.6") {
		t.Fatal("读库失败应保留原参数（每分钟 2），第 3 次必须被拒")
	}
}

// TestGlobalRateLimiterNoSourceIsNoop：未接线时 RefreshFromConfig 不 panic、不改变参数。
func TestGlobalRateLimiterNoSourceIsNoop(t *testing.T) {
	now := time.Unix(5000, 0)
	l := newCfgTestLimiter(&now) // 每分钟 1，未 SetConfigSource
	l.RefreshFromConfig(context.Background())
	if !l.Allow("5.5.5.5") {
		t.Fatal("未接线时首次应放行")
	}
	if l.Allow("5.5.5.5") {
		t.Fatal("未接线时仍用 env/默认每分钟 1，第 2 次应被拒")
	}
}
