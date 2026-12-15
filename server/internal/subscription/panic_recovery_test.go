package subscription

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// TestCacheLeaderPanicDoesNotHangFollowers 验证 leader 的 gen() panic 后：
//   - 等待中的跟随请求不会永久卡在 <-f.done，而是拿到错误返回；
//   - flight 条目被清理，下一次请求可重新生成成功（不再被旧 flight 卡住）。
//
// 变异靶子：去掉 load/runGeneration 里的 panic 清理（recover 里不 delete flight / 不 close done），
// 本用例跟随方会超时变红。
func TestCacheLeaderPanicDoesNotHangFollowers(t *testing.T) {
	fixed := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	c := newRenderCache(300, func() time.Time { return fixed })
	if c == nil {
		t.Fatal("缓存应开启")
	}

	leaderStarted := make(chan struct{})
	release := make(chan struct{})

	var mu sync.Mutex
	calls := 0
	gen := func() (cacheResult, bool, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			close(leaderStarted)
			<-release
			panic("boom in gen")
		}
		return cacheResult{body: "OK"}, true, nil
	}

	// leader 请求：预期 panic 向上传播
	leaderDone := make(chan any, 1)
	go func() {
		defer func() { leaderDone <- recover() }()
		_, _ = c.load("k", gen)
	}()
	<-leaderStarted

	// 跟随请求：并发进入 single-flight 等待
	followerDone := make(chan error, 1)
	followerRes := make(chan cacheResult, 1)
	go func() {
		res, err := c.load("k", gen)
		followerRes <- res
		followerDone <- err
	}()

	// 让 follower 进入等待
	time.Sleep(50 * time.Millisecond)
	close(release)

	select {
	case rec := <-leaderDone:
		if rec == nil {
			t.Fatal("leader 的 gen panic 应继续向上抛出")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader 请求未返回")
	}

	select {
	case err := <-followerDone:
		if err == nil || !strings.Contains(err.Error(), "panic") {
			t.Fatalf("跟随方应拿到 panic 错误，实际 %v", err)
		}
		if res := <-followerRes; res.body != "" {
			t.Fatalf("panic 后跟随方不应拿到正文，实际 %q", res.body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader panic 后跟随请求永久卡住（flight 未清理 / done 未关闭）")
	}

	// panic 结果不得进缓存，flight 必须清理
	c.mu.Lock()
	_, cached := c.items["k"]
	_, inflight := c.flight["k"]
	c.mu.Unlock()
	if inflight {
		t.Fatal("panic 后 flight 条目必须被清理")
	}
	if cached {
		t.Fatal("panic 结果不得写入缓存")
	}

	// 之后的请求必须能重新生成并成功
	res, err := c.load("k", func() (cacheResult, bool, error) {
		return cacheResult{body: "RECOVERED"}, true, nil
	})
	if err != nil || res.body != "RECOVERED" {
		t.Fatalf("panic 之后的新请求应能正常生成，实际 res=%+v err=%v", res, err)
	}
}
