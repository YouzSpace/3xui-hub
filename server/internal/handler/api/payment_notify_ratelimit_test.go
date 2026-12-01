package api

// 支付回调限流的专项用例（安全改造 2026-12，任务 A6）：
// 超限必须返回**纯文本 FAIL** + HTTP 200，而不是 429。
//
// 为什么单独钉这一条：网关只认响应体里的 OK/FAIL/success/fail 几个字母，
// 回 429 会被当成「暂时故障」无限重推，把限流变成放大器。这个文件就是那条
// 「网关语义优先于 HTTP 语义」的回归。

import (
	"net/http"
	"strings"
	"testing"
)

func TestPaymentNotifyOverLimitReturnsPlainFAIL(t *testing.T) {
	h, store := newNotifyFixture(t, map[string]string{"rate_payment_notify_per_minute": "2"})
	const ip = "198.51.100.44"

	// 前两次在额度内：照常走 HandleNotify（订单不存在 → FAIL，但这是业务应答）。
	for i := 0; i < 2; i++ {
		rec := doPOST(h.handlePaymentNotify, "/api/payment/notify", ip, "out_trade_no=nope")
		if rec.Code != http.StatusOK {
			t.Fatalf("额度内第 %d 次应 HTTP 200，得到 %d", i+1, rec.Code)
		}
	}

	// 第 3 次超限：HTTP 200 + 纯文本 FAIL（不是 JSON、不是 429）。
	rec := doPOST(h.handlePaymentNotify, "/api/payment/notify", ip, "out_trade_no=nope")
	if rec.Code != http.StatusOK {
		t.Fatalf("超限时必须 HTTP 200（网关只看 body），得到 %d", rec.Code)
	}
	body := strings.TrimSpace(rec.Body.String())
	if body != "FAIL" {
		t.Fatalf("超限应答应为纯文本 FAIL，得到 %q", body)
	}
	if strings.Contains(body, "{") {
		t.Fatalf("回调应答不能是 JSON 信封，得到 %q", body)
	}
	// Content-Type 与正常回调一致（text/html），网关不会因限流看到不同的响应类型。
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("Content-Type 应为 text/html，得到 %q", ct)
	}
	// 关键区分点：限流命中时**不查订单**，所以 OrderByNo 只被前两次调用。
	// 没有这条断言，「限流 FAIL」和「订单不存在 FAIL」在响应上无法区分，
	// 变异验证（删掉限流调用）测不出来。
	if store.lookups != 2 {
		t.Fatalf("限流命中后不应再查订单：期望 OrderByNo 调用 2 次，实际 %d 次", store.lookups)
	}
}

func TestPaymentNotifyToggleOffNeverLimits(t *testing.T) {
	h, _ := newNotifyFixture(t, map[string]string{
		"rate_payment_notify_enabled":    "0",
		"rate_payment_notify_per_minute": "1",
	})
	const ip = "198.51.100.45"
	for i := 0; i < 5; i++ {
		rec := doPOST(h.handlePaymentNotify, "/api/payment/notify", ip, "out_trade_no=nope")
		if rec.Code != http.StatusOK {
			t.Fatalf("开关关闭时第 %d 次应 HTTP 200，得到 %d", i+1, rec.Code)
		}
	}
}
