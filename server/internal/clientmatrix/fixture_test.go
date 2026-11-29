package clientmatrix

// 前后端能力表一致性锁（issue #152）。
//
// 问题：前端 `frontend/src/composables/clientMatrix.js` 是后端这张表的**镜像** ——
// 浏览器跑不了 Go，只能抄一份。抄两份必然分叉：改了 Go 忘了改 JS，面板上就会出现
// 「选得出来、保存被拒」的选项，或者反过来「本该能选却被藏掉」。
//
// 解法：把整张能力表 + 判定结果导出成 `testdata/clientmatrix.json`，两侧各自的测试
// 都对着这份 fixture 断言。任何一侧单独改动都会红：
//   - 只改 Go、没重新生成 fixture → 本文件的 TestFixtureUpToDate 红；
//   - 改了 fixture 但没改 JS      → 前端 clientMatrix.spec.js 的 fixture 用例红。
//
// 重新生成（改完 Go 能力表后必做）：
//   cd server && go test ./internal/clientmatrix/ -update-clientmatrix
//
// fixture 里除了「表」还固化了「判定结果」：把 Supports / RealityVerdict 在固定网格上
// 的全部输出也存进去。这样连例外规则（mihomo 的 xhttp 只给 vless、tcp+http 伪装
// sing-box 表达不了）都一起锁住 —— 光比表结构是锁不住这些 if 的。

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

var updateFixture = flag.Bool("update-clientmatrix", false,
	"重新生成 testdata/clientmatrix.json（改完能力表后运行）")

const fixturePath = "testdata/clientmatrix.json"

// fixtureDoc 是导出的完整口径快照。
type fixtureDoc struct {
	// Version 是 fixture 格式版本：结构变了就 +1，读的人能一眼看出是旧文件。
	Version int `json:"version"`
	// MLKEMMinVersion 是 REALITY 强制 ML-KEM 的内核版本门槛。
	MLKEMMinVersion string `json:"mlkemMinVersion"`
	// Clients 是能力表本体（顺序 = AllClients，前端按它画三行）。
	Clients []Capability `json:"clients"`
	// DispatchableProtocols / Securities 是交集计算的基准顺序（顺序即下拉顺序）。
	DispatchableProtocols  []string `json:"dispatchableProtocols"`
	DispatchableSecurities []string `json:"dispatchableSecurities"`
	// ProtocolSecurities 是协议级安全层约束（与客户端无关的那一半）。
	ProtocolSecurities map[string][]string `json:"protocolSecurities"`
	// RealityVerdicts / SupportVerdicts 是固定网格上的判定结果。
	RealityVerdicts []realityVerdictCase  `json:"realityVerdicts"`
	SupportVerdicts []supportVerdictCase  `json:"supportVerdicts"`
}

type realityVerdictCase struct {
	Client  string `json:"client"`
	Version string `json:"version"`
	OK      bool   `json:"ok"`
	Reason  string `json:"reason"`
}

type supportVerdictCase struct {
	Client     string `json:"client"`
	Protocol   string `json:"protocol"`
	Transport  string `json:"transport"`
	HeaderType string `json:"headerType"`
	OK         bool   `json:"ok"`
	Reason     string `json:"reason"`
}

// supportGrid 是判定网格：覆盖全部可下发协议 × 全部会出现的传输 × 两种伪装头。
//
// 传输里刻意带上 ""（空 = tcp）、hysteria（HY2 的 QUIC）与 kcp（未知传输），
// 这三类是历史踩坑点：空传输曾漏判成不支持、hysteria 曾被当成不兼容协议排除。
var supportGrid = struct {
	transports []string
	headers    []string
}{
	transports: []string{"", "tcp", "ws", "grpc", "httpupgrade", "xhttp", "hysteria", "kcp"},
	headers:    []string{"", "http"},
}

// realityVersions 是版本闸门的取样点：老内核 / 门槛边界 / 新内核 / 坏输入。
var realityVersions = []string{"", "bad", "26.7.28", "26.9.7", "26.9.8", "v26.10.1"}

// buildFixture 从当前代码生成口径快照。
func buildFixture() fixtureDoc {
	doc := fixtureDoc{
		Version:                1,
		MLKEMMinVersion:        MLKEMMinVersion,
		Clients:                Matrix(),
		DispatchableProtocols:  append([]string(nil), dispatchableProtocols...),
		DispatchableSecurities: append([]string(nil), dispatchableSecurities...),
		ProtocolSecurities:     map[string][]string{},
	}
	for proto, list := range protocolSecurities {
		doc.ProtocolSecurities[proto] = append([]string(nil), list...)
	}

	for _, c := range AllClients {
		for _, v := range realityVersions {
			verdict := RealityVerdict(c, v)
			doc.RealityVerdicts = append(doc.RealityVerdicts, realityVerdictCase{
				Client: string(c), Version: v, OK: verdict.Supported, Reason: verdict.Reason,
			})
		}
	}

	for _, c := range AllClients {
		for _, proto := range dispatchableProtocols {
			for _, transport := range supportGrid.transports {
				for _, header := range supportGrid.headers {
					verdict := Supports(c, Node{Protocol: proto, Transport: transport, HeaderType: header})
					doc.SupportVerdicts = append(doc.SupportVerdicts, supportVerdictCase{
						Client: string(c), Protocol: proto, Transport: transport, HeaderType: header,
						OK: verdict.Supported, Reason: verdict.Reason,
					})
				}
			}
		}
	}
	return doc
}

// encodeFixture 输出稳定的 JSON（map 键由 encoding/json 自动排序）。
func encodeFixture(doc fixtureDoc) ([]byte, error) {
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(raw, '\n'), nil
}

// TestFixtureUpToDate 断言 testdata/clientmatrix.json 与当前代码一致。
//
// 红了就说明「改了能力表但没重新生成 fixture」—— 按函数注释里的命令重新生成，
// 然后**务必**同步检查前端的 clientMatrix.js，它的测试会接着告诉你哪一项对不上。
func TestFixtureUpToDate(t *testing.T) {
	want, err := encodeFixture(buildFixture())
	if err != nil {
		t.Fatalf("编码 fixture 失败: %v", err)
	}

	if *updateFixture {
		if err := os.MkdirAll(filepath.Dir(fixturePath), 0o755); err != nil {
			t.Fatalf("创建 testdata 目录失败: %v", err)
		}
		if err := os.WriteFile(fixturePath, want, 0o644); err != nil {
			t.Fatalf("写 fixture 失败: %v", err)
		}
		t.Logf("已重新生成 %s（%d 字节）", fixturePath, len(want))
		return
	}

	got, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("读 %s 失败: %v\n如果这是首次生成，运行: go test ./internal/clientmatrix/ -update-clientmatrix", fixturePath, err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("能力表与 %s 不一致：改完 clientmatrix.go 后必须重新生成\n"+
			"  cd server && go test ./internal/clientmatrix/ -update-clientmatrix\n"+
			"然后再同步前端 frontend/src/composables/clientMatrix.js（前端测试会指出差异）",
			fixturePath)
	}
}

// TestFixtureShape 是 fixture 自身的健全性检查：防止生成出一份「全空也算过」的文件。
//
// 这条与上面那条互补：上面比的是「文件 == 代码输出」，如果生成逻辑本身坏了
// （比如循环写错导致 supports 只有 3 条），上面照样会绿。这里钉住规模与关键结论。
func TestFixtureShape(t *testing.T) {
	doc := buildFixture()

	if len(doc.Clients) != 3 {
		t.Fatalf("能力表应有 3 行，实际 %d", len(doc.Clients))
	}
	wantSupports := len(AllClients) * len(dispatchableProtocols) * len(supportGrid.transports) * len(supportGrid.headers)
	if len(doc.SupportVerdicts) != wantSupports {
		t.Fatalf("判定网格应有 %d 条，实际 %d", wantSupports, len(doc.SupportVerdicts))
	}
	wantReality := len(AllClients) * len(realityVersions)
	if len(doc.RealityVerdicts) != wantReality {
		t.Fatalf("REALITY 取样点应有 %d 条，实际 %d", wantReality, len(doc.RealityVerdicts))
	}

	// 关键结论在 fixture 里必须成立，否则说明规则被改坏了：
	// 1) sing-box 任何协议都没有 xhttp；
	// 2) mihomo 的 xhttp 只给 vless；
	// 3) HY2 用 hysteria 传输时三家都支持（绝不能被当成不兼容协议排除）；
	// 4) Xray 裸内核没有任何已知的拦截项。
	var (
		singboxXhttp = 0
		clashXhttpOK = map[string]bool{}
		hy2OK        = map[string]bool{}
		xrayBlocked  = 0
	)
	for _, c := range doc.SupportVerdicts {
		if c.Client == string(SingBox) && c.Transport == "xhttp" && c.OK {
			singboxXhttp++
		}
		if c.Client == string(Clash) && c.Transport == "xhttp" {
			clashXhttpOK[c.Protocol] = c.OK
		}
		if c.Protocol == "hysteria" && c.Transport == "hysteria" {
			hy2OK[c.Client] = c.OK
		}
		if c.Client == string(Xray) && !c.OK {
			xrayBlocked++
		}
	}
	if singboxXhttp != 0 {
		t.Fatalf("sing-box 不该支持 xhttp，但 fixture 里有 %d 条判成支持", singboxXhttp)
	}
	if !clashXhttpOK["vless"] {
		t.Fatal("mihomo 的 xhttp 必须支持 vless")
	}
	for _, proto := range dispatchableProtocols {
		if proto != "vless" && clashXhttpOK[proto] {
			t.Fatalf("mihomo 的 xhttp 不该支持 %s", proto)
		}
	}
	for _, c := range AllClients {
		if !hy2OK[string(c)] {
			t.Fatalf("HY2 是三家内核全支持的协议，%s 不得被排除", c)
		}
	}
	if xrayBlocked != 0 {
		t.Fatalf("Xray 裸内核不该有任何拦截项，实际 %d 条", xrayBlocked)
	}
}
