package subscription

// REALITY 兼容 + 静默丢节点计数（issue #152）：
//   1. support-x25519mlkem768 只在服务端内核 ≥ 26.9.8 时输出（vless 链接 + Clash reality-opts）；
//   2. sing-box / Clash 因能力缺口跳过的节点要计数（X-CH-Skipped + 日志），不能静默消失。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// mlkemInbound 是一个 vless + reality 入站（其余参数最小化）。
func mlkemInbound() XrayInbound {
	return XrayInbound{
		Tag:      "vl-reality",
		Protocol: "vless",
		Port:     443,
		StreamSettings: `{"network":"tcp","security":"reality","realitySettings":{
			"serverNames":["www.microsoft.com"],"shortIds":["ab"],"publicKey":"PUBKEY"}}`,
	}
}

// mlkemNode 是带 xray_version 的 xray 节点。
func mlkemNode(version string) Node {
	n := Node{ID: 20, Name: "n1", DriverType: "xray"}
	if version != "" {
		n.DriverConfig = `{"xray_version":"` + version + `"}`
	}
	return n
}

// ─────────── 1. 版本门槛 ───────────

// TestMLKEMVersionGate：v26.7.28 不输出；v26.9.8 输出；缺省（v26.3.27）不输出。
func TestMLKEMVersionGate(t *testing.T) {
	user := &User{ID: 7, UUID: "11111111-2222-3333-4444-555555555555"}

	cases := []struct {
		name    string
		version string
		want    bool
	}{
		{"v26.7.28（低于门槛）", "v26.7.28", false},
		{"v26.9.8（恰好门槛）", "v26.9.8", true},
		{"v26.9.8 无 v 前缀", "26.9.8", true},
		{"v26.10.0（更高）", "v26.10.0", true},
		{"v26.9.7（低于门槛）", "v26.9.7", false},
		{"v27.0.0", "v27.0.0", true},
		{"缺省（v26.3.27）", "", false},
		{"坏版本", "not-a-version", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			uri := XrayInboundURI(mlkemNode(c.version), mlkemInbound(), user, "1.2.3.4")
			has := strings.Contains(uri, "support-x25519mlkem768=true")
			if has != c.want {
				t.Fatalf("support-x25519mlkem768=%v，期望 %v（版本 %q）\n链接: %s", has, c.want, c.version, uri)
			}
			// 链接里不能出现裸键（必须是 =true 的 kv）
			if strings.Contains(uri, "support-x25519mlkem768&") {
				t.Fatalf("参数缺值: %s", uri)
			}
		})
	}
}

// TestMLKEMAfterPqv：参数追加在 &pqv= 之后（同级追加，其它参数顺序不变）。
func TestMLKEMAfterPqv(t *testing.T) {
	inbound := mlkemInbound()
	inbound.StreamSettings = strings.Replace(
		inbound.StreamSettings,
		`"publicKey":"PUBKEY"`,
		`"publicKey":"PUBKEY","settings":{"mldsa65Verify":"PQBASE64"}`,
		1,
	)
	user := &User{ID: 7, UUID: "11111111-2222-3333-4444-555555555555"}
	uri := XrayInboundURI(mlkemNode("v26.9.8"), inbound, user, "1.2.3.4")

	pqv := strings.Index(uri, "&pqv=")
	mlkem := strings.Index(uri, "&support-x25519mlkem768=true")
	if pqv < 0 || mlkem < 0 {
		t.Fatalf("pqv / mlkem 参数不全: %s", uri)
	}
	if mlkem < pqv {
		t.Fatalf("support-x25519mlkem768 必须排在 pqv 之后: %s", uri)
	}
}

// TestMLKEMClashRealityOpts：链接里的参数折进 Clash 的 reality-opts；老内核不出这行。
func TestMLKEMClashRealityOpts(t *testing.T) {
	s := &Service{}
	user := &User{ID: 7, UUID: "11111111-2222-3333-4444-555555555555"}
	cfg := &siteConfigReader{values: map[string]string{}}

	newURI := XrayInboundURI(mlkemNode("v26.9.8"), mlkemInbound(), user, "1.2.3.4")
	oldURI := XrayInboundURI(mlkemNode("v26.7.28"), mlkemInbound(), user, "1.2.3.4")

	out := s.generateClash(user, nil, []string{newURI}, cfg, newSkipStats())
	if !strings.Contains(out, "      support-x25519mlkem768: true\n") {
		t.Fatalf("Clash 的 reality-opts 缺 support-x25519mlkem768（缩进 6 空格、无引号）\n--- 输出 ---\n%s", out)
	}
	// 必须落在 reality-opts 段内
	idx := strings.Index(out, "reality-opts:")
	if idx < 0 || strings.Index(out, "support-x25519mlkem768") < idx {
		t.Fatalf("support-x25519mlkem768 不在 reality-opts 段内\n%s", out)
	}

	oldOut := s.generateClash(user, nil, []string{oldURI}, cfg, newSkipStats())
	if strings.Contains(oldOut, "support-x25519mlkem768") {
		t.Fatalf("老内核不该输出 support-x25519mlkem768（会被 ML-KEM 打断）\n%s", oldOut)
	}
}

// TestMLKEMSingboxUnaffected：sing-box 自己处理 ML-KEM，链接里的参数不应污染 sing-box 输出。
func TestMLKEMSingboxUnaffected(t *testing.T) {
	s := &Service{}
	user := &User{ID: 7, UUID: "11111111-2222-3333-4444-555555555555"}
	cfg := &siteConfigReader{values: map[string]string{}}

	uri := XrayInboundURI(mlkemNode("v26.9.8"), mlkemInbound(), user, "1.2.3.4")
	out := s.generateSingbox(user, nil, []string{uri}, cfg, newSkipStats())
	if strings.Contains(out, "support-x25519mlkem768") {
		t.Fatalf("sing-box 输出不该出现 support-x25519mlkem768\n%s", out)
	}
}

// TestParseVersionTriple 覆盖版本解析口径（前导 v / 后缀 / 缺段）。
func TestParseVersionTriple(t *testing.T) {
	cases := []struct {
		raw  string
		want [3]int64
		ok   bool
	}{
		{"v26.9.8", [3]int64{26, 9, 8}, true},
		{"26.9.8", [3]int64{26, 9, 8}, true},
		{"v26.9.8-beta1", [3]int64{26, 9, 8}, true},
		{"v26.9.8+build.3", [3]int64{26, 9, 8}, true},
		{"v26.9", [3]int64{26, 9, 0}, true},
		{"v26", [3]int64{26, 0, 0}, true},
		{"", [3]int64{}, false},
		{"vfoo", [3]int64{}, false},
		{"v26.x.8", [3]int64{}, false},
	}
	for _, c := range cases {
		got, ok := parseVersionTriple(c.raw)
		if ok != c.ok {
			t.Errorf("parseVersionTriple(%q) ok = %v，期望 %v", c.raw, ok, c.ok)
			continue
		}
		// 解析失败时只关心 ok=false，不约束部分填充的数字。
		if ok && got != c.want {
			t.Errorf("parseVersionTriple(%q) = %v，期望 %v", c.raw, got, c.want)
		}
	}
}

// ─────────── 2. 跳过计数 ───────────

// xhttpLink / trojanTCPHTTPLink 是 sing-box / Clash 各不支持的组合。
const (
	xhttpLink = "vless://11111111-2222-3333-4444-555555555555@1.2.3.4:443?type=xhttp&path=%2Fx&security=tls&sni=a.example.com#xhttp-node"
	// trojan + tcp + http 伪装：mihomo 的 trojan 没有 HTTP 伪装；sing-box 也表达不了。
	trojanTCPHTTPLink = "trojan://pw@1.2.3.4:443?type=tcp&headerType=http&path=%2Fp&host=p.example.com#trojan-http"
)

// TestSingboxSkipsXhttpAndCounts：xhttp 节点被 sing-box 跳过，计数为 1。
func TestSingboxSkipsXhttpAndCounts(t *testing.T) {
	s := &Service{}
	user := &User{ID: 7, UUID: "11111111-2222-3333-4444-555555555555"}
	cfg := &siteConfigReader{values: map[string]string{}}
	skipped := newSkipStats()

	out := s.generateSingbox(user, nil, []string{xhttpLink}, cfg, skipped)

	if skipped.sum() != 1 {
		t.Fatalf("跳过计数 = %d，期望 1（明细 %q）", skipped.sum(), skipped.String())
	}
	if got := skipped.counts[skipSingboxXhttp]; got != 1 {
		t.Fatalf("xhttp 明细 = %d，期望 1（全部：%v）", got, skipped.counts)
	}
	if strings.Contains(out, "xhttp-node") {
		t.Fatalf("xhttp 节点不该出现在 sing-box 输出里\n%s", out)
	}
	// 全部被跳过 → 注入提示出站（产品已知行为；正文是 JSON，中文被 \u 转义，这里解出来看）
	var doc struct {
		Outbounds []map[string]any `json:"outbounds"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("sing-box 正文不是合法 JSON: %v\n%s", err, out)
	}
	hinted := false
	for _, o := range doc.Outbounds {
		if strings.Contains(fmt.Sprint(o["tag"]), "Sing-box") {
			hinted = true
		}
	}
	if !hinted {
		t.Fatalf("全部节点被跳过时应注入提示出站\n%s", out)
	}
}

// TestSingboxSkipsTCPHTTPAndCounts：tcp+HTTP 伪装的节点单独计一档。
func TestSingboxSkipsTCPHTTPAndCounts(t *testing.T) {
	s := &Service{}
	user := &User{ID: 7, UUID: "11111111-2222-3333-4444-555555555555"}
	cfg := &siteConfigReader{values: map[string]string{}}
	skipped := newSkipStats()

	s.generateSingbox(user, nil, []string{trojanTCPHTTPLink}, cfg, skipped)

	if skipped.sum() != 1 || skipped.counts[skipSingboxTCPHTTP] != 1 {
		t.Fatalf("tcp+http 跳过计数不对：sum=%d 明细=%v", skipped.sum(), skipped.counts)
	}
}

// TestClashSkipsTrojanTCPHTTPAndCounts：Clash 侧 trojan+tcp+http 计一档。
func TestClashSkipsTrojanTCPHTTPAndCounts(t *testing.T) {
	s := &Service{}
	user := &User{ID: 7, UUID: "11111111-2222-3333-4444-555555555555"}
	cfg := &siteConfigReader{values: map[string]string{}}
	skipped := newSkipStats()

	out := s.generateClash(user, nil, []string{trojanTCPHTTPLink}, cfg, skipped)

	if skipped.sum() != 1 || skipped.counts[skipClashTrojanTCPHTTP] != 1 {
		t.Fatalf("Clash trojan+tcp+http 跳过计数不对：sum=%d 明细=%v", skipped.sum(), skipped.counts)
	}
	if strings.Contains(out, "trojan-http") {
		t.Fatalf("不支持的组合不该生成节点\n%s", out)
	}
}

// TestSkipStatsStringIsStable：日志里的明细格式固定（顺序与只列非零项）。
func TestSkipStatsStringIsStable(t *testing.T) {
	s := newSkipStats()
	s.add(skipSingboxXhttp)
	s.add(skipSingboxXhttp)
	s.add(skipSingboxXhttp)
	s.add(skipSingboxTCPHTTP)

	if got, want := s.String(), "xhttp=3 singbox-tcphttp=1"; got != want {
		t.Fatalf("明细 = %q，期望 %q", got, want)
	}
	if got := newSkipStats().String(); got != "" {
		t.Fatalf("零计数应输出空串，实际 %q", got)
	}
	// nil 安全：解析函数会无条件调 add。
	var nilStats *skipStats
	nilStats.add(skipSingboxXhttp)
	if nilStats.sum() != 0 {
		t.Fatalf("nil skipStats 的 sum 应为 0")
	}
}

// TestGenerateOutcomeCarriesSkipped：整条 generate 链路把计数带出来，日志只打一条。
func TestGenerateOutcomeCarriesSkipped(t *testing.T) {
	repo := newStd02Repo()
	// 只留一台 xray 节点，入站换成 xhttp（sing-box 不支持）。
	repo.nodes = repo.nodes[1:]
	repo.xrayInbounds[20] = []XrayInbound{{
		ID: 1, NodeID: 20, Tag: "xhttp", Protocol: "vless", Port: 8443,
		Settings:       `{"decryption":"none"}`,
		StreamSettings: `{"network":"xhttp","security":"tls","xhttpSettings":{"path":"/x"}}`,
		Enabled:        true,
	}}
	repo.configs["sub_singbox_enabled"] = "1"

	var logs []string
	svc := std02Service(repo, std02Now())
	svc.Logf = func(format string, args ...any) { logs = append(logs, format) }

	user, _ := repo.UserByToken(t.Context(), "tok-ok")
	out, err := svc.generate(t.Context(), user, FormatSingbox)
	if err != nil {
		t.Fatalf("生成失败: %v", err)
	}
	if out.skipped.sum() != 1 {
		t.Fatalf("generate 结果里跳过计数 = %d，期望 1", out.skipped.sum())
	}
	found := false
	for _, line := range logs {
		if strings.Contains(line, "[subscription] 跳过 %d 个节点: %s") {
			found = true
		}
	}
	if !found {
		t.Fatalf("应输出一条 `[subscription] 跳过 N 个节点` 日志，实际 %v", logs)
	}
}

// TestHandlerXCHSkippedHeader：HTTP 响应头带 X-CH-Skipped（0 时不加）。
func TestHandlerXCHSkippedHeader(t *testing.T) {
	repo := &fakeRepo{
		configs: map[string]string{"sub_singbox_enabled": "1", "sub_clash_enabled": "1"},
		users:   map[string]*User{"tok": testUser(t, "tok")},
	}
	fixed := std02Now()
	h := newTestHandler(repo, 0, 0, func() time.Time { return fixed })

	// 1) 有跳过 → X-CH-Skipped: 1
	h.generator = func(context.Context, *User, Format) (generateOutcome, error) {
		s := newSkipStats()
		s.add(skipSingboxXhttp)
		return generateOutcome{body: "body", skipped: s}, nil
	}
	w := serveShow(t, h, "tok", "singbox=1")
	if got := w.Header().Get("X-CH-Skipped"); got != "1" {
		t.Fatalf("X-CH-Skipped = %q，期望 \"1\"", got)
	}

	// 2) 无跳过 → 响应头不出现（与改动前逐字节一致）
	h.generator = func(context.Context, *User, Format) (generateOutcome, error) {
		return generateOutcome{body: "body"}, nil
	}
	w = serveShow(t, h, "tok", "clash=1")
	if _, has := w.Header()["X-Ch-Skipped"]; has {
		t.Fatalf("0 个跳过时不该加 X-CH-Skipped 头，实际 %q", w.Header().Get("X-CH-Skipped"))
	}
}

// TestCacheKeepsSkippedCount：计数随正文一起缓存，命中缓存时仍在响应头里。
func TestCacheKeepsSkippedCount(t *testing.T) {
	repo := &fakeRepo{
		configs: map[string]string{"sub_singbox_enabled": "1"},
		users:   map[string]*User{"tok": testUser(t, "tok")},
	}
	fixed := std02Now()
	h := newTestHandler(repo, 0, 300, func() time.Time { return fixed })

	h.generator = func(context.Context, *User, Format) (generateOutcome, error) {
		s := newSkipStats()
		s.add(skipSingboxXhttp)
		s.add(skipSingboxTCPHTTP)
		return generateOutcome{body: "CACHED", skipped: s}, nil
	}

	for i := 0; i < 3; i++ {
		w := serveShow(t, h, "tok", "singbox=1")
		if w.Body.String() != "CACHED" {
			t.Fatalf("第 %d 次正文 = %q", i+1, w.Body.String())
		}
		if got := w.Header().Get("X-CH-Skipped"); got != "2" {
			t.Fatalf("第 %d 次 X-CH-Skipped = %q，期望 \"2\"（计数必须随正文缓存）", i+1, got)
		}
	}
}

// TestSkippedJSONShapeGuard：确保 sing-box 正文仍是合法 JSON（计数逻辑不影响正文）。
func TestSkippedJSONShapeGuard(t *testing.T) {
	s := &Service{}
	user := &User{ID: 7, UUID: "11111111-2222-3333-4444-555555555555"}
	cfg := &siteConfigReader{values: map[string]string{}}
	skipped := newSkipStats()

	out := s.generateSingbox(user, nil, []string{
		xhttpLink,
		"vless://11111111-2222-3333-4444-555555555555@1.2.3.4:443?type=ws&path=%2Fws&security=tls&sni=a.example.com#ok-node",
	}, cfg, skipped)

	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("混合输入下 sing-box 正文不是合法 JSON: %v\n%s", err, out)
	}
	if skipped.sum() != 1 {
		t.Fatalf("跳过计数 = %d，期望 1", skipped.sum())
	}
	if !strings.Contains(out, "ok-node") {
		t.Fatalf("正常节点被误删\n%s", out)
	}
}
