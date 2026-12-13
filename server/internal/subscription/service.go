package subscription

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"controlhub-server/internal/clientmatrix"
	"controlhub-server/internal/groupdispatch"
)

// Service 是订阅生成器，逐条对齐 backend/app/Services/SubscriptionService.php。
//
// 生成链路：
//
//	ensureUsable → getLinks（本地节点 + 第三方）→ 按格式渲染
//
// 三格式渲染都在本包内手写（不引 yaml / 第三方 json），以保证与 PHP 逐字节一致。
type Service struct {
	repo Repository
	// Now 是时钟（PHP 侧取 time() / now()）。测试可注入固定时刻。
	Now func() time.Time
	// Concurrency 对齐 config/panel.php 的 subscription_concurrency（<=0 视为 1）。
	Concurrency int
	// Logf 是可注入的日志器（nil 时用标准库 log）。
	Logf func(format string, args ...any)
}

// logf 输出一条诊断日志：订阅少节点这类问题全靠它留痕。
func (s *Service) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

// NewService 构造订阅生成器。
func NewService(repo Repository) *Service {
	return &Service{repo: repo, Now: time.Now, Concurrency: 10}
}

// siteConfigReader 是 site_configs 的读取视图（每次请求只读一次库）。
//
// PHP 侧每个 getValue() 都是一次 SELECT；这里一次性读全表再取键，语义等价
// （同一请求内配置不会中途变化），但把 N 次查询压成 1 次。
type siteConfigReader struct {
	values map[string]string
}

// get 等价于 SiteConfig::getValue($key, $default)。
func (s *siteConfigReader) get(key, def string) string {
	if s == nil || s.values == nil {
		return def
	}
	if v, ok := s.values[key]; ok {
		return v
	}
	return def
}

// generateOutcome 是一次订阅渲染的完整结果。
//
// partial=true 表示本次渲染里至少有一个节点取数失败（含请求取消/超时）：
// 正文只是残缺快照，调用方**必须**据此跳过缓存 —— 否则用户在整个 TTL 内反复
// 拿到少节点的订阅，重试也不会恢复（issue #141）。
//
// skipped 是本格式渲染时因客户端能力缺口被跳过的节点计数（issue #152）：
// 正文里看不到这些节点，只能靠响应头与日志留痕。
type generateOutcome struct {
	body    string
	partial bool
	skipped *skipStats
}

// 被跳过节点的原因键。名字会出现在日志与 X-CH-Skipped 的明细里，改动等于改可观测契约。
// 值的真源在 clientmatrix（判定与计数键必须同一份，否则面板统计会对不上）。
const (
	skipSingboxXhttp       = clientmatrix.ReasonSingboxXhttp       // sing-box 没有 xhttp 传输
	skipSingboxTCPHTTP     = clientmatrix.ReasonSingboxTCPHTTP     // sing-box 无法忠实表达 tcp + HTTP 伪装
	skipSingboxTransport   = clientmatrix.ReasonSingboxTransport   // sing-box 不认识的其它传输
	skipClashXhttp         = clientmatrix.ReasonClashXhttp         // mihomo 的 xhttp 仅 vless 支持
	skipClashTrojanTCPHTTP = clientmatrix.ReasonClashTrojanTCPHTTP // mihomo 的 trojan 没有 HTTP 伪装
	skipSingboxReality     = clientmatrix.ReasonSingboxRealityMLKEM // sing-box 连不上 ≥26.9.8 的 REALITY
)

// skippedReasonOrder 是原因的输出顺序（固定，保证日志与统计稳定）。
var skippedReasonOrder = []string{
	skipSingboxXhttp,
	skipSingboxTCPHTTP,
	skipSingboxTransport,
	skipSingboxReality,
	skipClashXhttp,
	skipClashTrojanTCPHTTP,
	clientmatrix.ReasonClientTarget,
}

// skipStats 累积一次渲染中被跳过的节点数（按原因分组）。
//
// 零值可用；nil 上的 add/sum 是安全的 no-op，解析函数因此不必层层判空。
type skipStats struct {
	counts map[string]int
	total  int
}

func newSkipStats() *skipStats { return &skipStats{counts: map[string]int{}} }

// add 记一次跳过（reason 用上面的 skip* 常量）。
func (s *skipStats) add(reason string) {
	if s == nil {
		return
	}
	if s.counts == nil {
		s.counts = map[string]int{}
	}
	s.counts[reason]++
	s.total++
}

// sum 返回被跳过的节点总数。
func (s *skipStats) sum() int {
	if s == nil {
		return 0
	}
	return s.total
}

// String 输出 `xhttp=3 singbox-tcphttp=1`（固定顺序，只列非零项）。
func (s *skipStats) String() string {
	if s == nil || s.total == 0 {
		return ""
	}
	parts := make([]string, 0, len(s.counts))
	seen := map[string]bool{}
	for _, reason := range skippedReasonOrder {
		seen[reason] = true
		if n := s.counts[reason]; n > 0 {
			parts = append(parts, reason+"="+itoa(int64(n)))
		}
	}
	// 兜底：不在固定表里的原因按字典序补在后面（防止新增原因被日志吞掉）。
	extra := make([]string, 0, len(s.counts))
	for reason, n := range s.counts {
		if !seen[reason] && n > 0 {
			extra = append(extra, reason)
		}
	}
	sort.Strings(extra)
	for _, reason := range extra {
		parts = append(parts, reason+"="+itoa(int64(s.counts[reason])))
	}
	return strings.Join(parts, " ")
}

// renderStats 累积一次渲染中的节点取数失败次数。
//
// 并发取链的 goroutine 会同时写，故用 atomic；只关心「有没有」，不看具体条数。
type renderStats struct {
	failures atomic.Int64
}

// markFailed 记一次节点取数失败（失败原因由调用点负责记日志）。
func (st *renderStats) markFailed() { st.failures.Add(1) }

// partial 表示本次渲染是否残缺（有节点取数失败）。
func (st *renderStats) partial() bool { return st.failures.Load() > 0 }

// isContextErr 判断错误是否来自请求取消 / 超时（errors.Is 可穿透 *url.Error 等包装）。
func isContextErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// contextErrHint 给日志补一句「这是请求被取消，不是节点坏了」，便于区分两类失败。
func contextErrHint(err error) string {
	if isContextErr(err) {
		return "（请求已取消或超时）"
	}
	return ""
}

// Generate 生成订阅内容。校验失败返回 *Error（对应 SubscriptionException）。
//
// 对应 SubscriptionService::generate()。残缺标记在这里被丢弃：
// 需要它来决定「能不能写缓存」的调用方（handler）走 generate。
func (s *Service) Generate(ctx context.Context, user *User, format Format) (string, error) {
	out, err := s.generate(ctx, user, format)
	return out.body, err
}

// generate 是真正的生成实现：与 Generate 同口径，额外报告本次渲染是否残缺。
func (s *Service) generate(ctx context.Context, user *User, format Format) (generateOutcome, error) {
	st := &renderStats{}
	skipped := newSkipStats()

	cfg, err := s.loadSiteConfigs(ctx)
	if err != nil {
		return generateOutcome{}, err
	}

	plan, err := s.loadPlan(ctx, user)
	if err != nil {
		return generateOutcome{}, err
	}

	if err := ensureUsable(user, s.now()); err != nil {
		return generateOutcome{}, err
	}

	links, err := s.getLinks(ctx, user, plan, cfg, st, format, skipped)
	if err != nil {
		return generateOutcome{}, err
	}

	partial := st.partial()

	if len(links) == 0 {
		// 全空时不静默返回：xray 节点最常见的原因是「已启用、在线，但没填连接地址」——
		// 链接由 host 拼出，host 为空则一条都产不出。给出可诊断的原因（404 + 说明）。
		blankHost, err := s.repo.HasEnabledOnlineXrayNodeWithoutHost(ctx)
		if err != nil {
			return generateOutcome{}, err
		}
		if blankHost {
			return generateOutcome{}, &Error{
				Message: "暂无可用的节点配置：节点尚未设置连接地址，请联系管理员在面板中补充",
				Code:    404,
			}
		}
		return generateOutcome{partial: partial, skipped: skipped}, nil
	}

	switch format {
	case FormatClash:
		body := s.generateClash(user, plan, links, cfg, skipped)
		s.logSkipped(format, skipped)
		return generateOutcome{body: body, partial: partial, skipped: skipped}, nil
	case FormatSingbox:
		body := s.generateSingbox(user, plan, links, cfg, skipped)
		s.logSkipped(format, skipped)
		return generateOutcome{body: body, partial: partial, skipped: skipped}, nil
	default:
		body := s.generateBase64(user, plan, links, cfg)
		s.logSkipped(format, skipped)
		return generateOutcome{body: body, partial: partial, skipped: skipped}, nil
	}
}

// logSkipped 给「节点被静默丢掉」留一条日志（issue #152）。
//
// 只在该格式真的跳过节点时输出：正常订阅不该刷日志。
func (s *Service) logSkipped(format Format, skipped *skipStats) {
	if skipped.sum() == 0 {
		return
	}
	s.logf("[subscription] 跳过 %d 个节点: %s", skipped.sum(), skipped.String())
}

// EnsureUsable 单独暴露，供 handler 在生成前做一次快速校验（与 PHP 同一口径）。
func (s *Service) EnsureUsable(user *User) error { return ensureUsable(user, s.now()) }

// ensureUsable 对应 SubscriptionService::ensureUsable()。
func ensureUsable(user *User, now time.Time) error {
	if !user.Enabled {
		return &Error{Message: "账号已禁用", Code: 403}
	}
	if user.PlanID == nil || *user.PlanID == 0 {
		return &Error{Message: "无套餐，暂无流量", Code: 403}
	}
	if user.ExpiredAt != nil && user.ExpiredAt.Before(now) {
		return &Error{Message: "账号已过期", Code: 403}
	}
	if user.TrafficLimit > 0 && user.TrafficUsed >= user.TrafficLimit {
		return &Error{Message: "流量已耗尽", Code: 403}
	}
	return nil
}

func (s *Service) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func (s *Service) loadSiteConfigs(ctx context.Context) (*siteConfigReader, error) {
	values, err := s.repo.SiteConfigs(ctx)
	if err != nil {
		return nil, err
	}
	return &siteConfigReader{values: values}, nil
}

func (s *Service) loadPlan(ctx context.Context, user *User) (*Plan, error) {
	if user.PlanID == nil || *user.PlanID == 0 {
		return nil, nil
	}
	return s.repo.PlanByID(ctx, *user.PlanID)
}

// getLinks 对应 SubscriptionService::getLinks()。
//
// 本地节点：套餐「不含本地」时跳过。xray 节点本地拼链接（零 HTTP）；
// 3x-ui 节点按「协议匹配入站」过滤端口后取链接（生产实现里 Bearer 节点整批并发）。
// 第三方链接只读本地缓存（后台定时拉取），失败不影响本地订阅。
//
// st 累积本节点的取数失败：失败节点照旧被跳过（与 PHP 同口径），但整条渲染因此残缺。
//
// format + skipped 用于「按客户端下发过滤」（issue #152）：xray 节点的入站带
// client_targets，只有目标集合包含本格式对应客户端时才产出链接。3x-ui 节点的入站
// 在远端面板上、库里没有目标字段，只能在解析阶段按能力表剔除（见 parse.go）。
func (s *Service) getLinks(ctx context.Context, user *User, plan *Plan, cfg *siteConfigReader, st *renderStats, format Format, skipped *skipStats) ([]string, error) {
	var links []string
	email := clientEmail(user.ID)
	client := ClientForFormat(format)

	// 本地节点：是否包含公共线路由 groupdispatch.Scope.IncludePublic 决定（节点级过滤）。
	//
	// 注意**不能**用 plan.IncludesLocal() 在这里一刀切跳过：那个开关只管公共线路
	//（裸机 + 默认组），严格组（家宽这类）只由套餐勾选决定 —— 否则「关掉本地节点 +
	// 勾家宽」的纯隔离套餐会把家宽一起砍掉，等于无法单独卖严格组。
	{
		nodes, err := s.repo.SubscribableNodes(ctx, user.Protocol, uint64(user.ID))
		if err != nil {
			return nil, err
		}
		// 组级下发范围 + 地区严格表：逐入站过滤严格组时用（见 groupdispatch）。
		grants, strictMap, err := s.repo.GroupDispatchContext(ctx, uint64(user.ID))
		if err != nil {
			return nil, err
		}

		var concurrent, sequential []nodeEntry

		for _, node := range nodes {
			if node.IsXray() {
				sequential = append(sequential, nodeEntry{node: node})
				continue
			}

			inboundIDs, err := s.repo.NodeInboundIDs(ctx, node.ID, user.Protocol)
			if err != nil {
				return nil, err
			}
			// 3x-ui 节点维持原逻辑：没有该协议入站就跳过
			if len(inboundIDs) == 0 {
				continue
			}
			entry := nodeEntry{node: node, inboundIDs: inboundIDs}
			if isBearerNode(node) {
				concurrent = append(concurrent, entry)
			} else {
				sequential = append(sequential, entry)
			}
		}

		// 并发组（Bearer 模式，无状态）：PHP 用 array_chunk(subscription_concurrency) 分批，
		// 每批内所有节点的两条请求先全部发出去再统一收结果。
		//
		// 这里用同一套「分批 + 批内并发 + 按批序收集」：并发只影响耗时，不影响顺序 ——
		// 结果按 batch 内原顺序落位，与 PHP 的 foreach ($batch as $entry) 一致。
		for _, batch := range chunkEntries(concurrent, s.concurrency()) {
			nodeLinks := s.fetchBatchConcurrently(ctx, batch, user, plan, grants, strictMap, email, cfg, st, client, skipped)
			for _, perNode := range nodeLinks {
				links = appendUnique(links, perNode...)
			}
		}

		for _, entry := range sequential {
			nodeLinks, err := s.fetchNodeLinks(ctx, entry.node, entry.inboundIDs, user, plan, grants, strictMap, email, cfg, client, skipped)
			if err != nil {
				// 单节点取数失败照旧只跳过该节点（日志已在 fetchNodeLinks 里记），
				// 但本次渲染残缺 → 不能进缓存。
				st.markFailed()
				continue
			}
			links = appendUnique(links, nodeLinks...)
		}
	}

	// 第三方节点：只读本地缓存，不产生网络请求
	thirdParty, err := s.thirdPartyLinks(ctx, plan, cfg)
	if err != nil {
		// 第三方挂了不能毁掉本地订阅：PHP 侧 report() 后继续。
		thirdParty = nil
	}
	links = append(links, thirdParty...)

	return links, nil
}

// nodeEntry 是一个待取链的节点（xray 节点的 inboundIDs 为空）。
type nodeEntry struct {
	node       Node
	inboundIDs []int64
}

// concurrency 对应 concurrency()：config 缺省 10；<= 0 按 1 处理。
func (s *Service) concurrency() int {
	if s.Concurrency > 0 {
		return s.Concurrency
	}
	return 1
}

// chunkEntries 对应 PHP 的 array_chunk($items, $size)。
func chunkEntries(items []nodeEntry, size int) [][]nodeEntry {
	if size <= 0 {
		size = 1
	}
	var out [][]nodeEntry
	for start := 0; start < len(items); start += size {
		end := start + size
		if end > len(items) {
			end = len(items)
		}
		out = append(out, items[start:end])
	}
	return out
}

// fetchBatchConcurrently 对应 fetchNodeLinksConcurrently()：批内并发取链，按入参顺序返回。
//
// 单节点失败只丢该节点（PHP 侧 report 后 continue），不影响同批其它节点；
// 但仍要把本次渲染标记为残缺 —— 残缺结果不能进缓存。
func (s *Service) fetchBatchConcurrently(ctx context.Context, batch []nodeEntry, user *User, plan *Plan, grants *groupdispatch.Scope, strictMap map[int64]bool, email string, cfg *siteConfigReader, st *renderStats, client clientmatrix.Client, skipped *skipStats) [][]string {
	results := make([][]string, len(batch))
	var wg sync.WaitGroup

	for i, entry := range batch {
		i, entry := i, entry
		wg.Add(1)
		go func() {
			defer wg.Done()
			nodeLinks, err := s.fetchNodeLinks(ctx, entry.node, entry.inboundIDs, user, plan, grants, strictMap, email, cfg, client, skipped)
			if err != nil {
				results[i] = nil // 与单节点失败同口径：该节点不产出链接
				st.markFailed()
				return
			}
			results[i] = nodeLinks
		}()
	}
	wg.Wait()

	return results
}

// fetchNodeLinks 对应 fetchNodeLinks()（单节点）：单节点失败只记日志，不影响其它节点。
//
// 返回 error 表示该节点本次取数失败（含请求取消/超时）：链接不可信，调用方只丢该节点，
// 并把本次渲染标记为残缺。日志在这里统一记（带节点 id/名称），调用方不必重复打。
func (s *Service) fetchNodeLinks(ctx context.Context, node Node, inboundIDs []int64, user *User, plan *Plan, grants *groupdispatch.Scope, strictMap map[int64]bool, email string, cfg *siteConfigReader, client clientmatrix.Client, skipped *skipStats) ([]string, error) {
	var raw []string

	if node.IsXray() {
		uris, err := xraySubscriptionURIs(node, user, plan, grants, strictMap, ctx, s.repo, client, skipped)
		if err != nil {
			// 取入站失败不是「该节点没有入站」：必须留痕，否则用户看到订阅少节点却无从追查。
			s.logf("[sub] 节点 %d/%s 取入站失败%s: %v", node.ID, node.Name, contextErrHint(err), err)
			return nil, err
		}
		raw = uris
	} else {
		panelLinks, err := s.repo.PanelLinks(ctx, node, email)
		if err != nil {
			// 取链接失败不是「该节点没链接」，必须留痕：否则用户看到订阅少一个节点却无从追查。
			s.logf("[sub] 节点 %d/%s 取链接失败%s user=%d email=%s: %v",
				node.ID, node.Name, contextErrHint(err), user.ID, email, err)
			return nil, err
		}
		raw = filterNodeLinks(panelLinks)
		if len(raw) == 0 {
			// 节点在线、入站也配了，但该用户在 3x-ui 侧一个 client 都没有 —— 建号没跟上，
			// 这是「订阅里少节点」最常见的原因，留一条便于定位。
			s.logf("[sub] 节点 %d/%s 无任何链接 user=%d email=%s（3x-ui 上可能缺 client）", node.ID, node.Name, user.ID, email)
		}
	}

	return s.withMultiplierSuffix(node, raw, cfg), nil
}

// xraySubscriptionURIs 对应 XrayConfigService::subscriptionUris()。
//
// 读库失败**不能**等同于「该节点没有入站」：返回 error 由调用方留日志并标记本次渲染残缺
// （issue #141：一次请求取消就静默少十几个节点，而且残缺结果还会被缓存一个 TTL）。
//
// plan 非空且限了地区时，只输出「有效地区命中套餐地区」的入站（#入站级分组）：
// 有效地区 = COALESCE(入站地区, 节点地区)，与 planregion.InboundNodeFilter 同一口径。
// 节点没有任何命中入站 → 该节点一条链接都不产出（调用方已按 SQL 过滤掉整台，这里兜底）。
//
// client 非空时按入站的 client_targets 过滤（issue #152）：目标集合不含该客户端就跳过，
// 并计入 skipped。**空 client_targets = 公共组 = 三个客户端都发**，老数据不受影响。
func xraySubscriptionURIs(node Node, user *User, plan *Plan, grants *groupdispatch.Scope, strictMap map[int64]bool, ctx context.Context, repo Repository, client clientmatrix.Client, skipped *skipStats) ([]string, error) {
	host := phpTrim(node.Host)
	hostV6 := node.HostV6()
	// issue #88：只配了 host_v6、没配 host 的节点仍然可以有 v6 入口的链接，
	// 所以这里不再以 host 为空直接放弃，改为逐入站选地址。
	if user.UUID == "" {
		return nil, nil
	}
	if grants == nil {
		grants = groupdispatch.UnrestrictedScope()
	}

	inbounds, err := repo.XrayInbounds(ctx, node.ID)
	if err != nil {
		return nil, err
	}

	uris := make([]string, 0, len(inbounds))
	for _, inbound := range inbounds {
		if !groupdispatch.InboundVisible(grants, node.RegionID, node.ID, inbound.RegionID, strictMap, inbound.ID, node.DispatchMode == "full") {
			continue
		}
		// 下发客户端过滤：入站指定了目标、且不含当前格式对应的客户端 → 该客户端看不到这条。
		// 这一步放在地址解析之前：被排除的入站不该因为「地址解析失败」再记一次跳过。
		if !clientmatrix.Allows(inbound.ClientTargets, client) {
			skipped.add(clientmatrix.ReasonClientTarget)
			continue
		}
		// REALITY 的版本闸门（issue #152 §2.2 闸门 B）：sing-box 对内核 ≥26.9.8 的
		// REALITY 节点基本连不上（发不出 X25519MLKEM768 key share），与其下发一条
		// 连不上的节点，不如按「能力缺口」跳过并如实计数。
		// 老内核（<26.9.8）三家都能连，这里不拦。
		if v := clientmatrix.RealityVerdict(client, node.XrayVersion()); !v.Supported && inboundSecurityIsReality(inbound) {
			skipped.add(v.Reason)
			continue
		}
		// 用户全协议通用：节点上启用的每个入站都出一条链接，不按 users.protocol 过滤。
		inboundHost := strings.TrimSpace(inbound.ClientHost)
		if inboundHost == "" {
			var ok bool
			inboundHost, ok = subscriptionHostFor(host, hostV6, inbound.Listen)
			if !ok {
				// 两个地址都空 / v6 入站但只有 v4 地址：跳过，绝不产出 "host:port" 残缺链接。
				continue
			}
		}
		uris = append(uris, XrayInboundURI(node, inbound, user, inboundHost))
	}
	// PHP 侧 XrayDriver::getClientLinks 返回后还要过一遍 sanitizeLinks（过滤空串、去重）。
	return sanitizeLinks(uris), nil
}

// inboundSecurityIsReality 判断入站的安全层是不是 REALITY（读 streamSettings.security）。
//
// 解析失败按 false 处理：一条坏配置不该被当成 REALITY 而额外跳过。
func inboundSecurityIsReality(inbound XrayInbound) bool {
	stream := decodeJSONAny(inbound.StreamSettings)
	return phpString(jsonField(stream, "security")) == "reality"
}

// ClientForFormat 把订阅格式映射成客户端名（issue #152 的矩阵行）。
//
// 三种格式与三个客户端一一对应：base64 给 Xray 裸内核，clash 给 mihomo，singbox 给 sing-box。
// 这个映射是全链路唯一的：入站 client_targets、订阅过滤、跳过统计都用它。
func ClientForFormat(format Format) clientmatrix.Client {
	switch format {
	case FormatClash:
		return clientmatrix.Clash
	case FormatSingbox:
		return clientmatrix.SingBox
	default:
		return clientmatrix.Xray
	}
}

// effectiveRegion 是入站的有效地区：入站自己的归属优先，否则跟随节点。
// 返回 nil 表示「不属于任何地区」—— 这种入站永远不受套餐地区限制（老数据行为）。
//
//nolint:unused // 待产品决策：套餐地区限制目前整条链没有接线（见 inboundRegionAllowed 注释）
func effectiveRegion(inbound XrayInbound, node Node) *int64 {
	if inbound.RegionID != nil {
		return inbound.RegionID
	}
	return node.RegionID
}

// inboundRegionAllowed 判断该入站是否允许出现在订阅里（#入站级分组）。
//
// ⚠️ 当前未接线（待产品决策）：订阅路径已改用 internal/groupdispatch 的组级下发模型
// （见 SubscribableNodes 注释「取代了旧的 nodes.dispatch_mode + planregion 地区过滤」），
// 而管理端仍能配 plans.region_ids —— 于是「套餐地区限制」成了空壳：能配、不生效。
// 三种收法：① 在订阅里接回本函数；② 连管理端一起删掉；③ 管理端标注「已由地区分组接管」。
//
//   - 套餐不限地区 / 用户没套餐（plan 为 nil 或 RegionRestricted=false）→ 全部允许；
//   - 限了地区 → 有效地区为 NULL（未归属）或命中套餐地区才允许。
//
// 与 planregion.InboundNodeFilter 的 SQL 分支一一对应：SQL 负责把「一个命中入站都没有」
// 的节点整台筛掉，这里负责把同节点上「没命中的入站」逐条筛掉。
//
//nolint:unused // 见上，待产品决策
func inboundRegionAllowed(inbound XrayInbound, node Node, plan *Plan) bool {
	if plan == nil || !plan.RegionRestricted {
		return true
	}
	region := effectiveRegion(inbound, node)
	if region == nil {
		// 严格模式：未归组的入站同样不发 —— 与 planregion.InboundNodeFilter 的 SQL
		// 分支同口径。缺了这行就会出现「节点被 SQL 筛掉、同机未归组入站照样输出」。
		return !plan.RegionStrict
	}
	for _, id := range plan.RegionIDs {
		if id == *region {
			return true
		}
	}
	return false
}

// isBearerNode 对应 canFetchConcurrently()：3x-ui 节点 + api_key 非空（Bearer 无状态）。
func isBearerNode(node Node) bool { return !node.IsXray() && node.APIKey != "" }

// clientEmail 对应 User::clientEmail()。
func clientEmail(userID int64) string { return "ch_user_" + itoa(userID) }

// appendUnique 按 PHP 的 in_array($x, $arr, true) 去重后追加。
func appendUnique(dst []string, items ...string) []string {
	for _, item := range items {
		dup := false
		for _, existing := range dst {
			if existing == item {
				dup = true
				break
			}
		}
		if !dup {
			dst = append(dst, item)
		}
	}
	return dst
}

// sanitizeLinks 对应 sanitizeLinks()：过滤空串、去重。
func sanitizeLinks(raw []string) []string {
	out := make([]string, 0, len(raw))
	for _, link := range raw {
		if link != "" {
			out = appendUnique(out, link)
		}
	}
	return out
}

// filterNodeLinks 过滤空串并去重。
//
// 曾经按「入站端口」二次过滤（对应 PHP 的 filterNodeLinks），但 3x-ui 的
// /panel/api/clients/links/<email> 返回的链接本来就只属于该 client 的入站，
// 而 hy2/hysteria2 链接的端口位置与 vless 不同，按端口匹配会把它们整条丢掉
// （线上实测：hy2 入站已有 105 个 client，订阅里却一条 hy2 链接都没有）。
func filterNodeLinks(raw []string) []string {
	out := make([]string, 0, len(raw))
	for _, link := range raw {
		if link == "" {
			continue
		}
		out = appendUnique(out, link)
	}
	return out
}

// PanelInbound 是 3x-ui listInbounds() 的最小投影（id + port）。
type PanelInbound struct {
	ID   int64
	Port int64
}

// multiplierSuffix 对应 SubscriptionService::multiplierSuffix()：`-1.25x` / `-2x`。
//
// 两位小数：nodes.traffic_multiplier 是 decimal(6,2)，计费值最多两位 ——
// 用 1 位会把 1.25 显示成 1.3x、0.85 显示成 0.9x，展示与计费分叉。
func multiplierSuffix(multiplier float64) string {
	s := numberFormat2(multiplier)
	s = strings.TrimRight(s, "0")
	s = strings.TrimRight(s, ".")
	return "-" + s + "x"
}

// withMultiplierSuffix 对应 withMultiplierSuffix()：开关开着时在链接 #fragment 末尾追加倍率。
func (s *Service) withMultiplierSuffix(node Node, links []string, cfg *siteConfigReader) []string {
	flag := cfg.get("show_node_multiplier", "")
	if flag != "1" && flag != "true" && flag != "on" {
		return links
	}

	suffix := multiplierSuffix(s.effectiveMultiplier(node, cfg))

	out := make([]string, 0, len(links))
	for _, link := range links {
		if link == "" {
			out = append(out, link)
			continue
		}
		out = append(out, appendMultiplierToName(link, suffix))
	}
	return out
}

// effectiveMultiplier 对应 TrafficSyncService::multiplierFor()：
// 节点 traffic_multiplier 为 NULL → 继承 site_configs.default_node_multiplier（缺省 1.0）。
func (s *Service) effectiveMultiplier(node Node, cfg *siteConfigReader) float64 {
	if node.TrafficMultiplier != nil {
		return *node.TrafficMultiplier
	}
	stored := cfg.get("default_node_multiplier", "")
	if stored == "" {
		return 1.0
	}
	return mustParseFloat(stored)
}

// appendMultiplierToName 对应 appendMultiplierToName()：把后缀挂到 #fragment 末尾。
//
// 后缀追加在名称处理链的最末端：先摘掉旧后缀，名字（用户 ID 清理 / 正则改名 /
// 旗帜重建）全部处理完后再放回 —— 不管用户 ID 显不显示、旗帜开不开，倍率永远排最后。
func appendMultiplierToName(link, suffix string) string {
	hashPos := strings.LastIndex(link, "#")
	if hashPos < 0 {
		return link
	}

	name := urldecode(link[hashPos+1:])
	// 防重复追加：上次订阅已带后缀的名称先摘掉
	name = multiplierSuffixPattern.ReplaceAllString(name, "")

	if phpTrim(name) == "" {
		return link
	}

	return link[:hashPos] + "#" + urlencode(name+suffix)
}

// processNodeName 统一节点名称处理：用户 ID 清理 → 正则重命名 → 旗帜。
// 倍率后缀（-2.0x）先摘下来，全部处理完后再放回名称末尾。
func (s *Service) processNodeName(name string, regionCounters map[string]int, cfg *siteConfigReader) string {
	multSuffix := ""
	if loc := multiplierSuffixPattern.FindStringSubmatchIndex(name); loc != nil {
		multSuffix = name[loc[0]:loc[1]]
		name = name[:loc[0]] + name[loc[1]:]
	}

	if cfg.get("sub_show_userid", "0") != "1" {
		name = stripUserIDFromName(name)
	}

	name = s.renameNode(name, cfg)

	if cfg.get("sub_show_flag", "0") == "1" {
		name = addFlagToName(name, regionCounters)
	}

	return name + multSuffix
}

// stripUserIDFromName 对应 stripUserIdFromName()：清理 ch_user_N 与残留分隔符。
func stripUserIDFromName(name string) string {
	name = userIDPattern.ReplaceAllString(name, "")
	name = emptyBracketPattern.ReplaceAllString(name, "")
	name = multiSpacePattern.ReplaceAllString(name, " ")
	name = multiDashPattern.ReplaceAllString(name, "-")
	name = edgeSeparatorPattern.ReplaceAllString(name, "")
	return name
}

// renameNode 对应 renameNode()：高级开关（sub_rename_enabled）开着时才走正则改名。
func (s *Service) renameNode(name string, cfg *siteConfigReader) string {
	if cfg.get("sub_rename_enabled", "0") != "1" {
		return name
	}

	regex := cfg.get("sub_rename_regex", "")
	replacement := cfg.get("sub_rename_replacement", "")
	if regex == "" || replacement == "" {
		return name
	}

	pat, err := compilePHPRegex(regex)
	if err != nil {
		// 正则表达式错误，返回原名称
		return name
	}
	return phpPregReplaceAll(pat, replacement, name)
}

// addFlagToName 对应 addFlagToName()：识别地区 → 「旗帜 + 地区 + 两位编号」。
func addFlagToName(name string, regionCounters map[string]int) string {
	// 检查名称是否已经有旗帜，如果有则移除后再处理
	name = stripFlagEmoji(name)

	code := regionCode(name)
	if code == "" {
		return name
	}

	regionCounters[code]++
	number := fmt.Sprintf("%02d", regionCounters[code])

	return regionFlag(code) + " " + code + number
}

// applyNameToLink 对应 applyNameToLink()：只改 #fragment，链接其余部分原样保留。
func (s *Service) applyNameToLink(link string, regionCounters map[string]int, cfg *siteConfigReader) string {
	hashPos := strings.LastIndex(link, "#")
	if hashPos < 0 {
		return link
	}
	rawName := urldecode(link[hashPos+1:])
	newName := s.processNodeName(rawName, regionCounters, cfg)
	return link[:hashPos] + "#" + urlencode(newName)
}

// generateBase64 对应 generateBase64()：信息条目在前，节点链接在后，\n 连接后整体 base64。
func (s *Service) generateBase64(user *User, plan *Plan, links []string, cfg *siteConfigReader) string {
	regionCounters := map[string]int{}
	outLinks := make([]string, 0, len(links)+3)

	outLinks = append(outLinks, s.createInfoLinks(user, plan, cfg)...)

	for _, link := range links {
		outLinks = append(outLinks, s.applyNameToLink(link, regionCounters, cfg))
	}

	return b64encode([]byte(strings.Join(outLinks, "\n")))
}

// customInfoLines 对应 customInfoLines()：自定义显示文本行（空行忽略）。
func customInfoLines(cfg *siteConfigReader) []string {
	if cfg.get("sub_custom_info_enabled", "0") != "1" {
		return nil
	}
	text := cfg.get("sub_custom_info_text", "")
	lines := lineSplitPattern.Split(text, -1)
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = phpTrim(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

// infoState 是三个信息条目开关的公共判定（三种格式共用同一口径）。
type infoState struct {
	showExpire  bool
	showTraffic bool
	showReset   bool
	customLines []string
}

func newInfoState(user *User, plan *Plan, cfg *siteConfigReader) infoState {
	return infoState{
		showExpire:  cfg.get("sub_show_expire", "0") == "1",
		showTraffic: cfg.get("sub_show_traffic", "0") == "1",
		// 只有周期套餐且月数 > 1 才显示重置时间
		showReset:   plan.IsPeriod() && plan.Months > 1,
		customLines: customInfoLines(cfg),
	}
}

// expireText 返回「到期」条目里的日期文本：无到期时间显示「永久」。
func expireText(user *User) string {
	if user.ExpiredAt == nil {
		return "永久"
	}
	ts := user.ExpiredAt.Unix()
	if ts <= 0 {
		return "永久"
	}
	return phpDate(ts)
}

// resetDaysText 返回「重置: N天后」里的 N。
func resetDaysText(user *User, now time.Time) string {
	if user.NextTrafficResetAt == nil {
		return "0"
	}
	ts := user.NextTrafficResetAt.Unix()
	if ts <= 0 {
		return "0"
	}
	return ceilDays(ts, now.Unix())
}

// createInfoLinks 对应 createInfoLinks()：Base64 格式的信息条目（ss:// URI）。
func (s *Service) createInfoLinks(user *User, plan *Plan, cfg *siteConfigReader) []string {
	st := newInfoState(user, plan, cfg)
	userInfo := b64encode([]byte("aes-256-gcm:info"))

	links := make([]string, 0, 3+len(st.customLines))
	appendLink := func(name string) { links = append(links, "ss://"+userInfo+"@127.0.0.1:1#"+urlencode(name)) }

	if st.showExpire {
		appendLink("到期: " + expireText(user))
	}
	if st.showTraffic && plan.IsPeriod() {
		appendLink("当月: " + formatBytes(user.MonthlyTrafficUsed) + " / " + formatBytes(user.MonthlyTrafficLim))
	}
	if st.showReset {
		appendLink("重置: " + resetDaysText(user, s.now()) + "天后")
	}
	for _, line := range st.customLines {
		appendLink(line)
	}
	return links
}

// createInfoProxies 对应 createInfoProxies()：Clash 格式的信息节点（ss 代理，udp=false）。
func (s *Service) createInfoProxies(user *User, plan *Plan, cfg *siteConfigReader) []phpMap {
	st := newInfoState(user, plan, cfg)

	proxies := make([]phpMap, 0, 3+len(st.customLines))
	appendProxy := func(name string) {
		proxies = append(proxies, obj(
			"name", name,
			"type", "ss",
			"server", "127.0.0.1",
			"port", jsonNumber("1"),
			"cipher", "aes-256-gcm",
			"password", "info",
			"udp", false,
		))
	}

	if st.showExpire {
		appendProxy("到期: " + expireText(user))
	}
	if st.showTraffic && plan.IsPeriod() {
		appendProxy("当月: " + formatBytes(user.MonthlyTrafficUsed) + " / " + formatBytes(user.MonthlyTrafficLim))
	}
	if st.showReset {
		appendProxy("重置: " + resetDaysText(user, s.now()) + "天后")
	}
	for _, line := range st.customLines {
		appendProxy(line)
	}
	return proxies
}

// createInfoOutbounds 对应 createInfoOutbounds()：Sing-box 格式的信息出站。
func (s *Service) createInfoOutbounds(user *User, plan *Plan, cfg *siteConfigReader) []phpMap {
	st := newInfoState(user, plan, cfg)

	outbounds := make([]phpMap, 0, 3+len(st.customLines))
	appendOutbound := func(tag string) {
		outbounds = append(outbounds, obj(
			"type", "shadowsocks",
			"tag", tag,
			"server", "127.0.0.1",
			"server_port", jsonNumber("1"),
			"method", "aes-256-gcm",
			"password", "info",
		))
	}

	if st.showExpire {
		appendOutbound("到期: " + expireText(user))
	}
	if st.showTraffic && plan.IsPeriod() {
		appendOutbound("当月: " + formatBytes(user.MonthlyTrafficUsed) + " / " + formatBytes(user.MonthlyTrafficLim))
	}
	if st.showReset {
		appendOutbound("重置: " + resetDaysText(user, s.now()) + "天后")
	}
	for _, line := range st.customLines {
		appendOutbound(line)
	}
	return outbounds
}

// cleanSni 对应 cleanSni()：剥掉 `host:443` 形式的端口（纯 IPv6 多冒号不动）。
func cleanSni(sni string) string {
	last := strings.LastIndex(sni, ":")
	if last < 0 {
		return sni
	}
	if strings.Index(sni, ":") != last || last == 0 {
		return sni
	}
	if !isAllDigitsASCII(sni[last+1:]) {
		return sni
	}
	return sni[:last]
}
