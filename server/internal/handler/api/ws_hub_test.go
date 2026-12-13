package api

import (
	"sync"
	"testing"
)

// newTestConn 构造一条不接真实 websocket 的连接（ws 为 nil，close 里已判空）。
func newTestConn(userID uint64, buf int) *UserConn {
	return &UserConn{
		UserID: userID,
		send:   make(chan []byte, buf),
		done:   make(chan struct{}),
	}
}

// 连接关闭后继续 Push / trySend 不能 panic。
//
// 历史 bug：close() 关的是 send，而 Push 与 readLoop 都在锁外往 send 写，
// 慢客户端被断开的那一刻另一个 goroutine 正在写 → send on closed channel panic，
// 整个进程崩溃。修复后 close 只关 done，send 永不关闭。
func TestUserConnSendAfterCloseDoesNotPanic(t *testing.T) {
	h := NewUserHub()
	c := newTestConn(1, 1)
	h.register(c)
	h.unregister(c) // close(done)

	if got := h.Push(1, WSMessage{Type: "test"}); got != 0 {
		t.Fatalf("推送已关闭的连接应返回 0，实际 %d", got)
	}
	if c.trySend([]byte("x")) {
		t.Fatal("已关闭的连接 trySend 应返回 false")
	}
	// 再关一次：once 保证幂等，不 panic。
	c.close()
}

// 并发 Push 与 unregister 不得 panic（配合 go test -race 查数据竞争）。
//
// 这正是线上崩溃的场景：推送线程拿着快照遍历，另一线程因缓冲满把它 unregister。
func TestUserHubConcurrentPushUnregister(t *testing.T) {
	h := NewUserHub()
	const rounds = 200
	conns := make([]*UserConn, 0, rounds)
	for i := 0; i < rounds; i++ {
		c := newTestConn(1, 1)
		h.register(c)
		conns = append(conns, c)
	}

	var wg sync.WaitGroup
	for _, c := range conns {
		c := c
		wg.Add(2)
		go func() { defer wg.Done(); h.Push(1, WSMessage{Type: "test"}) }()
		go func() { defer wg.Done(); h.unregister(c) }()
	}
	wg.Wait()

	if got := h.Online(); got != 0 {
		t.Fatalf("全部 unregister 后在线数应为 0，实际 %d", got)
	}
}

// 慢客户端（缓冲满）被断开，正常客户端照常收到。
func TestUserHubSlowClientDroppedOthersKept(t *testing.T) {
	h := NewUserHub()
	slow := newTestConn(1, 1)
	fast := newTestConn(1, 1)
	h.register(slow)
	h.register(fast)

	slow.send <- []byte("filler") // 占满 slow 的缓冲

	if got := h.Push(1, WSMessage{Type: "test"}); got != 1 {
		t.Fatalf("应只有 fast 收到，实际送达 %d 条", got)
	}
	if got := h.Online(); got != 1 {
		t.Fatalf("slow 应被移出，在线数应为 1，实际 %d", got)
	}
	select {
	case <-fast.send:
	default:
		t.Fatal("fast 应收到消息")
	}
}

// trySend 在连接正常时投递成功。
func TestUserConnTrySend(t *testing.T) {
	c := newTestConn(7, 2)
	if !c.trySend([]byte("hello")) {
		t.Fatal("正常连接应投递成功")
	}
	if got := <-c.send; string(got) != "hello" {
		t.Fatalf("收到 %q，期望 hello", got)
	}
}
