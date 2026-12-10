package httpx

// 全局限流「超速累进封禁」的用例。
//
// 规则（用户口径 2026-12-10）：
//   第 1 次超速 → 封 5 分钟
//   第 2 次超速 → 仍封 5 分钟（**不加重**，保留宽容，防误封）
//   第 3 次起   → 封 24 小时
//
// 为什么要「前两次都 5 分钟」：正常用户可能一时手快多点几下、或前端某个循环请求
// 抽风，加重惩罚会把人误伤；而连续三次超速基本可以确定是恶意。

import (
	"context"
	"testing"
	"time"
)

// newBanFixture 构造一个「上限 1 次/分钟」的限流器，方便制造超速。
func newBanFixture(t *testing.T) (*GlobalRateLimiter, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	l := NewGlobalRateLimiter(GlobalRateOptions{
		PerMinute: 1,
		Now:       clock,
		Logf:      t.Logf,
	})
	return l, &now
}

// overSpeed 制造一次「超速」：先放行 1 次，第 2 次就超了。
func overSpeed(l *GlobalRateLimiter) AllowResult {
	ctx := context.Background()
	l.Check(ctx, "203.0.113.99") // 第 1 次：放行
	return l.Check(ctx, "203.0.113.99")
}

// TestGlobalRateBanProgression 验证 5min → 5min → 24h 的节奏。
func TestGlobalRateBanProgression(t *testing.T) {
	l, now := newBanFixture(t)
	const ip = "203.0.113.99"

	// 第 1 次超速：封 5 分钟。
	res1 := overSpeed(l)
	if res1.Allowed {
		t.Fatal("第 2 次请求应被拒（上限 1）")
	}
	if !res1.Banned {
		t.Fatal("第 1 次超速应触发封禁")
	}
	if res1.BanDuration != 5*time.Minute {
		t.Fatalf("第 1 次封禁应为 5 分钟，得到 %v", res1.BanDuration)
	}

	// 封禁期内：直接拒，且 Retry-After 是剩余封禁时长。
	*now = now.Add(time.Minute)
	resIn := l.Check(context.Background(), ip)
	if resIn.Allowed || !resIn.Banned {
		t.Fatal("封禁期内应继续拒")
	}
	if resIn.RetryAfter > 4*time.Minute+time.Second || resIn.RetryAfter <= 0 {
		t.Fatalf("剩余封禁应约 4 分钟，得到 %v", resIn.RetryAfter)
	}

	// 等封禁结束，再超速一次 → 第 2 次仍封 5 分钟（不加重）。
	*now = now.Add(5 * time.Minute)
	// 跨过计数窗口，重新攒满。
	*now = now.Add(globalRateWindow + time.Second)
	res2 := overSpeed(l)
	if !res2.Banned {
		t.Fatal("第 2 次超速应触发封禁")
	}
	if res2.BanDuration != 5*time.Minute {
		t.Fatalf("第 2 次封禁应仍为 5 分钟（保留宽容），得到 %v", res2.BanDuration)
	}

	// 等封禁结束，第 3 次超速 → 封 24 小时。
	*now = now.Add(5*time.Minute + globalRateWindow + time.Second)
	res3 := overSpeed(l)
	if !res3.Banned {
		t.Fatal("第 3 次超速应触发封禁")
	}
	if res3.BanDuration != 24*time.Hour {
		t.Fatalf("第 3 次封禁应为 24 小时，得到 %v", res3.BanDuration)
	}
}

// TestGlobalRateBanForgotten 验证：24h 不再犯则累进清零，下次从 5 分钟重新开始。
func TestGlobalRateBanForgotten(t *testing.T) {
	l, now := newBanFixture(t)
	const ip = "203.0.113.98"

	// 先攒到第 3 次（24h）。
	for i := 0; i < 3; i++ {
		*now = now.Add(globalRateWindow + time.Second)
		if i > 0 {
			// 等上一次封禁结束
			*now = now.Add(24*time.Hour + time.Second)
		}
		overSpeed(l)
	}

	// 过了遗忘窗口（24h）再犯：应回到 5 分钟。
	*now = now.Add(24*time.Hour + globalRateWindow + time.Second)
	res := overSpeed(l)
	if !res.Banned {
		t.Fatal("应触发封禁")
	}
	if res.BanDuration != 5*time.Minute {
		t.Fatalf("24h 不再犯后应回到 5 分钟，得到 %v", res.BanDuration)
	}
}

// TestGlobalRateBanIndependentPerIP 验证：封禁按 IP 独立，不牵连别人。
func TestGlobalRateBanIndependentPerIP(t *testing.T) {
	l, _ := newBanFixture(t)
	ctx := context.Background()

	// 把 IP1 打到封禁。
	l.Check(ctx, "203.0.113.1")
	l.Check(ctx, "203.0.113.1")

	// IP2 完全不受影响。
	if ok, _ := l.Allow(ctx, "203.0.113.2"); !ok {
		t.Fatal("另一个 IP 不该被封禁牵连")
	}
}

// TestHumanDuration 验证提示文案的时长转换（给用户看的中文）。
func TestHumanDuration(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{5 * time.Minute, "5 分钟"},
		{24 * time.Hour, "24 小时"},
		{10 * time.Minute, "10 分钟"},
		{90 * time.Second, "2 分钟"},
		{30 * time.Second, "30 秒"},
		{0, "片刻"},
	}
	for _, tc := range cases {
		if got := humanDuration(tc.d); got != tc.want {
			t.Errorf("humanDuration(%v)=%q，期望 %q", tc.d, got, tc.want)
		}
	}
}
