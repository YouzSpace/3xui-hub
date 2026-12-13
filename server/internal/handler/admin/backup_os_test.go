package admin

// backup_os_test.go 锁死整机迁移备份的打包行为（issue #172）：
//  1. includeNginx / includeAcme 打开时，zip 里出现 nginx/、acme/ 前缀的对应条目；
//  2. 两个开关都关时不出现任何宿主机目录条目（旧体积、旧行为）；
//  3. 目录不存在时跳过、不报错；
//  4. ExtractSQL 仍只认 dump.sql / .env（导入侧不在本卡范围，行为不许被带偏）。

import (
	"archive/zip"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// withBackupDirs 把生产写死的宿主机目录指到临时目录，测试结束还原。
func withBackupDirs(t *testing.T, nginxDir, acmeDir string) {
	t.Helper()
	oldNginx, oldAcme := backupNginxDir, backupAcmeDir
	backupNginxDir, backupAcmeDir = nginxDir, acmeDir
	t.Cleanup(func() { backupNginxDir, backupAcmeDir = oldNginx, oldAcme })
}

// writeFileT 建目录并写文件；内容无所谓，只验路径。
func writeFileT(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("建目录失败 %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("写文件失败 %s: %v", path, err)
	}
}

// zipNames 读出 zip 里的全部条目名（排好序，便于整段比对）。
func zipNames(t *testing.T, zipPath string) []string {
	t.Helper()
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatalf("打开 zip 失败: %v", err)
	}
	defer r.Close()
	names := make([]string, 0, len(r.File))
	for _, f := range r.File {
		names = append(names, f.Name)
	}
	sort.Strings(names)
	return names
}

func hasPrefix(names []string, prefix string) bool {
	for _, n := range names {
		if strings.HasPrefix(n, prefix) {
			return true
		}
	}
	return false
}

// buildZipT 准备一份 dump.sql 并跑 Build。
func buildZipT(t *testing.T, includeNginx, includeAcme bool) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	dump := filepath.Join(dir, "dump.sql")
	writeFileT(t, dump, "-- dump\n")
	zipPath := filepath.Join(dir, "backup.zip")
	z := NewOSBackupZip()
	if err := z.Build(dump, zipPath, "APP_KEY=base64:test\n", includeNginx, includeAcme); err != nil {
		t.Fatalf("Build 失败: %v", err)
	}
	return zipPath, zipNames(t, zipPath)
}

func TestOSBackupZip_Build_IncludeNginxAndAcme(t *testing.T) {
	root := t.TempDir()
	nginx := filepath.Join(root, "etc", "nginx")
	acme := filepath.Join(root, "root", ".acme.sh")

	writeFileT(t, filepath.Join(nginx, "nginx.conf"), "user nginx;\n")
	writeFileT(t, filepath.Join(nginx, "conf.d", "3xui-hub.conf"), "server {}\n")
	writeFileT(t, filepath.Join(nginx, "conf.d", "other.conf"), "server {}\n")
	// 非 .conf 不进 zip（conf.d 里可能有 .conf.bak / 临时文件）
	writeFileT(t, filepath.Join(nginx, "conf.d", "other.conf.bak"), "old\n")
	writeFileT(t, filepath.Join(nginx, "ssl", "example.com.pem"), "CERT\n")
	writeFileT(t, filepath.Join(nginx, "ssl", "example.com.key"), "KEY\n")
	// acme.sh 账户 + 域名续期 conf
	writeFileT(t, filepath.Join(acme, "account.conf"), "ACCOUNT_EMAIL=admin@example.com\n")
	writeFileT(t, filepath.Join(acme, "ca", "acme-v02.api.letsencrypt.org", "ca.conf"), "CA\n")
	writeFileT(t, filepath.Join(acme, "example.com", "example.com.conf"), "Le_Webroot='/var/www/acme'\n")
	withBackupDirs(t, nginx, acme)

	_, names := buildZipT(t, true, true)

	want := []string{
		".env",
		"acme/account.conf",
		"acme/ca/acme-v02.api.letsencrypt.org/ca.conf",
		"acme/example.com/example.com.conf",
		"dump.sql",
		"nginx/conf.d/3xui-hub.conf",
		"nginx/conf.d/other.conf",
		"nginx/nginx.conf",
		"nginx/ssl/example.com.key",
		"nginx/ssl/example.com.pem",
	}
	if strings.Join(names, "\n") != strings.Join(want, "\n") {
		t.Fatalf("zip 条目不符\n got: %v\nwant: %v", names, want)
	}
}

func TestOSBackupZip_Build_SwitchesOff(t *testing.T) {
	root := t.TempDir()
	nginx := filepath.Join(root, "etc", "nginx")
	acme := filepath.Join(root, "root", ".acme.sh")
	writeFileT(t, filepath.Join(nginx, "nginx.conf"), "user nginx;\n")
	writeFileT(t, filepath.Join(acme, "account.conf"), "ACCOUNT_EMAIL=admin@example.com\n")
	withBackupDirs(t, nginx, acme)

	_, names := buildZipT(t, false, false)

	want := []string{".env", "dump.sql"}
	if strings.Join(names, "\n") != strings.Join(want, "\n") {
		t.Fatalf("开关关闭时不应带宿主机目录\n got: %v\nwant: %v", names, want)
	}
	if hasPrefix(names, "nginx/") || hasPrefix(names, "acme/") {
		t.Fatal("开关关闭时 zip 里出现了 nginx/ 或 acme/ 条目")
	}
}

// 只开一个开关时，另一个目录即使存在也不能被打进去。
func TestOSBackupZip_Build_OnlyOneSwitch(t *testing.T) {
	root := t.TempDir()
	nginx := filepath.Join(root, "etc", "nginx")
	acme := filepath.Join(root, "root", ".acme.sh")
	writeFileT(t, filepath.Join(nginx, "nginx.conf"), "user nginx;\n")
	writeFileT(t, filepath.Join(acme, "account.conf"), "ACCOUNT_EMAIL=admin@example.com\n")
	withBackupDirs(t, nginx, acme)

	_, names := buildZipT(t, true, false)
	if !hasPrefix(names, "nginx/") {
		t.Fatalf("includeNginx=true 时缺少 nginx/ 条目: %v", names)
	}
	if hasPrefix(names, "acme/") {
		t.Fatalf("includeAcme=false 时不应出现 acme/ 条目: %v", names)
	}

	_, names = buildZipT(t, false, true)
	if !hasPrefix(names, "acme/") {
		t.Fatalf("includeAcme=true 时缺少 acme/ 条目: %v", names)
	}
	if hasPrefix(names, "nginx/") {
		t.Fatalf("includeNginx=false 时不应出现 nginx/ 条目: %v", names)
	}
}

// 路径不存在 → 跳过、不报错（非标准部署没有 /etc/nginx、/root/.acme.sh 也要能导出）。
func TestOSBackupZip_Build_MissingDirsSkipped(t *testing.T) {
	root := t.TempDir()
	withBackupDirs(t,
		filepath.Join(root, "no-such-nginx"),
		filepath.Join(root, "no-such-acme"),
	)

	_, names := buildZipT(t, true, true)
	want := []string{".env", "dump.sql"}
	if strings.Join(names, "\n") != strings.Join(want, "\n") {
		t.Fatalf("路径不存在时应只有 dump.sql/.env\n got: %v\nwant: %v", names, want)
	}
}

// nginx 目录存在但 conf.d / ssl 缺失：只打存在的 nginx.conf，不报错。
func TestOSBackupZip_Build_PartialNginxTree(t *testing.T) {
	root := t.TempDir()
	nginx := filepath.Join(root, "etc", "nginx")
	writeFileT(t, filepath.Join(nginx, "nginx.conf"), "user nginx;\n")
	withBackupDirs(t, nginx, filepath.Join(root, "no-such-acme"))

	_, names := buildZipT(t, true, true)
	want := []string{".env", "dump.sql", "nginx/nginx.conf"}
	if strings.Join(names, "\n") != strings.Join(want, "\n") {
		t.Fatalf("conf.d/ssl 缺失时应只打 nginx.conf\n got: %v\nwant: %v", names, want)
	}
}

// 导入侧保持原样：带 nginx/acme 的 zip 里，ExtractSQL 仍只认 dump.sql 与 .env。
func TestOSBackupZip_ExtractSQL_IgnoresHostDirs(t *testing.T) {
	root := t.TempDir()
	nginx := filepath.Join(root, "etc", "nginx")
	acme := filepath.Join(root, "root", ".acme.sh")
	writeFileT(t, filepath.Join(nginx, "nginx.conf"), "user nginx;\n")
	writeFileT(t, filepath.Join(acme, "account.conf"), "ACCOUNT_EMAIL=admin@example.com\n")
	withBackupDirs(t, nginx, acme)

	zipPath, _ := buildZipT(t, true, true)
	dest := filepath.Join(t.TempDir(), "out.sql")
	env, hasEnv, err := NewOSBackupZip().ExtractSQL(zipPath, dest)
	if err != nil {
		t.Fatalf("ExtractSQL 失败: %v", err)
	}
	if !hasEnv || env != "APP_KEY=base64:test\n" {
		t.Fatalf(".env 提取不符: hasEnv=%v env=%q", hasEnv, env)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("读解出的 SQL 失败: %v", err)
	}
	if string(got) != "-- dump\n" {
		t.Fatalf("dump.sql 内容不符: %q", string(got))
	}
}

// 备份 zip 里是整库 dump + .env（APP_KEY / 数据库密码）+ acme 证书私钥，
// 成品文件必须是 0600：同机其它账号（低权服务、被入侵的进程）不可读。
func TestOSBackupZip_Build_FilePerm0600(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 的 FileMode.Perm 不反映 ACL，权限断言只在 Linux 有意义")
	}
	zipPath, _ := buildZipT(t, false, false)
	st, err := os.Stat(zipPath)
	if err != nil {
		t.Fatalf("stat 备份 zip 失败: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("备份 zip 权限 = %o，期望 600（含 .env 与 acme 私钥，不能让同机其它用户读）", perm)
	}
}

// 备份临时目录里会落 dump.sql / 上传的 SQL / .env 临时副本，目录必须 0700；
// 老部署遗留的 0755 目录也要在下次 TmpDir 时被收紧（MkdirAll 不会改已存在目录）。
func TestOSBackupFiles_TmpDirPerm0700(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 的 FileMode.Perm 不反映 ACL，权限断言只在 Linux 有意义")
	}

	dir := filepath.Join(t.TempDir(), "controlhub-backup")
	// 预建一个 0755 目录，模拟历史版本留下的宽权限目录
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("预建目录失败: %v", err)
	}

	s := &OSBackupFiles{tmpDir: dir}
	got, err := s.TmpDir()
	if err != nil {
		t.Fatalf("TmpDir 失败: %v", err)
	}
	st, err := os.Stat(got)
	if err != nil {
		t.Fatalf("stat 备份临时目录失败: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o700 {
		t.Fatalf("备份临时目录权限 = %o，期望 700（目录里有整库 dump / .env 临时文件）", perm)
	}
}

// WriteFile 用于落 dump 记录 / 上传的 SQL / .env，成品文件固定 0600。
func TestOSBackupFiles_WriteFilePerm0600(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 的 FileMode.Perm 不反映 ACL，权限断言只在 Linux 有意义")
	}

	path := filepath.Join(t.TempDir(), "dump.sql")
	s := &OSBackupFiles{}
	if err := s.WriteFile(path, []byte("-- dump\n")); err != nil {
		t.Fatalf("WriteFile 失败: %v", err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat 备份文件失败: %v", err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Fatalf("备份文件权限 = %o，期望 600（含数据库 dump / 凭据）", perm)
	}
}
