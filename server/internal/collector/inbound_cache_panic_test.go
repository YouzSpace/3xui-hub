package collector

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestInboundCacheLeaderPanicDoesNotHangFollowers 验证 leader 的 fetch panic 后：
//   - 等待中的跟随方不会永久卡在 <-f.done，而是拿到错误返回；
//   - inflight 条目被清理，下一次请求可重新拉取成功。
//
// 变异靶子：去掉 cachedInboundsWith / runInboundFetch 里的 panic 清理，跟随方超时变红。
func TestInboundCacheLeaderPanicDoesNotHangFollowers(t *testing.T) {
	c := &Collector{
		nowFn:    func() time.Time { return time.Date(2026, 11, 7, 3, 0, 0, 0, time.UTC) },
		inbounds: inboundSnapshotCache{ttl: 60 * time.Second},
	}

	leaderStarted := make(chan struct{})
	release := make(chan struct{})

	var calls int
	fetch := func(context.Context) (*inboundSnapshot, error) {
		calls++
		if calls == 1 {
			close(leaderStarted)
			<-release
			panic("boom in fetch")
		}
		return &inboundSnapshot{Stats: map[string]ClientStat{}}, nil
	}

	leaderDone := make(chan any, 1)
	go func() {
		defer func() { leaderDone <- recover() }()
		_, _ = c.cachedInboundsWith(context.Background(), 7, fetch)
	}()
	<-leaderStarted

	type res struct {
		snap *inboundSnapshot
		err  error
	}
	followerDone := make(chan res, 1)
	go func() {
		snap, err := c.cachedInboundsWith(context.Background(), 7, fetch)
		followerDone <- res{snap, err}
	}()

	time.Sleep(50 * time.Millisecond)
	close(release)

	select {
	case rec := <-leaderDone:
		if rec == nil {
			t.Fatal("leader 的 fetch panic 应继续向上抛出")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader 请求未返回")
	}

	select {
	case r := <-followerDone:
		if r.err == nil || !strings.Contains(r.err.Error(), "panic") {
			t.Fatalf("跟随方应拿到 panic 错误，实际 snap=%v err=%v", r.snap, r.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader panic 后跟随调用永久卡住（inflight 未清理 / done 未关闭）")
	}

	// panic 之后必须能重新拉取
	snap, err := c.cachedInboundsWith(context.Background(), 7, func(context.Context) (*inboundSnapshot, error) {
		return &inboundSnapshot{Stats: map[string]ClientStat{}}, nil
	})
	if err != nil || snap == nil {
		t.Fatalf("panic 之后的新请求应能正常拉取，实际 snap=%v err=%v", snap, err)
	}

	c.inbounds.mu.Lock()
	_, inflight := c.inbounds.inflight[7]
	c.inbounds.mu.Unlock()
	if inflight {
		t.Fatal("panic 后 inflight 条目必须被清理")
	}
}
