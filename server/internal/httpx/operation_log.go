package httpx

// 操作日志中间件：对齐 backend/app/Http/Middleware/RecordOperationLog.php。
//
// 记录条件（与 PHP 逐字一致）：
//   - 写操作（POST/PUT/DELETE）无论成败都记
//   - 5xx 无论读写都记
//   - 成功/失败的 GET（含登录轮询）不记
//
// 路径过滤：只处理 admin-api/* 和 api/*，跳过 api/ping 与 api/node-api/*。

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

// OpLogErrorKey 是 gin.Context 的键：failServer 把「具体错误」（what + err）存到这里，
// 中间件优先读它写入 operation_logs.error（比响应 body 的「服务器错误」更具体，
// 让操作审计页面能查到真实报错，而不是前端 toast 消失后无从追溯）。
const OpLogErrorKey = "admin.oplog_error"

// OpLogSkipKey 是 gin.Context 的键：置 true 后本次请求不写 operation_logs 明细。
//
// 给「handler 自己聚合」的场景用 —— 管理端登录失败（含限流 429）由 login_guard
// 按来源 IP 的失败窗口汇总成一条 type='system' 审计，明细不再逐条落库。
// 否则一次爆破就能在审计表里灌出上万行同名记录（issue #142 第 3 条：
// operation_logs 20,269 行里 18,756 行是登录失败，占 92.5%，真正的系统事件被埋）。
const OpLogSkipKey = "admin.oplog_skip"

// OpLogAfterResponseKey 是 gin.Context 的键：置 true 后，中间件先完成并返回
// HTTP 响应，再用独立 goroutine 写 operation_logs。仅用于用户明确不能等待审计
// 写库的请求（当前只有注册）；其他路径保持同步写库行为。
const OpLogAfterResponseKey = "admin.oplog_after_response"

// operationLogActionMap 是 describeAction 的前缀映射表（逐字复制 PHP 的 $map）。
var operationLogActionMap = []struct{ prefix, desc string }{
	{"admin-api/login", "登录"},
	{"admin-api/logout", "退出"},
	{"admin-api/change-password", "修改密码"},
	{"admin-api/update-username", "修改用户名"},
	{"admin-api/users", "管理用户"},
	{"admin-api/nodes", "管理节点"},
	{"admin-api/plans", "管理套餐"},
	{"admin-api/orders", "查看订单"},
	{"admin-api/backup/export", "导出备份"},
	{"admin-api/backup/import", "导入备份"},
	{"admin-api/backup/preview", "预览备份"},
	{"admin-api/backup/settings", "自动备份开关"},
	{"admin-api/payments", "管理支付"},
	{"admin-api/email", "配置邮箱"},
	{"admin-api/site-settings", "修改站点设置"},
	{"admin-api/subscription-settings", "修改订阅设置"},
	{"admin-api/tutorials", "管理教程"},
	{"admin-api/announcement", "发布公告"},
	{"admin-api/async-tasks", "异步任务"},
	{"admin-api/google2fa", "2FA设置"},
	{"admin-api/system/status", "查看系统状态"},
	{"api/login", "用户登录"},
	{"api/login-email", "用户登录"},
	{"api/register", "用户注册"},
	{"api/password-reset/send", "找回密码"},
	{"api/password-reset/reset", "重置密码"},
	{"api/email-verify/send", "邮箱验证"},
	{"api/email-verify/check", "邮箱验证"},
	{"api/payment/create", "用户创建订单"},
	{"api/payment/notify", "支付回调"},
}

// describeOperationAction 对齐 PHP describeAction()：前缀映射 + 兜底 "METHOD /path"。
// 第二个返回值表示是否命中映射表 —— 没命中的是未知路径（扫描器探测、废弃接口），
// 审计里归 type=system，不和真实用户/管理员操作混在一起。
func describeOperationAction(method, path string) (string, bool) {
	for _, m := range operationLogActionMap {
		if strings.HasPrefix(path, m.prefix) {
			return m.desc, true
		}
	}
	return strings.ToUpper(method) + " /" + path, false
}

// oplogDBTimeout 是操作审计写库的超时上限：库抖动时请求 goroutine 不能被无限期挂住。
const oplogDBTimeout = 3 * time.Second

// oplogMaxBodyBytes 是响应体捕获上限。正常审计只需要错误响应的 JSON（几百字节）；
// /api/sub/<token> 订阅可达 MB 级且并发拉取，整份复制会成倍放大内存。
// 超过上限后不再累积正文，只保留状态码与路径。
const oplogMaxBodyBytes = 64 * 1024

// responseRecorder 包装 gin.ResponseWriter，捕获状态码与 body（有界）。
type responseRecorder struct {
	gin.ResponseWriter
	body      *bytes.Buffer
	status    int
	truncated bool
}

func (r *responseRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *responseRecorder) Write(data []byte) (int, error) {
	if r.status == 0 {
		r.status = 200
	}
	if !r.truncated {
		if r.body.Len()+len(data) > oplogMaxBodyBytes {
			// 超上限：丢弃已捕获正文并停止累积，避免留下截断 JSON 误导解析。
			r.truncated = true
			r.body.Reset()
		} else {
			r.body.Write(data)
		}
	}
	return r.ResponseWriter.Write(data)
}

// OperationLogMiddleware 对齐 RecordOperationLog 中间件。
type OperationLogMiddleware struct {
	db     *sql.DB
	logger *log.Logger
}

type operationLogRecord struct {
	logType   string
	actorID   *uint64
	actorName *string
	action    string
	method    string
	path      string
	status    int
	errMsg    *string
	ip        string
	createdAt time.Time
}

func (m *OperationLogMiddleware) writeOperationLog(rec operationLogRecord) {
	if m == nil || m.db == nil {
		return
	}
	dbCtx, cancel := context.WithTimeout(context.Background(), oplogDBTimeout)
	defer cancel()
	if _, err := m.db.ExecContext(dbCtx,
		`INSERT INTO operation_logs (type, actor_id, actor_name, action, method, path, status, error, ip, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.logType, rec.actorID, rec.actorName, rec.action, rec.method, rec.path,
		rec.status, rec.errMsg, rec.ip, rec.createdAt,
	); err != nil {
		m.logger.Printf("记录操作日志失败: %v", err)
	}
}

// RecordProbe 记录一次未知路径探测（路由表里没有的请求）。
//
// 为什么单独给 NoRoute 用，而不是靠中间件后置逻辑：gin 的 NoRoute 处理器
// 不保证经过 r.Use 的中间件链，靠中间件兜不住扫描器。扫描器打 /wp-admin、
// /.env、/api/gql 这类路径本来就不会命中任何路由，只能在这里留痕。
//
// 归类为 type=system：它们不是任何真实用户/管理员的操作。
func (m *OperationLogMiddleware) RecordProbe(c *gin.Context, status int) {
	if m == nil || m.db == nil {
		return
	}
	path := strings.TrimPrefix(c.Request.URL.Path, "/")
	// 静态资源（有扩展名的 js/css/图片）不记，纯噪音
	if path == "" || path == "api/ping" || strings.HasPrefix(path, "assets/") {
		return
	}
	if ext := strings.ToLower(path[strings.LastIndex(path, ".")+1:]); strings.Contains(path, ".") &&
		(ext == "js" || ext == "css" || ext == "png" || ext == "jpg" || ext == "jpeg" ||
			ext == "gif" || ext == "svg" || ext == "ico" || ext == "woff" || ext == "woff2" || ext == "map") {
		return
	}
	ip := c.ClientIP()
	now := time.Now().UTC()
	dbCtx, cancel := context.WithTimeout(context.TODO(), oplogDBTimeout)
	defer cancel()
	if _, err := m.db.ExecContext(dbCtx,
		`INSERT INTO operation_logs (type, actor_id, actor_name, action, method, path, status, error, ip, created_at)
		 VALUES ('system', NULL, NULL, ?, ?, ?, ?, NULL, ?, ?)`,
		strings.ToUpper(c.Request.Method)+" /"+path, c.Request.Method, path, status, ip, now,
	); err != nil {
		m.logger.Printf("记录探测请求失败: %v", err)
	}
}

// RecordBan 记录一次「触发封禁」审计（限流封禁 / 404 探测封禁）。
//
// 只封禁的那一刻写一条，不逐请求写：扫描器打满阈值后每个请求都 429，
// 逐条落库会把 operation_logs 刷爆（issue #188）。归类 type=system ——
// 封禁对象不是任何真实用户/管理员。
func (m *OperationLogMiddleware) RecordBan(ev BanEvent) {
	if m == nil || m.db == nil {
		return
	}
	path := strings.TrimPrefix(ev.Path, "/")
	method := ev.Method
	at := ev.At
	if at.IsZero() {
		at = time.Now().UTC()
	} else {
		at = at.UTC()
	}
	detail := ev.Detail()
	dbCtx, cancel := context.WithTimeout(context.TODO(), oplogDBTimeout)
	defer cancel()
	if _, err := m.db.ExecContext(dbCtx,
		`INSERT INTO operation_logs (type, actor_id, actor_name, action, method, path, status, error, ip, created_at)
		 VALUES ('system', NULL, NULL, ?, ?, ?, ?, ?, ?, ?)`,
		ev.Action, method, path, http.StatusTooManyRequests, detail, ev.IP, at,
	); err != nil {
		m.logger.Printf("记录封禁审计失败: %v", err)
	}
}

// NewOperationLogMiddleware 构造操作日志中间件。
func NewOperationLogMiddleware(db *sql.DB, logger *log.Logger) *OperationLogMiddleware {
	if logger == nil {
		logger = log.Default()
	}
	return &OperationLogMiddleware{db: db, logger: logger}
}

// Handler 返回 gin.HandlerFunc。
func (m *OperationLogMiddleware) Handler() gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.Request.URL.Path
		trimPath := strings.TrimPrefix(path, "/")

		isAPI := strings.HasPrefix(trimPath, "admin-api/") || strings.HasPrefix(trimPath, "api/")
		// 静态资源/健康检查不打审计
		if trimPath == "api/ping" || strings.HasPrefix(trimPath, "api/node-api/") ||
			strings.HasPrefix(trimPath, "assets/") || trimPath == "" || trimPath == "index.html" {
			c.Next()
			return
		}

		rec := &responseRecorder{ResponseWriter: c.Writer, body: &bytes.Buffer{}}
		c.Writer = rec

		c.Next()

		// handler 自己聚合了审计（如管理端登录失败）→ 本次不再落明细。
		if v, ok := c.Get(OpLogSkipKey); ok {
			if skip, ok2 := v.(bool); ok2 && skip {
				return
			}
		}

		status := rec.status
		if status == 0 {
			status = 200
		}
		method := c.Request.Method
		isWrite := method == "POST" || method == "PUT" || method == "DELETE"

		// 业务错误码（Go writeJSON 恒返 HTTP 200，错误码在 body 里）
		bodyCode := 0
		if rec.body.Len() > 0 {
			var tmp struct {
				Code int `json:"code"`
			}
			if json.Unmarshal(rec.body.Bytes(), &tmp) == nil {
				bodyCode = tmp.Code
			}
		}
		isServerError := status >= 500 || bodyCode >= 500

		// 404（路由表里没有这个路径）不在这里处理 —— NoRoute 的 RecordProbe 统一记，
		// 两处都记会重复。
		if !isAPI || (!isWrite && !isServerError) {
			return
		}

		// 优先用 handler 通过 failServer 存的「具体错误」（what + err），
		// 比响应 body 里的「服务器错误」笼统文案更有用——操作审计要能看到具体报错。
		var errMsg *string
		if v, ok := c.Get(OpLogErrorKey); ok {
			if s, ok2 := v.(string); ok2 && s != "" {
				r := []rune(s)
				if len(r) > 500 {
					s = string(r[:500])
				}
				errMsg = &s
			}
		} else if rec.body.Len() > 0 {
			var parsed struct {
				Code    int    `json:"code"`
				Msg     string `json:"msg"`
				Message string `json:"message"`
			}
			if err := json.Unmarshal(rec.body.Bytes(), &parsed); err == nil {
				if status >= 400 || parsed.Code >= 400 {
					msg := parsed.Msg
					if msg == "" {
						msg = parsed.Message
					}
					if msg != "" {
						r := []rune(msg)
						if len(r) > 500 {
							msg = string(r[:500])
						}
						errMsg = &msg
					}
				}
			}
		}

		// type / actor
		var logType string
		var actorID *uint64
		var actorName *string

		if strings.HasPrefix(trimPath, "admin-api/") {
			logType = "admin"
			if admin := AdminFromContext(c); admin != nil {
				id := admin.ID
				actorID = &id
				name := admin.Username
				if name == "" {
					name = "unknown"
				}
				actorName = &name
			} else if v, ok := c.Get("oplog.actor_name"); ok {
				// 登录/登出这类请求在 session 建立/销毁的过程中，AdminFromContext 取不到，
				// handler 用 oplog.actor_name 直接给出管理员用户名。
				if s, ok := v.(string); ok && s != "" {
					actorName = &s
				}
			} else {
				unknown := "unknown"
				actorName = &unknown
			}
		} else {
			logType = "user"
			if v, ok := c.Get("api.user"); ok {
				actorID, actorName = extractUserFields(v)
			}
			// 匿名操作（登录/注册/找回密码/邮箱验证）没有 session 也没有 User 对象，
			// handler 用 oplog.actor_name 直接给出邮箱，否则审计只有 IP 看不出是谁。
			if actorName == nil {
				if v, ok := c.Get("oplog.actor_name"); ok {
					if s, ok := v.(string); ok && s != "" {
						actorName = &s
					}
				}
			}
		}

		action, known := describeOperationAction(method, trimPath)
		// 未知路径（废弃接口）归 type=system：
		// 它们不是任何真实用户或管理员的操作，混进 user/admin 会淹掉真事件。
		if !known {
			logType = "system"
			actorID, actorName = nil, nil
		}
		ip := c.ClientIP()
		record := operationLogRecord{
			logType:   logType,
			actorID:   actorID,
			actorName: actorName,
			action:    action,
			method:    method,
			path:      trimPath,
			status:    status,
			errMsg:    errMsg,
			ip:        ip,
			createdAt: time.Now().UTC(),
		}

		if v, ok := c.Get(OpLogAfterResponseKey); ok {
			if afterResponse, ok2 := v.(bool); ok2 && afterResponse {
				// record 已在请求 goroutine 内完成快照；后台写入不持有或访问 *gin.Context。
				go m.writeOperationLog(record)
				return
			}
		}
		m.writeOperationLog(record)

		// 保留期不在这里做：原先的「500 条硬上限」改由 retention:purge 定时任务统一处理
		// （见 internal/task/retention.go）。放在请求路径里有三个问题 —— 每个写请求多
		// 两次库操作、500 这个值运维改不了、系统审计（type=system）会被一起挤掉。
	}
}

// extractUserFields 用反射从 context 里的 User 对象提取 ID 与 Email。
// 不依赖 handler/api 包类型（避免循环 import），只按字段名取。
func extractUserFields(v any) (*uint64, *string) {
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil, nil
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return nil, nil
	}

	var actorID *uint64
	var actorName *string

	if f := rv.FieldByName("ID"); f.IsValid() && f.Kind() == reflect.Uint64 {
		id := f.Uint()
		actorID = &id
	}

	if f := rv.FieldByName("Email"); f.IsValid() {
		// sql.NullString{String string; Valid bool}
		if f.Kind() == reflect.Struct {
			if sf := f.FieldByName("Valid"); sf.IsValid() && sf.Kind() == reflect.Bool && sf.Bool() {
				if ss := f.FieldByName("String"); ss.IsValid() && ss.Kind() == reflect.String {
					e := ss.String()
					if e != "" {
						actorName = &e
					}
				}
			}
		}
	}

	return actorID, actorName
}
