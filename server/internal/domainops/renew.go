package domainops

// 证书续期的业务编排（不查库、不启动定时器）：由调用方（task 层）传入 enabled 域名列表，
// 本包复用 Renderer（重建 conf）与 Issuer（lego 签发）完成「判断到期 → 续 → 重建 conf」。

import (
	"context"
	"fmt"
	"time"
)

// RenewBeforeDaysDefault 是续签窗口（天）。LE 证书 90 天有效，提前三周留足重试余量；
// 与 xray 远程证书续签（certRenewBeforeDaysDefault=21）同一口径。
const RenewBeforeDaysDefault = 21

// RenewSummary 是一轮续期的结果口径（定时任务日志与测试共用）。
type RenewSummary struct {
	Checked int      // 检查的域名数
	Due     int      // 进入续签窗口的数
	Renewed int      // 实际续签成功
	Failed  int      // 续签失败
	Skipped int      // 跳过（未到期 / 域名非法）
	ConfOK  bool     // 续签后有改动且 conf 重建 + reload 成功
	Reasons []string // 失败/跳过原因（最多 20 条）
}

const renewMaxReasons = 20

func (s *RenewSummary) reason(msg string) {
	if len(s.Reasons) < renewMaxReasons {
		s.Reasons = append(s.Reasons, msg)
	}
}

// CertIssuer 是续期所需的签发能力（*Issuer 实现；测试可替换）。
type CertIssuer interface {
	Issue(domain string) (IssueResult, error)
}

// Renewer 复用 conf 渲染与 lego 签发做一轮续期。
type Renewer struct {
	Renderer Renderer
	Issuer   CertIssuer
	// Reloader 在 conf 重建后调用（如 systemctl reload nginx）；nil 时只落盘不 reload。
	Reloader func(ctx context.Context) error
	// NginxTest 校验重建后的 conf；nil 时跳过校验（调用方可在 Reloader 里自带 nginx -t）。
	NginxTest Tester
	// Now 便于测试注入时间；nil 用 time.Now。
	Now func() time.Time
}

// RenewDue 扫描 domains，续掉 21 天内到期的证书，全部处理完后按需重建 conf 并 reload。
//
// 单个域名续签失败只记原因、不中断整轮（下次触发再试）。conf 重建只在确有改动时进行，
// 避免每天无谓 reload nginx。
func (r *Renewer) RenewDue(ctx context.Context, domains []string) (RenewSummary, error) {
	now := time.Now()
	if r.Now != nil {
		now = r.Now()
	}
	env := r.Renderer.Config.Env
	var sum RenewSummary

	changed := false
	valid := make([]string, 0, len(domains))
	for _, d := range domains {
		if !ValidDomain(d) {
			sum.reason(fmt.Sprintf("跳过非法域名 %q", d))
			continue
		}
		valid = append(valid, d)
		sum.Checked++

		st := env.CertStatusFor(d, now)
		if !RenewDue(st, now, RenewBeforeDaysDefault) {
			sum.Skipped++
			continue
		}
		sum.Due++

		if _, err := r.Issuer.Issue(d); err != nil {
			sum.Failed++
			sum.reason(fmt.Sprintf("%s 续签失败: %v", d, err))
			continue
		}
		sum.Renewed++
		changed = true
	}

	if !changed {
		return sum, nil
	}
	if err := ctx.Err(); err != nil {
		return sum, err
	}
	if err := r.rebuildAndReload(ctx, valid, now); err != nil {
		sum.reason("重建 nginx 配置失败: " + err.Error())
		return sum, err
	}
	sum.ConfOK = true
	return sum, nil
}

// RenewPanelCerts 是定时任务 domain-certs-renew 的执行入口：用默认环境配置把「传入的
// enabled 域名」里 21 天内到期的证书续掉，有改动则重建 conf 并 reload nginx。
// 生产调用方在 task.Deps.RenewPanelCerts 里接到 SQL 域名查询。
func RenewPanelCerts(ctx context.Context, domains []string) (RenewSummary, error) {
	cfg := LoadConfig()
	r := &Renewer{
		Renderer:  Renderer{Config: cfg},
		Issuer:    NewIssuer(cfg),
		Reloader:  func(context.Context) error { return ReloadNginx() },
		NginxTest: DefaultTester(),
	}
	return r.RenewDue(ctx, domains)
}

// rebuildAndReload 整份重建 conf（带 nginx -t 保护），成功后再 reload。
func (r *Renewer) rebuildAndReload(ctx context.Context, domains []string, now time.Time) error {
	if _, err := r.Renderer.Apply(domains, now, r.NginxTest); err != nil {
		return err
	}
	if r.Reloader == nil {
		return nil
	}
	if err := r.Reloader(ctx); err != nil {
		return fmt.Errorf("reload nginx: %w", err)
	}
	return nil
}
