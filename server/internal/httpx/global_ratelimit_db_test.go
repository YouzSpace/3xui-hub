package httpx

// 全局限流的 DB 配置用例（Issue #187）。
//
// 覆盖：
//  1. site_configs 的 rate_ip_per_minute 覆盖 env/默认值；
//  2. 旧键 rate_global_rps 的「读取兜底」（rps*60 折算）；
//  3. rate_global_enabled=0 时全部放行；
//  4. 60 秒缓存：窗口内不重复查库；
//  5. BumpRateConfigVersion 后立即重查（PUT 保存后的「立即生效」）；
//  6. 读库失败保留当前参数；
//  7. store 计数后端的接线（BumpWindow 生效）。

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
		PerMinute: 1,
		Now:       func() time.Time { return *now },
	})
}

// TestGlobalRateLimiterDBConfigOverrides：库里的 rate_ip_per_minute=300 让 40 连发全部放行。
func TestGlobalRateLimiterDBConfigOverrides(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newCfgTestLimiter(&now)
	src := &cfgSourceCounter{cfg: map[string]string{
		"rate_ip_per_minute": "300",
	}}
	l.SetConfigSource(src.load)
	l.RefreshFromConfig(context.Background())

	for i := 0; i < 40; i++ {
		if ok, _ := l.Allow(context.Background(), "9.9.9.9"); !ok {
			t.Fatalf("per-minute=300 时第 %d 次不该被拒", i+1)
		}
	}
	if src.calls != 1 {
		t.Fatalf("应查库 1 次，实际 %d", src.calls)
	}
	// 缓存窗口内不再查库，但参数继续生效。
	if ok, _ := l.Allow(context.Background(), "9.9.9.9"); !ok { // 第 41 次
		t.Fatal("窗口上限尚未用尽")
	}
	if src.calls != 1 {
		t.Fatalf("60 秒内不应重复查库，实际 %d", src.calls)
	}
}

// TestGlobalRateLimiterOldKeyFallback：库里只有旧键 rate_global_rps=5 时按 rps*60=300 兜底。
func TestGlobalRateLimiterOldKeyFallback(t *testing.T) {
	now := time.Unix(1500, 0)
	l := newCfgTestLimiter(&now)
	l.SetConfigSource((&cfgSourceCounter{cfg: map[string]string{
		"rate_global_rps": "5",
	}}).load)
	l.RefreshFromConfig(context.Background())

	for i := 0; i < 300; i++ {
		if ok, _ := l.Allow(context.Background(), "7.7.7.7"); !ok {
			t.Fatalf("旧键兜底 rps*60=300 时第 %d 次不该被拒", i+1)
		}
	}
	if ok, _ := l.Allow(context.Background(), "7.7.7.7"); ok {
		t.Fatal("第 301 次应被拒")
	}
}

// TestGlobalRateLimiterToggleOff：开关关闭时全部放行（即使上限=1）。
func TestGlobalRateLimiterToggleOff(t *testing.T) {
	now := time.Unix(2000, 0)
	l := newCfgTestLimiter(&now)
	l.SetConfigSource((&cfgSourceCounter{cfg: map[string]string{
		"rate_global_enabled": "0",
	}}).load)
	l.RefreshFromConfig(context.Background())

	for i := 0; i < 100; i++ {
		if ok, _ := l.Allow(context.Background(), "8.8.8.8"); !ok {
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

	// 上限仍是 2：第 3 次被拒（若错误处理把参数清零反而会全放行）。
	if ok, _ := l.Allow(context.Background(), "6.6.6.6"); !ok {
		t.Fatal("per-minute=2 的第一次应放行")
	}
	if ok, _ := l.Allow(context.Background(), "6.6.6.6"); !ok {
		t.Fatal("第二次应放行")
	}
	if ok, _ := l.Allow(context.Background(), "6.6.6.6"); ok {
		t.Fatal("读库失败应保留原参数（per-minute=2），第 3 次必须被拒")
	}
}

// TestGlobalRateLimiterNoSourceIsNoop：未接线时 RefreshFromConfig 不 panic、不改变参数。
func TestGlobalRateLimiterNoSourceIsNoop(t *testing.T) {
	now := time.Unix(5000, 0)
	l := newCfgTestLimiter(&now) // 上限=1，未 SetConfigSource
	l.RefreshFromConfig(context.Background())
	if ok, _ := l.Allow(context.Background(), "5.5.5.5"); !ok {
		t.Fatal("未接线时首次应放行")
	}
	if ok, _ := l.Allow(context.Background(), "5.5.5.5"); ok {
		t.Fatal("未接线时仍用 env/默认上限=1，第 2 次应被拒")
	}
}

// TestGlobalRateLimiterWithStore：计数后端接线后走 store 计数（进程内 mem 不再参与）。
func TestGlobalRateLimiterWithStore(t *testing.T) {
	now := time.Unix(6000, 0)
	store := &memFakeStore{now: func() time.Time { return now }}
	l := NewGlobalRateLimiter(GlobalRateOptions{
		PerMinute: 2,
		Store:     store,
		Now:       func() time.Time { return now },
	})
	for i := 0; i < 2; i++ {
		if ok, _ := l.Allow(context.Background(), "4.4.4.4"); !ok {
			t.Fatalf("store 计数下第 %d 次不应被拒", i+1)
		}
	}
	if ok, retry := l.Allow(context.Background(), "4.4.4.4"); ok {
		t.Fatal("store 计数下第 3 次应被拒")
	} else if retry <= 0 {
		t.Fatalf("被拒时应返回窗口剩余时间，得到 %v", retry)
	}
	if len(store.keys) != 1 {
		t.Fatalf("应只对一个 key 计数，实际 %v", store.keys)
	}
}

// memFakeStore 是进程内实现的 GlobalRateStore（测试计数接线）。
type memFakeStore struct {
	now  func() time.Time
	m    map[string]int64
	end  map[string]time.Time
	keys []string
}

func (s *memFakeStore) BumpWindow(_ context.Context, key string, window time.Duration) (int64, time.Time, error) {
	if s.m == nil {
		s.m = map[string]int64{}
		s.end = map[string]time.Time{}
	}
	now := s.now()
	if end, ok := s.end[key]; !ok || !now.Before(end) {
		s.m[key] = 1
		s.end[key] = now.Add(window)
		s.keys = append(s.keys, key)
	} else {
		s.m[key]++
	}
	return s.m[key], s.end[key], nil
}
