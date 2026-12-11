package admin

// 入站「只改开关」的窄更新路径。
//
// 现场问题（2026-12-11）：列表页 / 卡片上的启停开关只提交 {enabled}，而 update 端点
// 复用了**创建**时的全量校验（protocol / port 必填），于是每次点开关都是
// `The protocol field is required. (and 1 more error)`，库里一个字都没变 ——
// 用户以为停用了某个入站，实际它还在跑。批量启停（{enabled}）同样中招。
//
// 这里把「只带 enabled / sort 的请求」单独分流：不校验协议负载、不重建配置，
// 只把这两列写下去。其余列用库里的现值原样回填（store 的 UPDATE 是整行覆盖语义，
// 不回填就会把 tag / settings 等写成零值）。

import (
	"github.com/gin-gonic/gin"
)

// inboundToggleOnly 判断这次更新是不是「只改开关/排序」。
//
// 判据从严：**所有**键都必须是 enabled 或 sort，且至少带一个。
// 只要出现任何协议字段（protocol / port / settings 相关…），就走完整的编辑路径 ——
// 那条路径才负责重建 settings / stream_settings，不能在这里被短路。
func inboundToggleOnly(input map[string]any) bool {
	if len(input) == 0 {
		return false
	}
	for k := range input {
		if k != "enabled" && k != "sort" {
			return false
		}
	}
	return true
}

// updateInboundToggle 只改 enabled / sort，其余列保持库里的现值。
func (d *NodeDomain) updateInboundToggle(c *gin.Context, node *NodeRecord, existing *XrayInboundRecord, input map[string]any) {
	// 原样回填：UpdateXrayInbound 是整行覆盖，不回填会把 tag / settings 写成零值。
	in := XrayInboundInput{
		NodeID:         node.ID,
		Tag:            existing.Tag,
		Remark:         existing.Remark,
		Protocol:       existing.Protocol,
		Port:           existing.Port,
		Listen:         existing.Listen,
		ClientHost:     existing.ClientHost,
		Settings:       existing.Settings,
		StreamSettings: existing.StreamSettings,
		Sniffing:       existing.Sniffing,
	}

	if raw, present := input["enabled"]; present {
		enabled := inputBool(raw)
		// 重新启用时要过端口冲突：同节点上另一个启用入站已经占了这个端口，
		// 内核会起不来。关闭方向不查（关掉永远安全）。
		if enabled && !existing.Enabled {
			taken, err := d.store.XrayInboundPortTaken(
				ctxOf(c), node.ID, existing.Port,
				inboundFamilies(existing.Protocol, string(existing.Settings)),
				ptrUintOf(existing.ID))
			if err != nil {
				d.failServer(c, "检查入站端口", err)
				return
			}
			if taken {
				d.fail(c, "端口已被该节点其他启用入站占用", 500)
				return
			}
		}
		in.Enabled = &enabled
	}
	if raw, present := input["sort"]; present && raw != nil {
		sortVal := inputInt(raw)
		in.Sort = &sortVal
	}

	updated, err := d.store.UpdateXrayInbound(ctxOf(c), existing.ID, in)
	if err != nil {
		d.failServer(c, "保存入站", err)
		return
	}
	d.markNodeCustomConfig(ctxOf(c), node.ID)
	version, err := d.store.BumpConfigVersion(ctxOf(c), node.ID)
	if err != nil {
		d.failServer(c, "递增配置版本", err)
		return
	}

	counts, err := d.store.EligibleProtocolCounts(ctxOf(c), int64(node.ID))
	if err != nil {
		d.failServer(c, "统计可用用户", err)
		return
	}
	d.success(c, jo(
		"inbound", presentXrayInboundWithRegion(updated, counts, d.regionNames(c)),
		"config_version", version,
	))
}
