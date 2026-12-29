package subscription

import (
	"context"
	"encoding/base64"
	"strings"
	"sync"
	"testing"
	"time"

	"controlhub-server/internal/protocol/shadowsocks/ss2022"
)

const (
	srSS2022Method    = "2022-blake3-aes-256-gcm"
	srSS2022ServerKey = "+/v7+/v7+/v7+/v7+/v7+/v7+/v7+/v7+/v7+/v7+/s="
	srV2rayNUA        = "v2rayNG/1.9.0"
	srShadowrocketUA  = "Shadowrocket/2.2.58 (iPhone; iOS 17.5; Scale/3.00)"
)

func shadowrocketSS2022Repo() *std02Repo {
	repo := newStd02Repo()
	repo.configs = map[string]string{}
	repo.nodes = []Node{{
		ID: 20, Name: "SS 节点", Host: "ss.example.com", Port: 8388,
		Enabled: true, Status: "online", DriverType: "xray",
	}}
	repo.xrayInbounds = map[int64][]XrayInbound{
		20: {{
			ID: 1, NodeID: 20, Tag: "ss", Remark: "SS-2022",
			Protocol: "shadowsocks", Port: 8388, Listen: "0.0.0.0",
			Enabled: true, Sort: 1,
			Settings:       `{"method":"` + srSS2022Method + `","password":"` + srSS2022ServerKey + `"}`,
			StreamSettings: `{"network":"tcp","security":"none"}`,
		}},
	}
	return repo
}

func ss2022LinkOf(t *testing.T, body string) string {
	t.Helper()
	lines := decodeBase64Body(t, body)
	for _, line := range lines {
		if strings.HasPrefix(line, "ss://") {
			return line
		}
	}
	t.Fatalf("订阅里没有 ss:// 链接：%q", lines)
	return ""
}

func ssUserInfoOf(t *testing.T, link string) string {
	t.Helper()
	rest := strings.TrimPrefix(link, "ss://")
	at := strings.IndexByte(rest, '@')
	if at <= 0 {
		t.Fatalf("ss 链接缺少 userinfo：%s", link)
	}
	return rest[:at]
}

func TestShadowrocketSS2022UserInfoBase64URL(t *testing.T) {
	repo := shadowrocketSS2022Repo()
	svc := std02Service(repo, std02Now())
	user, _ := repo.UserByToken(context.Background(), "tok-ok")

	body, err := svc.Generate(context.Background(), user, FormatShadowrocket)
	if err != nil {
		t.Fatalf("生成 Shadowrocket 订阅失败: %v", err)
	}
	link := ss2022LinkOf(t, body)
	userInfo := ssUserInfoOf(t, link)
	clientKey := ss2022.ClientKey(srSS2022Method, user.UUID)
	wantPlain := srSS2022Method + ":" + srSS2022ServerKey + ":" + clientKey
	wantUserInfo := base64.RawURLEncoding.EncodeToString([]byte(wantPlain))

	if userInfo != wantUserInfo {
		t.Fatalf("Shadowrocket SS-2022 userinfo = %q，期望 %q", userInfo, wantUserInfo)
	}
	if strings.ContainsAny(userInfo, "%+/=") {
		t.Fatalf("Shadowrocket userinfo 不应含百分号编码或 base64 特殊字符：%q", userInfo)
	}
	if !strings.HasPrefix(link, "ss://"+userInfo+"@ss.example.com:8388#") {
		t.Fatalf("SS-2022 链接结构异常：%s", link)
	}
	method, password, ok := parseSsCredentials(userInfo)
	if !ok || method != srSS2022Method || password != srSS2022ServerKey+":"+clientKey {
		t.Fatalf("解析 Shadowrocket userinfo 失败：method=%q password=%q ok=%v", method, password, ok)
	}
}

func TestV2rayNSS2022RemainsSIP022(t *testing.T) {
	repo := shadowrocketSS2022Repo()
	svc := std02Service(repo, std02Now())
	user, _ := repo.UserByToken(context.Background(), "tok-ok")

	body, err := svc.Generate(context.Background(), user, FormatBase64)
	if err != nil {
		t.Fatalf("生成 base64 订阅失败: %v", err)
	}
	userInfo := ssUserInfoOf(t, ss2022LinkOf(t, body))
	clientKey := ss2022.ClientKey(srSS2022Method, user.UUID)
	wantUserInfo := ss2022.UserInfo(srSS2022Method, srSS2022ServerKey, clientKey)

	if userInfo != wantUserInfo {
		t.Fatalf("普通 base64 的 SS-2022 userinfo 被改动了：%q，期望 %q", userInfo, wantUserInfo)
	}
	for _, escaped := range []string{"%2B", "%2F", "%3D"} {
		if !strings.Contains(userInfo, escaped) {
			t.Fatalf("普通 base64 的 SS-2022 userinfo 应保留 %s：%q", escaped, userInfo)
		}
	}
}

func TestShadowrocketUACacheIsolation(t *testing.T) {
	fixed := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	repo := shadowrocketSS2022Repo()
	svc := NewService(repo)
	svc.Now = func() time.Time { return fixed }
	h := &Handler{Service: svc, Repo: repo, now: func() time.Time { return fixed }}
	h.limiter = newTokenLimiter(0, clockOf(&h.now))
	h.cache = newRenderCache(300, clockOf(&h.now))

	var mu sync.Mutex
	calls := map[Format]int{}
	h.generator = func(ctx context.Context, u *User, f Format) (generateOutcome, error) {
		mu.Lock()
		calls[f]++
		mu.Unlock()
		return svc.generate(ctx, u, f)
	}

	stdBody := serveShowUA(t, h, "tok-ok", "", srV2rayNUA).Body.String()
	srBody := serveShowUA(t, h, "tok-ok", "", srShadowrocketUA).Body.String()
	if stdBody == srBody {
		t.Fatalf("Shadowrocket 与普通 base64 不应返回相同正文")
	}
	stdUserInfo := ssUserInfoOf(t, ss2022LinkOf(t, stdBody))
	srUserInfo := ssUserInfoOf(t, ss2022LinkOf(t, srBody))
	if !strings.Contains(stdUserInfo, "%") {
		t.Fatalf("v2rayNG 应拿到 SIP022 百分号编码 userinfo：%q", stdUserInfo)
	}
	if strings.ContainsAny(srUserInfo, "%+/=") {
		t.Fatalf("Shadowrocket 应拿到 base64url userinfo：%q", srUserInfo)
	}

	// 同一 token 交替请求：两个方向都不能命中对方的缓存。
	if got := serveShowUA(t, h, "tok-ok", "", srV2rayNUA).Body.String(); got != stdBody {
		t.Fatalf("再次用 v2rayNG UA 拉取时命中了错误缓存")
	}
	if got := serveShowUA(t, h, "tok-ok", "", srShadowrocketUA).Body.String(); got != srBody {
		t.Fatalf("再次用 Shadowrocket UA 拉取时命中了错误缓存")
	}

	mu.Lock()
	defer mu.Unlock()
	if calls[FormatBase64] != 1 {
		t.Fatalf("FormatBase64 应只生成 1 次，实际 %d 次", calls[FormatBase64])
	}
	if calls[FormatShadowrocket] != 1 {
		t.Fatalf("FormatShadowrocket 应只生成 1 次，实际 %d 次", calls[FormatShadowrocket])
	}
}

func TestShadowrocketUAExplicitClashStillUsesClash(t *testing.T) {
	fixed := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	repo := shadowrocketSS2022Repo()
	repo.configs = map[string]string{"sub_clash_enabled": "1"}
	svc := NewService(repo)
	svc.Now = func() time.Time { return fixed }
	h := &Handler{Service: svc, Repo: repo, now: func() time.Time { return fixed }}
	h.limiter = newTokenLimiter(0, clockOf(&h.now))
	h.cache = newRenderCache(0, clockOf(&h.now))
	h.generator = svc.generate

	w := serveShowUA(t, h, "tok-ok", "clash=1", srShadowrocketUA)
	if w.Code != 200 || w.Header().Get("X-CH-Code") != "0" {
		t.Fatalf("Shadowrocket 显式 clash 订阅失败：HTTP %d, X-CH-Code=%q, body=%q", w.Code, w.Header().Get("X-CH-Code"), w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/yaml; charset=UTF-8" {
		t.Fatalf("显式 ?clash=1 应返回 YAML，实际 Content-Type=%q", ct)
	}
	user, _ := repo.UserByToken(context.Background(), "tok-ok")
	clientKey := ss2022.ClientKey(srSS2022Method, user.UUID)
	wantPassword := "password: " + srSS2022ServerKey + ":" + clientKey
	if !strings.Contains(w.Body.String(), wantPassword) {
		t.Fatalf("Clash 订阅应输出解码后的 SS-2022 密码；正文=%s", w.Body.String())
	}
}
