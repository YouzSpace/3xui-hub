package task

// backup_perm_test.go 锁死自动备份的落盘权限。
//
// 备份目录与备份文件里是整库导出（用户 / 订单 / 密码哈希），
// 目录必须 0700、文件必须 0600，否则同机其它账号能直接读走。
// Windows 的 FileMode.Perm 不反映 ACL，断言只在 Linux 有意义。

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func requireUnix(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows 的 FileMode.Perm 不反映 ACL，权限断言只在 Linux 有意义")
	}
}

func TestEnsureDirPerm0700(t *testing.T) {
	requireUnix(t)

	dir := filepath.Join(t.TempDir(), "backups")
	if err := ensureDir(dir); err != nil {
		t.Fatalf("ensureDir 失败: %v", err)
	}
	st, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat 目录失败: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o700 {
		t.Fatalf("备份目录权限 = %o，期望 700（里面是整库导出）", perm)
	}
}

func TestNewGzipFilePerm0600(t *testing.T) {
	requireUnix(t)

	p := filepath.Join(t.TempDir(), "backup-test.sql.gz")
	w, err := newGzipFile(p)
	if err != nil {
		t.Fatalf("创建 gzip 文件失败: %v", err)
	}
	if _, err := w.Write([]byte("CREATE TABLE t (id int);\n")); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("关闭失败: %v", err)
	}

	st, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat 文件失败: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("备份文件权限 = %o，期望 600（含整库数据）", perm)
	}
}
