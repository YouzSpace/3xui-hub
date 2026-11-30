package subscription

// 客户端下发过滤（issue #152）的回归测试。
//
// 三条必须钉死的行为：
//  1. 老数据（client_targets 为空）= 公共组 = 三个格式都照常下发，正文逐字不变；
//  2. 指定了目标 → 只有目标内的格式能看到它，其它格式计入 skipped；
//  3. HY2 是三家内核全支持的协议，任何情况下都不得被这条过滤误杀。

import (
	"context"
	"testing"

	"controlhub-server/internal/clientmatrix"
)

// xrayInboundRepo 是只提供 XrayInbounds 的最小仓库（其余方法返回零值）。
type xrayInboundRepo struct {
	*fakeRepo
	inbounds []XrayInbound
}

func (r *xrayInboundRepo) XrayInbounds(context.Context, int64) ([]XrayInbound, error) {
	return r.inbounds, nil
}

func newInboundRepo(inbounds ...XrayInbound) *xrayInboundRepo {
	return &xrayInboundRepo{fakeRepo: &fakeRepo{}, inbounds: inbounds}
}

// vlessInbound 造一条 vless 入站；targets 为空 = 公共组。
func vlessInbound(id int64, targets ...string) XrayInbound {
	return XrayInbound{
		ID:            id,
		NodeID:        1,
		Tag:           "vless-" + itoa(id),
		Protocol:      "vless",
		Port:          4432 + id,
		Listen:        "0.0.0.0",
		Settings:      `{}`,
		StreamSettings: `{"network":"tcp","security":"none"}`,
		ClientTargets: targets,
		Enabled:       true,
	}
}

// hy2Inbound 造一条 hysteria2 入站。
func hy2Inbound(id int64, targets ...string) XrayInbound {
	return XrayInbound{
		ID:             id,
		NodeID:         1,
		Tag:            "hy2-" + itoa(id),
		Protocol:       "hysteria",
		Port:           20000 + id,
		Listen:         "0.0.0.0",
		Settings:       `{"version":2}`,
		StreamSettings: `{"network":"hysteria","security":"tls"}`,
		ClientTargets:  targets,
		Enabled:        true,
	}
}

func testNode() Node {
	return Node{ID: 1, Name: "N1", Host: "1.2.3.4", Enabled: true, Status: "online", DriverType: "xray"}
}

func clientTargetsUser() *User { return &User{ID: 7, UUID: "11111111-2222-3333-4444-555555555555"} }

// 老数据兼容：client_targets 为空的入站，三个格式都必须照常下发。
func TestClientTargetsLegacyUnrestricted(t *testing.T) {
	repo := newInboundRepo(vlessInbound(1), hy2Inbound(2))
	node, user := testNode(), clientTargetsUser()

	for _, format := range []Format{FormatBase64, FormatClash, FormatSingbox} {
		t.Run(string(format), func(t *testing.T) {
			skipped := newSkipStats()
			uris, err := xraySubscriptionURIs(node, user, nil, nil, nil, context.Background(), repo, ClientForFormat(format), skipped)
			if err != nil {
				t.Fatalf("取链接失败: %v", err)
			}
			if len(uris) != 2 {
				t.Fatalf("老数据（未分组）应下发全部 2 条入站，实际 %d 条：%v", len(uris), uris)
			}
			if skipped.sum() != 0 {
				t.Fatalf("老数据不该有任何跳过，实际 %d（%s）", skipped.sum(), skipped.String())
			}
		})
	}
}

// 指定目标 → 只有目标内的格式能看到它。
func TestClientTargetsFilter(t *testing.T) {
	// 这条只发给 mihomo。
	repo := newInboundRepo(vlessInbound(1, "clash"))
	node, user := testNode(), clientTargetsUser()

	cases := []struct {
		format   Format
		wantURIs int
		wantSkip int
	}{
		{FormatClash, 1, 0},
		{FormatBase64, 0, 1},
		{FormatSingbox, 0, 1},
	}
	for _, tc := range cases {
		t.Run(string(tc.format), func(t *testing.T) {
			skipped := newSkipStats()
			uris, err := xraySubscriptionURIs(node, user, nil, nil, nil, context.Background(), repo, ClientForFormat(tc.format), skipped)
			if err != nil {
				t.Fatalf("取链接失败: %v", err)
			}
			if len(uris) != tc.wantURIs {
				t.Fatalf("链接数 = %d，期望 %d", len(uris), tc.wantURIs)
			}
			if skipped.sum() != tc.wantSkip {
				t.Fatalf("跳过数 = %d，期望 %d", skipped.sum(), tc.wantSkip)
			}
			if tc.wantSkip > 0 && skipped.counts[clientmatrix.ReasonClientTarget] != tc.wantSkip {
				t.Fatalf("跳过原因应为 %q，实际 %v", clientmatrix.ReasonClientTarget, skipped.counts)
			}
		})
	}
}

// HY2 三家全支持：只要目标含当前客户端，任何格式都必须拿到 HY2 节点。
// 这是防「误把 HY2 当不兼容协议排除」的回归锁。
func TestHysteria2NeverDroppedByTargets(t *testing.T) {
	repo := newInboundRepo(hy2Inbound(1)) // 公共组
	node, user := testNode(), clientTargetsUser()

	for _, format := range []Format{FormatBase64, FormatClash, FormatSingbox} {
		t.Run(string(format), func(t *testing.T) {
			skipped := newSkipStats()
			uris, err := xraySubscriptionURIs(node, user, nil, nil, nil, context.Background(), repo, ClientForFormat(format), skipped)
			if err != nil {
				t.Fatalf("取链接失败: %v", err)
			}
			if len(uris) != 1 {
				t.Fatalf("HY2 节点在 %s 格式里被丢掉了：%v", format, uris)
			}
			if !containsStr(uris[0], "hysteria2://") {
				t.Fatalf("产出的不是 HY2 链接：%s", uris[0])
			}
		})
	}
}

// 混合场景：公共组 + 只发 sing-box 的两条入站，验证「按格式各取所需」。
func TestClientTargetsMixed(t *testing.T) {
	repo := newInboundRepo(
		vlessInbound(1),               // 公共组
		vlessInbound(2, "singbox"),    // 只给 sing-box
		hy2Inbound(3, "clash", "xray"), // 只给 mihomo + xray
	)
	node, user := testNode(), clientTargetsUser()

	want := map[Format]int{
		FormatBase64:  2, // 公共组 + hy2
		FormatClash:   2, // 公共组 + hy2
		FormatSingbox: 2, // 公共组 + 只给 sing-box 的 vless
	}
	for format, n := range want {
		t.Run(string(format), func(t *testing.T) {
			skipped := newSkipStats()
			uris, err := xraySubscriptionURIs(node, user, nil, nil, nil, context.Background(), repo, ClientForFormat(format), skipped)
			if err != nil {
				t.Fatalf("取链接失败: %v", err)
			}
			if len(uris) != n {
				t.Fatalf("%s 应有 %d 条链接，实际 %d：%v", format, n, len(uris), uris)
			}
		})
	}
}

// 空目标与「三个全选」必须等价：都按公共组处理（Normalize 已归一，这里锁端到端）。
func TestClientTargetsAllEqualsUnrestricted(t *testing.T) {
	node, user := testNode(), clientTargetsUser()

	all := newInboundRepo(vlessInbound(1, "xray", "clash", "singbox"))
	none := newInboundRepo(vlessInbound(1))

	for _, format := range []Format{FormatBase64, FormatClash, FormatSingbox} {
		a, err := xraySubscriptionURIs(node, user, nil, nil, nil, context.Background(), all, ClientForFormat(format), newSkipStats())
		if err != nil {
			t.Fatalf("全选：取链接失败: %v", err)
		}
		b, err := xraySubscriptionURIs(node, user, nil, nil, nil, context.Background(), none, ClientForFormat(format), newSkipStats())
		if err != nil {
			t.Fatalf("空目标：取链接失败: %v", err)
		}
		if len(a) != len(b) {
			t.Fatalf("%s：全选 %d 条 vs 空目标 %d 条，两者应等价", format, len(a), len(b))
		}
	}
}

func containsStr(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
