package task

import (
	"context"
	"encoding/json"
	"testing"
)

type deliveryDispatchCapture struct {
	jobs []JobPayload
}

func (c *deliveryDispatchCapture) Enqueue(job JobPayload) {
	c.jobs = append(c.jobs, job)
}

func TestDispatchUserDeliveryCarriesPersistedMeta(t *testing.T) {
	cap := &deliveryDispatchCapture{}
	svc := &Service{Queue: cap}
	userID := int64(447)
	meta := json.RawMessage(`{"change":{"old_scope":{"991312":{"2":true,"3":true}},"sync_retained":true}}`)
	task := &Task{
		ID:        88,
		Type:      TypeUserDelivery,
		SubjectID: &userID,
		Meta:      meta,
	}

	if err := svc.Dispatch(context.Background(), task, []string{"deliver"}); err != nil {
		t.Fatalf("Dispatch: %v", err)
	}
	if len(cap.jobs) != 1 {
		t.Fatalf("应派发 1 个任务，实际 %d", len(cap.jobs))
	}
	job := cap.jobs[0]
	if job.Kind != JobUserDelivery || job.TaskID != 88 || job.ItemKey != "deliver" {
		t.Fatalf("任务基础字段错误: %+v", job)
	}
	if job.UserID == nil || *job.UserID != userID {
		t.Fatalf("user_id 未传出: %+v", job.UserID)
	}
	if string(job.Meta) != string(meta) {
		t.Fatalf("旧可见快照必须随重试任务透传:\n got=%s\nwant=%s", job.Meta, meta)
	}
}
