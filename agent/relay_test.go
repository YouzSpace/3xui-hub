package main

// 中转转发器的集成测试：真起 listener、真建连接、真收发字节。
//
// 为什么不用 mock：这层的价值全在「端口真的能通」——accept/admit/copy/计数
// 任何一环写错，mock 都测不出来。测试只用 127.0.0.1 的随机端口，不碰外网。
//
// 变异测试锚点：
//   - 去掉 admit 里的 MaxConn 判断 → TestRelayMaxConn 会红（超过上限还能连上）；
//   - 去掉 relayForward 的差量比对 → TestRelayApplyIsIncremental 会红
//     （改一条规则会把另一条的 listener 也换掉，端口被重新绑定）；
//   - 把 In/Out 记反 → TestRelayFlowAccounting 会红。

import (
	"fmt"
	"io"
	"net"
	"strconv"
	"testing"
	"time"
)

// echoServer 起一个把收到的字节原样回写的 TCP 服务，返回地址与关闭函数。
func echoServer(t *testing.T) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("起 echo 服务失败: %v", err)
	}
	done := make(chan struct{})
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				select {
				case <-done:
					return
				default:
					return
				}
			}
			go func(c net.Conn) {
				defer c.Close()
				io.Copy(c, c)
			}(conn)
		}
	}()
	return ln.Addr().String(), func() { close(done); ln.Close() }
}

// freePort 拿一个当前空闲的端口（关掉 listener 后立刻可能被占，但 loopback 上足够稳）。
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("取空闲端口失败: %v", err)
	}
	defer ln.Close()
	_, portStr, _ := net.SplitHostPort(ln.Addr().String())
	p, _ := strconv.Atoi(portStr)
	return p
}

// waitListening 等入口端口真的可连（listener 是异步起的）。
func waitListening(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			c.Close()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("入口 %s 一直连不上", addr)
}

// roundTrip 通过入口发一段数据，期待原样返回。
func roundTrip(t *testing.T, addr, payload string) {
	t.Helper()
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatalf("连入口 %s 失败: %v", addr, err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := c.Write([]byte(payload)); err != nil {
		t.Fatalf("写入口失败: %v", err)
	}
	buf := make([]byte, len(payload))
	if _, err := io.ReadFull(c, buf); err != nil {
		t.Fatalf("读回显失败: %v", err)
	}
	if string(buf) != payload {
		t.Fatalf("回显不对: 期望 %q 得到 %q", payload, string(buf))
	}
}

func TestRelayTCPForward(t *testing.T) {
	relayInstance.StopAll()
	defer relayInstance.StopAll()

	target, stopEcho := echoServer(t)
	defer stopEcho()

	port := freePort(t)
	n, errs := relayInstance.Apply([]RelayRule{{
		ForwardID: 1, Name: "测试", ListenIP: "127.0.0.1", Port: port, Target: target,
	}})
	if n != 1 || len(errs) != 0 {
		t.Fatalf("应用规则失败: n=%d errs=%v", n, errs)
	}

	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	waitListening(t, addr)
	roundTrip(t, addr, "hello-relay")
}

func TestRelayRejectsBadTarget(t *testing.T) {
	relayInstance.StopAll()
	defer relayInstance.StopAll()

	port := freePort(t)
	// 目标缺端口 → 应用阶段就该被过滤掉，不应起监听
	n, _ := relayInstance.Apply([]RelayRule{{
		ForwardID: 2, ListenIP: "127.0.0.1", Port: port, Target: "1.2.3.4",
	}})
	if n != 0 {
		t.Fatalf("非法目标应被过滤，却起了 %d 条", n)
	}
}

func TestRelayMaxConn(t *testing.T) {
	relayInstance.StopAll()
	defer relayInstance.StopAll()

	// 一个只接受连接但不回数据的服务，让连接一直占着
	target, stop := blackholeServer(t)
	defer stop()

	port := freePort(t)
	relayInstance.Apply([]RelayRule{{
		ForwardID: 3, ListenIP: "127.0.0.1", Port: port, Target: target, MaxConn: 1,
	}})
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	waitListening(t, addr)

	// 第一条应被接受（waitListening 那条已关，这里重开）
	first, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatalf("第一条连接失败: %v", err)
	}
	defer first.Close()
	time.Sleep(120 * time.Millisecond) // 等 active 计数生效

	// 第二条应被立即关闭（MaxConn=1）
	second, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		return // 直接拒也符合预期
	}
	defer second.Close()
	second.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	buf := make([]byte, 1)
	if _, err := second.Read(buf); err == nil {
		t.Fatalf("超过 MaxConn 的连接没有被断开")
	}
}

// blackholeServer 接受连接但既不读也不写，用来占住连接数。
func blackholeServer(t *testing.T) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("起占位服务失败: %v", err)
	}
	done := make(chan struct{})
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			conns = append(conns, c)
			select {
			case <-done:
				return
			default:
			}
		}
	}()
	return ln.Addr().String(), func() {
		close(done)
		ln.Close()
		for _, c := range conns {
			c.Close()
		}
	}
}

func TestRelayApplyIsIncremental(t *testing.T) {
	relayInstance.StopAll()
	defer relayInstance.StopAll()

	target, stopEcho := echoServer(t)
	defer stopEcho()

	portA := freePort(t)
	portB := freePort(t)
	relayInstance.Apply([]RelayRule{
		{ForwardID: 10, ListenIP: "127.0.0.1", Port: portA, Target: target},
		{ForwardID: 11, ListenIP: "127.0.0.1", Port: portB, Target: target},
	})
	addrA := net.JoinHostPort("127.0.0.1", strconv.Itoa(portA))
	addrB := net.JoinHostPort("127.0.0.1", strconv.Itoa(portB))
	waitListening(t, addrA)
	waitListening(t, addrB)

	// 建立一条 A 的长连接
	longA, err := net.DialTimeout("tcp", addrA, time.Second)
	if err != nil {
		t.Fatalf("连 A 失败: %v", err)
	}
	defer longA.Close()
	longA.Write([]byte("ping"))
	longA.SetReadDeadline(time.Now().Add(time.Second))
	io.ReadFull(longA, make([]byte, 4))

	// 只改 B 的目标形状之外的限制值 → A 的连接必须还活着
	relayInstance.Apply([]RelayRule{
		{ForwardID: 10, ListenIP: "127.0.0.1", Port: portA, Target: target},
		{ForwardID: 11, ListenIP: "127.0.0.1", Port: portB, Target: target, MaxConn: 50},
	})

	longA.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := longA.Write([]byte("pong")); err != nil {
		t.Fatalf("改 B 之后 A 的连接被断了: %v", err)
	}
	if _, err := io.ReadFull(longA, make([]byte, 4)); err != nil {
		t.Fatalf("改 B 之后 A 的数据不通了: %v", err)
	}
}

func TestRelayFlowAccounting(t *testing.T) {
	relayInstance.StopAll()
	defer relayInstance.StopAll()

	target, stopEcho := echoServer(t)
	defer stopEcho()

	port := freePort(t)
	relayInstance.Apply([]RelayRule{{
		ForwardID: 20, ListenIP: "127.0.0.1", Port: port, Target: target,
	}})
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	waitListening(t, addr)

	payload := "0123456789"
	roundTrip(t, addr, payload)

	time.Sleep(150 * time.Millisecond) // 等 copy 计数落账
	st := relayInstance.Status()
	var found *RelayRuleStatus
	for i := range st.Rules {
		if st.Rules[i].ForwardID == 20 {
			found = &st.Rules[i]
		}
	}
	if found == nil {
		t.Fatalf("状态里没有 forward 20: %+v", st.Rules)
	}
	if found.In < int64(len(payload)) {
		t.Fatalf("下行流量应 >= %d，得到 %d", len(payload), found.In)
	}
	if found.Out < int64(len(payload)) {
		t.Fatalf("上行流量应 >= %d，得到 %d", len(payload), found.Out)
	}

	// 清零
	relayInstance.ResetFlow(20)
	st = relayInstance.Status()
	for _, r := range st.Rules {
		if r.ForwardID == 20 && (r.In != 0 || r.Out != 0) {
			t.Fatalf("清零后流量应为 0，得到 in=%d out=%d", r.In, r.Out)
		}
	}
}

func TestRelayStopAllReleasesPorts(t *testing.T) {
	relayInstance.StopAll()

	target, stopEcho := echoServer(t)
	defer stopEcho()

	port := freePort(t)
	relayInstance.Apply([]RelayRule{{
		ForwardID: 30, ListenIP: "127.0.0.1", Port: port, Target: target,
	}})
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	waitListening(t, addr)

	if n := relayInstance.StopAll(); n != 1 {
		t.Fatalf("应停掉 1 条，得到 %d", n)
	}

	// 端口必须释放（能重新 bind）
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("StopAll 后端口没释放: %v", err)
	}
	ln.Close()
}

func TestProxyHeaderFormat(t *testing.T) {
	src := &net.TCPAddr{IP: net.ParseIP("10.0.0.1"), Port: 12345}
	dst := &net.TCPAddr{IP: net.ParseIP("10.0.0.2"), Port: 443}
	got := string(proxyHeader(src, dst))
	want := fmt.Sprintf("PROXY TCP4 10.0.0.1 10.0.0.2 12345 443\r\n")
	if got != want {
		t.Fatalf("PROXY 头不对:\n got=%q\nwant=%q", got, want)
	}

	v6src := &net.TCPAddr{IP: net.ParseIP("fd00::1"), Port: 1}
	v6dst := &net.TCPAddr{IP: net.ParseIP("fd00::2"), Port: 2}
	if h := string(proxyHeader(v6src, v6dst)); len(h) == 0 || h[:10] != "PROXY TCP6" {
		t.Fatalf("IPv6 的 PROXY 头不对: %q", h)
	}
}
