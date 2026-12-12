package task

// 邮件里的订阅链接绝对化（T3 订阅 bug 2/2）。
//
// 覆盖：
//   - 配了主域名 → https://<domain>/api/sub/<token>
//   - 未配主域名（domains 表空）→ 退回相对路径（不报错、不发信失败）
//   - 主域名未启用 / 非主域名 → 不被选中
//   - deps.DB 为 nil（精简部署 / 局部单测）→ 退回相对路径
//
// 变异锚点：把 subscriptionURL 改回直接返回 "/api/sub/"+token，
// TestSubscriptionURLUsesPrimaryDomain 必须变红。

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

// seedDomains 往测试库里插域名行。
func seedDomains(t *testing.T, db *sql.DB, rows ...[3]any) {
	t.Helper()
	for _, r := range rows {
		mustExecTask(t, db,
			"INSERT INTO domains (domain, is_primary, enabled) VALUES (?, ?, ?)", r[0], r[1], r[2])
	}
}

func TestSubscriptionURLUsesPrimaryDomain(t *testing.T) {
	db := newStd02TaskDB(t, "suburl_primary")
	r := std02Runner(t, db, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), CommandDeps{})

	seedDomains(t, db,
		[3]any{"secondary.example.com", 0, 1}, // 启用但不是主域名
		[3]any{"off.example.com", 1, 0},       // 是主域名但被禁用
		[3]any{"panel.example.com", 1, 1},     // 唯一可用的主域名
	)

	got := r.subscriptionURL(context.Background(), "sub_abc123")
	want := "https://panel.example.com/api/sub/sub_abc123"
	if got != want {
		t.Fatalf("订阅链接 = %q，期望 %q", got, want)
	}
}

func TestSubscriptionURLFallsBackWhenNoPrimaryDomain(t *testing.T) {
	db := newStd02TaskDB(t, "suburl_empty")
	r := std02Runner(t, db, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), CommandDeps{})

	got := r.subscriptionURL(context.Background(), "sub_abc123")
	if want := "/api/sub/sub_abc123"; got != want {
		t.Fatalf("未配主域名应退回相对路径 %q，实际 %q", want, got)
	}
	if strings.Contains(got, "https://") {
		t.Fatalf("未配主域名时不能凭空拼出域名: %q", got)
	}
}

func TestSubscriptionURLFallsBackWhenOnlyDisabledPrimary(t *testing.T) {
	db := newStd02TaskDB(t, "suburl_disabled")
	r := std02Runner(t, db, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), CommandDeps{})
	seedDomains(t, db, [3]any{"off.example.com", 1, 0})

	got := r.subscriptionURL(context.Background(), "tok")
	if want := "/api/sub/tok"; got != want {
		t.Fatalf("主域名被禁用时应退回相对路径 %q，实际 %q", want, got)
	}
}

func TestSubscriptionURLNilDB(t *testing.T) {
	r := &commandRunner{deps: CommandDeps{}}
	got := r.subscriptionURL(context.Background(), "tok")
	if want := "/api/sub/tok"; got != want {
		t.Fatalf("DB 为 nil 时应退回相对路径 %q，实际 %q", want, got)
	}
}

// renderNotify 端到端：正文里的 {{subscribe_url}} 也必须是绝对地址。
func TestRenderNotifyUsesAbsoluteSubscribeURL(t *testing.T) {
	db := newStd02TaskDB(t, "suburl_render")
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	r := std02Runner(t, db, now, CommandDeps{})
	seedDomains(t, db, [3]any{"panel.example.com", 1, 1})

	mustExecTask(t, db, "INSERT INTO site_configs (`key`, value) VALUES (?, ?)",
		"notify_traffic_exhausted_body", "<p>订阅地址：{{subscribe_url}}</p>")

	u := &notifyUser{ID: 7, Email: "u7@example.com", Token: "sub_token_x", TrafficLimit: 100}
	got := r.renderNotify(context.Background(), "traffic_exhausted", u)
	if got == nil {
		t.Fatal("renderNotify 返回 nil")
	}
	if !strings.Contains(got.Body, "https://panel.example.com/api/sub/sub_token_x") {
		t.Fatalf("正文应含绝对订阅链接，实际 %q", got.Body)
	}
}
