package task

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// TestQueueWorkerSurvivesHandlerPanic 验证队列 worker 在单元处理 panic 后不退出：
// handler 自身的 panic 由 runAttempt 的 recover 兜住；execute 自身的 panic（例如
// 落库/标记失败路径出错）以前没有 recover，会直接带走 worker goroutine，4 个
// worker 全挂后 Enqueue 永久阻塞在满 buffer 上。
//
// 变异靶子：去掉 worker 的 safeExecute recover → execute 级 panic 带崩测试进程，本用例红。
func TestQueueWorkerSurvivesHandlerPanic(t *testing.T) {
	q, _, _ := newTestQueue(t, 1, 0, []time.Duration{0})

	var runs atomic.Int64
	q.Register(JobSyncNodeTraffic, func(ctx context.Context, job JobPayload) error {
		if job.ItemKey == "panic" {
			panic("handler boom")
		}
		runs.Add(1)
		return nil
	})
	q.Start()

	q.Enqueue(JobPayload{Kind: JobSyncNodeTraffic, TaskID: 1, ItemKey: "panic"})
	q.Enqueue(JobPayload{Kind: JobSyncNodeTraffic, TaskID: 2, ItemKey: "ok"})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && runs.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if runs.Load() == 0 {
		t.Fatal("panic 之后后续单元未被处理（worker 已退出）")
	}
	q.Stop()
}

// TestQueueWorkerRecoversExecutePanic 直接验证 safeExecute 对 execute 自身 panic 的兜底：
// 用 nil DB 的 Service 让 failItem 路径 panic（execute 内调用），确认 worker 存活、
// running 水位回落，后续单元继续被处理。
func TestQueueWorkerRecoversExecutePanic(t *testing.T) {
	q := NewQueue(&Service{}, QueueOptions{
		Workers: 1,
		Retries: -1,
		Backoff: []time.Duration{0},
		Sleep:   func(time.Duration) {},
		Logf:    func(string, ...any) {},
	})
	t.Cleanup(q.Stop)

	var ran atomic.Int64
	q.Register(JobNodeClientsCleanup, func(ctx context.Context, job JobPayload) error {
		ran.Add(1)
		return nil
	})
	q.Start()

	// 未知类型 → execute 走 failItem；svc.DB == nil 使 FailItem panic → 由 safeExecute 接住。
	q.Enqueue(JobPayload{Kind: JobKind("PanicKind"), TaskID: 9, ItemKey: "x"})
	q.Enqueue(JobPayload{Kind: JobNodeClientsCleanup, TaskID: 10, ItemKey: "y"})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && ran.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if ran.Load() == 0 {
		t.Fatal("execute 级 panic 后 worker 退出了，后续单元未被处理")
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && q.Stats().Running != 0 {
		time.Sleep(5 * time.Millisecond)
	}
	if got := q.Stats().Running; got != 0 {
		t.Fatalf("panic 后 running 水位应回落为 0，实际 %d", got)
	}
}
