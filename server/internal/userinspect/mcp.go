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
	ID      json.RawMessage `json:"id,omitempty"`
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
		return mcpResultResponse(req.ID, callMCPTool(ctx, reader, req.Params)), true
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
			"全量审查用 audit_users，按 next_cursor 循环调用直到 has_more=false；输出不含密码、token、uuid、access token 等凭据。",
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
	}
}

func callMCPTool(ctx context.Context, reader Reader, rawParams json.RawMessage) any {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := decodeStrictJSON(rawParams, &params); err != nil {
		return mcpToolError("参数格式错误: " + err.Error())
	}

	var (
		result any
		err    error
	)
	switch params.Name {
	case "list_users":
		var args struct {
			Query  string `json:"query"`
			Limit  int    `json:"limit"`
			Offset int    `json:"offset"`
		}
		if err = decodeStrictJSON(params.Arguments, &args); err == nil {
			if args.Offset < 0 || args.Limit < 0 || args.Limit > MaxListLimit {
				err = fmt.Errorf("limit 须在 1-%d，offset 须 >= 0", MaxListLimit)
			} else {
				result, err = reader.ListUsers(ctx, UserFilter{Query: args.Query, Limit: args.Limit, Offset: args.Offset})
			}
		}
	case "get_user_dossier":
		var args struct {
			User string `json:"user"`
			Days int    `json:"days"`
		}
		if err = decodeStrictJSON(params.Arguments, &args); err == nil {
			switch {
			case strings.TrimSpace(args.User) == "":
				err = fmt.Errorf("user 不能为空")
			case args.Days < 0 || args.Days > MaxDays:
				err = fmt.Errorf("days 须在 1-%d", MaxDays)
			default:
				result, err = reader.GetUser(ctx, args.User, args.Days)
			}
		}
	case "audit_users":
		var args struct {
			AfterID uint64 `json:"after_id"`
			Limit   int    `json:"limit"`
		}
		if err = decodeStrictJSON(params.Arguments, &args); err == nil {
			if args.Limit < 0 || args.Limit > MaxAuditLimit {
				err = fmt.Errorf("limit 须在 1-%d", MaxAuditLimit)
			} else {
				result, err = reader.AuditUsers(ctx, AuditQuery{AfterID: args.AfterID, Limit: args.Limit})
			}
		}
	default:
		return mcpToolError("未知工具: " + params.Name)
	}
	if err != nil {
		return mcpToolError(err.Error())
	}
	payload, err := json.Marshal(result)
	if err != nil {
		return mcpToolError("编码工具结果失败: " + err.Error())
	}
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": string(payload)}},
		"isError": false,
	}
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
