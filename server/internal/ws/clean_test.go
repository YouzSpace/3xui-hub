package ws

import (
	"fmt"
	"testing"
)

func TestCleanStatsDropsNegative(t *testing.T) {
	stats := map[string]any{
		"ch_user_1": map[string]any{"up": 10, "down": 20},
		"ch_user_2": map[string]any{"up": -1, "down": 20},
		"ch_user_3": map[string]any{"up": 10, "down": -20},
		"ch_user_4": "not-a-map",
	}
	got := cleanStats(stats)
	if len(got) != 1 || got[0].Email != "ch_user_1" {
		t.Fatalf("cleanStats 只应保留合法正数项，实际 %+v", got)
	}
}

func TestCleanOutboundsCapsAndDropsNegative(t *testing.T) {
	out := map[string]any{
		"bad-neg": map[string]any{"up": -5, "down": 1},
	}
	for i := 0; i < MAX_OUTBOUNDS_PER_REPORT+5; i++ {
		out[fmt.Sprintf("tag-%d", i)] = map[string]any{"up": 1, "down": 2}
	}
	got := cleanOutbounds(out)
	if len(got) != MAX_OUTBOUNDS_PER_REPORT {
		t.Fatalf("cleanOutbounds 应封顶到 %d，实际 %d", MAX_OUTBOUNDS_PER_REPORT, len(got))
	}
	for _, row := range got {
		if row.Upload < 0 || row.Download < 0 {
			t.Fatalf("负数条目不应保留: %+v", row)
		}
	}
}
