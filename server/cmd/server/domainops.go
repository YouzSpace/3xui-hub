package main

// domain 域真实实现：对齐 PHP DomainService + ApplyDomainJob。
//
//   - domainTaskSubmitter 实现 admin.DomainTaskSubmitter：建 async_tasks（domain_action）
//     并 dispatchAfterCommit，worker 异步执行（前端据 ssl_status=pending 显示「配置中」）。
//   - handleApplyDomain 是 JobApplyDomain 的执行体：直接调 internal/domainops 包
//     （lego 签发 + 重建 nginx conf），回写 domains 表。
//
// 取代旧版「sudo 调 /usr/local/bin/3hub-domain bash 助手」：助手已删除，面板进程本身即 root，
// 无需 sudoers。签发失败只回写 ssl_status=failed，不抛异常（对齐 PHP DomainService
// 「不抛异常，标 failed」的语义，队列不重试、item 标 succeeded）。

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"time"

	"controlhub-server/internal/domainops"
	"controlhub-server/internal/handler/admin"
	"controlhub-server/internal/task"
)

// domainTaskSubmitter 实现 admin.DomainTaskSubmitter。
type domainTaskSubmitter struct {
	async *task.Service
}

// NewDomainTaskSubmitter 构造域名域的异步任务提交器。
func NewDomainTaskSubmitter(async *task.Service) admin.DomainTaskSubmitter {
	return &domainTaskSubmitter{async: async}
}

// Submit 对齐 DomainService::submit：建 domain_action 任务 + dispatchAfterCommit。
func (s *domainTaskSubmitter) Submit(ctx context.Context, action string, domainID uint64, domainName string) (*admin.DomainTask, error) {
	meta, err := json.Marshal(map[string]string{"action": action, "domain": domainName})
	if err != nil {
		return nil, err
	}
	subjectType := "domain"
	subjectID := int64(domainID)
	t, err := s.async.Create(ctx, task.CreateInput{
		Type:        task.TypeDomainAction,
		SubjectType: &subjectType,
		SubjectID:   &subjectID,
		Total:       1,
		Meta:        meta,
		MaxAttempts: 3,
		ItemKeys:    []string{"domain:" + strconv.FormatUint(domainID, 10)},
	})
	if err != nil {
		return nil, err
	}
	if err := s.async.DispatchAfterCommit(ctx, t); err != nil {
		return nil, err
	}
	return &admin.DomainTask{ID: uint64(t.ID)}, nil
}

// registerDomainHandler 注册 JobApplyDomain 的执行体。
func registerDomainHandler(q *task.Queue, svc *task.Service, db *sql.DB, logger *log.Logger) {
	q.Register(task.JobApplyDomain, func(ctx context.Context, job task.JobPayload) error {
		return handleApplyDomain(ctx, svc, db, logger, job)
	})
}

// handleApplyDomain 执行一次域名操作（对齐 ApplyDomainJob::handle）。
//
// 认领 → 执行 → 完成/失败，三步与 PHP 的 claimItem/completeItem/failItem 一致。
// 漏掉认领会让子项永远 pending，10 分钟后被 async-task-timeout 扫成「任务超时未完成」，
// 即使已经成功执行完（历史上就是这样误报的）。
func handleApplyDomain(ctx context.Context, svc *task.Service, db *sql.DB, logger *log.Logger, job task.JobPayload) error {
	if job.TaskID != 0 && job.ItemKey != "" {
		ok, err := svc.ClaimItem(ctx, job.TaskID, job.ItemKey)
		if err != nil {
			return err
		}
		if !ok {
			return nil // 已终态/已认领（幂等重放）
		}
	}

	action := job.Action
	if action == "" {
		action = "apply"
	}
	domainID := job.NodeID

	// 读域名行（拿 domain 名；remove 后行已删则跳过）
	var name string
	err := db.QueryRowContext(ctx, "SELECT domain FROM domains WHERE id = ?", domainID).Scan(&name)
	if err == sql.ErrNoRows {
		// 行已删（remove 场景）：用派发时携带的域名跑重建（按剩余 enabled 域名重建 conf）
		if job.Domain == nil || *job.Domain == "" {
			completeDomainItem(ctx, svc, job, logger)
			return nil
		}
		name = *job.Domain
	} else if err != nil {
		return fmt.Errorf("读域名 #%d: %w", domainID, err)
	} else if job.Domain != nil && *job.Domain != "" {
		name = *job.Domain
	}

	res := runDomainOp(ctx, db, action, name, logger)
	if err := writeDomainResult(ctx, db, domainID, res); err != nil {
		// 回写失败（如 datetime 格式）不吞掉：子项标失败并留错误，否则页面永远停在 pending。
		msg := fmt.Sprintf("回写域名 #%d 结果失败: %v", domainID, err)
		logger.Printf("[domain] %s", msg)
		failDomainItem(ctx, svc, job, msg, logger)
		return nil
	}
	if res.Error != "" {
		logger.Printf("[domain] 域名操作失败 domain=%s action=%s: %s", name, action, res.Error)
	}
	// 执行完毕即算 item 成功（对齐 PHP：签发失败只标 ssl_status=failed，不重试队列）。
	completeDomainItem(ctx, svc, job, logger)
	return nil
}

// completeDomainItem 标子项成功（无任务上下文时什么也不做）。
func completeDomainItem(ctx context.Context, svc *task.Service, job task.JobPayload, logger *log.Logger) {
	if svc == nil || job.TaskID == 0 || job.ItemKey == "" {
		return
	}
	if _, err := svc.CompleteItem(ctx, job.TaskID, job.ItemKey); err != nil {
		logger.Printf("[domain] 标记成功项出错 task=%d item=%s: %v", job.TaskID, job.ItemKey, err)
	}
}

// failDomainItem 标子项失败（无任务上下文时什么也不做）。
func failDomainItem(ctx context.Context, svc *task.Service, job task.JobPayload, reason string, logger *log.Logger) {
	if svc == nil || job.TaskID == 0 || job.ItemKey == "" {
		return
	}
	if _, err := svc.FailItem(ctx, job.TaskID, job.ItemKey, reason); err != nil {
		logger.Printf("[domain] 标记失败项出错 task=%d item=%s: %v", job.TaskID, job.ItemKey, err)
	}
}

// domainResult 是一次域名操作的结果（复用旧助手 stdout JSON 的同字段口径）。
type domainResult struct {
	OK            bool
	SSLStatus     string
	CertExpiresAt *time.Time
	Error         string
}

// runDomainOp 是 handleApplyDomain 的执行体：取代旧版 exec 3hub-domain。
//
// action 语义沿用旧助手：
//   - apply/renew：签发/续期证书 → 按 domains 表重建 conf → nginx -t → reload
//   - remove：按剩余 enabled 域名重建 conf（该域 80/443 块消失）
//   - status：只读证书状态，不改任何文件
func runDomainOp(ctx context.Context, db *sql.DB, action, domain string, logger *log.Logger) domainResult {
	cfg := domainops.LoadConfig()
	env := cfg.Env

	var out domainResult
	switch action {
	case "remove":
		if err := rebuildDomainConf(ctx, db, cfg); err != nil {
			out.SSLStatus = domainops.SSLFailed
			out.Error = err.Error()
			return out
		}
		out.OK = true
		out.SSLStatus = domainops.SSLNone
		return out
	case "status":
		st := env.CertStatusFor(domain, time.Now())
		out.OK = true
		out.SSLStatus = st.Status
		if !st.ExpiresAt.IsZero() {
			t := st.ExpiresAt
			out.CertExpiresAt = &t
		}
		if st.Err != nil {
			out.Error = st.Err.Error()
		}
		return out
	case "apply", "renew":
		// 继续往下走签发流程
	default:
		out.SSLStatus = domainops.SSLFailed
		out.Error = "未知域名操作: " + action
		return out
	}

	issuer := domainops.NewIssuer(cfg)
	if _, err := issuer.Issue(domain); err != nil {
		// 签发失败：仍尝试把当前证书状态回写，conf 不重建（旧证据保持）。
		out.SSLStatus = domainops.SSLFailed
		out.Error = err.Error()
		st := env.CertStatusFor(domain, time.Now())
		if !st.ExpiresAt.IsZero() {
			t := st.ExpiresAt
			out.CertExpiresAt = &t
		}
		return out
	}

	if err := rebuildDomainConf(ctx, db, cfg); err != nil {
		// 证书签到了但 conf 重建失败：如实标 failed + 记原因（证书文件已落盘，下次重建即可用）。
		out.SSLStatus = domainops.SSLFailed
		out.Error = "证书已签发，但重建 nginx 配置失败: " + err.Error()
		st := env.CertStatusFor(domain, time.Now())
		if !st.ExpiresAt.IsZero() {
			t := st.ExpiresAt
			out.CertExpiresAt = &t
		}
		return out
	}

	st := env.CertStatusFor(domain, time.Now())
	out.OK = true
	out.SSLStatus = st.Status
	if !st.ExpiresAt.IsZero() {
		t := st.ExpiresAt
		out.CertExpiresAt = &t
	}
	return out
}

// rebuildDomainConf 读 domains 表（enabled，主域优先）→ 重建 conf（带 nginx -t 保护）→ reload。
func rebuildDomainConf(ctx context.Context, db *sql.DB, cfg domainops.Config) error {
	domains, err := enabledDomains(ctx, db)
	if err != nil {
		return fmt.Errorf("读取域名列表: %w", err)
	}
	r := domainops.Renderer{Config: cfg}
	if _, err := r.Apply(domains, time.Now(), domainops.DefaultTester()); err != nil {
		return err
	}
	return domainops.ReloadNginx()
}

// enabledDomains 对齐旧助手 SQL：主域优先、再按字典序，只取 enabled 行。
func enabledDomains(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx,
		"SELECT domain FROM domains WHERE enabled = 1 ORDER BY is_primary DESC, domain ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// writeDomainResult 回写 domains 表（对齐 DomainService::finish）。
//
// cert_expires_at 是 datetime 列，DSN 为 parseTime=true&loc=UTC，传 time.Time 时驱动
// 会按 loc 格式化；这里显式 .UTC() 保证写进库的是 UTC，与读取口径一致。
func writeDomainResult(ctx context.Context, db *sql.DB, domainID int64, res domainResult) error {
	var expires any
	if res.CertExpiresAt != nil {
		expires = res.CertExpiresAt.UTC()
	}
	var lastErr any
	if res.Error != "" {
		lastErr = res.Error
	}
	_, err := db.ExecContext(ctx,
		"UPDATE domains SET ssl_status = ?, cert_expires_at = ?, last_error = ?, updated_at = NOW() WHERE id = ?",
		res.SSLStatus, expires, lastErr, domainID)
	return err
}
