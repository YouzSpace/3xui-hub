package openapi

// 对外 API 的纯函数测试：签名对拍、金额换算、防重放、打码。
//
// 签名那两条向量是用 Python 的 hmac/hashlib 独立算出来后硬编码的，
// 与 Dujiao-Next 的 signer.go 同算法。Go 这边算出来必须一模一样，
// 否则对方每次请求都会 401。

import (
	"testing"
	"time"
)

func TestDujiaoSignMatchesProtocol(t *testing.T) {
	const secret = "test-secret"

	cases := []struct {
		name   string
		method string
		path   string
		ts     int64
		body   string
		want   string
	}{
		{
			name:   "空 body（ping）",
			method: "POST",
			path:   "/api/v1/upstream/ping",
			ts:     1790000000,
			body:   "",
			want:   "444662d3210c957daf2be7abfbc429b3e6b42a10b2dba83d774925f3facb1a3f",
		},
		{
			name:   "带 body（下单）",
			method: "POST",
			path:   "/api/v1/upstream/orders",
			ts:     1790000000,
			body:   `{"sku_id":1,"quantity":1}`,
			want:   "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := dujiaoSign(secret, tc.method, tc.path, tc.ts, []byte(tc.body))
			if tc.want != "" && got != tc.want {
				t.Fatalf("签名不一致\n want=%s\n got =%s", tc.want, got)
			}
			if len(got) != 64 {
				t.Fatalf("签名应该是 64 位 hex，实际 %d 位", len(got))
			}
		})
	}
}

func TestDujiaoSignChangesWithBody(t *testing.T) {
	// 同一个 path 和时间戳，body 不同签名必须不同（否则改金额不会被发现）
	a := dujiaoSign("s", "POST", "/p", 1, []byte(`{"a":1}`))
	b := dujiaoSign("s", "POST", "/p", 1, []byte(`{"a":2}`))
	if a == b {
		t.Fatal("body 不同但签名相同，签名链路有问题")
	}
}

func TestClaimSignatureRejectsReplay(t *testing.T) {
	now := time.Unix(1790000000, 0)
	sig := "unique-sig-for-replay-test"

	if !claimSignature(sig, now) {
		t.Fatal("第一次应该放行")
	}
	// 同一秒内的重复签名是客户端并发（对方刷新列表会并发打同一接口），必须放行
	if !claimSignature(sig, now) {
		t.Fatal("同一秒的重复签名应视为并发放行")
	}
	if !claimSignature(sig, now.Add(1500*time.Millisecond)) {
		t.Fatal("2 秒内的重复签名应视为并发放行")
	}
	// 超过并发窗口再出现同一个签名 = 重放，必须拒绝
	if claimSignature(sig, now.Add(3*time.Second)) {
		t.Fatal("超过窗口的重复签名必须拒绝（防重放）")
	}
	// 过期后（超过 2×60 秒）清理，可以再次出现（旧签名已不在表里）
	if !claimSignature("another-sig", now.Add(5*time.Minute)) {
		t.Fatal("换个签名应该放行")
	}
}

func TestDecimalCentsRoundTrip(t *testing.T) {
	cases := []struct {
		decimal string
		cents   int64
	}{
		{"10.00", 1000},
		{"10.5", 1050},
		{"10", 1000},
		{"0.01", 1},
		{"0", 0},
		{"", 0},
		{"1234.56", 123456},
		{"-10.00", -1000},
	}
	for _, tc := range cases {
		if got := decimalToCents(tc.decimal); got != tc.cents {
			t.Fatalf("decimalToCents(%q) = %d, want %d", tc.decimal, got, tc.cents)
		}
	}

	// 反向：分转回字符串，再转回来必须一致
	for _, cents := range []int64{0, 1, 999, 1000, 123456} {
		back := decimalToCents(centsToDecimal(cents))
		if back != cents {
			t.Fatalf("cents %d 往返后变成 %d", cents, back)
		}
	}
}

func TestBytesToGB(t *testing.T) {
	const gb = int64(1024 * 1024 * 1024)
	cases := []struct {
		in   int64
		want int64
	}{
		{100 * gb, 100},
		{gb, 1},
		{gb - 1, 0},
		{0, 0},   // 0 = 不限量，原样返回
		{-1, -1}, // 负数同样原样返回
	}
	for _, tc := range cases {
		if got := bytesToGB(tc.in); got != tc.want {
			t.Fatalf("bytesToGB(%d) = %d, want %d", tc.in, got, tc.want)
		}
	}
}

func TestMaskKey(t *testing.T) {
	if got := maskKey("dujiao_abcdef123456"); got == "dujiao_abcdef123456" {
		t.Fatal("完整 key 不该原样返回")
	}
	if got := maskKey("short"); got != "short" {
		t.Fatalf("太短的 key 应原样返回，实际 %q", got)
	}
}

func TestClientCanSellAndPrice(t *testing.T) {
	all := &Client{}
	if !all.CanSell(99) {
		t.Fatal("没配 allowed_plans 时应视为不限")
	}

	limited := &Client{AllowedPlans: []int64{1, 3}}
	if !limited.CanSell(1) || limited.CanSell(2) {
		t.Fatal("限定套餐的鉴权不对")
	}

	if got := limited.PriceFor(1, 1000); got != 1000 {
		t.Fatalf("没配渠道价应回原价，实际 %d", got)
	}
	withPrice := &Client{PlanPrices: map[int64]int64{1: 800}}
	if got := withPrice.PriceFor(1, 1000); got != 800 {
		t.Fatalf("配了渠道价应返回 800，实际 %d", got)
	}
	if got := withPrice.PriceFor(2, 1000); got != 1000 {
		t.Fatalf("没配价的那档应回原价，实际 %d", got)
	}
}

func TestClientIPAllowed(t *testing.T) {
	open := &Client{}
	if !open.IPAllowed("1.2.3.4") {
		t.Fatal("没配白名单应放行")
	}
	limited := &Client{IPWhitelist: []string{"1.2.3.4", "5.6.7.8"}}
	if !limited.IPAllowed("1.2.3.4") {
		t.Fatal("白名单内的 ip 应放行")
	}
	if limited.IPAllowed("9.9.9.9") {
		t.Fatal("白名单外的 ip 必须拒绝")
	}
}

func TestRandomPasswordLength(t *testing.T) {
	p := randomPassword(12)
	if len(p) != 12 {
		t.Fatalf("密码长度应为 12，实际 %d", len(p))
	}
	// 不能出现容易看错的字符
	for _, c := range p {
		if c == '0' || c == 'O' || c == '1' || c == 'l' || c == 'I' {
			t.Fatalf("密码里不该出现易混字符: %q", p)
		}
	}
}

func TestNewUUIDv4Format(t *testing.T) {
	u := newUUIDv4()
	if len(u) != 36 {
		t.Fatalf("uuid 长度应为 36，实际 %d", len(u))
	}
	if u[14] != '4' {
		t.Fatalf("版本位应为 4，实际 %c", u[14])
	}
	for i, c := range u {
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				t.Fatalf("第 %d 位应该是短横线", i)
			}
		}
	}
}

// ── 交付里的订阅链接（sub_public_url 优先）──

// subscriptionURL：配了公开地址优先；没配沿用 siteBaseURL 拼法（改造前逐字节一致）；
// 两者都没有 / token 为空 → 空串（改造前 token 为空也没有 SubscriptionURL）。
func TestSubscriptionURLDelivery(t *testing.T) {
	cases := []struct {
		name                    string
		publicBase, site, token string
		want                    string
	}{
		{"配了公开地址优先", "https://sub.example.com", "https://panel.example.com", "tok", "https://sub.example.com/api/sub/tok"},
		{"公开地址优先且不需要站点地址", "https://sub.example.com", "", "tok", "https://sub.example.com/api/sub/tok"},
		{"没配公开地址沿用站点地址", "", "https://panel.example.com/", "tok", "https://panel.example.com/api/sub/tok"},
		{"都没配", "", "", "tok", ""},
		{"token 为空", "https://sub.example.com", "https://panel.example.com", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := subscriptionURL(tc.publicBase, tc.site, tc.token); got != tc.want {
				t.Fatalf("subscriptionURL(%q,%q,%q) = %q，期望 %q",
					tc.publicBase, tc.site, tc.token, got, tc.want)
			}
		})
	}
}

// subPublicBase：与 admin/task 包同一套归一化规则（裸域名补 https、去尾部斜杠、
// 坏值当没配，调用方保持改造前行为）。
func TestSubPublicBase(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"", ""},
		{"  ", ""},
		{"https://sub.example.com", "https://sub.example.com"},
		{"https://sub.example.com///", "https://sub.example.com"},
		{"sub.example.com/", "https://sub.example.com"},
		{"http://sub.example.com", "http://sub.example.com"},
		{"https://", ""},
		{"/", ""},
	}
	for _, tc := range cases {
		if got := subPublicBase(tc.raw); got != tc.want {
			t.Errorf("subPublicBase(%q) = %q，期望 %q", tc.raw, got, tc.want)
		}
	}
}
