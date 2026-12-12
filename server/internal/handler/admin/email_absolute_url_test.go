package admin

// 群发邮件里的订阅链接绝对化（T3 订阅 bug 2/2：admin/email.go renderForUser）。
//
// 覆盖：
//   - store 实现 PrimaryDomain 且配了主域名 → https://<domain>/api/sub/<token>
//   - 未配主域名（PrimaryDomain 返回空串）→ 退回相对路径
//   - 主域名查询失败 → 退回相对路径，不 panic、不影响渲染
//   - store 未实现 PrimaryDomain（窄 fake / 局部单测）→ 退回相对路径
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
}

func (f *primaryDomainFake) PrimaryDomain(context.Context) (string, error) {
	return f.domain, f.err
}

func (f *primaryDomainFake) MailConfigMany(_ context.Context, keys []string) (map[string]string, error) {
	return map[string]string{}, nil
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
