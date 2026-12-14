// Package httpx 提供与 Laravel ApiResponse trait 完全对齐的响应封装。
//
// 契约（Traits/ApiResponse.php，contracts/api-contract.md §1）：
//   - 成功：{"code":0,"msg":"ok","data":...}
//   - 失败：{"code":非0,"msg":"...","data":null}，HTTP status 默认 200（前端靠 code 判断，不看 http status）
//   - 分页：{"code":0,"msg":"ok","data":[当前页数组],"pagination":{current_page,last_page,total,per_page}}
package httpx

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// PerPage 是分页固定条数。契约明确：固定 50 条/页，不接受 per_page 参数。
const PerPage = 50

// Success 成功响应。data 可为 nil / 对象 / 数组。msg 缺省为 "ok"。
func Success(c *gin.Context, data any, msg ...string) {
	m := "ok"
	if len(msg) > 0 && msg[0] != "" {
		m = msg[0]
	}
	c.JSON(http.StatusOK, gin.H{"code": 0, "msg": m, "data": data})
}

// Error 失败响应。code 为业务错误码（非 0），httpStatus 默认 200（与 Laravel 一致）。
// 只有少数端点（429 限流、节点端 401）需要显式传 httpStatus。
func Error(c *gin.Context, msg string, code int, httpStatus ...int) {
	status := http.StatusOK
	if len(httpStatus) > 0 {
		status = httpStatus[0]
	}
	c.JSON(status, gin.H{"code": code, "msg": msg, "data": nil})
}

// Pagination 分页元信息，字段名与 Laravel paginate() 一致（snake_case，逐字对齐）。
type Pagination struct {
	CurrentPage int   `json:"current_page"`
	LastPage    int   `json:"last_page"`
	Total       int64 `json:"total"`
	PerPage     int   `json:"per_page"`
}

// Limit 是 LIMIT 子句的条数。
func (p Pagination) Limit() int { return p.PerPage }

// Page 分页成功响应。data 为当前页数组，分页元信息放顶层 pagination
// （data 仍是数组，老消费方解 data 不受影响）。
func Page(c *gin.Context, data any, p Pagination) {
	c.JSON(http.StatusOK, gin.H{
		"code":       0,
		"msg":        "ok",
		"data":       data,
		"pagination": p,
	})
}
