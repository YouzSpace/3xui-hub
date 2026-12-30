package trafficday

import (
	"testing"
	"time"
)

func TestDateUsesBusinessBoundary(t *testing.T) {
	beijing := time.FixedZone("UTC+8", 8*60*60)
	before := time.Date(2026, 12, 30, 15, 59, 59, 0, time.UTC)
	after := time.Date(2026, 12, 30, 16, 0, 0, 0, time.UTC)
	if got := Date(before, beijing); got != "2026-12-30" {
		t.Fatalf("UTC 15:59:59 应归北京时间 12/30，实际 %s", got)
	}
	if got := Date(after, beijing); got != "2026-12-31" {
		t.Fatalf("UTC 16:00:00 应归北京时间 12/31，实际 %s", got)
	}
}

func TestWindowEndsAtBusinessToday(t *testing.T) {
	beijing := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 30, 16, 5, 0, 0, time.UTC)
	from, to, dates := Window(now, beijing, 30)
	if from != "2026-12-02" || to != "2026-12-31" {
		t.Fatalf("窗口 = %s..%s，期望 2026-12-02..2026-12-31", from, to)
	}
	if len(dates) != 30 || dates[0] != from || dates[29] != to {
		t.Fatalf("日期序列不正确: len=%d first=%q last=%q", len(dates), dates[0], dates[len(dates)-1])
	}
}

func TestRetentionCutoffKeepsTodayAndPreviousDays(t *testing.T) {
	beijing := time.FixedZone("UTC+8", 8*60*60)
	now := time.Date(2026, 12, 30, 4, 0, 0, 0, time.UTC)
	if got := RetentionCutoff(now, beijing, 30); got != "2026-12-01" {
		t.Fatalf("边界 = %s，期望 2026-12-01", got)
	}
	if got := RetentionCutoff(now, beijing, 0); got != "" {
		t.Fatalf("关闭清理时应返回空边界，实际 %q", got)
	}
}
