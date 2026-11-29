package admin

// 中转域 HTTP 层：线路（Tunnel）/ 转发规则（Forward）/ 入口端口（ForwardPort）。
//
// 路由挂在 AdminAuth 组下（见调用方注册处），与地区域同一套响应封装。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

// RelayDomain 是中转域的 HTTP 处理器。
type RelayDomain struct {
	store RelayStore
	// nodes 用来把规则下发到入口节点的指令队列（可为 nil：只做 CRUD 不下发）。
	nodes   NodeStore
	logger  *log.Logger
	metrics RelayMetricsSink
}

// RelayMetricsSink 让中转的增删改计入统一指标（可为 nil）。
type RelayMetricsSink interface {
	RelayChanged(action string)
}

// RelayDeps 是构造依赖。
type RelayDeps struct {
	Store   RelayStore
	Nodes   NodeStore // 转发规则下发到节点用；nil 则只存库不下发
	Logger  *log.Logger
	Metrics RelayMetricsSink
}

// NewRelayDomain 构造中转域；Store 为空直接 panic（启动期错误要暴露）。
func NewRelayDomain(d RelayDeps) *RelayDomain {
	if d.Store == nil {
		panic("admin: RelayStore 不能为空")
	}
	logger := d.Logger
	if logger == nil {
		logger = log.Default()
	}
	return &RelayDomain{store: d.Store, nodes: d.Nodes, logger: logger, metrics: d.Metrics}
}

// Register 注册中转域路由。
func (d *RelayDomain) Register(r gin.IRouter) {
	r.GET("/relay/tunnels", d.tunnelIndex)
	r.POST("/relay/tunnels", d.tunnelStore)
	r.GET("/relay/tunnels/:tunnel", d.tunnelShow)
	r.PUT("/relay/tunnels/:tunnel", d.tunnelUpdate)
	r.DELETE("/relay/tunnels/:tunnel", d.tunnelDestroy)

	r.GET("/relay/forwards", d.forwardIndex)
	r.POST("/relay/forwards", d.forwardStore)
	r.GET("/relay/forwards/:forward", d.forwardShow)
	r.PUT("/relay/forwards/:forward", d.forwardUpdate)
	r.DELETE("/relay/forwards/:forward", d.forwardDestroy)
}

// ---- 响应封装（与地区域一致）----

func (d *RelayDomain) success(c *gin.Context, data any, msg ...string) {
	m := "ok"
	if len(msg) > 0 && msg[0] != "" {
		m = msg[0]
	}
	writeJSON(c, phpEncode(jo("code", 0, "msg", m, "data", data)))
}

func (d *RelayDomain) fail(c *gin.Context, msg string, code int) {
	writeJSONStatus(c, phpEncode(jo("code", code, "msg", msg, "data", nil)), code)
}

func (d *RelayDomain) failServer(c *gin.Context, what string, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		d.fail(c, "记录不存在", 404)
		return
	}
	d.logger.Printf("中转域 %s 失败: %v", what, err)
	d.fail(c, what+"失败", 500)
}

// ---- 线路 ----

func (d *RelayDomain) tunnelIndex(c *gin.Context) {
	list, err := d.store.RelayTunnelList(c.Request.Context())
	if err != nil {
		d.failServer(c, "加载中转线路", err)
		return
	}
	if list == nil {
		list = []RelayTunnelView{}
	}
	d.success(c, presentRelayTunnelViews(list))
}

func (d *RelayDomain) tunnelShow(c *gin.Context) {
	id, ok := parseRelayID(c, "tunnel")
	if !ok {
		return
	}
	t, err := d.store.RelayTunnelByID(c.Request.Context(), id)
	if err != nil {
		d.failServer(c, "加载中转线路", err)
		return
	}
	d.success(c, presentRelayTunnel(t))
}

func (d *RelayDomain) tunnelStore(c *gin.Context) {
	var in RelayTunnelInput
	if err := c.ShouldBindJSON(&in); err != nil {
		d.fail(c, "请求参数错误", 400)
		return
	}
	if msg := validateRelayTunnel(in, true); msg != "" {
		d.fail(c, msg, 400)
		return
	}
	ctx := c.Request.Context()
	taken, err := d.store.RelayTunnelNameTaken(ctx, strOr(in.Name, ""), 0)
	if err != nil {
		d.failServer(c, "校验线路名称", err)
		return
	}
	if taken {
		d.fail(c, "线路名称已存在", 400)
		return
	}
	t, err := d.store.RelayTunnelCreate(ctx, in)
	if err != nil {
		d.failServer(c, "新建中转线路", err)
		return
	}
	d.relayChanged("tunnel_create")
	d.success(c, presentRelayTunnel(t), "新建成功")
}

func (d *RelayDomain) tunnelUpdate(c *gin.Context) {
	id, ok := parseRelayID(c, "tunnel")
	if !ok {
		return
	}
	var in RelayTunnelInput
	if err := c.ShouldBindJSON(&in); err != nil {
		d.fail(c, "请求参数错误", 400)
		return
	}
	if msg := validateRelayTunnel(in, false); msg != "" {
		d.fail(c, msg, 400)
		return
	}
	ctx := c.Request.Context()
	if in.Name != nil {
		taken, err := d.store.RelayTunnelNameTaken(ctx, *in.Name, id)
		if err != nil {
			d.failServer(c, "校验线路名称", err)
			return
		}
		if taken {
			d.fail(c, "线路名称已存在", 400)
			return
		}
	}
	t, err := d.store.RelayTunnelUpdate(ctx, id, in)
	if err != nil {
		d.failServer(c, "更新中转线路", err)
		return
	}
	// 状态切换（启用/停用）要落到节点：停用 = 新列表里没有它 = agent 关掉监听。
	d.syncTunnel(ctx, id)
	d.relayChanged("tunnel_update")
	d.success(c, presentRelayTunnel(t), "保存成功")
}

func (d *RelayDomain) tunnelDestroy(c *gin.Context) {
	id, ok := parseRelayID(c, "tunnel")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	// 删线路会连带删规则与端口，先把受影响的节点记下来再删，删完让它们清空监听。
	var affected []uint64
	if st, isSQL := d.store.(*relaySQLStore); isSQL {
		if ids, err := st.affectedNodeIDs(ctx, id); err == nil {
			affected = ids
		}
	}
	if err := d.store.RelayTunnelDelete(ctx, id); err != nil {
		d.failServer(c, "删除中转线路", err)
		return
	}
	d.SyncNodes(ctx, affected)
	d.relayChanged("tunnel_delete")
	d.success(c, gin.H{"id": id}, "删除成功")
}

// ---- 转发规则 ----

func (d *RelayDomain) forwardIndex(c *gin.Context) {
	var tunnelID uint64
	if raw := strings.TrimSpace(c.Query("tunnel_id")); raw != "" {
		v, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			d.fail(c, "tunnel_id 不合法", 400)
			return
		}
		tunnelID = v
	}
	list, err := d.store.RelayForwardList(c.Request.Context(), tunnelID)
	if err != nil {
		d.failServer(c, "加载转发规则", err)
		return
	}
	if list == nil {
		list = []RelayForwardView{}
	}
	d.success(c, presentRelayForwardViews(list))
}

func (d *RelayDomain) forwardShow(c *gin.Context) {
	id, ok := parseRelayID(c, "forward")
	if !ok {
		return
	}
	f, err := d.store.RelayForwardByID(c.Request.Context(), id)
	if err != nil {
		d.failServer(c, "加载转发规则", err)
		return
	}
	d.success(c, presentRelayForwardView(*f))
}

func (d *RelayDomain) forwardStore(c *gin.Context) {
	var in RelayForwardInput
	if err := c.ShouldBindJSON(&in); err != nil {
		d.fail(c, "请求参数错误", 400)
		return
	}
	if msg := validateRelayForward(in, true); msg != "" {
		d.fail(c, msg, 400)
		return
	}
	ctx := c.Request.Context()
	if _, err := d.store.RelayTunnelByID(ctx, uintOr(in.TunnelID, 0)); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			d.fail(c, "所属线路不存在", 400)
			return
		}
		d.failServer(c, "校验所属线路", err)
		return
	}
	f, err := d.store.RelayForwardCreate(ctx, in)
	if err != nil {
		d.failServer(c, "新建转发规则", err)
		return
	}
	d.syncForward(ctx, f.ID)
	d.relayChanged("forward_create")
	d.success(c, presentRelayForward(f), "新建成功")
}

func (d *RelayDomain) forwardUpdate(c *gin.Context) {
	id, ok := parseRelayID(c, "forward")
	if !ok {
		return
	}
	var in RelayForwardInput
	if err := c.ShouldBindJSON(&in); err != nil {
		d.fail(c, "请求参数错误", 400)
		return
	}
	if msg := validateRelayForward(in, false); msg != "" {
		d.fail(c, msg, 400)
		return
	}
	ctx := c.Request.Context()
	if in.TunnelID != nil {
		if _, err := d.store.RelayTunnelByID(ctx, *in.TunnelID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				d.fail(c, "所属线路不存在", 400)
				return
			}
			d.failServer(c, "校验所属线路", err)
			return
		}
	}
	f, err := d.store.RelayForwardUpdate(ctx, id, in)
	if err != nil {
		d.failServer(c, "更新转发规则", err)
		return
	}
	d.syncForward(ctx, id)
	d.relayChanged("forward_update")
	d.success(c, presentRelayForward(f), "保存成功")
}

func (d *RelayDomain) forwardDestroy(c *gin.Context) {
	id, ok := parseRelayID(c, "forward")
	if !ok {
		return
	}
	ctx := c.Request.Context()
	// 端口随规则一起删，所以要先记下节点，删完再让它们按新列表关监听。
	var affected []uint64
	if st, isSQL := d.store.(*relaySQLStore); isSQL {
		if ids, err := st.forwardNodeIDs(ctx, id); err == nil {
			affected = ids
		}
	}
	if err := d.store.RelayForwardDelete(ctx, id); err != nil {
		d.failServer(c, "删除转发规则", err)
		return
	}
	d.SyncNodes(ctx, affected)
	d.relayChanged("forward_delete")
	d.success(c, gin.H{"id": id}, "删除成功")
}

func (d *RelayDomain) relayChanged(action string) {
	if d.metrics != nil {
		d.metrics.RelayChanged(action)
	}
}

// ---- 校验与解析 ----

func parseRelayID(c *gin.Context, param string) (uint64, bool) {
	raw := c.Param(param)
	v, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || v == 0 {
		writeJSONStatus(c, phpEncode(jo("code", 404, "msg", "记录不存在", "data", nil)), 404)
		return 0, false
	}
	return v, true
}

var relayTunnelProtocols = map[string]bool{"tls": true, "ws": true, "mtls": true}
var relayTunnelEngines = map[string]bool{"": true, "realm": true, "builtin": true}
var relayStrategies = map[string]bool{"fifo": true, "round": true}

// validateRelayTunnel 校验线路入参；creating=true 表示新建（必填项更严）。
func validateRelayTunnel(in RelayTunnelInput, creating bool) string {
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" {
			return "线路名称不能为空"
		}
		if len([]rune(name)) > 100 {
			return "线路名称最长 100 字"
		}
	} else if creating {
		return "线路名称不能为空"
	}
	if in.Protocol != nil && !relayTunnelProtocols[*in.Protocol] {
		return "协议只能是 tls / ws / mtls"
	}
	if in.Engine != nil && !relayTunnelEngines[*in.Engine] {
		return "引擎只能是空（agent 内置）/ realm / builtin"
	}
	if in.IPPreference != nil {
		v := *in.IPPreference
		if v != "" && v != "v4" && v != "v6" {
			return "IP 偏好只能是空 / v4 / v6"
		}
	}
	if in.ProbeTargetPort != nil {
		p := *in.ProbeTargetPort
		if p < 0 || p > 65535 {
			return "探测端口必须在 0-65535"
		}
	}
	if in.TrafficRatio != nil {
		r := *in.TrafficRatio
		if r < 0 || r > 1000 {
			return "流量倍率必须在 0-1000"
		}
	}
	if in.Status != nil {
		if s := *in.Status; s != 0 && s != 1 {
			return "状态只能是 0 或 1"
		}
	}
	return ""
}

// validateRelayForward 校验转发规则入参。
func validateRelayForward(in RelayForwardInput, creating bool) string {
	if creating && (in.TunnelID == nil || *in.TunnelID == 0) {
		return "必须指定所属线路"
	}
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if name == "" {
			return "规则名称不能为空"
		}
		if len([]rune(name)) > 100 {
			return "规则名称最长 100 字"
		}
	} else if creating {
		return "规则名称不能为空"
	}
	if in.RemoteAddr != nil {
		if msg := validateRemoteAddr(*in.RemoteAddr); msg != "" {
			return msg
		}
	} else if creating {
		return "落地地址不能为空"
	}
	if in.Strategy != nil && !relayStrategies[*in.Strategy] {
		return "策略只能是 fifo / round"
	}
	for _, v := range []struct {
		name string
		val  *int
	}{{"总连接数", in.MaxConn}, {"单 IP 连接数", in.IPMaxConn}} {
		if v.val != nil && *v.val < 0 {
			return v.name + "不能为负"
		}
	}
	for _, v := range []struct {
		name string
		val  *int
	}{
		{"proxy_protocol", in.ProxyProtocol},
		{"proxy_protocol_receive", in.ProxyProtocolReceive},
		{"proxy_protocol_send", in.ProxyProtocolSend},
		{"status", in.Status},
	} {
		if v.val != nil {
			x := *v.val
			if v.name == "status" {
				if x != 0 && x != 1 {
					return "状态只能是 0 或 1"
				}
				continue
			}
			if x != 0 && x != 1 {
				return v.name + " 只能是 0 或 1"
			}
		}
	}
	seen := map[string]struct{}{}
	for _, p := range in.Ports {
		if p.NodeID == 0 {
			return "入口端口必须指定节点"
		}
		if p.Port < 1 || p.Port > 65535 {
			return "入口端口必须在 1-65535"
		}
		key := fmt.Sprintf("%d:%d", p.NodeID, p.Port)
		if _, ok := seen[key]; ok {
			return fmt.Sprintf("同一节点上的端口 %d 重复", p.Port)
		}
		seen[key] = struct{}{}
	}
	return ""
}

// validateRemoteAddr 校验 host:port（host 允许域名 / IPv4 / IPv6 字面量）。
func validateRemoteAddr(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "落地地址不能为空"
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		return "落地地址格式应为 host:port"
	}
	if strings.TrimSpace(host) == "" {
		return "落地地址缺少主机"
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return "落地端口必须在 1-65535"
	}
	return ""
}

// relayContext 仅供测试替身使用，保证接口签名一致。
var _ = context.Background

// ---- present 转换 ----
//
// 为什么要手写转换而不是直接传 struct：本包的响应走 phpEncode（复刻 PHP
// json_encode 的转义口径），它只认白名单类型，遇到任意 struct 会输出 null。
// 所以每个要吐出去的实体都必须显式展开成 jsObj。

func presentRelayTunnel(t *RelayTunnel) *jsObj {
	return jo(
		"id", t.ID,
		"name", t.Name,
		"protocol", t.Protocol,
		"engine", t.Engine,
		"ip_preference", t.IPPreference,
		"probe_target_host", t.ProbeTargetHost,
		"probe_target_port", t.ProbeTargetPort,
		"traffic_ratio", t.TrafficRatio,
		"in_flow", t.InFlow,
		"out_flow", t.OutFlow,
		"status", t.Status,
		"sort", t.Sort,
		"created_at", t.CreatedAt,
		"updated_at", t.UpdatedAt,
	)
}

func presentRelayTunnelView(v RelayTunnelView) *jsObj {
	o := presentRelayTunnel(&v.RelayTunnel)
	o.put("forward_count", v.ForwardCount)
	nodes := make(jsArr, 0, len(v.EntryNodes))
	for _, id := range v.EntryNodes {
		nodes = append(nodes, id)
	}
	o.put("entry_nodes", nodes)
	names := make(jsArr, 0, len(v.EntryNames))
	for _, n := range v.EntryNames {
		names = append(names, n)
	}
	o.put("entry_names", names)
	return o
}

func presentRelayTunnelViews(list []RelayTunnelView) jsArr {
	out := make(jsArr, 0, len(list))
	for _, v := range list {
		out = append(out, presentRelayTunnelView(v))
	}
	return out
}

func presentRelayForward(f *RelayForward) *jsObj {
	var speedID, ipSpeedID any
	if f.SpeedID != nil {
		speedID = *f.SpeedID
	}
	if f.IPSpeedID != nil {
		ipSpeedID = *f.IPSpeedID
	}
	return jo(
		"id", f.ID,
		"tunnel_id", f.TunnelID,
		"name", f.Name,
		"remote_addr", f.RemoteAddr,
		"strategy", f.Strategy,
		"in_flow", f.InFlow,
		"out_flow", f.OutFlow,
		"speed_id", speedID,
		"ip_speed_id", ipSpeedID,
		"max_conn", f.MaxConn,
		"ip_max_conn", f.IPMaxConn,
		"proxy_protocol", f.ProxyProtocol,
		"proxy_protocol_receive", f.ProxyProtocolReceive,
		"proxy_protocol_send", f.ProxyProtocolSend,
		"status", f.Status,
		"created_at", f.CreatedAt,
		"updated_at", f.UpdatedAt,
	)
}

func presentRelayForwardView(v RelayForwardView) *jsObj {
	o := presentRelayForward(&v.RelayForward)
	ports := make(jsArr, 0, len(v.Ports))
	for _, p := range v.Ports {
		ports = append(ports, jo(
			"id", p.ID,
			"forward_id", p.ForwardID,
			"node_id", p.NodeID,
			"port", p.Port,
			"in_ip", p.InIP,
		))
	}
	o.put("ports", ports)
	names := make(jsArr, 0, len(v.NodeNames))
	for _, n := range v.NodeNames {
		names = append(names, n)
	}
	o.put("node_names", names)
	o.put("tunnel_name", v.TunnelName)
	return o
}

func presentRelayForwardViews(list []RelayForwardView) jsArr {
	out := make(jsArr, 0, len(list))
	for _, v := range list {
		out = append(out, presentRelayForwardView(v))
	}
	return out
}
