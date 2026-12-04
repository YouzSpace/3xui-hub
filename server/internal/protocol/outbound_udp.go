package protocol

// 出站 UDP 能力判定：两端渲染层（internal/nodeapi 与 internal/driver/xray）共用。
//
// 放在本包的理由是依赖方向：driver/xray 与 nodeapi 都只依赖 internal/protocol 的
// 子包/根包，而 protocol 不依赖这两者；反过来放进任一端都会形成循环依赖。

import (
	"bytes"
	"encoding/json"
	"strconv"
)

// OutboundCarriesUDP 返回该出站能否承载 UDP 业务流量。
//
// http 是内核硬限制（proxy/http/client.go: "UDP is not supported by HTTP outbound"）；
// socks 取决于对端服务端是否实现 UDP ASSOCIATE，未探测确认前按不支持（保持现状，
// 否则 UDP 流量会被静默黑洞：DNS 全超时、客户端「延迟正常但没网」）；其余协议按支持处理。
func OutboundCarriesUDP(protocol string, capability *bool) bool {
	switch protocol {
	case "http":
		return false
	case "socks":
		return capability != nil && *capability
	default:
		return true
	}
}

// OutboundUDPCapability 由落库的探测结果推导出该 socks 出站当前是否支持 UDP。
//
// 探测结果按目标指纹失效：只有当 udp_probe_target 与当前 settings 里 servers[0]
// 拼出的 "addr:port|user" 完全相等时，才认 udp_support（true/false）；否则返回 nil
// （视为未知 → 按不支持处理）。非 socks 出站没有探测语义，恒返回 nil。
func OutboundUDPCapability(protocol string, settings []byte, support *bool, probeTarget *string) *bool {
	if protocol != "socks" || support == nil || probeTarget == nil || *probeTarget == "" {
		return nil
	}
	if OutboundUDPTarget(settings) != *probeTarget {
		return nil
	}
	v := *support
	return &v
}

// OutboundUDPTarget 从 socks 出站 settings 里拼出探测目标指纹 "addr:port|user"。
//
// 取值口径与构建端一致（protocol/socks/spec.go）：servers[0].address / port / users[0].user。
// 任一字段缺失或 settings 不是合法 JSON 时返回空串（空串不会与任何落库指纹相等）。
func OutboundUDPTarget(settings []byte) string {
	if len(bytes.TrimSpace(settings)) == 0 {
		return ""
	}
	dec := json.NewDecoder(bytes.NewReader(settings))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return ""
	}
	root, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	server := firstObject(root["servers"])
	if server == nil {
		return ""
	}
	addr := scalarString(server["address"])
	port := scalarString(server["port"])
	user := scalarString(firstObject(server["users"])["user"])
	if addr == "" || port == "" {
		return ""
	}
	return addr + ":" + port + "|" + user
}

// firstObject 取数组首个元素并当对象读（缺失/非对象 → nil，读 nil map 安全返回零值）。
func firstObject(v any) map[string]any {
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return nil
	}
	obj, _ := arr[0].(map[string]any)
	return obj
}

// scalarString 把 JSON 标量按字面量转字符串（对齐 PHP `(string)$v`：数字保留原文）。
func scalarString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case bool:
		if t {
			return "1"
		}
		return ""
	}
	return ""
}
