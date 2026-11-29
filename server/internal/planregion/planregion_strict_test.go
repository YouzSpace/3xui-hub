package planregion

import (
	"strings"
	"testing"
)

// 严格分组模式（regions.strict）的 SQL 片段契约。
//
// 非严格 = 升级前行为：未归组的节点（region_id IS NULL）放行，老套餐不会突然少节点。
// 严格   = 只放行「组内节点」+「显式 full 的节点」，未归组的机器不再漏进来。
func TestNodeFilterStrictFlag(t *testing.T) {
	t.Run("非严格保留 NULL 放行且不看 dispatch_mode", func(t *testing.T) {
		q, args := NodeFilter([]int64{1, 2}, false)
		if !strings.Contains(q, "n.region_id IS NULL") {
			t.Fatalf("非严格必须放行未归组节点: %s", q)
		}
		if strings.Contains(q, "dispatch_mode") {
			t.Fatalf("非严格不该引用 dispatch_mode: %s", q)
		}
		if !strings.Contains(q, "n.region_id IN (?,?)") {
			t.Fatalf("组内条件缺失: %s", q)
		}
		if len(args) != 2 {
			t.Fatalf("参数个数应为 2，实际 %v", args)
		}
	})

	t.Run("严格只发组内（连 full 也不发）", func(t *testing.T) {
		q, args := NodeFilter([]int64{7}, true)
		if strings.Contains(q, "IS NULL") {
			t.Fatalf("严格模式不该再有 IS NULL 放行: %s", q)
		}
		// 用户口径：严格模式就是「只有这个分组的」，显式 full 的机器也不发。
		if strings.Contains(q, "dispatch_mode") {
			t.Fatalf("严格模式不该再引用 dispatch_mode: %s", q)
		}
		if !strings.Contains(q, "n.region_id IN (?)") {
			t.Fatalf("组内条件缺失: %s", q)
		}
		if len(args) != 1 || args[0] != int64(7) {
			t.Fatalf("参数应为 [7]，实际 %v", args)
		}
	})

	t.Run("空分组不产生任何条件", func(t *testing.T) {
		for _, strict := range []bool{false, true} {
			q, args := NodeFilter(nil, strict)
			if q != "" || len(args) != 0 {
				t.Fatalf("空 ids 应返回空条件（strict=%v），实际 %q %v", strict, q, args)
			}
		}
	})
}

func TestInboundNodeFilterStrictFlag(t *testing.T) {
	t.Run("非严格：xray 入站按 COALESCE 且保留 NULL 放行", func(t *testing.T) {
		q, args := InboundNodeFilter([]int64{3}, false)
		if !strings.Contains(q, "COALESCE(xi.region_id, n.region_id) IS NULL") {
			t.Fatalf("非严格应保留入站级 NULL 放行: %s", q)
		}
		if strings.Contains(q, "dispatch_mode") {
			t.Fatalf("非严格不该引用 dispatch_mode: %s", q)
		}
		if len(args) != 2 {
			t.Fatalf("两处 IN 应带两份参数，实际 %v", args)
		}
	})

	t.Run("严格只发组内（连 full 也不发）", func(t *testing.T) {
		q, args := InboundNodeFilter([]int64{3}, true)
		if strings.Contains(q, "IS NULL") {
			t.Fatalf("严格模式不该有 IS NULL 放行: %s", q)
		}
		// 用户口径：严格 = 只有这个分组，显式 full 的机器也不发。
		if strings.Contains(q, "dispatch_mode") {
			t.Fatalf("严格模式不该再引用 dispatch_mode: %s", q)
		}
		if len(args) != 2 {
			t.Fatalf("两处 IN 应带两份参数，实际 %v", args)
		}
	})

	t.Run("占位符数量与参数数量一致", func(t *testing.T) {
		for _, strict := range []bool{false, true} {
			q, args := InboundNodeFilter([]int64{3, 4}, strict)
			if n := strings.Count(q, "?"); n != len(args) {
				t.Fatalf("占位符 %d != 参数 %d（strict=%v）: %s", n, len(args), strict, q)
			}
		}
	})
}
