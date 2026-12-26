package admin

// 群发邮件里的订阅链接绝对化（T3 订阅 bug 2/2：admin/email.go renderForUser）。
//
// 覆盖：
//   - store 实现 PrimaryDomain 且配了主域名 → https://<domain>/api/sub/<token>
//   - 未配主域名（PrimaryDomain 返回空串）→ 退回相对路径
//   - 主域名查询失败 → 退回相对路径，不 panic、不影响渲染
//   - store 未实现 PrimaryDomain（窄 fake / 局部单测）→ 退回相对路径
//   - 配了 sub_public_url（完整地址 / 裸域名 / 尾部斜杠）→ 优先用它拼
//   - 没配 sub_public_url → 输出与改造前 absoluteSubURL 逐字节一致
//   - 读 sub_public_url 失败 → 只记日志，退回主域名，渲染不失败
//
// 变异锚点：把 renderForUser 里的 absoluteSubURL(...) 改回 "/api/sub/"+token，
// TestRenderForUserUsesAbsoluteSubscribeURL 必须变红。

import (
	"context"
	"errors"
	"io"
	"log"
	"strings"
	"testing"
	"time"
)

// primaryDomainFake 只实现渲染用到的两个方法：PrimaryDomain（可选能力）与 siteTitle 读的配置。
type primaryDomainFake struct {
	MailStore
	domain string
	err    error
	// cfg 是按请求键返回的 site_configs（sub_public_url / site_title 都从这里取）。
	cfg map[string]string
	// cfgErr 模拟 site_configs 查询失败。
	cfgErr error
}

func (f *primaryDomainFake) PrimaryDomain(context.Context) (string, error) {
	return f.domain, f.err
}

func (f *primaryDomainFake) MailConfigMany(_ context.Context, keys []string) (map[string]string, error) {
	if f.cfgErr != nil {
		return nil, f.cfgErr
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = f.cfg[k]
	}
	return out, nil
}

// renderDomain 组装一个只用于渲染的 MailDomain（不排队、不发信）。
func renderDomain(store MailStore) *MailDomain {
	return NewMailDomain(MailDeps{
		Store:     store,
		Transport: nopTransport{},
		Queue:     nopMailQueue{},
		Now:       func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) },
		Logger:    log.New(io.Discard, "", 0),
	})
}

type nopTransport struct{}

func (nopTransport) Send(SMTPSettings, string, string, string) error { return nil }

// renderHTML 用固定模板渲染一封，取出 {{subscribe_url}} 的落点。
func renderHTML(t *testing.T, store MailStore) string {
	t.Helper()
	d := renderDomain(store)
	user := MailUser{ID: 7, Email: "u7@example.com", Token: "sub_token_x"}
	return d.renderForUser(context.Background(), "<p>{{subscribe_url}}</p>", user,
		time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
}

func TestRenderForUserUsesAbsoluteSubscribeURL(t *testing.T) {
	html := renderHTML(t, &primaryDomainFake{domain: "panel.example.com"})
	if !strings.Contains(html, "https://panel.example.com/api/sub/sub_token_x") {
		t.Fatalf("群发正文应含绝对订阅链接，实际 %q", html)
	}
}

func TestRenderForUserFallsBackWhenNoPrimaryDomain(t *testing.T) {
	html := renderHTML(t, &primaryDomainFake{})
	if !strings.Contains(html, "/api/sub/sub_token_x") {
		t.Fatalf("未配主域名时应保留相对路径，实际 %q", html)
	}
	if strings.Contains(html, "https://") {
		t.Fatalf("未配主域名时不能凭空拼出域名: %q", html)
	}
}

func TestRenderForUserFallsBackOnDomainQueryError(t *testing.T) {
	html := renderHTML(t, &primaryDomainFake{err: errors.New("db down")})
	if !strings.Contains(html, "/api/sub/sub_token_x") {
		t.Fatalf("查主域名失败应退回相对路径，实际 %q", html)
	}
}

// 窄 fake 不实现 PrimaryDomain：类型断言失败也要安全退回，不能 panic。
func TestRenderForUserWithoutPrimaryDomainCapability(t *testing.T) {
	html := renderHTML(t, &fakeCaptchaStore{cfg: map[string]string{}})
	if !strings.Contains(html, "/api/sub/sub_token_x") {
		t.Fatalf("store 无该能力时应退回相对路径，实际 %q", html)
	}
}

// 域名返回空串（domains 表没有可用行）：同样退回相对路径。
func TestRenderForUserEmptyPrimaryDomain(t *testing.T) {
	html := renderHTML(t, &primaryDomainFake{domain: "   "})
	if !strings.Contains(html, "/api/sub/sub_token_x") || strings.Contains(html, "https://") {
		t.Fatalf("空域名应按未配置处理，实际 %q", html)
	}
}

// absoluteSubURL 本身的边界：空白域名按未配置处理，token 原样拼接。
func TestAbsoluteSubURL(t *testing.T) {
	cases := []struct{ domain, want string }{
		{"panel.example.com", "https://panel.example.com/api/sub/t"},
		{"  panel.example.com  ", "https://panel.example.com/api/sub/t"},
		{"", "/api/sub/t"},
		{"   ", "/api/sub/t"},
	}
	for _, tc := range cases {
		if got := absoluteSubURL(tc.domain, "t"); got != tc.want {
			t.Errorf("absoluteSubURL(%q) = %q，期望 %q", tc.domain, got, tc.want)
		}
	}
}

// 配了 sub_public_url 时优先用它拼订阅链接（面板挂在反代/独立订阅域名后）。
//
// 断言整封正文而不是 Contains：确保没有把「主域名 + 公开地址」拼在一块。
func TestRenderForUserUsesConfiguredPublicURL(t *testing.T) {
	cases := []struct{ name, cfg, want string }{
		{"完整地址", "https://sub.example.com", "https://sub.example.com/api/sub/sub_token_x"},
		{"裸域名补 https", "sub.example.com", "https://sub.example.com/api/sub/sub_token_x"},
		{"去尾部斜杠与空白", "  https://sub.example.com///  ", "https://sub.example.com/api/sub/sub_token_x"},
		{"保留 http scheme", "http://sub.example.com", "http://sub.example.com/api/sub/sub_token_x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			html := renderHTML(t, &primaryDomainFake{
				domain: "panel.example.com",
				cfg:    map[string]string{"sub_public_url": tc.cfg},
			})
			if want := "<p>" + tc.want + "</p>"; html != want {
				t.Fatalf("群发正文 = %q，期望 %q", html, want)
			}
		})
	}
}

// 配了 sub_public_url 而主域名查不到：仍要绝对链接 —— 这正是这个配置存在的意义。
func TestRenderForUserConfiguredPublicURLWithoutPrimaryDomain(t *testing.T) {
	html := renderHTML(t, &primaryDomainFake{cfg: map[string]string{"sub_public_url": "sub.example.com"}})
	if want := "<p>https://sub.example.com/api/sub/sub_token_x</p>"; html != want {
		t.Fatalf("配了公开地址但没主域名时正文 = %q，期望 %q", html, want)
	}
}

// 没配 sub_public_url（键缺失/空白）必须与改造前逐字节一致。
func TestRenderForUserNoPublicURLIsByteIdenticalToLegacy(t *testing.T) {
	for _, cfg := range []map[string]string{nil, {"sub_public_url": ""}, {"sub_public_url": "   "}} {
		html := renderHTML(t, &primaryDomainFake{domain: "panel.example.com", cfg: cfg})
		want := "<p>" + absoluteSubURL("panel.example.com", "sub_token_x") + "</p>"
		if html != want {
			t.Fatalf("cfg=%v 时正文 = %q，期望与改造前一致 %q", cfg, html, want)
		}
	}
}

// 读 sub_public_url 失败：只记日志，退回主域名并正常渲染（不能把发信搞失败）。
func TestRenderForUserFallsBackWhenPublicURLReadFails(t *testing.T) {
	html := renderHTML(t, &primaryDomainFake{
		domain: "panel.example.com",
		cfgErr: errors.New("site_configs down"),
	})
	want := "<p>https://panel.example.com/api/sub/sub_token_x</p>"
	if html != want {
		t.Fatalf("读配置失败时正文 = %q，期望退回主域名 %q", html, want)
	}
}

// absoluteSubURLFrom：没配/坏值走主域名，配了走公开地址。
func TestAbsoluteSubURLFrom(t *testing.T) {
	cases := []struct {
		name                     string
		publicURL, domain, token string
		want                     string
	}{
		{"没配走主域名", "", "panel.example.com", "t", "https://panel.example.com/api/sub/t"},
		{"没配且没主域名", "  ", "", "t", "/api/sub/t"},
		{"配了完整地址", "https://sub.example.com/", "panel.example.com", "t", "https://sub.example.com/api/sub/t"},
		{"配了裸域名", "sub.example.com", "", "t", "https://sub.example.com/api/sub/t"},
		{"坏值只剩 scheme 当没配", "https://", "panel.example.com", "t", "https://panel.example.com/api/sub/t"},
		{"坏值只有斜杠当没配", "/", "", "t", "/api/sub/t"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := absoluteSubURLFrom(tc.publicURL, tc.domain, tc.token); got != tc.want {
				t.Fatalf("absoluteSubURLFrom(%q,%q,%q) = %q，期望 %q",
					tc.publicURL, tc.domain, tc.token, got, tc.want)
			}
		})
	}
}
