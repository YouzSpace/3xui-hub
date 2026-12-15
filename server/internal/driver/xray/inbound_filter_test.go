package xray

import "testing"

// filterInboundsByID: nil = 不限制（老行为）；非 nil = 只留命中（逐入站可见性子集）。
func TestFilterInboundsByID(t *testing.T) {
	all := []Inbound{{ID: 1, Tag: "a"}, {ID: 2, Tag: "b"}, {ID: 3, Tag: "c"}}
	if got := filterInboundsByID(all, nil); len(got) != 3 {
		t.Fatalf("nil 应返回全部，得到 %d", len(got))
	}
	got := filterInboundsByID(all, []int64{1, 3})
	if len(got) != 2 || got[0].ID != 1 || got[1].ID != 3 {
		t.Fatalf("应只留 1,3，得到 %+v", got)
	}
	if got := filterInboundsByID(all, []int64{}); len(got) != 0 {
		t.Fatalf("空集应无入站，得到 %d", len(got))
	}
}
