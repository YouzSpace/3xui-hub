package domainops

import (
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"time"
)

// Renderer 汇总环境、端口等，产出/落盘整份 conf。
type Renderer struct {
	Config Config
}

// RenderNginx 生成 conf 内容：自动扫描同目录其它 .conf 的 server_name 冲突并跳过。
func (r Renderer) RenderNginx(domains []string, genAt time.Time) (content []byte, skipped map[string]string) {
	return Render(RenderInput{
		Domains:     domains,
		Conflicts:   ConfConflicts(r.Config.Env.ConfDir, OwnConfName),
		Env:         r.Config.Env,
		WebRoot:     r.Config.WebRoot,
		BackendPort: r.Config.BackendPort,
		GeneratedAt: genAt,
	})
}

// Tester 校验生成的 conf 是否通过 nginx 语法检查；返回错误即视为失败。
type Tester func(confPath string) error

// WriteResult 是一次落盘的结果。
type WriteResult struct {
	Path    string   // 目标 conf 路径
	Skipped []string // 被其它 conf 占用而跳过的域名（已排序）
}

// Apply 渲染 → 写临时文件 → nginx -t → 原子 rename 覆盖目标。
//
// `nginx -t` 失败时绝不替换目标文件（旧实现直接 mv 后 test，坏配置会留在磁盘上让 reload
// 后 nginx 起不来）。临时文件与目标同目录，保证 rename 是同一文件系统上的原子操作；
// test 失败时删除临时文件、保留原有目标。
func (r Renderer) Apply(domains []string, genAt time.Time, test Tester) (WriteResult, error) {
	target := r.Config.OwnConfPath()
	content, skipped := r.RenderNginx(domains, genAt)
	res := WriteResult{Path: target, Skipped: sortedKeys(skipped)}

	dir := path.Dir(target)
	fsDir := filepath.FromSlash(dir)
	if err := os.MkdirAll(fsDir, 0o755); err != nil {
		return res, fmt.Errorf("创建 conf 目录 %s: %w", dir, err)
	}

	// 临时文件名必须是 *.conf：主配置按 `*.conf` include 该目录，只有这样的临时文件才会
	// 被 `nginx -t` 真正解析——否则 test 校验的是旧配置，坏内容照样能落盘。
	tmp, err := os.CreateTemp(fsDir, "."+OwnConfName+".tmp-*.conf")
	if err != nil {
		return res, fmt.Errorf("创建临时 conf: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }

	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		cleanup()
		return res, fmt.Errorf("写入临时 conf: %w", err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		cleanup()
		return res, fmt.Errorf("设置临时 conf 权限: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return res, fmt.Errorf("关闭临时 conf: %w", err)
	}

	if test != nil {
		if err := test(tmpPath); err != nil {
			cleanup()
			return res, fmt.Errorf("nginx 配置校验未通过，保留原文件: %w", err)
		}
	}

	if err := os.Rename(tmpPath, target); err != nil {
		cleanup()
		return res, fmt.Errorf("替换 conf %s: %w", target, err)
	}
	return res, nil
}

// NginxTest 返回一个用 `nginx -t` 校验配置树的 Tester。
//
// nginx -t 校验整棵树而非单个文件；接线时 conf 目录需被主配置 include，临时文件与目标
// 同目录且以 .conf 结尾（见 Apply），因此 test 时已覆盖新内容。
func NginxTest(nginxBin string) Tester {
	return func(confPath string) error {
		out, err := exec.Command(nginxBin, "-t").CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, tail(out, 2000))
		}
		return nil
	}
}

// DefaultTester 是本机 nginx 的校验入口：PATH 里有 nginx 才校验，没有则跳过（返回 nil），
// 这样开发机 / 无 nginx 的容器不会因为「找不到 nginx」把 conf 挡在门外。
func DefaultTester() Tester {
	bin, err := exec.LookPath("nginx")
	if err != nil {
		return nil
	}
	return NginxTest(bin)
}

// ReloadNginx 执行一次热加载：systemctl 优先，失败退 `nginx -s reload`。
// 与 install.sh / 3hub 的 reload 口径一致。
func ReloadNginx() error {
	var systemctlErr error
	if _, err := exec.LookPath("systemctl"); err == nil {
		if _, err := exec.Command("systemctl", "reload", "nginx").CombinedOutput(); err == nil {
			return nil
		} else {
			systemctlErr = err
		}
	}
	bin, err := exec.LookPath("nginx")
	if err != nil {
		if systemctlErr != nil {
			return fmt.Errorf("systemctl reload nginx 失败且未找到 nginx 可执行文件: %v: %w", systemctlErr, err)
		}
		return fmt.Errorf("未找到 nginx 可执行文件，无法 reload: %w", err)
	}
	if out, err := exec.Command(bin, "-s", "reload").CombinedOutput(); err != nil {
		if systemctlErr != nil {
			return fmt.Errorf("systemctl reload 与 nginx -s reload 均失败: %v / %w: %s", systemctlErr, err, tail(out, 300))
		}
		return fmt.Errorf("nginx -s reload 失败: %w: %s", err, tail(out, 300))
	}
	return nil
}

func tail(b []byte, n int) string {
	if len(b) > n {
		b = b[len(b)-n:]
	}
	return string(b)
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
