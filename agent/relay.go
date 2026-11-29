package main

// 中转转发器（单跳）：入口机监听端口 → 落地地址。
//
// 为什么自己写而不是引 gost：
//   - 只用标准库，agent 二进制不膨胀，交叉编译不变慢；
//   - 面板侧的三层模型（线路/规则/入口端口）只要求「端口对端口」，
//     加密隧道（tls/ws/mtls）是第二阶段的事，接 gost 时可以只替换这一层；
//   - 不引入 GPLv3 代码，将来换引擎不受约束。
//
// 设计要点：
//   - 差量应用：面板每次下发全量规则，这里比对后只重启真正变化的那几条，
//     改一条规则不会把其它线路的连接全断掉；
//   - TCP 与 UDP 都支持：UDP 用固定后端地址的会话映射（每条客户端地址一个
//     goroutine，空闲 60s 回收）；
//   - 流量按 forward id 统计上下行，面板轮询 relay_status 取走；
//   - 限连接：总连接数与单 IP 连接数分开计（0 = 不限），超限直接拒绝，
//     不做排队 —— 排队只会把限流问题变成内存问题。

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	relayUDPIdle       = 60 * time.Second
	relayDialTimeout   = 10 * time.Second
	relayCopyBufferLen = 32 * 1024
)

// RelayRule 是面板下发的一条转发规则（一条规则可能对应多个入口端口，
// 面板侧拆成多条下发，这里只认「一个端口一条」）。
type RelayRule struct {
	ForwardID uint64 `json:"forward_id"`
	Name      string `json:"name"`
	ListenIP  string `json:"listen_ip"` // 空 = 0.0.0.0
	Port      int    `json:"port"`
	Target    string `json:"target"` // host:port
	MaxConn   int    `json:"max_conn"`
	IPMaxConn int    `json:"ip_max_conn"`
	// ProxyProtocolSend 在握手前给后端发一行 PROXY 头（真实 IP 透传）。
	ProxyProtocolSend bool `json:"proxy_protocol_send"`
}

// relayStat 是一条规则的累计流量（面板按字节取走）。
type relayStat struct {
	// In 是「客户端 → 落地」（下行），Out 是「落地 → 客户端」（上行）。
	// 口径与面板 relay_forwards.in_flow / out_flow 一致。
	In  atomic.Int64
	Out atomic.Int64
}

// relayStatus 是 relay_status 的结果，面板据此更新流量与在线连接数。
type relayStatus struct {
	Rules []RelayRuleStatus `json:"rules"`
}

// RelayRuleStatus 是单条规则的运行态。
type RelayRuleStatus struct {
	ForwardID uint64 `json:"forward_id"`
	Key       string `json:"key"` // listenIP:port
	Target    string `json:"target"`
	Active    int    `json:"active"`
	In        int64  `json:"in"`
	Out       int64  `json:"out"`
	Error     string `json:"error,omitempty"`
}

// relayManager 管理本机全部转发，进程内单例。
type relayManager struct {
	mu    sync.Mutex
	rules map[string]*relayRuntime // key = listenIP:port
	stats map[uint64]*relayStat    // forwardID → 累计流量
}

type relayRuntime struct {
	rule     RelayRule
	key      string
	listener net.Listener
	udpConn  *net.UDPConn
	done     chan struct{}
	active   atomic.Int64
	// perIP 记录单 IP 当前连接数，仅 TCP 用（UDP 无连接概念）。
	perIPMu sync.Mutex
	perIP   map[string]int
	err     error
}

var relayInstance = &relayManager{
	rules: map[string]*relayRuntime{},
	stats: map[uint64]*relayStat{},
}

func (m *relayManager) statFor(id uint64) *relayStat {
	if s, ok := m.stats[id]; ok {
		return s
	}
	s := &relayStat{}
	m.stats[id] = s
	return s
}

// Apply 差量应用一批规则：新增的起、消失的停、目标/限制变化的重启。
//
// 返回实际生效的规则数与错误列表（单条规则起不来不影响其它规则）。
func (m *relayManager) Apply(rules []RelayRule) (int, []string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	want := make(map[string]RelayRule, len(rules))
	for _, r := range rules {
		if r.Port <= 0 || r.Port > 65535 {
			continue
		}
		if _, _, err := net.SplitHostPort(r.Target); err != nil {
			continue
		}
		want[relayKey(r.ListenIP, r.Port)] = r
	}

	var errs []string
	// 停掉多余的
	for key, rt := range m.rules {
		if _, keep := want[key]; keep {
			continue
		}
		rt.close()
		delete(m.rules, key)
	}
	// 起新的 / 重启变化的
	for key, rule := range want {
		if cur, ok := m.rules[key]; ok {
			if cur.sameShape(rule) {
				// 只更新限制值，不断连接
				cur.rule.MaxConn = rule.MaxConn
				cur.rule.IPMaxConn = rule.IPMaxConn
				cur.rule.ProxyProtocolSend = rule.ProxyProtocolSend
				continue
			}
			cur.close()
			delete(m.rules, key)
		}
		rt, err := newRelayRuntime(rule)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", key, err))
			continue
		}
		m.rules[key] = rt
		m.statFor(rule.ForwardID)
	}
	return len(m.rules), errs
}

// StopAll 停掉全部转发（升级前调用，避免端口被占）。
//
// 注意：它**不**锁定管理器 —— 之后 Apply 仍然能重新起规则。升级流程是
// 「StopAll → 换二进制 → 重启」，锁死会让重启后的第一次下发直接失败。
func (m *relayManager) StopAll() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for key, rt := range m.rules {
		rt.close()
		delete(m.rules, key)
		n++
	}
	return n
}

// Status 返回当前运行态 + 累计流量。
func (m *relayManager) Status() relayStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := relayStatus{Rules: make([]RelayRuleStatus, 0, len(m.rules))}
	for _, rt := range m.rules {
		st := m.statFor(rt.rule.ForwardID)
		s := RelayRuleStatus{
			ForwardID: rt.rule.ForwardID,
			Key:       rt.key,
			Target:    rt.rule.Target,
			Active:    int(rt.active.Load()),
			In:        st.In.Load(),
			Out:       st.Out.Load(),
		}
		if rt.err != nil {
			s.Error = rt.err.Error()
		}
		out.Rules = append(out.Rules, s)
	}
	return out
}

// ResetFlow 清零某条规则（或全部，id=0）的累计流量，面板记账后调用。
func (m *relayManager) ResetFlow(id uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id == 0 {
		m.stats = map[uint64]*relayStat{}
		return
	}
	if s, ok := m.stats[id]; ok {
		s.In.Store(0)
		s.Out.Store(0)
	}
}

func relayKey(ip string, port int) string {
	if ip == "" {
		ip = "0.0.0.0"
	}
	return net.JoinHostPort(ip, strconv.Itoa(port))
}

func (rt *relayRuntime) sameShape(r RelayRule) bool {
	return rt.rule.Target == r.Target &&
		rt.rule.ListenIP == r.ListenIP &&
		rt.rule.Port == r.Port &&
		rt.rule.ForwardID == r.ForwardID
}

func (rt *relayRuntime) close() {
	select {
	case <-rt.done:
		return
	default:
	}
	close(rt.done)
	if rt.listener != nil {
		rt.listener.Close()
	}
	if rt.udpConn != nil {
		rt.udpConn.Close()
	}
}

// newRelayRuntime 按目标地址形态决定起 TCP 还是 UDP 监听。
//
// 面板的规则不带协议字段（FLYX 也是复用一个入口），这里用一条约定：
// Target 写 "udp://host:port" 走 UDP，其它一律 TCP。这样不引入新字段就能
// 表达两种转发，前端只需要在落地地址前面加前缀。
func newRelayRuntime(rule RelayRule) (*relayRuntime, error) {
	rt := &relayRuntime{rule: rule, key: relayKey(rule.ListenIP, rule.Port), done: make(chan struct{}), perIP: map[string]int{}}

	target := rule.Target
	isUDP := false
	if len(target) > 6 && target[:6] == "udp://" {
		isUDP = true
		target = target[6:]
		rt.rule.Target = target
	}

	if isUDP {
		addr, err := net.ResolveUDPAddr("udp", rt.key)
		if err != nil {
			return nil, err
		}
		conn, err := net.ListenUDP("udp", addr)
		if err != nil {
			return nil, err
		}
		rt.udpConn = conn
		go rt.serveUDP(target)
		return rt, nil
	}

	ln, err := net.Listen("tcp", rt.key)
	if err != nil {
		return nil, err
	}
	rt.listener = ln
	go rt.serveTCP()
	return rt, nil
}

func (rt *relayRuntime) serveTCP() {
	for {
		conn, err := rt.listener.Accept()
		if err != nil {
			select {
			case <-rt.done:
				return
			default:
				rt.err = err
				log.Printf("relay %s accept: %v", rt.key, err)
				return
			}
		}
		if !rt.admit(conn.RemoteAddr()) {
			conn.Close()
			continue
		}
		go rt.handleTCP(conn)
	}
}

// admit 做连接数准入；拒绝时立即减回去。
func (rt *relayRuntime) admit(addr net.Addr) bool {
	if rt.rule.MaxConn > 0 && int(rt.active.Load()) >= rt.rule.MaxConn {
		return false
	}
	host := ""
	if addr != nil {
		host, _, _ = net.SplitHostPort(addr.String())
	}
	rt.perIPMu.Lock()
	if rt.rule.IPMaxConn > 0 && rt.perIP[host] >= rt.rule.IPMaxConn {
		rt.perIPMu.Unlock()
		return false
	}
	rt.perIP[host]++
	rt.perIPMu.Unlock()
	rt.active.Add(1)
	return true
}

func (rt *relayRuntime) release(addr net.Addr) {
	host := ""
	if addr != nil {
		host, _, _ = net.SplitHostPort(addr.String())
	}
	rt.perIPMu.Lock()
	if rt.perIP[host] > 0 {
		rt.perIP[host]--
		if rt.perIP[host] == 0 {
			delete(rt.perIP, host)
		}
	}
	rt.perIPMu.Unlock()
	rt.active.Add(-1)
}

func (rt *relayRuntime) handleTCP(client net.Conn) {
	defer func() {
		rt.release(client.RemoteAddr())
		client.Close()
	}()

	upstream, err := net.DialTimeout("tcp", rt.rule.Target, relayDialTimeout)
	if err != nil {
		return
	}
	defer upstream.Close()

	if rt.rule.ProxyProtocolSend {
		if _, err := upstream.Write(proxyHeader(client.RemoteAddr(), upstream.RemoteAddr())); err != nil {
			return
		}
	}

	st := relayInstance.statFor(rt.rule.ForwardID)
	// 双向 copy：client→upstream 记 In，upstream→client 记 Out。
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		n, _ := io.Copy(upstream, client)
		st.In.Add(n)
		closeWrite(upstream)
	}()
	go func() {
		defer wg.Done()
		n, _ := io.Copy(client, upstream)
		st.Out.Add(n)
		closeWrite(client)
	}()
	wg.Wait()
}

// closeWrite 尽量半关，让对端读完剩余数据（非 TCP 连接忽略）。
func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
		return
	}
	c.Close()
}

// serveUDP 为每个客户端地址维持一个到后端的会话，空闲 60s 回收。
func (rt *relayRuntime) serveUDP(target string) {
	type session struct {
		conn     *net.UDPConn
		lastSeen atomic.Int64
	}
	var mu sync.Mutex
	sessions := map[string]*session{}

	buf := make([]byte, 64*1024)
	st := relayInstance.statFor(rt.rule.ForwardID)

	// 回收循环
	go func() {
		t := time.NewTicker(relayUDPIdle / 2)
		defer t.Stop()
		for {
			select {
			case <-rt.done:
				return
			case <-t.C:
				now := time.Now().Unix()
				mu.Lock()
				for k, s := range sessions {
					if now-s.lastSeen.Load() > int64(relayUDPIdle/time.Second) {
						s.conn.Close()
						delete(sessions, k)
					}
				}
				mu.Unlock()
			}
		}
	}()

	for {
		n, clientAddr, err := rt.udpConn.ReadFromUDP(buf)
		if err != nil {
			select {
			case <-rt.done:
				return
			default:
				rt.err = err
				return
			}
		}
		key := clientAddr.String()
		mu.Lock()
		s, ok := sessions[key]
		if !ok {
			raddr, err := net.ResolveUDPAddr("udp", target)
			if err != nil {
				mu.Unlock()
				continue
			}
			conn, err := net.DialUDP("udp", nil, raddr)
			if err != nil {
				mu.Unlock()
				continue
			}
			rt.active.Add(1)
			s = &session{conn: conn}
			sessions[key] = s
			// 后端回包直接写给客户端
			go func(c *net.UDPConn, ca *net.UDPAddr) {
				rb := make([]byte, 64*1024)
				for {
					rn, rerr := c.Read(rb)
					if rerr != nil {
						return
					}
					st.Out.Add(int64(rn))
					if _, werr := rt.udpConn.WriteToUDP(rb[:rn], ca); werr != nil {
						return
					}
				}
			}(conn, clientAddr)
		}
		s.lastSeen.Store(time.Now().Unix())
		mu.Unlock()

		if _, werr := s.conn.Write(buf[:n]); werr == nil {
			st.In.Add(int64(n))
		}
	}
}

// proxyHeader 生成 PROXY protocol v1 头（仅 TCP over IPv4/IPv6）。
func proxyHeader(src, dst net.Addr) []byte {
	fam := "TCP4"
	sa, sok := src.(*net.TCPAddr)
	da, dok := dst.(*net.TCPAddr)
	if !sok || !dok {
		return nil
	}
	if sa.IP.To4() == nil || da.IP.To4() == nil {
		fam = "TCP6"
	}
	return []byte(fmt.Sprintf("PROXY %s %s %s %d %d\r\n", fam, sa.IP.String(), da.IP.String(), sa.Port, da.Port))
}

// ---- 面板指令入口 ----

// relayApplyPayload 是 relay_apply 的参数。
type relayApplyPayload struct {
	Rules []RelayRule `json:"rules"`
}

// relayStatusPayload 是 relay_status 的参数（reset_flow=true 顺带清零）。
type relayStatusPayload struct {
	ResetFlow bool `json:"reset_flow"`
}

func runRelayApply(_ Paths, cmd Command) AckResult {
	var p relayApplyPayload
	if len(cmd.Payload) > 0 {
		if err := json.Unmarshal(cmd.Payload, &p); err != nil {
			return AckResult{Success: false, Output: "参数解析失败: " + err.Error()}
		}
	}
	n, errs := relayInstance.Apply(p.Rules)
	if len(errs) > 0 {
		return AckResult{Success: true, Output: fmt.Sprintf("已应用 %d 条转发，%d 条失败: %v", n, len(errs), errs)}
	}
	return AckResult{Success: true, Output: fmt.Sprintf("已应用 %d 条转发", n)}
}

func runRelayStatus(_ Paths, cmd Command) AckResult {
	var p relayStatusPayload
	if len(cmd.Payload) > 0 {
		_ = json.Unmarshal(cmd.Payload, &p)
	}
	st := relayInstance.Status()
	body, _ := json.Marshal(st)
	if p.ResetFlow {
		relayInstance.ResetFlow(0)
	}
	return AckResult{Success: true, Output: string(body)}
}

func runRelayStop(_ Paths, _ Command) AckResult {
	n := relayInstance.StopAll()
	return AckResult{Success: true, Output: fmt.Sprintf("已停止 %d 条转发", n)}
}
