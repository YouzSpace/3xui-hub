package admin

// 套餐「允许用户自助重置流量」开关（plans.reset_enabled）的接口集成测试：
// 真连 MySQL，独立库 ch_region27_*，复用 plan15 建库/调用基建。
//
// 打桩证明不了的三件事：
//  1. POST 带 reset_enabled:true → 落库为 1，回显 true；
//  2. PUT 不带 reset_enabled → 保持原值（改价格不该把手动开的开关关掉）；
//  3. PUT 显式 false → 落库 0，回显 false。
//
// 变异锚点：把 planWriteValues 里 ResetEnabledSet 的分支删掉（或改成无条件写 0），
// TestPlan27UpdateKeepsResetEnabledWhenOmitted 变红。

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
)

// plan27Plan 是 presentPlan 输出里本用例关心的字段。
type plan27Plan struct {
	ID           uint64 `json:"id"`
	ResetEnabled bool   `json:"reset_enabled"`
}

func plan27Create(t *testing.T, engine *gin.Engine, body string) plan27Plan {
	t.Helper()
	resp := plan15Call(t, engine, http.MethodPost, "/admin-api/plans", body)
	if resp.Code != 0 {
		t.Fatalf("建套餐失败: code=%d msg=%s", resp.Code, resp.Msg)
	}
	var p plan27Plan
	if err := json.Unmarshal(resp.Data, &p); err != nil {
		t.Fatalf("解析新建套餐失败: %v（raw=%s）", err, resp.Data)
	}
	return p
}

// TestPlan27CreateResetEnabled 建套餐时带开关 → 落库 1、回显 true；不带 → 默认 0。
func TestPlan27CreateResetEnabled(t *testing.T) {
	db := newPlanRegion15DB(t, "reset_create")
	engine := newPlanRegion15Router(t, db)

	on := plan27Create(t, engine,
		`{"name":"可自助重置","type":"period","months":1,"monthly_traffic":1024,"price":"10.00","reset_price":"5.00","reset_enabled":true}`)
	if !on.ResetEnabled {
		t.Fatalf("回显 reset_enabled 应为 true")
	}
	var v int
	if err := db.QueryRow("SELECT reset_enabled FROM plans WHERE id = ?", on.ID).Scan(&v); err != nil {
		t.Fatalf("读取 reset_enabled 失败: %v", err)
	}
	if v != 1 {
		t.Fatalf("库里 reset_enabled = %d，期望 1", v)
	}

	off := plan27Create(t, engine,
		`{"name":"不可自助重置","type":"period","months":1,"monthly_traffic":1024,"price":"10.00","reset_price":"5.00"}`)
	if off.ResetEnabled {
		t.Fatalf("不传开关时应默认关闭，回显却是 true")
	}
	if err := db.QueryRow("SELECT reset_enabled FROM plans WHERE id = ?", off.ID).Scan(&v); err != nil {
		t.Fatalf("读取 reset_enabled 失败: %v", err)
	}
	if v != 0 {
		t.Fatalf("库里 reset_enabled = %d，期望 0", v)
	}
}

// TestPlan27UpdateKeepsResetEnabledWhenOmitted 只改价格（不带开关）→ 开关保持原值；
// 显式 false → 落库 0。
func TestPlan27UpdateKeepsResetEnabledWhenOmitted(t *testing.T) {
	db := newPlanRegion15DB(t, "reset_update")
	engine := newPlanRegion15Router(t, db)

	created := plan27Create(t, engine,
		`{"name":"先开再改价","type":"period","months":1,"monthly_traffic":1024,"price":"10.00","reset_price":"5.00","reset_enabled":true}`)
	path := "/admin-api/plans/" + strconv.FormatUint(created.ID, 10)

	upd := plan15Call(t, engine, http.MethodPut, path,
		`{"name":"先开再改价","type":"period","months":1,"monthly_traffic":1024,"price":"12.00","reset_price":"8.00"}`)
	if upd.Code != 0 {
		t.Fatalf("改价失败: code=%d msg=%s", upd.Code, upd.Msg)
	}
	var v int
	if err := db.QueryRow("SELECT reset_enabled FROM plans WHERE id = ?", created.ID).Scan(&v); err != nil {
		t.Fatalf("读取 reset_enabled 失败: %v", err)
	}
	if v != 1 {
		t.Fatalf("只改价格不该动开关，库里 reset_enabled = %d，期望 1", v)
	}

	upd = plan15Call(t, engine, http.MethodPut, path,
		`{"name":"先开再改价","type":"period","months":1,"monthly_traffic":1024,"price":"12.00","reset_price":"8.00","reset_enabled":false}`)
	if upd.Code != 0 {
		t.Fatalf("关闭开关失败: code=%d msg=%s", upd.Code, upd.Msg)
	}
	var shown plan27Plan
	if err := json.Unmarshal(upd.Data, &shown); err != nil {
		t.Fatalf("解析更新响应失败: %v", err)
	}
	if shown.ResetEnabled {
		t.Fatalf("显式 false 后回显应为 false")
	}
	if err := db.QueryRow("SELECT reset_enabled FROM plans WHERE id = ?", created.ID).Scan(&v); err != nil {
		t.Fatalf("读取 reset_enabled 失败: %v", err)
	}
	if v != 0 {
		t.Fatalf("显式 false 后库里 reset_enabled = %d，期望 0", v)
	}
}
