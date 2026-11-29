package subscription

// sing-box 订阅模板：管理员给一份完整的 sing-box 配置，节点被塞进指定位置。
//
// 为什么不做成「整份 JSON 重排」：模板里可能有注释式字段顺序、用户自己的 dns/route/
// inbounds，解析再序列化会把它们全打乱。这里只做两处占位符替换，其余一个字节不动：
//
//	"__ALL__"  → 节点出站对象（逗号分隔，作为数组元素）
//	"__TAGS__" → 节点 tag（逗号分隔的字符串，作为数组元素）
//
// 两个占位符都是「数组元素级」的，所以模板里要写成：
//
//	"outbounds": [
//	  {"type":"direct","tag":"direct"},
//	  {"type":"selector","tag":"proxy","outbounds":["direct","__TAGS__"]},
//	  "__ALL__"
//	]
//
// 替换后第一处变成 ["direct","节点1","节点2"]，第二处变成 {...},{...}。
//
// 没有配置模板时走原来的内置生成逻辑（generateSingbox），老用户行为完全不变。

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

const (
	// SingboxAllSlot 是节点出站对象数组的占位符（带引号，替换时连同引号一起换掉）。
	SingboxAllSlot = `"__ALL__"`
	// SingboxTagsSlot 是节点 tag 数组的占位符。
	SingboxTagsSlot = `"__TAGS__"`
)

// DefaultSingboxTemplate 是内置默认模板（管理员点「载入默认」时返回它）。
//
// 刻意保持最小：只有 log / outbounds / route 三段。太复杂的默认模板反而会让
// 新手不敢改；够用 + 占位符位置清楚就行。
const DefaultSingboxTemplate = `{
  "log": {
    "level": "warn",
    "timestamp": true
  },
  "outbounds": [
    {
      "type": "direct",
      "tag": "direct"
    },
    {
      "type": "selector",
      "tag": "proxy",
      "outbounds": [
        "direct",
        "__TAGS__"
      ]
    },
    "__ALL__"
  ],
  "route": {
    "rules": [
      {
        "action": "sniff"
      },
      {
        "protocol": "dns",
        "action": "hijack-dns"
      }
    ],
    "final": "proxy"
  }
}
`

// ValidateSingboxTemplate 校验模板可用性。
//
// 两条硬要求：
//  1. 至少有一个占位符 —— 否则节点进不去，订阅等于废的；
//  2. 用空数组替换占位符后必须是合法 JSON —— 否则客户端直接解析失败。
func ValidateSingboxTemplate(tmpl string) error {
	if strings.TrimSpace(tmpl) == "" {
		return errors.New("模板不能为空")
	}
	if !strings.Contains(tmpl, SingboxAllSlot) && !strings.Contains(tmpl, SingboxTagsSlot) {
		return fmt.Errorf("模板必须包含 %s 或 %s 占位符（节点会替换到这里）", SingboxAllSlot, SingboxTagsSlot)
	}
	// 校验替换必须保证「替换后仍是合法 JSON」：
	//   - "…__ALL__"（带引号）换成 {}  —— 数组元素位置，替换成空串会留下尾逗号
	//   - "…__TAGS__"（带引号）换成 "" —— 数组元素位置，空字符串是合法元素
	probe := strings.ReplaceAll(tmpl, SingboxAllSlot, `{}`)
	probe = strings.ReplaceAll(probe, SingboxTagsSlot, `""`)
	var v any
	if err := json.Unmarshal([]byte(probe), &v); err != nil {
		return fmt.Errorf("模板不是合法 JSON（占位符会被替换成节点内容）: %w", err)
	}
	if _, ok := v.(map[string]any); !ok {
		return errors.New("模板必须是一个 JSON 对象（不能是数组或标量）")
	}
	return nil
}

// RenderSingboxTemplate 把节点出站塞进模板。
//
// outbounds 是已序列化好的出站对象（逗号分隔、不带方括号）；tags 是对应的 tag 列表。
// 模板里没有某个占位符就跳过对应的替换（允许只用其中一个）。
func RenderSingboxTemplate(tmpl, outbounds, tags string) string {
	out := tmpl
	if strings.Contains(out, SingboxAllSlot) {
		out = strings.ReplaceAll(out, SingboxAllSlot, outbounds)
	}
	if strings.Contains(out, SingboxTagsSlot) {
		out = strings.ReplaceAll(out, SingboxTagsSlot, tags)
	}
	return out
}

// renderSingboxWithTemplate 把 outbounds 列表渲染进模板。
//
// 返回 ok=false 表示模板里一个占位符都没有（保存时不可能通过校验，属于兜底）。
func renderSingboxWithTemplate(tmpl string, outbounds []any) (string, bool) {
	hasAll := strings.Contains(tmpl, SingboxAllSlot)
	hasTags := strings.Contains(tmpl, SingboxTagsSlot)
	if !hasAll && !hasTags {
		return "", false
	}

	bodies := make([]string, 0, len(outbounds))
	tags := make([]string, 0, len(outbounds))
	for _, o := range outbounds {
		bodies = append(bodies, jsonPretty(o))
		if m, ok := o.(phpMap); ok {
			for _, kv := range m {
				if kv.Key == "tag" {
					if s, isStr := kv.Value.(string); isStr && s != "" {
						tags = append(tags, strconv.Quote(s))
					}
					break
				}
			}
		}
	}
	return RenderSingboxTemplate(tmpl, strings.Join(bodies, ","), strings.Join(tags, ",")), true
}
