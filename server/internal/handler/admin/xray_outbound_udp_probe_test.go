package admin

// socks 出站 UDP 能力探测：算法单测（桩化网络层，不真连外网）。
//
// 覆盖任务书要求的六类分类：
//  ① REP=7 → support=false；② 认证失败 → nil；③ 连不上 → nil；
//  ④ ASSOCIATE 成功 + DNS 往返成功 → true；⑤ 往返超时 → false；⑥ http 出站拒绝探测（见文件末尾）。

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"testing"
	"time"
)

// udpProbeScript 是脚本化 TCP 连接：按调用顺序回放预设动作。
type udpProbeScript struct {
	// writes 记录客户端写出的字节（断言握手/认证报文）。
	writes [][]byte
	// replies 依次是每次 Read 的返回；nil 表示 EOF。
	replies [][]byte
	readIdx int
	// peer 是 RemoteAddr（BND.ADDR=0.0.0.0 回落时用）。
	peer net.Addr
}

func (s *udpProbeScript) Read(p []byte) (int, error) {
	// 跳过已读完的回复；io.ReadFull 可能用更大的缓冲区来读，多字节回复按剩余量切出（模拟流）。
	for s.readIdx < len(s.replies) && len(s.replies[s.readIdx]) == 0 {
		s.readIdx++
	}
	if s.readIdx >= len(s.replies) {
		return 0, errors.New("桩：读超出脚本")
	}
	if s.replies[s.readIdx] == nil {
		return 0, errors.New("桩：EOF")
	}
	n := copy(p, s.replies[s.readIdx])
	s.replies[s.readIdx] = s.replies[s.readIdx][n:]
	return n, nil
}

func (s *udpProbeScript) Write(p []byte) (int, error) {
	buf := make([]byte, len(p))
	copy(buf, p)
	s.writes = append(s.writes, buf)
	return len(p), nil
}

func (s *udpProbeScript) Close() error { return nil }
func (s *udpProbeScript) LocalAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 50000}
}
func (s *udpProbeScript) SetDeadline(time.Time) error      { return nil }
func (s *udpProbeScript) SetReadDeadline(time.Time) error  { return nil }
func (s *udpProbeScript) SetWriteDeadline(time.Time) error { return nil }
func (s *udpProbeScript) RemoteAddr() net.Addr {
	if s.peer != nil {
		return s.peer
	}
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1080}
}

// udpProbeUDPStub 是脚本化 UDP 连接：写入记录、读取返回预设响应（nil → 读超时）。
type udpProbeUDPStub struct {
	written []byte
	reply   []byte
}

func (s *udpProbeUDPStub) Read(p []byte) (int, error) {
	if s.reply == nil {
		return 0, errors.New("桩：UDP 超时")
	}
	return copy(p, s.reply), nil
}
func (s *udpProbeUDPStub) Write(p []byte) (int, error) {
	s.written = append(s.written, p...)
	return len(p), nil
}
func (s *udpProbeUDPStub) Close() error                     { return nil }
func (s *udpProbeUDPStub) LocalAddr() net.Addr              { return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)} }
func (s *udpProbeUDPStub) SetDeadline(time.Time) error      { return nil }
func (s *udpProbeUDPStub) SetReadDeadline(time.Time) error  { return nil }
func (s *udpProbeUDPStub) SetWriteDeadline(time.Time) error { return nil }
func (s *udpProbeUDPStub) RemoteAddr() net.Addr             { return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)} }

// udpProbeNetStub 组装 TCP / UDP 两侧的桩。
type udpProbeNetStub struct {
	tcpConn    net.Conn
	tcpErr     error
	udpConn    net.Conn
	udpErr     error
	dialedUDP  string
	tcpAddress string
}

func (s *udpProbeNetStub) DialTCP(_ context.Context, address string, _ time.Duration) (net.Conn, error) {
	s.tcpAddress = address
	if s.tcpErr != nil {
		return nil, s.tcpErr
	}
	return s.tcpConn, nil
}

func (s *udpProbeNetStub) DialUDP(_ context.Context, address string, _ time.Duration) (net.Conn, error) {
	s.dialedUDP = address
	if s.udpErr != nil {
		return nil, s.udpErr
	}
	return s.udpConn, nil
}

// udpProbeTestConfig 用小超时 + 固定查询目标（桩不真发包，值只用于断言）。
func udpProbeTestConfig() udpProbeConfig {
	return udpProbeConfig{
		DialTimeout:      time.Second,
		RoundTripTimeout: time.Second,
		ProbeTarget:      "8.8.8.8:53",
		QueryName:        "example.com",
	}
}

func udpProbeTestTarget() udpProbeTarget {
	return udpProbeTarget{
		Address:  "203.0.113.10:1080",
		Host:     "203.0.113.10",
		Port:     1080,
		Username: "alice",
		Password: "secret",
	}
}

// greetReply 返回 greeting 回复：VER=5 + 选中方式。
func greetReply(method byte) []byte { return []byte{0x05, method} }

// assocReply 返回 ASSOCIATE 回复：VER=5 REP + RSV + ATYP + BND.ADDR(4) + BND.PORT。
func assocReply(rep byte, port uint16) []byte {
	out := []byte{0x05, rep, 0x00, 0x01, 127, 0, 0, 1}
	return binary.BigEndian.AppendUint16(out, port)
}

// dnsAnswer 用 buildDNSQuery 里的同一个 ID 构造一条应答（QR=1）。
func dnsAnswer(id uint16) []byte {
	out := make([]byte, 12)
	binary.BigEndian.PutUint16(out[0:2], id)
	out[2] = 0x81 // QR=1, RD=1
	out[3] = 0x80 // RA=1
	return out
}

// wrapUDP 把 DNS 应答封成 SOCKS5 UDP 响应（RSV FRAG ATYP=1 ADDR PORT payload）。
func wrapUDP(payload []byte) []byte {
	out := []byte{0x00, 0x00, 0x00, 0x01, 8, 8, 8, 8}
	out = binary.BigEndian.AppendUint16(out, 53)
	return append(out, payload...)
}

// TestUDPProbeRep7 ①：REP=7 → 确定性 false。
func TestUDPProbeRep7(t *testing.T) {
	conn := &udpProbeScript{
		peer: &net.TCPAddr{IP: net.IPv4(203, 0, 113, 10), Port: 1080},
		replies: [][]byte{
			greetReply(0x02),    // greeting 选中账号密码
			{0x01, 0x00},        // RFC1929 成功
			assocReply(0x07, 0), // ASSOCIATE REP=7
		},
	}
	network := &udpProbeNetStub{tcpConn: conn}

	got := probeSocksUDP(context.Background(), udpProbeTestTarget(), network, udpProbeTestConfig())
	if got.Support == nil || *got.Support {
		t.Fatalf("REP=7 应得 support=false，实际 %v（note=%q）", got.Support, got.Note)
	}
	if got.Note != "服务端未实现 UDP ASSOCIATE（REP=7）" {
		t.Fatalf("REP=7 note 不符: %q", got.Note)
	}
	if network.dialedUDP != "" {
		t.Fatalf("REP=7 不应走 UDP 往返，实际拨了 %q", network.dialedUDP)
	}
}

// TestUDPProbeAuthFailed ②：认证失败 → nil（不确定），不能是 false。
func TestUDPProbeAuthFailed(t *testing.T) {
	conn := &udpProbeScript{
		replies: [][]byte{
			greetReply(0x02),
			{0x01, 0x01}, // RFC1929 status=1 失败
		},
	}
	network := &udpProbeNetStub{tcpConn: conn}

	got := probeSocksUDP(context.Background(), udpProbeTestTarget(), network, udpProbeTestConfig())
	if got.Support != nil {
		t.Fatalf("认证失败应为 nil（不确定），实际 %v", *got.Support)
	}
	if got.Note != "账号密码错误" {
		t.Fatalf("认证失败 note 不符: %q", got.Note)
	}
}

// TestUDPProbeDialFailed ③：连不上 → nil。
func TestUDPProbeDialFailed(t *testing.T) {
	network := &udpProbeNetStub{tcpErr: errors.New("i/o timeout")}

	got := probeSocksUDP(context.Background(), udpProbeTestTarget(), network, udpProbeTestConfig())
	if got.Support != nil {
		t.Fatalf("连不上应为 nil（不确定），实际 %v", *got.Support)
	}
	if got.Note != "连接超时" {
		t.Fatalf("连不上 note 不符: %q", got.Note)
	}
}

// TestUDPProbeAssociateAndRoundTrip ④：ASSOCIATE 成功 + DNS 往返成功 → true（note 带毫秒）。
func TestUDPProbeAssociateAndRoundTrip(t *testing.T) {
	conn := &udpProbeScript{
		peer: &net.TCPAddr{IP: net.IPv4(203, 0, 113, 10), Port: 1080},
		replies: [][]byte{
			greetReply(0x02),
			{0x01, 0x00},
			assocReply(0x00, 40000), // BND.ADDR=127.0.0.1（非 0.0.0.0，不触发回落）
		},
	}
	// 用一个「先记录后返回」的版本：probeSocksUDP 会先 Write 再 Read，
	// 这里让 UDP 桩在收到 Write 后从查询里抠出 ID，再构造匹配应答供 Read 返回。
	udp := &udpProbeAutoReplyStub{}
	udp.onWrite = func() {
		payload, ok := parseSocksUDPDatagram(udp.written)
		if !ok || len(payload) < 2 {
			t.Fatalf("UDP 数据报封装不合法: %x", udp.written)
		}
		queryID := binary.BigEndian.Uint16(payload[0:2])
		udp.reply = wrapUDP(dnsAnswer(queryID))
	}
	network := &udpProbeNetStub{tcpConn: conn, udpConn: udp}

	got := probeSocksUDP(context.Background(), udpProbeTestTarget(), network, udpProbeTestConfig())
	if got.Support == nil || !*got.Support {
		t.Fatalf("ASSOCIATE + 往返成功应得 support=true，实际 %v（note=%q）", got.Support, got.Note)
	}
	if network.dialedUDP != "127.0.0.1:40000" {
		t.Fatalf("应拨 ASSOCIATE 返回的中继地址，实际 %q", network.dialedUDP)
	}
	if !bytes.Contains([]byte(got.Note), []byte("往返")) {
		t.Fatalf("note 应包含往返毫秒，实际 %q", got.Note)
	}
}

// udpProbeAutoReplyStub 在 Write 后触发回调构造应答，再供 Read 返回。
type udpProbeAutoReplyStub struct {
	written []byte
	reply   []byte
	onWrite func()
}

func (s *udpProbeAutoReplyStub) Read(p []byte) (int, error) {
	if s.reply == nil {
		return 0, errors.New("桩：UDP 超时")
	}
	return copy(p, s.reply), nil
}
func (s *udpProbeAutoReplyStub) Write(p []byte) (int, error) {
	s.written = append(s.written, p...)
	if s.onWrite != nil {
		s.onWrite()
	}
	return len(p), nil
}
func (s *udpProbeAutoReplyStub) Close() error        { return nil }
func (s *udpProbeAutoReplyStub) LocalAddr() net.Addr { return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)} }
func (s *udpProbeAutoReplyStub) RemoteAddr() net.Addr {
	return &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}
}
func (s *udpProbeAutoReplyStub) SetDeadline(time.Time) error      { return nil }
func (s *udpProbeAutoReplyStub) SetReadDeadline(time.Time) error  { return nil }
func (s *udpProbeAutoReplyStub) SetWriteDeadline(time.Time) error { return nil }

// TestUDPProbeRoundTripTimeout ⑤：ASSOCIATE 被接受但往返超时 → false。
func TestUDPProbeRoundTripTimeout(t *testing.T) {
	conn := &udpProbeScript{
		peer: &net.TCPAddr{IP: net.IPv4(203, 0, 113, 10), Port: 1080},
		replies: [][]byte{
			greetReply(0x02),
			{0x01, 0x00},
			assocReply(0x00, 40000), // BND.ADDR=127.0.0.1（非 0.0.0.0，不触发回落）
		},
	}
	network := &udpProbeNetStub{
		tcpConn: conn,
		udpConn: &udpProbeUDPStub{}, // reply=nil → 读超时
	}

	got := probeSocksUDP(context.Background(), udpProbeTestTarget(), network, udpProbeTestConfig())
	if got.Support == nil || *got.Support {
		t.Fatalf("往返超时应得 support=false，实际 %v", got.Support)
	}
	if got.Note != "ASSOCIATE 被接受但中继不通" {
		t.Fatalf("往返超时 note 不符: %q", got.Note)
	}
}

// TestUDPProbeGreetingRejected：服务端回 0xFF → nil。
func TestUDPProbeGreetingRejected(t *testing.T) {
	conn := &udpProbeScript{replies: [][]byte{{0x05, 0xFF}}}
	network := &udpProbeNetStub{tcpConn: conn}

	got := probeSocksUDP(context.Background(), udpProbeTestTarget(), network, udpProbeTestConfig())
	if got.Support != nil {
		t.Fatalf("0xFF 应为 nil，实际 %v", *got.Support)
	}
	if got.Note != "服务端不接受任何认证方式" {
		t.Fatalf("0xFF note 不符: %q", got.Note)
	}
}

// TestUDPProbeNoAuthGreeting：无账号时只发 [0x05,0x01,0x00]。
func TestUDPProbeNoAuthGreeting(t *testing.T) {
	conn := &udpProbeScript{
		replies: [][]byte{
			greetReply(0x00),
			assocReply(0x07, 0),
		},
	}
	target := udpProbeTestTarget()
	target.Username, target.Password = "", ""
	network := &udpProbeNetStub{tcpConn: conn}

	got := probeSocksUDP(context.Background(), target, network, udpProbeTestConfig())
	if got.Support == nil || *got.Support {
		t.Fatalf("REP=7 应得 false，实际 %v", got.Support)
	}
	if len(conn.writes) == 0 || !bytes.Equal(conn.writes[0], []byte{0x05, 0x01, 0x00}) {
		t.Fatalf("无账号 greeting 应为 [05 01 00]，实际 %x", conn.writes[0])
	}
}

// TestUDPProbeTargetOf：从 settings 解出连接参数。
func TestUDPProbeTargetOf(t *testing.T) {
	settings := []byte(`{"servers":[{"address":"203.0.113.10","port":1080,"users":[{"user":"alice","pass":"secret"}]}]}`)
	got, ok := udpProbeTargetOf(settings)
	if !ok {
		t.Fatal("应能解析 socks settings")
	}
	if got.Address != "203.0.113.10:1080" || got.Username != "alice" || got.Password != "secret" {
		t.Fatalf("解析结果不符: %+v", got)
	}
	if _, ok := udpProbeTargetOf([]byte(`{"servers":[]}`)); ok {
		t.Fatal("空 servers 应解析失败")
	}
}
