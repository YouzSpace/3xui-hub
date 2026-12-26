package subscription

// RelaySettings 单测：不连数据库（loader/save 全部注入）。
//
// 覆盖：默认值、ttl 缓存命中（loader 计数）、Reload 强制刷新、读失败回默认 + 短缓存、
// EnsureRelayKey 生成 40 位小写 hex / 已有值不覆盖 / 写失败报错、并发未命中只打一次 loader。

import (
	"context"
	"errors"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// relayTestKeyPattern 是 EnsureRelayKey 的生成规格：40 位小写 hex。
var relayTestKeyPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// newStaticRelaySettings 用固定键值构造设置（每次 load 返回一份拷贝）。
func newStaticRelaySettings(t *testing.T, kv map[string]string) *RelaySettings {
	t.Helper()
	return NewRelaySettingsWithLoader(func(context.Context) (map[string]string, error) {
		out := make(map[string]string, len(kv))
		for k, v := range kv {
			out[k] = v
		}
		return out, nil
	}, time.Minute)
}

func TestRelaySettingsDefaults(t *testing.T) {
	var loads atomic.Int64
	s := NewRelaySettingsWithLoader(func(context.Context) (map[string]string, error) {
		loads.Add(1)
		return map[string]string{}, nil
	}, time.Minute)
	ctx := context.Background()

	if s.Enabled(ctx) {
		t.Fatal("sub_relay_enabled 缺省应为 false")
	}
	if !s.PanelEnabled(ctx) {
		t.Fatal("sub_panel_enabled 缺省应为 true")
	}
	if got := s.ListenAddr(ctx); got != "0.0.0.0:1919" {
		t.Fatalf("ListenAddr 缺省应为 0.0.0.0:1919，实际 %q", got)
	}
	if got := s.RelayKey(ctx); got != "" {
		t.Fatalf("RelayKey 缺省应为空，实际 %q", got)
	}
	if got := s.TunnelPort(ctx); got != 11919 {
		t.Fatalf("TunnelPort 缺省应为 11919，实际 %d", got)
	}
	if got := s.PublicURL(ctx); got != "" {
		t.Fatalf("PublicURL 缺省应为空，实际 %q", got)
	}
	if got := s.Get(ctx, "not_exists", "def"); got != "def" {
		t.Fatalf("缺失键应返回默认值 def，实际 %q", got)
	}
	if got := loads.Load(); got != 1 {
		t.Fatalf("同一 ttl 内多次读取应只调 1 次 loader，实际 %d 次", got)
	}
}

func TestRelaySettingsTTLCacheHit(t *testing.T) {
	var loads atomic.Int64
	s := NewRelaySettingsWithLoader(func(context.Context) (map[string]string, error) {
		loads.Add(1)
		return map[string]string{relayCfgEnabled: "1"}, nil
	}, time.Minute)

	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	ctx := context.Background()

	if !s.Enabled(ctx) {
		t.Fatal("sub_relay_enabled=1 时应为 true")
	}
	if loads.Load() != 1 {
		t.Fatalf("首次读取应调 1 次 loader，实际 %d", loads.Load())
	}

	now = now.Add(59 * time.Second)
	if !s.Enabled(ctx) {
		t.Fatal("ttl 内仍应为 true")
	}
	if loads.Load() != 1 {
		t.Fatalf("ttl 内应命中缓存（loader 仍 1 次），实际 %d", loads.Load())
	}

	now = now.Add(2 * time.Second) // 越过 60s
	if !s.Enabled(ctx) {
		t.Fatal("ttl 过期后重新加载仍应为 true")
	}
	if loads.Load() != 2 {
		t.Fatalf("ttl 过期后应重新加载（loader 2 次），实际 %d", loads.Load())
	}
}

func TestRelaySettingsReloadForcesRefresh(t *testing.T) {
	var (
		mu    sync.Mutex
		value = "a"
		loads int
	)
	s := NewRelaySettingsWithLoader(func(context.Context) (map[string]string, error) {
		mu.Lock()
		defer mu.Unlock()
		loads++
		return map[string]string{relayCfgPublicURL: value}, nil
	}, time.Hour)
	ctx := context.Background()

	if got := s.PublicURL(ctx); got != "a" {
		t.Fatalf("首次应为 a，实际 %q", got)
	}

	mu.Lock()
	value = "b"
	mu.Unlock()

	if got := s.PublicURL(ctx); got != "a" {
		t.Fatalf("ttl 内应命中缓存 a，实际 %q", got)
	}

	got, err := s.Reload(ctx)
	if err != nil {
		t.Fatalf("Reload 出错: %v", err)
	}
	if got[relayCfgPublicURL] != "b" {
		t.Fatalf("Reload 应返回最新值 b，实际 %q", got[relayCfgPublicURL])
	}
	if v := s.PublicURL(ctx); v != "b" {
		t.Fatalf("Reload 后缓存应为 b，实际 %q", v)
	}

	mu.Lock()
	defer mu.Unlock()
	if loads != 2 {
		t.Fatalf("Reload 应强制多加载 1 次（共 2 次），实际 %d", loads)
	}
}

func TestRelaySettingsErrorFallsBackToDefaults(t *testing.T) {
	var loads atomic.Int64
	s := NewRelaySettingsWithLoader(func(context.Context) (map[string]string, error) {
		loads.Add(1)
		return nil, errors.New("Table 'site_configs' doesn't exist")
	}, time.Hour)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	ctx := context.Background()

	if s.Enabled(ctx) {
		t.Fatal("读库失败时应回默认 false")
	}
	if !s.PanelEnabled(ctx) {
		t.Fatal("读库失败时应回默认 true（不误伤 8080 订阅）")
	}
	if got := s.ListenAddr(ctx); got != defaultRelayListenAddr {
		t.Fatalf("读库失败时应回默认监听地址，实际 %q", got)
	}
	if got := s.TunnelPort(ctx); got != defaultRelayTunnelPort {
		t.Fatalf("读库失败时应回默认端口，实际 %d", got)
	}

	// 读失败时的缓存必须短（5s），不能跟着配置 ttl 走一小时：否则库恢复后开关迟迟不生效。
	if got := loads.Load(); got != 1 {
		t.Fatalf("短缓存内应只调 1 次 loader，实际 %d", got)
	}
	now = now.Add(relaySettingsErrorTTL + time.Second)
	_ = s.Enabled(ctx)
	if got := loads.Load(); got != 2 {
		t.Fatalf("超过错误短缓存后应重新加载（2 次），实际 %d", got)
	}

	if _, err := s.EnsureRelayKey(ctx); err == nil {
		t.Fatal("读库失败时 EnsureRelayKey 必须返回错误，不能凭空发密钥")
	}
}

func TestRelaySettingsEnsureRelayKeyGenerates(t *testing.T) {
	var (
		mu     sync.Mutex
		stored = map[string]string{}
		saves  int
	)
	s := NewRelaySettingsWithLoader(func(context.Context) (map[string]string, error) {
		mu.Lock()
		defer mu.Unlock()
		out := make(map[string]string, len(stored))
		for k, v := range stored {
			out[k] = v
		}
		return out, nil
	}, time.Minute)
	s.save = func(_ context.Context, key, value string) error {
		mu.Lock()
		defer mu.Unlock()
		saves++
		stored[key] = value
		return nil
	}

	ctx := context.Background()
	key1, err := s.EnsureRelayKey(ctx)
	if err != nil {
		t.Fatalf("EnsureRelayKey 出错: %v", err)
	}
	if len(key1) != 40 || !relayTestKeyPattern.MatchString(key1) {
		t.Fatalf("生成的密钥必须是 40 位小写 hex，实际 %q", key1)
	}
	mu.Lock()
	if saves != 1 || stored[relayCfgKey] != key1 {
		mu.Unlock()
		t.Fatalf("应写库 1 次且写入生成的密钥，实际 saves=%d stored=%q", saves, stored[relayCfgKey])
	}
	mu.Unlock()

	// 第二次：库/缓存里已有值，必须原样返回，不再生成、不再写库。
	key2, err := s.EnsureRelayKey(ctx)
	if err != nil {
		t.Fatalf("第二次 EnsureRelayKey 出错: %v", err)
	}
	if key2 != key1 {
		t.Fatalf("已有密钥时不应覆盖：第一次 %q，第二次 %q", key1, key2)
	}
	mu.Lock()
	defer mu.Unlock()
	if saves != 1 {
		t.Fatalf("已有密钥时不应再写库，实际 saves=%d", saves)
	}
}

func TestRelaySettingsEnsureRelayKeyKeepsExisting(t *testing.T) {
	const existing = "0123456789abcdef0123456789abcdef01234567"
	var saves atomic.Int64
	s := newStaticRelaySettings(t, map[string]string{relayCfgKey: existing})
	s.save = func(context.Context, string, string) error {
		saves.Add(1)
		return nil
	}

	key, err := s.EnsureRelayKey(context.Background())
	if err != nil {
		t.Fatalf("EnsureRelayKey 出错: %v", err)
	}
	if key != existing {
		t.Fatalf("已有密钥应原样返回 %q，实际 %q", existing, key)
	}
	if saves.Load() != 0 {
		t.Fatalf("已有密钥时不得写库，实际 %d 次", saves.Load())
	}
}

func TestRelaySettingsEnsureRelayKeySaveFailure(t *testing.T) {
	s := newStaticRelaySettings(t, map[string]string{})
	s.save = func(context.Context, string, string) error {
		return errors.New("boom")
	}
	key, err := s.EnsureRelayKey(context.Background())
	if err == nil {
		t.Fatalf("写库失败必须返回错误，实际拿到 key=%q", key)
	}
	if key != "" {
		t.Fatalf("写库失败不得返回未落库的密钥，实际 %q", key)
	}
}

func TestRelaySettingsConcurrentLoadsOnce(t *testing.T) {
	var loads atomic.Int64
	s := NewRelaySettingsWithLoader(func(context.Context) (map[string]string, error) {
		loads.Add(1)
		time.Sleep(50 * time.Millisecond) // 放大并发窗口
		return map[string]string{relayCfgEnabled: "1"}, nil
	}, time.Minute)

	const n = 32
	var wg sync.WaitGroup
	results := make([]bool, n)
	for i := 0; i < n; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = s.Enabled(context.Background())
		}()
	}
	wg.Wait()

	if got := loads.Load(); got != 1 {
		t.Fatalf("并发未命中同一缓存应只调 1 次 loader，实际 %d 次", got)
	}
	for i, v := range results {
		if !v {
			t.Fatalf("第 %d 个并发请求结果应为 true", i)
		}
	}
}

func TestRelaySettingsAccessors(t *testing.T) {
	s := newStaticRelaySettings(t, map[string]string{
		relayCfgEnabled:    "1",
		relayCfgPanel:      "0",
		relayCfgPublicURL:  " https://sub.example.com ",
		relayCfgKey:        " abc ",
		relayCfgListen:     "127.0.0.1:11919",
		relayCfgTunnelPort: "20000",
	})
	ctx := context.Background()

	if !s.Enabled(ctx) {
		t.Fatal("enabled=1 应为 true")
	}
	if s.PanelEnabled(ctx) {
		t.Fatal("panel=0 应为 false")
	}
	if got := s.PublicURL(ctx); got != "https://sub.example.com" {
		t.Fatalf("PublicURL 应去掉两侧空白，实际 %q", got)
	}
	if got := s.RelayKey(ctx); got != "abc" {
		t.Fatalf("RelayKey 应去掉两侧空白，实际 %q", got)
	}
	if got := s.ListenAddr(ctx); got != "127.0.0.1:11919" {
		t.Fatalf("ListenAddr 不对：%q", got)
	}
	if got := s.TunnelPort(ctx); got != 20000 {
		t.Fatalf("TunnelPort 不对：%d", got)
	}
}

func TestRelaySettingsTunnelPortInvalidFallsBack(t *testing.T) {
	for _, raw := range []string{"abc", "0", "-1", "70000"} {
		raw := raw
		t.Run(raw, func(t *testing.T) {
			s := newStaticRelaySettings(t, map[string]string{relayCfgTunnelPort: raw})
			if got := s.TunnelPort(context.Background()); got != defaultRelayTunnelPort {
				t.Fatalf("非法端口 %q 应回默认 %d，实际 %d", raw, defaultRelayTunnelPort, got)
			}
		})
	}
}
