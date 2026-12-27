package subscription

// 1919 订阅中继监听器的来源 IP 白名单（在 X-Relay-Key 校验之前）。
//
// 放行条件：来源为本机回环（127.0.0.0/8、::1），或命中 sub_relays.addr 集合。
// 集合由注入的查询函数返回原始字符串（IP 或域名）：
//   - IP 字面量直接入集合（netip.ParseAddr + Unmap）；
//   - 域名用可注入的 lookup 解析后入集合（默认 net.DefaultResolver.LookupHost）；
//   - 查询结果与域名解析结果缓存约 60s；域名解析失败沿用上次成功结果（没有则该项无 IP）；
//   - 查询函数出错时 fail-closed：快照立即失效，非回环来源一律拒（日志限频，不每请求一行）。
//
// 查询函数 / 判定器为 nil 表示不启用来源限制（未接线或测试兼容，保持旧行为）。

import (
	"context"
	"log"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const (
	// relaySourceCacheTTL 是来源白名单查询结果与域名解析结果的缓存时长。
	relaySourceCacheTTL = 60 * time.Second
	// relaySourceLogEvery 是白名单查询失败日志的最小间隔（避免每请求刷一行）。
	relaySourceLogEvery = time.Minute
	// relaySourceRefreshTimeout 是一次快照刷新（查询 + 域名解析）的最长时间。
	relaySourceRefreshTimeout = 5 * time.Second
	// relaySourceDenyBody 是来源被拒的 403 正文（与 key 403 同风格）。
	relaySourceDenyBody = "[403] source not allowed\n"
)

// RelaySourceAllowlistFunc 返回 sub_relays.addr 原始字符串列表（IP 或域名）。
// 由 routes.go 注入 SQL 查询：subscription 包不 import admin。
type RelaySourceAllowlistFunc func(ctx context.Context) ([]string, error)

// relayHostResolution 是单个域名的解析缓存。
// ips 是上次成功解析的 IP；expires 是本次结果的有效期（过期后重解析）。
// 解析失败时沿用 ips（不刷新 expires，下次快照刷新仍会重试）。
type relayHostResolution struct {
	ips     []netip.Addr
	expires time.Time
}

// relaySourceGuard 是来源判定器；nil 表示不启用来源限制。
type relaySourceGuard struct {
	query    RelaySourceAllowlistFunc
	lookup   func(ctx context.Context, host string) ([]string, error)
	logger   *log.Logger
	now      func() time.Time
	ttl      time.Duration
	logEvery time.Duration

	mu         sync.Mutex
	hosts      map[string]*relayHostResolution // 域名 → 上次解析结果（失败时沿用）
	snapIPs    map[netip.Addr]struct{}         // 当前快照的 IP 集合
	snapExp    time.Time                       // 快照过期时间
	snapValid  bool                            // false = 未计算或查询失败（fail-closed）
	lastErrLog time.Time                       // 查询失败日志的上次输出时刻（限频）
}

// newRelaySourceGuard 构造来源判定器；query 为 nil 时返回 nil（不启用来源限制）。
// lookup 为 nil 时使用 net.DefaultResolver.LookupHost。
func newRelaySourceGuard(query RelaySourceAllowlistFunc, lookup func(ctx context.Context, host string) ([]string, error), logger *log.Logger) *relaySourceGuard {
	if query == nil {
		return nil
	}
	if logger == nil {
		logger = log.Default()
	}
	if lookup == nil {
		lookup = net.DefaultResolver.LookupHost
	}
	return &relaySourceGuard{
		query:    query,
		lookup:   lookup,
		logger:   logger,
		now:      time.Now,
		ttl:      relaySourceCacheTTL,
		logEvery: relaySourceLogEvery,
		hosts:    map[string]*relayHostResolution{},
	}
}

// allowed 判断请求来源是否放行：回环永远放行；其他来源须命中白名单集合。
// 白名单查询出错时 fail-closed（非回环一律拒）。g 为 nil 时不做限制（放行）。
func (g *relaySourceGuard) allowed(ctx context.Context, remoteAddr string) bool {
	if g == nil {
		return true
	}
	addr, ok := relayRemoteIP(remoteAddr)
	if !ok {
		return false
	}
	if addr.IsLoopback() {
		return true
	}
	return g.contains(ctx, addr)
}

// contains 判断非回环地址是否在快照集合内；快照缺失/过期时先刷新。
func (g *relaySourceGuard) contains(ctx context.Context, addr netip.Addr) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if !g.snapValid || !now.Before(g.snapExp) {
		g.refreshLocked(ctx, now)
	}
	if !g.snapValid {
		return false
	}
	_, ok := g.snapIPs[addr]
	return ok
}

// refreshLocked 重新查询并解析白名单，结果写入快照（调用方已持 g.mu）。
// 查询出错时快照标记无效（fail-closed），日志按 logEvery 限频。
func (g *relaySourceGuard) refreshLocked(ctx context.Context, now time.Time) {
	if ctx == nil {
		ctx = context.Background()
	}
	refreshCtx, cancel := context.WithTimeout(ctx, relaySourceRefreshTimeout)
	defer cancel()

	raw, err := g.query(refreshCtx)
	if err != nil {
		g.snapValid = false
		g.snapIPs = nil
		g.snapExp = now
		if g.lastErrLog.IsZero() || now.Sub(g.lastErrLog) >= g.logEvery {
			g.lastErrLog = now
			g.logger.Printf("订阅中继来源白名单查询失败（非回环来源一律拒绝）: %v", err)
		}
		return
	}

	ips := make(map[netip.Addr]struct{}, len(raw))
	for _, item := range raw {
		entry := strings.TrimSpace(item)
		if entry == "" {
			continue
		}
		if addr, parseErr := netip.ParseAddr(entry); parseErr == nil {
			ips[normalizeRelayAddr(addr)] = struct{}{}
			continue
		}
		for _, addr := range g.resolveHostLocked(refreshCtx, entry, now) {
			ips[addr] = struct{}{}
		}
	}
	g.snapIPs = ips
	g.snapExp = now.Add(g.ttl)
	g.snapValid = true
}

// resolveHostLocked 解析域名并缓存（调用方已持 g.mu）。
// 解析失败（错误或结果为空）时沿用上次成功结果；没有上次结果则返回 nil（该项无 IP）。
func (g *relaySourceGuard) resolveHostLocked(ctx context.Context, rawHost string, now time.Time) []netip.Addr {
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(rawHost), "."))
	if host == "" {
		return nil
	}
	cached := g.hosts[host]
	if cached != nil && now.Before(cached.expires) {
		return cached.ips
	}

	resolved, err := g.lookup(ctx, host)
	var parsed []netip.Addr
	if err == nil {
		seen := make(map[netip.Addr]struct{}, len(resolved))
		for _, s := range resolved {
			addr, parseErr := netip.ParseAddr(strings.TrimSpace(s))
			if parseErr != nil {
				continue
			}
			addr = normalizeRelayAddr(addr)
			if _, dup := seen[addr]; dup {
				continue
			}
			seen[addr] = struct{}{}
			parsed = append(parsed, addr)
		}
	}
	if len(parsed) == 0 {
		if cached != nil {
			return cached.ips
		}
		return nil
	}
	g.hosts[host] = &relayHostResolution{ips: parsed, expires: now.Add(g.ttl)}
	return parsed
}

// relayRemoteIP 从 RemoteAddr 取 host，解析为 netip.Addr 并处理 ::ffff:x.x.x.x 映射。
func relayRemoteIP(remoteAddr string) (netip.Addr, bool) {
	s := strings.TrimSpace(remoteAddr)
	if s == "" {
		return netip.Addr{}, false
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	} else if strings.HasPrefix(s, "[") || strings.HasSuffix(s, "]") {
		// 方括号只允许出现在 host:port 形式经 SplitHostPort 取出的 host 里，
		// 否则是畸形地址（如 "[::1"），直接判为不可解析。
		return netip.Addr{}, false
	}
	addr, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, false
	}
	return normalizeRelayAddr(addr), true
}

// normalizeRelayAddr 统一地址形态：去掉 IPv4 映射前缀（::ffff:a.b.c.d → a.b.c.d）与 IPv6 zone。
func normalizeRelayAddr(addr netip.Addr) netip.Addr {
	addr = addr.Unmap()
	if addr.Is6() && addr.Zone() != "" {
		addr = addr.WithZone("")
	}
	return addr
}
