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

// ── sub_public_url 优先（站点对外公开地址）──

// seedSubPublicURL 写 site_configs.sub_public_url。
func seedSubPublicURL(t *testing.T, db *sql.DB, v string) {
	t.Helper()
	mustExecTask(t, db, "INSERT INTO site_configs (`key`, value) VALUES (?, ?)",
		"sub_public_url", v)
}

// 配了公开地址 → 优先于 domains 主域名，且尾部斜杠归一化。
func TestSubscriptionURLPrefersPublicURL(t *testing.T) {
	db := newStd02TaskDB(t, "suburl_public")
	r := std02Runner(t, db, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), CommandDeps{})
	seedDomains(t, db, [3]any{"panel.example.com", 1, 1})
	seedSubPublicURL(t, db, "https://sub.example.com/")

	got := r.subscriptionURL(context.Background(), "tok")
	if want := "https://sub.example.com/api/sub/tok"; got != want {
		t.Fatalf("订阅链接 = %q，期望优先用公开地址 %q", got, want)
	}
}

// 裸域名也要补 https；没有主域名也能拼出绝对链接。
func TestSubscriptionURLPublicURLBareDomainWithoutDomain(t *testing.T) {
	db := newStd02TaskDB(t, "suburl_public_bare")
	r := std02Runner(t, db, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), CommandDeps{})
	seedSubPublicURL(t, db, "  sub.example.com/  ")

	got := r.subscriptionURL(context.Background(), "tok")
	if want := "https://sub.example.com/api/sub/tok"; got != want {
		t.Fatalf("裸域名公开地址应补 https，实际 %q，期望 %q", got, want)
	}
}

// 配了空白值 = 没配：仍按 domains 主域名拼，与改造前逐字节一致。
func TestSubscriptionURLBlankPublicURLKeepsPrimaryDomain(t *testing.T) {
	db := newStd02TaskDB(t, "suburl_public_blank")
	r := std02Runner(t, db, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), CommandDeps{})
	seedDomains(t, db, [3]any{"panel.example.com", 1, 1})
	seedSubPublicURL(t, db, "   ")

	got := r.subscriptionURL(context.Background(), "tok")
	if want := "https://panel.example.com/api/sub/tok"; got != want {
		t.Fatalf("空白公开地址应按主域名拼 %q，实际 %q", want, got)
	}
}

// 读 site_configs 失败（表没了/库抖动）：只记日志并退回主域名，通知不能因此缺链接。
func TestSubscriptionURLFallsBackWhenPublicURLReadFails(t *testing.T) {
	db := newStd02TaskDB(t, "suburl_public_err")
	var logged bool
	r := std02Runner(t, db, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), CommandDeps{
		Logf: func(string, ...any) { logged = true },
	})
	seedDomains(t, db, [3]any{"panel.example.com", 1, 1})
	mustExecTask(t, db, "DROP TABLE site_configs")

	got := r.subscriptionURL(context.Background(), "tok")
	if want := "https://panel.example.com/api/sub/tok"; got != want {
		t.Fatalf("读配置失败应退回主域名 %q，实际 %q", want, got)
	}
	if !logged {
		t.Fatal("读配置失败应记日志（不能静默吞掉）")
	}
}

// 纯函数：与 admin/openapi 同一套归一化规则。
func TestSubPublicBase(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"", ""},
		{"   ", ""},
		{"https://sub.example.com", "https://sub.example.com"},
		{"https://sub.example.com///", "https://sub.example.com"},
		{"sub.example.com/", "https://sub.example.com"},
		{"http://sub.example.com", "http://sub.example.com"},
		{"https://", ""}, // 坏值当没配，不能拼出 https:///api/sub/...
		{"/", ""},
	}
	for _, tc := range cases {
		if got := subPublicBase(tc.raw); got != tc.want {
			t.Errorf("subPublicBase(%q) = %q，期望 %q", tc.raw, got, tc.want)
		}
	}
}
