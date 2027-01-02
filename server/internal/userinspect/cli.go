package userinspect

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// RunCLI 处理只读巡查命令。返回 handled=false 表示参数不属于巡查入口，调用方继续正常启动。
// 所有成功结果只写 stdout 的 JSON；错误写 stderr。
func RunCLI(ctx context.Context, reader Reader, args []string, stdin io.Reader, stdout, stderr io.Writer) (bool, int) {
	inv, ok, err := parseInspectArgs(args)
	if !ok {
		return false, 0
	}
	if err != nil {
		writeInspectError(stderr, err)
		return true, 1
	}
	if reader == nil {
		writeInspectError(stderr, fmt.Errorf("巡查数据源未初始化"))
		return true, 1
	}
	if inv.mode == "mcp" {
		if err := ServeMCP(ctx, reader, stdin, stdout); err != nil {
			writeInspectError(stderr, err)
			return true, 1
		}
		return true, 0
	}

	var result any
	switch inv.mode {
	case "users":
		result, err = reader.ListUsers(ctx, UserFilter{
			Query: inv.query, Limit: inv.limit, Offset: inv.offset,
		})
	case "user":
		result, err = reader.GetUser(ctx, inv.ref, inv.days)
	case "audit":
		if inv.all {
			result, err = auditAll(ctx, reader, inv.afterID, inv.limit)
		} else {
			result, err = reader.AuditUsers(ctx, AuditQuery{AfterID: inv.afterID, Limit: inv.limit})
		}
	}
	if err != nil {
		writeInspectError(stderr, err)
		return true, 1
	}
	if err := writeInspectJSON(stdout, result); err != nil {
		writeInspectError(stderr, err)
		return true, 1
	}
	return true, 0
}

type inspectArgs struct {
	mode    string
	query   string
	ref     string
	limit   int
	offset  int
	days    int
	afterID uint64
	all     bool
}

// IsInspectArgs 报告 args 是否属于只读巡查入口（包括参数非法的巡查调用）。
func IsInspectArgs(args []string) bool {
	_, ok, _ := parseInspectArgs(args)
	return ok
}

func parseInspectArgs(args []string) (inspectArgs, bool, error) {
	if len(args) == 0 {
		return inspectArgs{}, false, nil
	}
	first := args[0]
	var inv inspectArgs
	switch {
	case first == "--inspect-users":
		inv.mode = "users"
	case first == "--inspect-audit":
		inv.mode = "audit"
	case first == "--inspect-mcp":
		inv.mode = "mcp"
	case first == "--inspect-user":
		inv.mode = "user"
	case strings.HasPrefix(first, "--inspect-user="):
		inv.mode = "user"
		inv.ref = strings.TrimPrefix(first, "--inspect-user=")
	default:
		return inspectArgs{}, false, nil
	}

	valueFlags := map[string]bool{
		"--query": true, "--limit": true, "--offset": true, "--days": true,
		"--after-id": true, "--ref": true,
	}
	seen := map[string]bool{}
	for i := 1; i < len(args); i++ {
		arg := args[i]
		if arg == "--all" {
			if inv.mode != "audit" {
				return inspectArgs{}, true, fmt.Errorf("--all 只能用于 --inspect-audit")
			}
			inv.all = true
			seen["--all"] = true
			continue
		}
		if inv.mode == "user" && inv.ref == "" && !strings.HasPrefix(arg, "--") {
			inv.ref = arg
			continue
		}
		name, value, hasValue := splitInspectFlag(arg)
		if !valueFlags[name] {
			return inspectArgs{}, true, fmt.Errorf("未知参数: %s", arg)
		}
		if seen[name] {
			return inspectArgs{}, true, fmt.Errorf("参数重复: %s", name)
		}
		seen[name] = true
		if !hasValue {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				return inspectArgs{}, true, fmt.Errorf("参数 %s 缺少值", name)
			}
			i++
			value = args[i]
		}
		if err := applyInspectValue(&inv, name, value); err != nil {
			return inspectArgs{}, true, err
		}
	}
	if inv.mode == "mcp" && len(args) > 1 {
		return inspectArgs{}, true, fmt.Errorf("--inspect-mcp 不接受额外参数")
	}
	if inv.mode == "user" && strings.TrimSpace(inv.ref) == "" {
		return inspectArgs{}, true, fmt.Errorf("--inspect-user 需要用户 ID 或精确邮箱")
	}
	return inv, true, nil
}

func splitInspectFlag(arg string) (name, value string, hasValue bool) {
	if idx := strings.IndexByte(arg, '='); idx >= 0 {
		return arg[:idx], arg[idx+1:], true
	}
	return arg, "", false
}

func applyInspectValue(inv *inspectArgs, name, value string) error {
	switch name {
	case "--query":
		inv.query = value
	case "--ref":
		inv.ref = value
	case "--limit":
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 {
			return fmt.Errorf("--limit 必须是正整数")
		}
		max := MaxListLimit
		if inv.mode == "audit" {
			max = MaxAuditLimit
		}
		if n > max {
			return fmt.Errorf("--limit 不能超过 %d", max)
		}
		inv.limit = n
	case "--offset":
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			return fmt.Errorf("--offset 必须是非负整数")
		}
		inv.offset = n
	case "--days":
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 || n > MaxDays {
			return fmt.Errorf("--days 必须在 1-%d 之间", MaxDays)
		}
		inv.days = n
	case "--after-id":
		n, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			return fmt.Errorf("--after-id 必须是非负整数")
		}
		inv.afterID = n
	default:
		return fmt.Errorf("未知参数: %s", name)
	}
	return nil
}

type auditAllPage struct {
	TotalUsers int            `json:"total_users"`
	Returned   int            `json:"returned"`
	Pages      int            `json:"pages"`
	Timezone   string         `json:"timezone"`
	From       string         `json:"from"`
	To         string         `json:"to"`
	Users      []AuditSummary `json:"users"`
}

func auditAll(ctx context.Context, reader Reader, afterID uint64, limit int) (auditAllPage, error) {
	out := auditAllPage{Users: []AuditSummary{}}
	cursor := afterID
	for {
		page, err := reader.AuditUsers(ctx, AuditQuery{AfterID: cursor, Limit: limit})
		if err != nil {
			return out, err
		}
		out.TotalUsers = page.TotalUsers
		out.Timezone = page.Timezone
		out.From = page.From
		out.To = page.To
		out.Pages++
		out.Users = append(out.Users, page.Users...)
		if !page.HasMore {
			out.Returned = len(out.Users)
			return out, nil
		}
		if page.NextCursor == nil || *page.NextCursor <= cursor {
			return out, fmt.Errorf("全量审查游标未前进（after_id=%d）", cursor)
		}
		cursor = *page.NextCursor
	}
}

func writeInspectJSON(w io.Writer, value any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		return fmt.Errorf("输出巡查结果失败: %w", err)
	}
	return nil
}

func writeInspectError(w io.Writer, err error) {
	_, _ = fmt.Fprintf(w, "巡查失败: %v\n", err)
}
