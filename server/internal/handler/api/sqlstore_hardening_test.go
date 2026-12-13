package api

// SQL 层加固守卫（sec-11 同口径）。
//
// token 列都是 utf8mb4_unicode_ci，裸写 `token = ?` 会让 'ABCDEF' 命中 'abcdef'：
//   - users.token 是订阅/登录凭据；
//   - access_tokens.token 是 bearer 登录态。
// 两处都必须用 `token = BINARY ?` 逐字节比较。
//
// 这里读源码做守卫（不连库），任何环境、包括没有 MySQL 的 CI 都能跑；
// 变异测试靶子：把任一 `token = BINARY ?` 改回 `token = ?`，本用例必须变红。

import (
	"os"
	"strings"
	"testing"
)

func TestSQLStoreTokenLookupsUseBinary(t *testing.T) {
	src, err := os.ReadFile("sqlstore.go")
	if err != nil {
		t.Fatalf("读取 sqlstore.go 失败: %v", err)
	}
	text := string(src)

	for _, want := range []string{
		"FROM users WHERE token = BINARY ?",
		"FROM access_tokens WHERE token = BINARY ?",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("sqlstore.go 必须包含 %q（token 大小写敏感），当前源码里没有", want)
		}
	}

	if got := strings.Count(text, "token = BINARY ?"); got != 2 {
		t.Fatalf("sqlstore.go 应有 2 处 `token = BINARY ?`（users / access_tokens），实际 %d 处", got)
	}
	if strings.Contains(text, "WHERE token = ?") {
		t.Fatalf("sqlstore.go 仍有大小写不敏感的 `WHERE token = ?`，必须改成 `token = BINARY ?`")
	}
}
