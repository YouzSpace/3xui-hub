package payment

import (
	"context"
	"testing"
)

func TestPayindexEmptyAPIKeyRejectsPay(t *testing.T) {
	d := &PayindexDriver{}
	cfg := Config{Gateway: "https://pay.example.test", MemberID: "m1", BankCode: "alipay"}
	res := d.Pay(context.Background(), PayRequest{
		Order:     Order{OrderNo: "20261103100000000001", Amount: "10.00"},
		NotifyURL: "https://example.test/notify",
		ReturnURL: "/",
	}, cfg)
	if res.Err == nil || res.Success {
		t.Fatalf("空 api_key 必须拒绝下单, 实际 %+v", res)
	}
}

func TestPayindexEmptyAPIKeyRejectsVerify(t *testing.T) {
	d := &PayindexDriver{}
	data := map[string]string{
		"memberid": "m1", "orderid": "o1", "amount": "10.00",
		"transaction_id": "t1", "datetime": "2026-11-03 10:00:00", "returncode": "00",
	}
	data["sign"] = signSelected(data, callbackSignFields, "", SignEncodeRaw)
	if d.VerifySignature(data, Config{MemberID: "m1"}) {
		t.Fatalf("空 api_key 不得验签通过")
	}
}

func TestEpayEmptyAPIKeyRejectsPay(t *testing.T) {
	d := &EpayV1Driver{}
	cfg := Config{Gateway: "https://pay.example.test", MemberID: "m1", BankCode: "alipay"}
	res := d.Pay(context.Background(), PayRequest{
		Order:     Order{OrderNo: "20261103100000000002", Amount: "10.00"},
		NotifyURL: "https://example.test/notify",
		ReturnURL: "/",
	}, cfg)
	if res.Err == nil || res.Success {
		t.Fatalf("空 api_key 必须拒绝下单, 实际 %+v", res)
	}
}

func TestEpayEmptyAPIKeyRejectsVerify(t *testing.T) {
	d := &EpayV1Driver{}
	data := map[string]string{
		"pid": "m1", "trade_no": "t1", "out_trade_no": "o1",
		"type": "alipay", "name": "p", "money": "10.00", "trade_status": "TRADE_SUCCESS",
	}
	data["sign"] = EpaySignParams(data, "")
	if d.VerifySignature(data, Config{MemberID: "m1"}) {
		t.Fatalf("空 api_key 不得验签通过")
	}
}
