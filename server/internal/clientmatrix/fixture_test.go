package clientmatrix

// 前后端能力表一致性锁（issue #152）。
//
// 问题：前端 `frontend/src/composables/clientMatrix.js` 是后端这张表的**镜像** ——
// 浏览器跑不了 Go，只能抄一份。抄两份必然分叉：改了 Go 忘了改 JS，面板上就会出现
// 「选得出来、保存被拒」的选项，或者反过来「本该能选却被藏掉」。
//
// 解法：把能力表 + 判定结果导出成 `testdata/clientmatrix.json`，两侧各自的测试
// 都对着这份 fixture 断言。任何一侧单独改动都会红：
//   - 只改 Go、没重新生成 fixture → TestFixtureUpToDate 红；
//   - 改了 fixture 但没改 JS      → 前端 clientMatrix.spec.js 红（报错精确到某一项）。
//
// 重新生成（改完 Go 能力表后必做）：
//   cd server && go test ./internal/clientmatrix/ -update-clientmatrix
//
// **只存例外，不存正例**：判定网格里有 240+ 格，绝大多数是「支持」（默认值）。
// 把它们全写进 fixture 会让文件涨到两千多行而没有任何信息量 —— 真正承载知识的是
// 那 20 来条「不支持 + 原因」。所以 fixture 记「网格坐标」+「例外清单」，
// 两侧测试都按「不在例外里 = 支持」推导出全网格，锁的强度不变。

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
	// Version 是 fixture 格式版本：结构变了就 +1。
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
	// Grid 是判定网格的坐标轴：两侧都按它展开全网格。
	Grid fixtureGrid `json:"grid"`
	// RealityVerdicts / SupportExceptions 用「键 → 原因」的映射（键格式见下），
	// 一条一行。不用对象数组是因为 MarshalIndent 会把每个对象摊成 6 行 ——
	// 20 条例外就变 120 行，纯噪声。
	//
	// 键格式：
	//   SupportExceptions: "client|protocol|transport|headerType"
	//   RealityVerdicts:   "client@version"（version 可以是空串）
	// 值一律是跳过原因（与 X-CH-Skipped 统计同口径）。
	RealityVerdicts   map[string]string `json:"realityVerdicts"`
	SupportExceptions map[string]string `json:"supportExceptions"`
}

// fixtureGrid 是判定网格的坐标轴。
//
// 传输里刻意带上 ""（空 = tcp）、hysteria（HY2 的 QUIC）与 kcp（未知传输）——
// 这三类是历史踩坑点：空传输曾漏判、hysteria 曾被当成不兼容协议排除。
type fixtureGrid struct {
	Protocols  []string `json:"protocols"`
	Transports []string `json:"transports"`
	Headers    []string `json:"headers"`
}

var grid = fixtureGrid{
	Protocols:  append([]string(nil), dispatchableProtocols...),
	Transports: []string{"", "tcp", "ws", "grpc", "httpupgrade", "xhttp", "hysteria", "kcp"},
	Headers:    []string{"", "http"},
}

// realityVersions 是版本闸门的取样点：老内核 / 门槛边界 / 新内核 / 坏输入。
var realityVersions = []string{"", "bad", "26.7.28", "26.9.7", "26.9.8", "v26.10.1"}

type supportCase struct {
	Client     string `json:"client"`
	Protocol   string `json:"protocol"`
	Transport  string `json:"transport"`
	HeaderType string `json:"headerType"`
	Reason     string `json:"reason"`
}

// supportKey / realityKey 是 fixture 里的键格式。
func supportKey(client, protocol, transport, header string) string {
	return client + "|" + protocol + "|" + transport + "|" + header
}

func realityKey(client, version string) string {
	return client + "@" + version
}

// buildFixture 从当前代码生成口径快照。
func buildFixture() fixtureDoc {
	doc := fixtureDoc{
		Version:                2,
		MLKEMMinVersion:        MLKEMMinVersion,
		Clients:                Matrix(),
		DispatchableProtocols:  append([]string(nil), dispatchableProtocols...),
		DispatchableSecurities: append([]string(nil), dispatchableSecurities...),
		ProtocolSecurities:     map[string][]string{},
		Grid:                   grid,
		RealityVerdicts:        map[string]string{},
		SupportExceptions:      map[string]string{},
	}
	for proto, list := range protocolSecurities {
		doc.ProtocolSecurities[proto] = append([]string(nil), list...)
	}

	// 支持的组合不记：不在清单里 = 支持。
	for _, c := range AllClients {
		for _, v := range realityVersions {
			if verdict := RealityVerdict(c, v); !verdict.Supported {
				doc.RealityVerdicts[realityKey(string(c), v)] = verdict.Reason
			}
		}
	}

	for _, c := range AllClients {
		for _, proto := range grid.Protocols {
			for _, transport := range grid.Transports {
				for _, header := range grid.Headers {
					verdict := Supports(c, Node{Protocol: proto, Transport: transport, HeaderType: header})
					if !verdict.Supported {
						doc.SupportExceptions[supportKey(string(c), proto, transport, header)] = verdict.Reason
					}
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
// 红了就说明「改了能力表但没重新生成 fixture」—— 按包注释里的命令重新生成，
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

// TestFixtureShape 是 fixture 自身的健全性检查：防止生成出「例外为空也算过」的文件。
//
// 这条与上面那条互补：上面比的是「文件 == 代码输出」，如果生成逻辑本身坏了
// （比如循环写错导致一条例外都不记），上面照样会绿。这里钉住关键结论。
func TestFixtureShape(t *testing.T) {
	doc := buildFixture()

	if len(doc.Clients) != 3 {
		t.Fatalf("能力表应有 3 行，实际 %d", len(doc.Clients))
	}

	// 例外必须「真的存在」，否则这条锁形同虚设。
	if len(doc.SupportExceptions) == 0 {
		t.Fatal("一条 support 例外都没有：生成逻辑或判定规则坏了")
	}
	if len(doc.RealityVerdicts) == 0 {
		t.Fatal("一条 REALITY 例外都没有：版本闸门没生效")
	}

	// 关键结论必须成立，否则说明规则被改坏了：
	// 1) sing-box 任何协议都没有 xhttp；
	// 2) mihomo 的 xhttp 只给 vless；
	// 3) HY2 用 hysteria 传输时三家都支持（绝不能被当成不兼容协议排除）；
	// 4) Xray 裸内核没有任何拦截项。
	for _, proto := range grid.Protocols {
		if _, bad := doc.SupportExceptions[supportKey("singbox", proto, "xhttp", "")]; !bad {
			t.Fatalf("sing-box 的 %s + xhttp 必须是不支持的例外", proto)
		}
		if proto == "vless" {
			continue
		}
		if _, bad := doc.SupportExceptions[supportKey("clash", proto, "xhttp", "")]; !bad {
			t.Fatalf("mihomo 的 xhttp 不该支持 %s", proto)
		}
	}
	if _, bad := doc.SupportExceptions[supportKey("clash", "vless", "xhttp", "")]; bad {
		t.Fatal("mihomo 的 xhttp 必须支持 vless")
	}
	for _, c := range AllClients {
		if _, bad := doc.SupportExceptions[supportKey(string(c), "hysteria", "hysteria", "")]; bad {
			t.Fatalf("HY2 是三家内核全支持的协议，%s 不得被排除", c)
		}
	}
	for key := range doc.SupportExceptions {
		if len(key) > 5 && key[:5] == "xray|" {
			t.Fatalf("Xray 裸内核不该有任何拦截项，实际有: %s", key)
		}
	}
}
