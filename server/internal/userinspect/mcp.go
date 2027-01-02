package userinspect

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

const (
	mcpServerName    = "controlhub-user-inspect"
	mcpServerVersion = "1.0.0"
	mcpMaxLineBytes  = 4 << 20
)

// ServeMCP 提供只读 MCP stdio 服务（每行一条 JSON-RPC 2.0 消息），直到 stdin 结束或 ctx 取消。
// stdout 只输出协议消息，诊断信息由调用方写 stderr。
func ServeMCP(ctx context.Context, reader Reader, in io.Reader, out io.Writer) error {
	if reader == nil {
		return fmt.Errorf("巡查数据源未初始化")
	}
	if in == nil || out == nil {
		return fmt.Errorf("MCP stdio 未初始化")
	}
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), mcpMaxLineBytes)
	writer := bufio.NewWriter(out)
	defer writer.Flush()

	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		resp, hasResp := handleMCPLine(ctx, reader, line)
		if !hasResp {
			continue
		}
		payload, err := json.Marshal(resp)
		if err != nil {
			return fmt.Errorf("编码 MCP 响应失败: %w", err)
		}
		if _, err := writer.Write(payload); err != nil {
			return fmt.Errorf("写入 MCP 响应失败: %w", err)
		}
		if err := writer.WriteByte('\n'); err != nil {
			return fmt.Errorf("写入 MCP 响应失败: %w", err)
		}
		if err := writer.Flush(); err != nil {
			return fmt.Errorf("刷新 MCP 响应失败: %w", err)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("读取 MCP 输入失败: %w", err)
	}
	return nil
}

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpError       `json:"error,omitempty"`
}

type mcpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func handleMCPLine(ctx context.Context, reader Reader, line []byte) (*mcpResponse, bool) {
	var req mcpRequest
	if err := json.Unmarshal(line, &req); err != nil {
		return mcpErrorResponse(nil, -32700, "JSON 解析失败: "+err.Error()), true
	}
	hasID := len(req.ID) > 0
	if req.JSONRPC != "2.0" || strings.TrimSpace(req.Method) == "" {
		if !hasID {
			return nil, false
		}
		return mcpErrorResponse(req.ID, -32600, "无效的 JSON-RPC 请求"), true
	}
	if strings.HasPrefix(req.Method, "notifications/") {
		return nil, false
	}
	if !hasID {
		return nil, false
	}

	switch req.Method {
	case "initialize":
		return mcpResultResponse(req.ID, initializeResult(req.Params)), true
	case "ping":
		return mcpResultResponse(req.ID, map[string]any{}), true
	case "tools/list":
		return mcpResultResponse(req.ID, map[string]any{"tools": mcpTools()}), true
	case "tools/call":
		result, rpcErr := callMCPTool(ctx, reader, req.Params)
		if rpcErr != nil {
			return mcpErrorResponse(req.ID, rpcErr.Code, rpcErr.Message), true
		}
		return mcpResultResponse(req.ID, result), true
	default:
		return mcpErrorResponse(req.ID, -32601, "未实现的方法: "+req.Method), true
	}
}

func mcpResultResponse(id json.RawMessage, result any) *mcpResponse {
	return &mcpResponse{JSONRPC: "2.0", ID: id, Result: result}
}

func mcpErrorResponse(id json.RawMessage, code int, message string) *mcpResponse {
	resp := &mcpResponse{JSONRPC: "2.0", Error: &mcpError{Code: code, Message: message}}
	if len(id) > 0 {
		resp.ID = id
	}
	return resp
}

func initializeResult(params json.RawMessage) map[string]any {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(params, &p)
	version := "2025-06-18"
	switch p.ProtocolVersion {
	case "2025-06-18", "2025-03-26", "2024-11-05":
		version = p.ProtocolVersion
	}
	return map[string]any{
		"protocolVersion": version,
		"capabilities": map[string]any{
			"tools": map[string]any{"listChanged": false},
		},
		"serverInfo": map[string]any{
			"name": mcpServerName, "version": mcpServerVersion,
			"title": "ControlHub 用户只读巡查",
		},
		"instructions": "只读巡查工具，不会修改任何数据。单个用户用 get_user_dossier（支持用户 ID 或精确邮箱）。" +
			"全量审查用 audit_users，按 next_cursor 循环调用直到 has_more=false；输出不含密码、token、uuid、access token 等凭据。" +
			"按风险标记筛用户 ID 用 risk_users（flag 必填，按 next_cursor 翻页）；全站流量走势与排行用 traffic_overview。" +
			"传输：stdio；支持的协议版本：2025-06-18、2025-03-26、2024-11-05。",
	}
}

func mcpTools() []map[string]any {
	return []map[string]any{
		{
			"name":        "list_users",
			"description": "搜索/分页查看用户摘要（按用户 ID 倒序）。只读。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query":  map[string]any{"type": "string", "description": "用户 ID 或邮箱关键字"},
					"limit":  map[string]any{"type": "integer", "minimum": 1, "maximum": MaxListLimit, "default": DefaultListLimit},
					"offset": map[string]any{"type": "integer", "minimum": 0, "default": 0},
				},
				"additionalProperties": false,
			},
		},
		{
			"name":        "get_user_dossier",
			"description": "按用户 ID 或精确邮箱聚合该用户的账户、套餐、近 30 天流量、余额流水、订单、绑定节点、快照、设备、返佣、卡码。只读且已脱敏。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"user": map[string]any{"type": "string", "description": "数字用户 ID 或精确邮箱"},
					"days": map[string]any{"type": "integer", "minimum": 1, "maximum": MaxDays, "default": DefaultDays},
				},
				"required":             []string{"user"},
				"additionalProperties": false,
			},
		},
		{
			"name":        "audit_users",
			"description": "全量用户审查的一页：按 after_id 游标升序，带近 30 天流量、订单/绑定统计与风险标记。反复调用并传上次的 next_cursor，直到 has_more=false。只读。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"after_id": map[string]any{"type": "integer", "minimum": 0, "default": 0},
					"limit":    map[string]any{"type": "integer", "minimum": 1, "maximum": MaxAuditLimit, "default": DefaultAuditLimit},
				},
				"additionalProperties": false,
			},
		},
		{
			"name":        "risk_users",
			"description": "按风险标记筛选用户 ID：返回全局匹配人数与按 ID 升序的一页 user_ids，按 next_cursor 翻页直到 has_more=false。只读。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"flag": map[string]any{
						"type":        "string",
						"enum":        riskAuditFlags(),
						"description": "风险标记",
					},
					"after_id": map[string]any{"type": "integer", "minimum": 0, "default": 0},
					"limit":    map[string]any{"type": "integer", "minimum": 1, "maximum": MaxRiskLimit, "default": DefaultRiskLimit},
				},
				"required":             []string{"flag"},
				"additionalProperties": false,
			},
		},
		{
			"name":        "traffic_overview",
			"description": "全站近 N 天计费流量总览：每日走势（缺日补零）、总量与按用户或节点 ID 的排行。只读，不含邮箱/名字/设备。",
			"inputSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"days":     map[string]any{"type": "integer", "minimum": 1, "maximum": MaxTrafficDays, "default": DefaultTrafficDays},
					"group_by": map[string]any{"type": "string", "enum": []string{"user", "node"}, "default": DefaultTrafficGroupBy},
					"limit":    map[string]any{"type": "integer", "minimum": 1, "maximum": MaxTrafficRankingSize, "default": DefaultTrafficRankingSize},
				},
				"additionalProperties": false,
			},
		},
	}
}

func callMCPTool(ctx context.Context, reader Reader, rawParams json.RawMessage) (any, *mcpError) {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Meta      json.RawMessage `json:"_meta"`
	}
	if err := decodeStrictJSON(rawParams, &params); err != nil {
		return nil, &mcpError{Code: -32602, Message: "参数格式错误: " + err.Error()}
	}
	// 客户端 SDK 会在 params._meta 里带 progressToken 等元数据；可省略，显式给出必须是对象，不参与业务参数校验。
	if meta := bytes.TrimSpace(params.Meta); len(meta) > 0 && meta[0] != '{' {
		return nil, mcpInvalidArg("_meta 必须是对象")
	}

	var (
		result any
		err    error
	)
	switch params.Name {
	case "list_users":
		args, argErr := decodeListUsersArgs(params.Arguments)
		if argErr != nil {
			return nil, argErr
		}
		result, err = reader.ListUsers(ctx, args)
	case "get_user_dossier":
		args, argErr := decodeDossierArgs(params.Arguments)
		if argErr != nil {
			return nil, argErr
		}
		result, err = reader.GetUser(ctx, args.User, args.Days)
	case "audit_users":
		args, argErr := decodeAuditArgs(params.Arguments)
		if argErr != nil {
			return nil, argErr
		}
		result, err = reader.AuditUsers(ctx, args)
	case "risk_users":
		args, argErr := decodeRiskUsersArgs(params.Arguments)
		if argErr != nil {
			return nil, argErr
		}
		result, err = reader.RiskUsers(ctx, args)
		if err != nil {
			return mcpToolError("查询风险用户失败"), nil
		}
	case "traffic_overview":
		args, argErr := decodeTrafficOverviewArgs(params.Arguments)
		if argErr != nil {
			return nil, argErr
		}
		result, err = reader.TrafficOverview(ctx, args)
		if err != nil {
			return mcpToolError("查询流量总览失败"), nil
		}
	default:
		return nil, &mcpError{Code: -32602, Message: "未知工具: " + params.Name}
	}
	if err != nil {
		return mcpToolError(err.Error()), nil
	}
	payload, err := json.Marshal(result)
	if err != nil {
		return mcpToolError("编码工具结果失败: " + err.Error()), nil
	}
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": string(payload)}},
		"isError": false,
	}, nil
}

// decodeListUsersArgs 严格校验 list_users 的 arguments：省略字段走默认值，
// 显式 0、null、错类型和未知字段一律拒绝（-32602）。
func decodeListUsersArgs(raw json.RawMessage) (UserFilter, *mcpError) {
	obj, rpcErr := decodeArgumentsObject(raw, "list_users")
	if rpcErr != nil {
		return UserFilter{}, rpcErr
	}
	out := UserFilter{Limit: DefaultListLimit}
	for key, val := range obj {
		switch key {
		case "query":
			v, ok := decodeStringArg(val)
			if !ok {
				return UserFilter{}, mcpInvalidArg("query 必须是字符串")
			}
			out.Query = v
		case "limit":
			v, ok := decodeIntArg(val)
			if !ok || v < 1 || v > MaxListLimit {
				return UserFilter{}, mcpInvalidArg(fmt.Sprintf("limit 须为 1-%d 的整数", MaxListLimit))
			}
			out.Limit = v
		case "offset":
			v, ok := decodeIntArg(val)
			if !ok || v < 0 {
				return UserFilter{}, mcpInvalidArg("offset 须为 >= 0 的整数")
			}
			out.Offset = v
		default:
			return UserFilter{}, mcpInvalidArg("未知参数: " + key)
		}
	}
	return out, nil
}

type dossierArgs struct {
	User string
	Days int
}

func decodeDossierArgs(raw json.RawMessage) (dossierArgs, *mcpError) {
	obj, rpcErr := decodeArgumentsObject(raw, "get_user_dossier")
	if rpcErr != nil {
		return dossierArgs{}, rpcErr
	}
	out := dossierArgs{Days: DefaultDays}
	for key, val := range obj {
		switch key {
		case "user":
			v, ok := decodeStringArg(val)
			if !ok || strings.TrimSpace(v) == "" {
				return dossierArgs{}, mcpInvalidArg("user 必须是非空字符串")
			}
			out.User = v
		case "days":
			v, ok := decodeIntArg(val)
			if !ok || v < 1 || v > MaxDays {
				return dossierArgs{}, mcpInvalidArg(fmt.Sprintf("days 须为 1-%d 的整数", MaxDays))
			}
			out.Days = v
		default:
			return dossierArgs{}, mcpInvalidArg("未知参数: " + key)
		}
	}
	if out.User == "" {
		return dossierArgs{}, mcpInvalidArg("缺少必填参数: user")
	}
	return out, nil
}

func decodeAuditArgs(raw json.RawMessage) (AuditQuery, *mcpError) {
	obj, rpcErr := decodeArgumentsObject(raw, "audit_users")
	if rpcErr != nil {
		return AuditQuery{}, rpcErr
	}
	out := AuditQuery{Limit: DefaultAuditLimit}
	for key, val := range obj {
		switch key {
		case "after_id":
			v, ok := decodeUintArg(val)
			if !ok {
				return AuditQuery{}, mcpInvalidArg("after_id 须为 >= 0 的整数")
			}
			out.AfterID = v
		case "limit":
			v, ok := decodeIntArg(val)
			if !ok || v < 1 || v > MaxAuditLimit {
				return AuditQuery{}, mcpInvalidArg(fmt.Sprintf("limit 须为 1-%d 的整数", MaxAuditLimit))
			}
			out.Limit = v
		default:
			return AuditQuery{}, mcpInvalidArg("未知参数: " + key)
		}
	}
	return out, nil
}

func decodeRiskUsersArgs(raw json.RawMessage) (RiskUsersQuery, *mcpError) {
	obj, rpcErr := decodeArgumentsObject(raw, "risk_users")
	if rpcErr != nil {
		return RiskUsersQuery{}, rpcErr
	}
	out := RiskUsersQuery{Limit: DefaultRiskLimit}
	for key, val := range obj {
		switch key {
		case "flag":
			v, ok := decodeStringArg(val)
			if !ok {
				return RiskUsersQuery{}, mcpInvalidArg("flag 必须是字符串")
			}
			if !isValidRiskFlag(v) {
				return RiskUsersQuery{}, mcpInvalidArg("flag 须为 " + strings.Join(riskAuditFlags(), "/") + " 之一")
			}
			out.Flag = v
		case "after_id":
			v, ok := decodeUintArg(val)
			if !ok {
				return RiskUsersQuery{}, mcpInvalidArg("after_id 须为 >= 0 的整数")
			}
			out.AfterID = v
		case "limit":
			v, ok := decodeIntArg(val)
			if !ok || v < 1 || v > MaxRiskLimit {
				return RiskUsersQuery{}, mcpInvalidArg(fmt.Sprintf("limit 须为 1-%d 的整数", MaxRiskLimit))
			}
			out.Limit = v
		default:
			return RiskUsersQuery{}, mcpInvalidArg("未知参数: " + key)
		}
	}
	if out.Flag == "" {
		return RiskUsersQuery{}, mcpInvalidArg("缺少必填参数: flag")
	}
	return out, nil
}

func decodeTrafficOverviewArgs(raw json.RawMessage) (TrafficOverviewQuery, *mcpError) {
	obj, rpcErr := decodeArgumentsObject(raw, "traffic_overview")
	if rpcErr != nil {
		return TrafficOverviewQuery{}, rpcErr
	}
	out := TrafficOverviewQuery{
		Days:    DefaultTrafficDays,
		GroupBy: DefaultTrafficGroupBy,
		Limit:   DefaultTrafficRankingSize,
	}
	for key, val := range obj {
		switch key {
		case "days":
			v, ok := decodeIntArg(val)
			if !ok || v < 1 || v > MaxTrafficDays {
				return TrafficOverviewQuery{}, mcpInvalidArg(fmt.Sprintf("days 须为 1-%d 的整数", MaxTrafficDays))
			}
			out.Days = v
		case "group_by":
			v, ok := decodeStringArg(val)
			if !ok || (v != "user" && v != "node") {
				return TrafficOverviewQuery{}, mcpInvalidArg("group_by 须为 user 或 node")
			}
			out.GroupBy = v
		case "limit":
			v, ok := decodeIntArg(val)
			if !ok || v < 1 || v > MaxTrafficRankingSize {
				return TrafficOverviewQuery{}, mcpInvalidArg(fmt.Sprintf("limit 须为 1-%d 的整数", MaxTrafficRankingSize))
			}
			out.Limit = v
		default:
			return TrafficOverviewQuery{}, mcpInvalidArg("未知参数: " + key)
		}
	}
	return out, nil
}

func mcpInvalidArg(message string) *mcpError {
	return &mcpError{Code: -32602, Message: message}
}

// decodeArgumentsObject 把 arguments 解成原始字段表；省略按 {} 处理，
// 显式 null 或非对象（数组、字符串、数字等）拒绝。
func decodeArgumentsObject(raw json.RawMessage, tool string) (map[string]json.RawMessage, *mcpError) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return map[string]json.RawMessage{}, nil
	}
	if trimmed[0] != '{' {
		return nil, mcpInvalidArg(tool + " 的 arguments 必须是对象")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, mcpInvalidArg(tool + " 的 arguments 格式错误: " + err.Error())
	}
	if obj == nil {
		obj = map[string]json.RawMessage{}
	}
	return obj, nil
}

func decodeStringArg(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return "", false
	}
	return s, true
}

func decodeIntArg(raw json.RawMessage) (int, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] == '"' || bytes.Equal(trimmed, []byte("null")) {
		return 0, false
	}
	var n int64
	if err := json.Unmarshal(trimmed, &n); err != nil {
		return 0, false
	}
	if int64(int(n)) != n {
		return 0, false
	}
	return int(n), true
}

func decodeUintArg(raw json.RawMessage) (uint64, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] == '"' || bytes.Equal(trimmed, []byte("null")) {
		return 0, false
	}
	var n uint64
	if err := json.Unmarshal(trimmed, &n); err != nil {
		return 0, false
	}
	return n, true
}

func mcpToolError(message string) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": message}},
		"isError": true,
	}
}

// decodeStrictJSON 解码单个 JSON 值并拒绝未知字段/尾随内容；空参数按 {} 处理。
func decodeStrictJSON(raw json.RawMessage, dst any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return fmt.Errorf("存在多余内容")
		}
		return err
	}
	return nil
}
