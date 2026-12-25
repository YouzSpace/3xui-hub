package admin

// 下发客户端（issue #152）的老数据兼容测试。
//
// 这条最要紧：**库里 client_targets 为 NULL 的老入站，升级后行为必须一字不变**。
// 一旦这里判错，全站所有存量入站会从某几个订阅里消失，用户看到的是「节点全没了」。

import (
	"encoding/json"
	"testing"
)

func TestDecodeClientTargets(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want []string
	}{
		{"空串（老库 NULL）→ 公共组", "", nil},
		{"纯空白 → 公共组", "   ", nil},
		{"JSON null → 公共组", "null", nil},
		{"空数组 → 公共组", "[]", nil},
		{"坏 JSON → 公共组（不能让入站从订阅里消失）", "{oops", nil},
		{"单个客户端", `["clash"]`, []string{"clash"}},
		{"多个客户端按固定顺序", `["singbox","xray"]`, []string{"xray", "singbox"}},
		{"全选 → 归一成公共组", `["xray","clash","singbox","surge"]`, nil},
		{"非法值被丢弃", `["quantumult","clash"]`, []string{"clash"}},
		{"全是非法值 → 公共组", `["quantumult"]`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decodeClientTargets(tc.raw)
			if len(got) != len(tc.want) {
				t.Fatalf("decodeClientTargets(%q) = %v，期望 %v", tc.raw, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("decodeClientTargets(%q) = %v，期望 %v", tc.raw, got, tc.want)
				}
			}
		})
	}
}

func TestEncodeClientTargets(t *testing.T) {
	// 空 / 全选都存 NULL：库里只有一种「不限制」的写法。
	for _, in := range [][]string{nil, {}, {"xray", "clash", "singbox", "surge"}} {
		if v := encodeClientTargets(in); v != nil {
			t.Fatalf("encodeClientTargets(%v) = %v，期望 nil（公共组存 NULL）", in, v)
		}
	}

	v := encodeClientTargets([]string{"singbox", "xray"})
	s, ok := v.(string)
	if !ok {
		t.Fatalf("encodeClientTargets 返回 %T，期望 string", v)
	}
	var back []string
	if err := json.Unmarshal([]byte(s), &back); err != nil {
		t.Fatalf("编码结果不是合法 JSON：%s", s)
	}
	if len(back) != 2 || back[0] != "xray" || back[1] != "singbox" {
		t.Fatalf("往返后 = %v，期望 [xray singbox]", back)
	}
}

func TestClientTargetsInput(t *testing.T) {
	cases := []struct {
		name string
		raw  any
		want []string
	}{
		{"缺失 → 公共组", nil, nil},
		{"空串 → 公共组", "", nil},
		{"单字符串（表单只选一个）", "clash", []string{"clash"}},
		{"[]any", []any{"xray", "singbox"}, []string{"xray", "singbox"}},
		{"[]any 含非字符串", []any{"clash", 1, nil}, []string{"clash"}},
		{"jsArr", jsArr{"singbox"}, []string{"singbox"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := clientTargetsInput(tc.raw)
			if len(got) != len(tc.want) {
				t.Fatalf("clientTargetsInput(%v) = %v，期望 %v", tc.raw, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("clientTargetsInput(%v) = %v，期望 %v", tc.raw, got, tc.want)
				}
			}
		})
	}
}

func TestClientTargetsValid(t *testing.T) {
	if !clientTargetsValid(nil) {
		t.Fatal("空列表（公共组）应当合法")
	}
	for _, ok := range []string{"xray", "clash", "singbox", "surge", " CLASH "} {
		if !clientTargetsValid([]string{ok}) {
			t.Fatalf("%q 应当合法", ok)
		}
	}
	if clientTargetsValid([]string{"quantumult"}) {
		t.Fatal("quantumult 不是合法客户端，应当被拦下")
	}
}

// checkClientCompat 是后端最后一道闸：前端能选的这里必须通过，
// 直接调 API 传非法组合必须被拦下。
func TestCheckClientCompat(t *testing.T) {
	cases := []struct {
		name     string
		targets  []string
		protocol string
		network  string
		wantFail bool
	}{
		// 公共组：三家都要支持
		{"公共组 + vless/ws 通过", nil, "vless", "ws", false},
		{"公共组 + vless/tcp 通过", nil, "vless", "tcp", false},
		{"公共组 + hy2（传输 hysteria）通过", nil, "hysteria", "hysteria", false},
		{"公共组 + vless/xhttp 被拦（sing-box 没有）", nil, "vless", "xhttp", true},

		// 只发 xray：xhttp 可以
		{"只发 xray + vless/xhttp 通过", []string{"xray"}, "vless", "xhttp", false},
		{"只发 xray + trojan/xhttp 通过（xray 支持）", []string{"xray"}, "trojan", "xhttp", false},

		// 只发 mihomo：xhttp 仅 vless
		{"只发 clash + vless/xhttp 通过", []string{"clash"}, "vless", "xhttp", false},
		{"只发 clash + trojan/xhttp 被拦", []string{"clash"}, "trojan", "xhttp", true},

		// 只发 sing-box：xhttp 一律不行
		{"只发 singbox + vless/xhttp 被拦", []string{"singbox"}, "vless", "xhttp", true},
		{"只发 singbox + vless/ws 通过", []string{"singbox"}, "vless", "ws", false},

		// 多选取交集
		{"xray+clash + vless/xhttp 通过", []string{"xray", "clash"}, "vless", "xhttp", false},
		{"xray+singbox + vless/xhttp 被拦（交集无 xhttp）", []string{"xray", "singbox"}, "vless", "xhttp", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg := checkClientCompat(tc.targets, tc.protocol, tc.network)
			if tc.wantFail && msg == "" {
				t.Fatalf("期望被拦下，实际通过")
			}
			if !tc.wantFail && msg != "" {
				t.Fatalf("期望通过，实际报错：%s", msg)
			}
		})
	}
}

// 报错文案要能直接指路（管理员看到得知道改成什么）。
func TestCheckClientCompatMessage(t *testing.T) {
	msg := checkClientCompat(nil, "vless", "xhttp")
	if msg == "" {
		t.Fatal("公共组 + xhttp 应当报错")
	}
	// 文案里要点出「只有哪些客户端支持」，否则管理员只能去猜。
	for _, want := range []string{"Xray", "Clash"} {
		if !containsSub(msg, want) {
			t.Fatalf("报错文案缺 %q：%s", want, msg)
		}
	}
}

func containsSub(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
