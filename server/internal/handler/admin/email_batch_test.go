package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// fakeBatchStore 是「发信任务持久化 + 进度」的最小假实现（其余 MailStore 方法留空）。
type fakeBatchStore struct {
	MailStore
	tasks    []MailBatch
	progress map[int64]*MailBatchProgress
}

func (s *fakeBatchStore) CreateMailBatch(context.Context, MailBatch) error { return nil }

func (s *fakeBatchStore) MailBatchList(_ context.Context, limit int64) ([]MailBatch, error) {
	if int64(len(s.tasks)) > limit {
		return s.tasks[:limit], nil
	}
	return s.tasks, nil
}

func (s *fakeBatchStore) MailBatchByID(_ context.Context, id int64) (*MailBatch, error) {
	for i := range s.tasks {
		if s.tasks[i].BatchID == id {
			b := s.tasks[i]
			return &b, nil
		}
	}
	return nil, nil
}

func (s *fakeBatchStore) MailBatchProgress(_ context.Context, id int64) (*MailBatchProgress, error) {
	if p := s.progress[id]; p != nil {
		copied := *p
		return &copied, nil
	}
	return &MailBatchProgress{BatchID: id}, nil
}

// fakeBatchQueue 只实现 BatchState（MailQueue 的 Enqueue 用不到，给个空实现）。
type fakeBatchQueue struct{ states map[int64]MailQueueBatchState }

func (q *fakeBatchQueue) Enqueue(MailJob) error { return nil }
func (q *fakeBatchQueue) BatchState(id int64) MailQueueBatchState {
	return q.states[id]
}

func newBatchTestDomain(st *fakeBatchStore, q MailQueue) *MailDomain {
	return &MailDomain{store: st, queue: q}
}

func batchResponse(t *testing.T, h func(*gin.Context)) map[string]any {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/admin-api/email/batches?limit=5", nil)
	h(c)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON: %v (%s)", err, w.Body.String())
	}
	return out
}

func TestMailBatchListShowsPersistedProgress(t *testing.T) {
	st := &fakeBatchStore{
		tasks: []MailBatch{{BatchID: 100, Kind: "manual", Mode: "single", Subject: "测试", Total: 4}},
		progress: map[int64]*MailBatchProgress{
			100: {BatchID: 100, Sent: 1, Failed: 1},
		},
	}
	q := &fakeBatchQueue{states: map[int64]MailQueueBatchState{100: {Queued: 1, Sending: 1}}}
	d := newBatchTestDomain(st, q)

	out := batchResponse(t, d.mailBatchList)
	data, _ := out["data"].(map[string]any)
	items, _ := data["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("应有 1 条任务，实际 %v", data["items"])
	}
	it, _ := items[0].(map[string]any)
	if it["total"].(float64) != 4 || it["sent"].(float64) != 1 || it["failed"].(float64) != 1 {
		t.Fatalf("任务数字不对: %v", it)
	}
	if it["remaining"].(float64) != 2 || it["done"].(bool) || it["status"] != "running" {
		t.Fatalf("running 状态不对: %v", it)
	}
}

func TestMailBatchListMarksInterruptedWhenQueueLost(t *testing.T) {
	st := &fakeBatchStore{
		tasks:    []MailBatch{{BatchID: 101, Total: 4}},
		progress: map[int64]*MailBatchProgress{101: {BatchID: 101, Sent: 1, Failed: 0}},
	}
	d := newBatchTestDomain(st, &fakeBatchQueue{}) // 队列里没有这批（进程重启过）
	out := batchResponse(t, d.mailBatchList)
	data := out["data"].(map[string]any)
	it := data["items"].([]any)[0].(map[string]any)
	if it["status"] != "interrupted" || it["done"].(bool) {
		t.Fatalf("队列丢失后应标 interrupted 而不是 done: %v", it)
	}
	if it["remaining"].(float64) != 3 {
		t.Fatalf("剩余应为 3: %v", it)
	}
}

func TestMailBatchProgressUsesPersistedTotalAfterRefresh(t *testing.T) {
	st := &fakeBatchStore{
		tasks:    []MailBatch{{BatchID: 102, Total: 5}},
		progress: map[int64]*MailBatchProgress{102: {BatchID: 102, Sent: 2, Failed: 0}},
	}
	q := &fakeBatchQueue{states: map[int64]MailQueueBatchState{102: {Queued: 2, Sending: 1}}}
	d := newBatchTestDomain(st, q)

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/admin-api/email/batch-progress?batch_id=102", nil)
	d.mailBatchProgress(c)

	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是 JSON: %v", err)
	}
	data := out["data"].(map[string]any)
	if data["total"].(float64) != 5 || data["remaining"].(float64) != 3 || data["status"] != "running" {
		t.Fatalf("持久化总量未生效: %v", data)
	}
}

func TestMailBatchProgressFallsBackForOldBatches(t *testing.T) {
	st := &fakeBatchStore{progress: map[int64]*MailBatchProgress{103: {BatchID: 103, Sent: 1, Failed: 0}}}
	q := &fakeBatchQueue{states: map[int64]MailQueueBatchState{103: {Queued: 2}}}
	d := newBatchTestDomain(st, q)

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/admin-api/email/batch-progress?batch_id=103", nil)
	d.mailBatchProgress(c)

	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	data := out["data"].(map[string]any)
	// 老批次没有 mail_batches 行：total 仍是「已发+失败+排队」的水位
	if data["total"].(float64) != 3 || data["done"].(bool) {
		t.Fatalf("老批次口径被破坏: %v", data)
	}
}
