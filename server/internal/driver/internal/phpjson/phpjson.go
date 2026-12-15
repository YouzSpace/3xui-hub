// Package phpjson 是驱动层用到的 PHP JSON 口径。
//
// Decode：解析响应为 map/slice，数字保留原文（json.Number），避免大整数（流量字节）
// 与 expiryTime 被 float64 改写。
//
// 3x-ui 面板下线后，编码侧（EncodeRequest 及 appendValue/appendString 等）已无调用方，
// 一并删除；解码侧仍被 xray 驱动与 phpval 复用。
package phpjson

import (
	"bytes"
	"encoding/json"
)

// Decode 解析 JSON 文本为通用结构：对象 → map[string]any，数组 → []any，
// 数字 → json.Number（保原文）。失败返回错误（等价于 PHP json_decode 返回 null）。
func Decode(body []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}
