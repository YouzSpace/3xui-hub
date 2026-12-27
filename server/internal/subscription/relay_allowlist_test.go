package subscription

// 1919 来源 IP 白名单单测：判定器（回环放行、IP/域名命中、解析失败沿用缓存、
// 查询失败 fail-closed、空列表只放行回环、::ffff: 映射地址、缓存 TTL、日志限频）
// 以及接入监听器后的中间件顺序（来源拒时 403，不泄露 key 信息）。

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// newAllowlistTestGuard 构造用假时钟的判定器（时钟固定 2026-12-27T12:00:00Z）。
func newAllowlistTestGuard(t *testing.T, query RelaySourceAllowlistFunc, lookup func(ctx context.Context, host string) ([]string, error)) (*relaySourceGuard, *time.Time) {
	t.Helper()
	g := newRelaySourceGuard(query, lookup, log.New(io.Discard, "", 0))
	if g == nil {
		t.Fatal("query 非 nil 时 newRelaySourceGuard 不应返回 nil")
	}
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	g.now = func() time.Time { return now }
	return g, &now
}

// TestRelaySourceGuardLoopbackAlwaysAllowed：回环来源永远放行，且不触发白名单查询
// （即使查询函数出错也不受影响）。
func TestRelaySourceGuardLoopbackAlwaysAllowed(t *testing.T) {
	calls := 0
	g, _ := newAllowlistTestGuard(t, func(context.Context) ([]string, error) {
		calls++
		return nil, errors.New("db down")
	}, nil)

	for _, remote := range []string{
		"127.0.0.1:1234",
		"127.8.9.10:443",
		"[::1]:5555",
		"[::ffff:127.0.0.1]:6666", // 映射地址也属回环
		"127.0.0.1",               // 无端口
		"::1",
	} {
		if !g.allowed(context.Background(), remote) {
			t.Fatalf("回环来源 %q 应放行", remote)
		}
	}
	if calls != 0 {
		t.Fatalf("回环放行不应触发白名单查询，实际调用 %d 次", calls)
	}
}

// TestRelaySourceGuardIPAllowlist：IP 字面量直接入集合；命中放行、不命中拒绝；
// 白名单里的映射写法与请求的映射写法都能归一化匹配。
func TestRelaySourceGuardIPAllowlist(t *testing.T) {
	g, _ := newAllowlistTestGuard(t, func(context.Context) ([]string, error) {
		return []string{"203.0.113.7", " 2001:db8::5 ", "::ffff:192.0.2.55", "198.51.100.9"}, nil
	}, func(ctx context.Context, host string) ([]string, error) {
		t.Fatalf("IP 字面量不应触发域名解析: %q", host)
		return nil, nil
	})

	cases := []struct {
		remote string
		want   bool
	}{
		{"203.0.113.7:4000", true},
		{"[2001:db8::5]:4000", true},
		{"[::ffff:203.0.113.7]:4000", true}, // 请求来源是映射地址
		{"192.0.2.55:4000", true},           // 白名单条目是映射写法 → 归一化为 IPv4
		{"203.0.113.8:4000", false},
		{"[2001:db8::6]:4000", false},
		{"192.0.2.56:4000", false},
	}
	for _, tc := range cases {
		if got := g.allowed(context.Background(), tc.remote); got != tc.want {
			t.Fatalf("来源 %q 判定应为 %v，实际 %v", tc.remote, tc.want, got)
		}
	}
}

// TestRelaySourceGuardDomainResolution：域名经注入的解析函数解析后入集合；
// 域名大小写/尾点归一化；再次请求命中缓存不重复解析。
func TestRelaySourceGuardDomainResolution(t *testing.T) {
	var lookups []string
	g, _ := newAllowlistTestGuard(t, func(context.Context) ([]string, error) {
		return []string{"Relay.Example.COM.", "203.0.113.7"}, nil
	}, func(ctx context.Context, host string) ([]string, error) {
		lookups = append(lookups, host)
		if host != "relay.example.com" {
			return nil, errors.New("unexpected host")
		}
		return []string{"198.51.100.20", "2001:db8::20", "not-an-ip"}, nil
	})

	cases := []struct {
		remote string
		want   bool
	}{
		{"198.51.100.20:443", true},
		{"[2001:db8::20]:443", true},
		{"203.0.113.7:443", true},
		{"198.51.100.21:443", false},
	}
	for _, tc := range cases {
		if got := g.allowed(context.Background(), tc.remote); got != tc.want {
			t.Fatalf("来源 %q 判定应为 %v，实际 %v", tc.remote, tc.want, got)
		}
	}
	if len(lookups) != 1 || lookups[0] != "relay.example.com" {
		t.Fatalf("域名应只解析一次且归一化为小写无尾点，实际 %v", lookups)
	}
}

// TestRelaySourceGuardDomainFallbackOnLookupFailure：TTL 过期后重新解析失败时
// 沿用上次成功结果；从未成功解析过的域名失败则没有 IP（不放行）。
func TestRelaySourceGuardDomainFallbackOnLookupFailure(t *testing.T) {
	fail := false
	lookups := 0
	g, now := newAllowlistTestGuard(t, func(context.Context) ([]string, error) {
		return []string{"relay.example.com"}, nil
	}, func(ctx context.Context, host string) ([]string, error) {
		lookups++
		if fail {
			return nil, errors.New("dns timeout")
		}
		return []string{"198.51.100.20"}, nil
	})

	if !g.allowed(context.Background(), "198.51.100.20:1") {
		t.Fatal("首次解析成功后应放行")
	}
	if lookups != 1 {
		t.Fatalf("首次应解析 1 次，实际 %d", lookups)
	}

	*now = now.Add(relaySourceCacheTTL + time.Second)
	fail = true
	if !g.allowed(context.Background(), "198.51.100.20:1") {
		t.Fatal("域名解析失败时应沿用上次成功结果")
	}
	if g.allowed(context.Background(), "198.51.100.21:1") {
		t.Fatal("不在白名单内的地址不应放行")
	}
	if lookups != 2 {
		t.Fatalf("TTL 过期后应重新解析成功 1 次（失败不更新缓存），实际累计 %d 次", lookups)
	}

	// 从未成功解析过的域名：解析失败 → 该项无 IP → 不放行。
	g2, _ := newAllowlistTestGuard(t, func(context.Context) ([]string, error) {
		return []string{"never.example.com"}, nil
	}, func(ctx context.Context, host string) ([]string, error) {
		return nil, errors.New("dns timeout")
	})
	if g2.allowed(context.Background(), "198.51.100.20:1") {
		t.Fatal("从未解析成功的域名不应放行任何地址")
	}
}

// TestRelaySourceGuardQueryErrorFailClosedAndLogRateLimited：
// 查询出错 → 非回环一律拒；不缓存错误（查询恢复立即生效）；日志限频。
func TestRelaySourceGuardQueryErrorFailClosedAndLogRateLimited(t *testing.T) {
	var buf bytes.Buffer
	var calls int
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	queryErr := errors.New("Error 1146: Table 'sub_relays' doesn't exist")
	g := newRelaySourceGuard(func(context.Context) ([]string, error) {
		calls++
		if queryErr != nil {
			return nil, queryErr
		}
		return []string{"203.0.113.7"}, nil
	}, nil, log.New(&buf, "", 0))
	g.now = func() time.Time { return now }

	// 回环不受查询失败影响。
	if !g.allowed(context.Background(), "127.0.0.1:1") {
		t.Fatal("查询失败时回环仍应放行")
	}
	for i := 0; i < 5; i++ {
		if g.allowed(context.Background(), "203.0.113.7:1") {
			t.Fatal("查询失败时必须 fail-closed：非回环来源拒绝")
		}
	}
	if calls != 5 {
		t.Fatalf("查询出错不缓存结果，应每次重试，实际调用 %d 次", calls)
	}
	if lines := strings.Count(buf.String(), "\n"); lines != 1 {
		t.Fatalf("查询失败日志应限频为 1 行，实际 %d 行: %q", lines, buf.String())
	}

	// 过了限频窗口再失败 → 再记一行。
	now = now.Add(relaySourceLogEvery + time.Second)
	if g.allowed(context.Background(), "203.0.113.7:1") {
		t.Fatal("查询失败时必须 fail-closed：非回环来源拒绝")
	}
	if lines := strings.Count(buf.String(), "\n"); lines != 2 {
		t.Fatalf("限频窗口过后应再记 1 行，实际 %d 行: %q", lines, buf.String())
	}

	// 查询恢复 → 立即放行，不再等缓存 TTL。
	queryErr = nil
	if !g.allowed(context.Background(), "203.0.113.7:1") {
		t.Fatal("查询恢复后应立即放行命中地址")
	}
	if g.allowed(context.Background(), "203.0.113.8:1") {
		t.Fatal("不在集合内的地址不应放行")
	}
	if lines := strings.Count(buf.String(), "\n"); lines != 2 {
		t.Fatalf("恢复后不应再记失败日志，实际 %d 行", lines)
	}
}

// TestRelaySourceGuardEmptyListAllowsLoopbackOnly：未配置前置机（空列表/空白条目）
// 时只放行回环。
func TestRelaySourceGuardEmptyListAllowsLoopbackOnly(t *testing.T) {
	for name, entries := range map[string][]string{
		"nil":   nil,
		"empty": {},
		"blank": {"", "   "},
	} {
		t.Run(name, func(t *testing.T) {
			g, _ := newAllowlistTestGuard(t, func(context.Context) ([]string, error) {
				return entries, nil
			}, func(ctx context.Context, host string) ([]string, error) {
				t.Fatalf("空白条目不应触发域名解析: %q", host)
				return nil, nil
			})
			if !g.allowed(context.Background(), "127.0.0.1:1") || !g.allowed(context.Background(), "[::1]:1") {
				t.Fatal("空列表时应放行回环")
			}
			if g.allowed(context.Background(), "203.0.113.7:1") || g.allowed(context.Background(), "[2001:db8::1]:1") {
				t.Fatal("空列表时应拒绝所有非回环来源")
			}
		})
	}
}

// TestRelaySourceGuardCacheTTL：查询结果与域名解析结果在 TTL 内复用；过期后重查；
// 白名单增删在 TTL 到期后才生效。
func TestRelaySourceGuardCacheTTL(t *testing.T) {
	var queries, lookups int
	var entries []string
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	g := newRelaySourceGuard(func(context.Context) ([]string, error) {
		queries++
		return entries, nil
	}, func(ctx context.Context, host string) ([]string, error) {
		lookups++
		return []string{"198.51.100.20"}, nil
	}, log.New(io.Discard, "", 0))
	g.now = func() time.Time { return now }
	entries = []string{"203.0.113.7", "relay.example.com"}

	if !g.allowed(context.Background(), "203.0.113.7:1") {
		t.Fatal("IP 命中应放行")
	}
	if !g.allowed(context.Background(), "198.51.100.20:1") {
		t.Fatal("域名解析出的 IP 应放行")
	}
	if queries != 1 || lookups != 1 {
		t.Fatalf("首次应各查 1 次，实际 query=%d lookup=%d", queries, lookups)
	}

	// TTL 内不重复查询/解析。
	now = now.Add(relaySourceCacheTTL - time.Second)
	if !g.allowed(context.Background(), "198.51.100.20:1") {
		t.Fatal("TTL 内应继续放行")
	}
	if queries != 1 || lookups != 1 {
		t.Fatalf("TTL 内不应重查，实际 query=%d lookup=%d", queries, lookups)
	}

	// 过期后重查；此时白名单移除 IP、只剩新 IP：新值生效。
	entries = []string{"203.0.113.8"}
	now = now.Add(2 * time.Second)
	if g.allowed(context.Background(), "203.0.113.7:1") {
		t.Fatal("TTL 过期后已移除的 IP 不应再放行")
	}
	if queries != 2 {
		t.Fatalf("TTL 过期后应重新查询，实际 query=%d", queries)
	}
	if !g.allowed(context.Background(), "203.0.113.8:1") {
		t.Fatal("TTL 过期后新增的 IP 应放行")
	}
	if g.allowed(context.Background(), "198.51.100.20:1") {
		t.Fatal("名单已不含该域名，对应 IP 不应再放行")
	}
}

// TestRelaySourceGuardInvalidRemoteAndDisabled：无法解析的 RemoteAddr 拒绝；
// nil 判定器（未启用来源限制）放行；query 为 nil 时构造函数返回 nil。
func TestRelaySourceGuardInvalidRemoteAndDisabled(t *testing.T) {
	g, _ := newAllowlistTestGuard(t, func(context.Context) ([]string, error) {
		return []string{"203.0.113.7"}, nil
	}, nil)
	for _, remote := range []string{"", "   ", "garbage", "not-an-ip:80", "999.1.1.1:80", "[::1"} {
		if g.allowed(context.Background(), remote) {
			t.Fatalf("无法解析的来源 %q 应拒绝", remote)
		}
	}
	if newRelaySourceGuard(nil, nil, nil) != nil {
		t.Fatal("query 为 nil 时 newRelaySourceGuard 应返回 nil（不启用来源限制）")
	}
	var nilGuard *relaySourceGuard
	if !nilGuard.allowed(context.Background(), "203.0.113.7:1") {
		t.Fatal("nil 判定器应放行（不启用来源限制）")
	}
}

// newRelayGuardTestEngine 构造一个 1919 的 gin 引擎；query 为 nil 时不启用来源限制。
func newRelayGuardTestEngine(t *testing.T, query RelaySourceAllowlistFunc) http.Handler {
	t.Helper()
	settings := newStaticRelaySettings(t, map[string]string{relayCfgKey: relayTestKey})
	repo := &fakeRepo{users: map[string]*User{}}
	h := newTestHandler(repo, 0, 0, func() time.Time {
		return time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	})
	l := NewRelayListener("127.0.0.1:0", settings, h, log.New(io.Discard, "", 0))
	if query != nil {
		l.sources = newRelaySourceGuard(query, func(ctx context.Context, host string) ([]string, error) {
			return nil, errors.New("不应触发域名解析")
		}, log.New(io.Discard, "", 0))
	}
	return l.engine()
}

// relayEngineDo 直接喂给 gin 引擎一条请求（RemoteAddr 可伪造，无需真实 TCP）。
func relayEngineDo(handler http.Handler, method, path, remoteAddr, key string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = remoteAddr
	if key != "" {
		req.Header.Set("X-Relay-Key", key)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// TestRelaySourceGuardMiddlewareOrderAndResponses：来源校验在 keyGuard 之前；
// 来源拒时一律 403 `[403] source not allowed`，无论 key 对错都不泄露 key 信息；
// 来源放行后 key 校验照旧（错误正文不变）。
func TestRelaySourceGuardMiddlewareOrderAndResponses(t *testing.T) {
	eng := newRelayGuardTestEngine(t, func(context.Context) ([]string, error) {
		return []string{"203.0.113.7"}, nil
	})
	const sourceDeny = "[403] source not allowed\n"
	const keyDeny = "[403] relay key invalid\n"

	// 1. 非白名单来源：无论 key 正确 / 错误 / 缺失，都是来源 403。
	for name, key := range map[string]string{
		"正确 key": relayTestKey,
		"错误 key": "wrong-key",
		"无 key":  "",
	} {
		rec := relayEngineDo(eng, http.MethodGet, "/api/sub/x", "203.0.113.8:5555", key)
		if rec.Code != http.StatusForbidden || rec.Body.String() != sourceDeny {
			t.Fatalf("非白名单来源（%s）应 403 + %q，实际 %d %q", name, sourceDeny, rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/plain; charset=UTF-8" {
			t.Fatalf("来源拒绝 Content-Type 应为 text/plain; charset=UTF-8，实际 %q", ct)
		}
	}

	// 2. 非白名单来源访问其它路径仍是 404（不因来源错误改状态码）。
	rec := relayEngineDo(eng, http.MethodGet, "/api/other", "203.0.113.8:5555", relayTestKey)
	if rec.Code != http.StatusNotFound || rec.Body.String() != "[404] not found\n" {
		t.Fatalf("非订阅路径应 404，实际 %d %q", rec.Code, rec.Body.String())
	}

	// 3. 白名单来源 + 正确 key → 进入订阅 Handler。
	for _, remote := range []string{
		"203.0.113.7:5555",
		"[::ffff:203.0.113.7]:5555", // 映射地址命中白名单
		"127.0.0.1:5555",            // 回环
		"[::ffff:127.0.0.1]:5555",   // 映射回环
	} {
		rec = relayEngineDo(eng, http.MethodGet, "/api/sub/x", remote, relayTestKey)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "[404] 用户不存在") {
			t.Fatalf("来源 %q + 正确 key 应 200 走订阅 Handler，实际 %d %q", remote, rec.Code, rec.Body.String())
		}
	}

	// 4. 白名单来源 + 错 key / 无 key → 仍由 keyGuard 判 403 key 正文。
	for _, key := range []string{"wrong-key", ""} {
		rec = relayEngineDo(eng, http.MethodGet, "/api/sub/x", "203.0.113.7:5555", key)
		if rec.Code != http.StatusForbidden || rec.Body.String() != keyDeny {
			t.Fatalf("白名单来源 + 错误 key 应 403 + %q，实际 %d %q", keyDeny, rec.Code, rec.Body.String())
		}
	}
}

// TestRelaySourceGuardMiddlewareQueryError：查询出错时非回环被拒、回环照常放行。
func TestRelaySourceGuardMiddlewareQueryError(t *testing.T) {
	eng := newRelayGuardTestEngine(t, func(context.Context) ([]string, error) {
		return nil, errors.New("Error 1146: Table 'sub_relays' doesn't exist")
	})

	rec := relayEngineDo(eng, http.MethodGet, "/api/sub/x", "203.0.113.7:5555", relayTestKey)
	if rec.Code != http.StatusForbidden || rec.Body.String() != "[403] source not allowed\n" {
		t.Fatalf("查询出错时非回环来源应 403 + 来源正文，实际 %d %q", rec.Code, rec.Body.String())
	}

	rec = relayEngineDo(eng, http.MethodGet, "/api/sub/x", "127.0.0.1:5555", relayTestKey)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "[404] 用户不存在") {
		t.Fatalf("查询出错时回环来源应照常 200，实际 %d %q", rec.Code, rec.Body.String())
	}
}

// TestRelayListenerWithoutAllowlistKeepsOldBehavior：SourceAllowlist 未接线（nil）
// 时不做来源限制 —— 非回环来源也按原逻辑只校验 key。
func TestRelayListenerWithoutAllowlistKeepsOldBehavior(t *testing.T) {
	eng := newRelayGuardTestEngine(t, nil)

	rec := relayEngineDo(eng, http.MethodGet, "/api/sub/x", "203.0.113.8:5555", relayTestKey)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "[404] 用户不存在") {
		t.Fatalf("未启用来源限制时非回环来源 + 正确 key 应 200，实际 %d %q", rec.Code, rec.Body.String())
	}
	rec = relayEngineDo(eng, http.MethodGet, "/api/sub/x", "203.0.113.8:5555", "wrong-key")
	if rec.Code != http.StatusForbidden || rec.Body.String() != "[403] relay key invalid\n" {
		t.Fatalf("未启用来源限制时错 key 应 403 key 正文，实际 %d %q", rec.Code, rec.Body.String())
	}
}

// TestRelaySupervisorWiresSourceAllowlist：监督器把同一份来源判定器装配到监听器上；
// 空名单时监听器只放行回环。
func TestRelaySupervisorWiresSourceAllowlist(t *testing.T) {
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("无法获取空闲端口: %v", err)
	}
	addr := probe.Addr().String()
	_ = probe.Close()

	settings := newStaticRelaySettings(t, map[string]string{
		relayCfgEnabled: "1",
		relayCfgListen:  addr,
		relayCfgKey:     relayTestKey,
	})
	h := newTestHandler(&fakeRepo{users: map[string]*User{}},
		0, 0, func() time.Time { return time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC) })
	guard := newRelaySourceGuard(func(context.Context) ([]string, error) {
		return nil, nil // 没配前置机：只放行回环
	}, nil, log.New(io.Discard, "", 0))

	sup := &relaySupervisor{
		settings: settings,
		handler:  h,
		logger:   log.New(io.Discard, "", 0),
		interval: time.Second,
		sources:  guard,
	}
	sup.reconcile(context.Background())
	defer sup.stopCurrent("测试结束", context.Background())
	if sup.current == nil {
		t.Fatal("总开关打开时应启动监听器")
	}
	if sup.current.sources != guard {
		t.Fatal("监听器应装配监督器同一份来源判定器（共用缓存）")
	}

	eng := sup.current.engine()
	rec := relayEngineDo(eng, http.MethodGet, "/api/sub/x", "203.0.113.7:5555", relayTestKey)
	if rec.Code != http.StatusForbidden || rec.Body.String() != "[403] source not allowed\n" {
		t.Fatalf("空名单时非回环来源应 403 + 来源正文，实际 %d %q", rec.Code, rec.Body.String())
	}
	rec = relayEngineDo(eng, http.MethodGet, "/api/sub/x", "127.0.0.1:5555", relayTestKey)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "[404] 用户不存在") {
		t.Fatalf("空名单时回环来源应 200，实际 %d %q", rec.Code, rec.Body.String())
	}
}

// TestRunRelaySupervisorWithOptionsNilSettingsReturns：选项入口在缺少 Settings/Handler
// 时记一条日志后立即返回（不阻塞、不起协程）。
func TestRunRelaySupervisorWithOptionsNilSettingsReturns(t *testing.T) {
	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		RunRelaySupervisorWithOptions(context.Background(), RelaySupervisorOptions{
			Logger: log.New(&buf, "", 0),
		})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("缺少 Settings/Handler 时应立即返回")
	}
	if !strings.Contains(buf.String(), "未启动") {
		t.Fatalf("应记一条未启动日志，实际 %q", buf.String())
	}
}
