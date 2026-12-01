package httpx

// 全局限流的 DB 配置用例（安全改造 2026-12，任务 A4/A6）。
//
// 覆盖：
//  1. site_configs 的 rate_global_rps/burst 覆盖 env/默认值；
//  2. rate_global_enabled=0 时全部放行；
//  3. 60 秒缓存：窗口内不重复查库；
//  4. BumpRateConfigVersion 后立即重查（PUT 保存后的「立即生效」）。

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
		RPS: 1, Burst: 1, MaxIPs: 10,
		Now: func() time.Time { return *now },
	})
}

// TestGlobalRateLimiterDBConfigOverrides：库里的 rps=100/burst=50 让 40 连发全部放行。
func TestGlobalRateLimiterDBConfigOverrides(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newCfgTestLimiter(&now)
	src := &cfgSourceCounter{cfg: map[string]string{
		"rate_global_rps":   "100",
		"rate_global_burst": "50",
	}}
	l.SetConfigSource(src.load)
	l.RefreshFromConfig(context.Background())

	for i := 0; i < 40; i++ {
		if !l.Allow("9.9.9.9") {
			t.Fatalf("burst=50 时第 %d 次不该被拒", i+1)
		}
	}
	if src.calls != 1 {
		t.Fatalf("应查库 1 次，实际 %d", src.calls)
	}
	// 缓存窗口内不再查库，但参数继续生效。
	if !l.Allow("9.9.9.9") { // 第 41 次
		t.Fatal("burst 尚未用尽")
	}
	if src.calls != 1 {
		t.Fatalf("60 秒内不应重复查库，实际 %d", src.calls)
	}
}

// TestGlobalRateLimiterToggleOff：开关关闭时全部放行（即使 burst=1）。
func TestGlobalRateLimiterToggleOff(t *testing.T) {
	now := time.Unix(2000, 0)
	l := newCfgTestLimiter(&now) // burst=1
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
	src := &cfgSourceCounter{cfg: map[string]string{"rate_global_burst": "5"}}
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
	src := &cfgSourceCounter{cfg: map[string]string{"rate_global_burst": "2"}}
	l.SetConfigSource(src.load)
	l.RefreshFromConfig(context.Background())

	// 让后续读库出错。
	src.err = errors.New("db down")
	now = now.Add(61 * time.Second)
	l.RefreshFromConfig(context.Background())

	// burst 仍是 2：第 3 次被拒（若错误处理把参数清零反而会全放行）。
	if !l.Allow("6.6.6.6") || !l.Allow("6.6.6.6") {
		t.Fatal("burst=2 的前两次应放行")
	}
	if l.Allow("6.6.6.6") {
		t.Fatal("读库失败应保留原参数（burst=2），第 3 次必须被拒")
	}
}

// TestGlobalRateLimiterNoSourceIsNoop：未接线时 RefreshFromConfig 不 panic、不改变参数。
func TestGlobalRateLimiterNoSourceIsNoop(t *testing.T) {
	now := time.Unix(5000, 0)
	l := newCfgTestLimiter(&now) // burst=1，未 SetConfigSource
	l.RefreshFromConfig(context.Background())
	if !l.Allow("5.5.5.5") {
		t.Fatal("未接线时首次应放行")
	}
	if l.Allow("5.5.5.5") {
		t.Fatal("未接线时仍用 env/默认 burst=1，第 2 次应被拒")
	}
}
