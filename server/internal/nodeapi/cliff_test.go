package nodeapi

import (
	"testing"
)

// 断崖保护的判定（返工说明 3.1）：只有「上次发过 >0、这次要发 0」才算断崖。
//
// 变异靶子：把 shouldBlockCliff 改成 `now == 0` → 「从未下发过的空节点」用例会红。
func TestShouldBlockCliff(t *testing.T) {
	cases := []struct {
		prev, now int
		want      bool
		why       string
	}{
		{0, 0, false, "一直是空（新机器 / 空严格组）不该拦"},
		{-1, 0, false, "从未成功下发过（未知）不该拦"},
		{5, 3, false, "人数变少但没到 0，不是断崖"},
		{5, 0, true, "上次 5 个、这次 0 个 → 断崖，必须拦"},
		{1, 0, true, "哪怕只有 1 个也是断崖"},
		{0, 5, false, "从 0 涨上来正常"},
	}
	for _, c := range cases {
		if got := shouldBlockCliff(c.prev, c.now); got != c.want {
			t.Fatalf("%s（prev=%d now=%d）：得到 %v，期望 %v", c.why, c.prev, c.now, got, c.want)
		}
	}
}

// countInjectedClients 数的是「真正注入到各入站的客户端条数」。
func TestCountInjectedClients(t *testing.T) {
	if got := countInjectedClients(nil); got != 0 {
		t.Fatalf("nil 应为 0，实际 %d", got)
	}

	d := &RenderData{
		UsersByInbound: map[int64][]RenderUser{
			1: {{ID: 1}, {ID: 2}},
			2: nil,
			3: {{ID: 3}},
		},
	}
	if got := countInjectedClients(d); got != 3 {
		t.Fatalf("应数出 3 个客户端，实际 %d", got)
	}

	// 没有按入站拆分时退回节点级人数。
	d2 := &RenderData{Users: []RenderUser{{ID: 1}, {ID: 2}}}
	if got := countInjectedClients(d2); got != 2 {
		t.Fatalf("节点级应数出 2 个，实际 %d", got)
	}
}
