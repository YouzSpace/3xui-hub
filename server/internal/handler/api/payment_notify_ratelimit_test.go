package api

// 支付回调限流的专项用例。
//
// 两条口径（Issue #187）：
//   - §五：payment_notify 的 2 个配置键并入收敛表 —— **不再从 site_configs 读**，
//     阈值写死在代码里（paymentNotifyPerMinute）。
//   - §六：支付回调是「必须写死、不暴露成配置的排除项」，但它仍是公开写接口，
//     必须有频率上限，不能因为「跳过全局限流」就变成无上限。
//
// 还要钉住网关语义：超限返回**纯文本 FAIL** + HTTP 200，不是 429 ——
// 网关只认响应体里的 OK/FAIL，回 429 会被当成「暂时故障」无限重推。

import (
	"net/http"
	"strings"
	"testing"
)

// TestPaymentNotifyOverLimitReturnsPlainFAIL 验证超限时的应答形态与「不再查订单」。
func TestPaymentNotifyOverLimitReturnsPlainFAIL(t *testing.T) {
	h, store := newNotifyFixture(t, nil)
	const ip = "198.51.100.44"

	// 打满额度（paymentNotifyPerMinute 次）—— 每次都照常走 HandleNotify。
	for i := 0; i < paymentNotifyPerMinute; i++ {
		rec := doPOST(h.handlePaymentNotify, "/api/payment/notify", ip, "out_trade_no=nope")
		if rec.Code != http.StatusOK {
			t.Fatalf("额度内第 %d 次应 HTTP 200，得到 %d", i+1, rec.Code)
		}
	}
	if store.lookups != paymentNotifyPerMinute {
		t.Fatalf("额度内应查订单 %d 次，实际 %d 次", paymentNotifyPerMinute, store.lookups)
	}

	// 第 N+1 次超限：HTTP 200 + 纯文本 FAIL（不是 JSON、不是 429）。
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
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("Content-Type 应为 text/html，得到 %q", ct)
	}
	// 关键区分点：限流命中时**不查订单**。
	// 没有这条断言，「限流 FAIL」和「订单不存在 FAIL」在响应上无法区分，
	// 变异验证（删掉限流调用）测不出来。
	if store.lookups != paymentNotifyPerMinute {
		t.Fatalf("限流命中后不应再查订单：期望 OrderByNo 调用 %d 次，实际 %d 次",
			paymentNotifyPerMinute, store.lookups)
	}
}

// TestPaymentNotifyThresholdNotConfigurable 验证阈值不再受 site_configs 影响。
//
// Issue #187 §五把 rate_payment_notify_per_minute 从键表里删了；即使库里还留着
// 历史值（老部署升级上来时常见），也必须**完全无效** —— 否则「参数收敛」没落地。
func TestPaymentNotifyThresholdNotConfigurable(t *testing.T) {
	// 故意写一个极小的历史值：若代码仍在读它，第一次就会被限掉。
	h, _ := newNotifyFixture(t, map[string]string{
		"rate_payment_notify_per_minute": "1",
		"rate_payment_notify_enabled":    "0",
	})
	const ip = "198.51.100.46"

	// 前两次必须都放行（说明历史键既没把阈值压到 1，开关也没生效）。
	for i := 0; i < 2; i++ {
		rec := doPOST(h.handlePaymentNotify, "/api/payment/notify", ip, "out_trade_no=nope")
		if rec.Code != http.StatusOK {
			t.Fatalf("第 %d 次应 HTTP 200，得到 %d", i+1, rec.Code)
		}
		if strings.TrimSpace(rec.Body.String()) != "FAIL" {
			t.Fatalf("第 %d 次应走到 HandleNotify（订单不存在 → FAIL），实际 body=%q",
				i+1, rec.Body.String())
		}
	}
}
