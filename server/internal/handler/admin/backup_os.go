package admin

// backup_os.go 是 BackupTools / BackupZip / BackupFileStore 的生产实现。
// 对齐 PHP 的 mysqldump / mysql / ZipArchive / File::* 调用。

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// 备份产物的文件/目录权限。dump、zip、上传的 SQL、.env 里是整库数据与凭据
// （APP_KEY、数据库密码、证书私钥），只允许运行面板的身份访问；临时目录必须
// 0700，否则同机任意用户都能读走目录里的备份文件。
const (
	backupDirPerm  os.FileMode = 0o700
	backupFilePerm os.FileMode = 0o600
)

// ---- BackupTools：mysqldump / mysql ----

// OSBackupTools 用宿主机 CLI 工具做数据库导出/导入。
type OSBackupTools struct{}

// NewOSBackupTools 构造生产实现。
func NewOSBackupTools() *OSBackupTools { return &OSBackupTools{} }

// ExportDump 跑 mysqldump 把整库 dump 到 destPath。
func (t *OSBackupTools) ExportDump(ctx context.Context, cfg BackupDBConfig, destPath string) error {
	cmd := exec.CommandContext(ctx, "mysqldump",
		"-h", cfg.Host, "-P", cfg.Port,
		"-u", cfg.Username,
		"--single-transaction", "--routines", "--triggers",
		cfg.Database,
	)
	if cfg.Password != "" {
		cmd.Env = append(os.Environ(), "MYSQL_PWD="+cfg.Password)
	}
	f, err := os.OpenFile(destPath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, backupFilePerm)
	if err != nil {
		return fmt.Errorf("创建 dump 文件失败: %w", err)
	}
	defer f.Close()
	cmd.Stdout = f
	cmd.Stderr = nil
	return cmd.Run()
}

// ImportSQL 把 sqlPath 灌进 cfg.Database。
func (t *OSBackupTools) ImportSQL(ctx context.Context, cfg BackupDBConfig, sqlPath string) error {
	cmd := exec.CommandContext(ctx, "mysql",
		"-h", cfg.Host, "-P", cfg.Port,
		"-u", cfg.Username,
		cfg.Database,
	)
	if cfg.Password != "" {
		cmd.Env = append(os.Environ(), "MYSQL_PWD="+cfg.Password)
	}
	f, err := os.Open(sqlPath)
	if err != nil {
		return fmt.Errorf("打开 SQL 文件失败: %w", err)
	}
	defer f.Close()
	cmd.Stdin = f
	cmd.Stderr = nil
	return cmd.Run()
}

// CreateDatabase 创建临时库（merge 模式用）。
func (t *OSBackupTools) CreateDatabase(ctx context.Context, cfg BackupDBConfig, name string) error {
	cmd := exec.CommandContext(ctx, "mysql",
		"-h", cfg.Host, "-P", cfg.Port,
		"-u", cfg.Username,
		"-e", fmt.Sprintf("CREATE DATABASE IF NOT EXISTS `%s`", name),
	)
	if cfg.Password != "" {
		cmd.Env = append(os.Environ(), "MYSQL_PWD="+cfg.Password)
	}
	return cmd.Run()
}

// DropDatabase 删除临时库。
func (t *OSBackupTools) DropDatabase(ctx context.Context, cfg BackupDBConfig, name string) error {
	cmd := exec.CommandContext(ctx, "mysql",
		"-h", cfg.Host, "-P", cfg.Port,
		"-u", cfg.Username,
		"-e", fmt.Sprintf("DROP DATABASE IF EXISTS `%s`", name),
	)
	if cfg.Password != "" {
		cmd.Env = append(os.Environ(), "MYSQL_PWD="+cfg.Password)
	}
	return cmd.Run()
}

// ---- BackupZip：archive/zip ----

// OSBackupZip 用 Go 标准库做 zip 打包/解包。
type OSBackupZip struct{}

// NewOSBackupZip 构造生产实现。
func NewOSBackupZip() *OSBackupZip { return &OSBackupZip{} }

// backupNginxDir / backupAcmeDir 是整机迁移时要带走的宿主机目录（生产默认即线上路径，
// 变量形式只为了测试能指到临时目录）。
var (
	backupNginxDir = "/etc/nginx"
	backupAcmeDir  = "/root/.acme.sh"
)

// Build 打包 dump.sql + 可选 .env + 可选 nginx / acme.sh 目录。
//
// includeNginx：nginx/conf.d/*.conf、nginx/nginx.conf、nginx/ssl/（递归）
// includeAcme： acme/（/root/.acme.sh 递归，含账户与续期 conf）
// 路径不存在时跳过、不报错（非标准部署没有这些目录也要能导出）。
func (z *OSBackupZip) Build(dumpPath, zipPath, envContents string, includeNginx, includeAcme bool) error {
	out, err := os.OpenFile(zipPath, os.O_RDWR|os.O_CREATE|os.O_TRUNC, backupFilePerm)
	if err != nil {
		return err
	}
	defer out.Close()

	w := zip.NewWriter(out)
	defer w.Close()

	// dump.sql
	dumpFile, err := os.Open(dumpPath)
	if err != nil {
		return err
	}
	defer dumpFile.Close()

	dumpEntry, err := w.Create("dump.sql")
	if err != nil {
		return err
	}
	if _, err := io.Copy(dumpEntry, dumpFile); err != nil {
		return err
	}

	// .env（可选）
	if envContents != "" {
		envEntry, err := w.Create(".env")
		if err != nil {
			return err
		}
		if _, err := envEntry.Write([]byte(envContents)); err != nil {
			return err
		}
	}

	if includeNginx {
		// nginx.conf 单文件 + conf.d/*.conf（只要 .conf）+ ssl/ 整棵目录
		if err := addDirToZip(w, backupNginxDir, "nginx",
			filepath.Join(backupNginxDir, "nginx.conf"),
			filepath.Join(backupNginxDir, "ssl"),
		); err != nil {
			return err
		}
		if err := addConfDirToZip(w, filepath.Join(backupNginxDir, "conf.d"), "nginx"); err != nil {
			return err
		}
	}
	if includeAcme {
		if err := addDirToZip(w, backupAcmeDir, "acme"); err != nil {
			return err
		}
	}
	return nil
}

// addDirToZip 把 baseDir 下的指定子路径递归写进 zip，zip 内以 zipPrefix 为前缀。
// 每个 paths 元素可以是文件或目录；不存在就跳过。软链按符号链接本身跳过（不跟随，
// 避免把指向整盘根目录的链接拖进备份）。
func addDirToZip(w *zip.Writer, baseDir, zipPrefix string, paths ...string) error {
	if len(paths) == 0 {
		paths = []string{baseDir}
	}
	for _, p := range paths {
		info, err := os.Lstat(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("读取 %s 失败: %w", p, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			continue // 不跟随软链（避免把链接指向的任意路径拖进备份）
		}
		if !info.IsDir() {
			if err := addFileToZip(w, p, baseDir, zipPrefix); err != nil {
				return err
			}
			continue
		}
		err = filepath.WalkDir(p, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				// 目录里个别文件读不动（权限）不该让整份备份失败，跳过即可
				if os.IsNotExist(walkErr) || os.IsPermission(walkErr) {
					return nil
				}
				return walkErr
			}
			if d.IsDir() || d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			return addFileToZip(w, path, baseDir, zipPrefix)
		})
		if err != nil {
			return fmt.Errorf("打包 %s 失败: %w", p, err)
		}
	}
	return nil
}

// addConfDirToZip 打包 nginx conf.d 目录下的 *.conf（需求口径：只带 .conf，
// 不带目录里可能存在的备份/临时文件）。目录不存在就跳过。
func addConfDirToZip(w *zip.Writer, dir, zipPrefix string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("读取 %s 失败: %w", dir, err)
	}
	if !info.IsDir() {
		return nil
	}
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if os.IsNotExist(walkErr) || os.IsPermission(walkErr) {
				return nil
			}
			return walkErr
		}
		if d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".conf") {
			return nil
		}
		return addFileToZip(w, path, filepath.Dir(dir), zipPrefix)
	})
}

// addFileToZip 写入单个文件（zip 内路径 = zipPrefix/相对 baseDir 的路径，统一用 /）。
func addFileToZip(w *zip.Writer, path, baseDir, zipPrefix string) error {
	rel, err := filepath.Rel(baseDir, path)
	if err != nil {
		return fmt.Errorf("计算 %s 的相对路径失败: %w", path, err)
	}
	name := zipPrefix + "/" + filepath.ToSlash(rel)
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) || os.IsPermission(err) {
			return nil // 打包过程中文件被删/无权限：跳过
		}
		return fmt.Errorf("打开 %s 失败: %w", path, err)
	}
	defer f.Close()
	entry, err := w.Create(name)
	if err != nil {
		return fmt.Errorf("写入 zip 条目 %s 失败: %w", name, err)
	}
	if _, err := io.Copy(entry, f); err != nil {
		return fmt.Errorf("复制 %s 到 zip 失败: %w", path, err)
	}
	return nil
}

// ExtractSQL 解出 dump.sql 到 destSQL；返回 .env 原文。
func (z *OSBackupZip) ExtractSQL(zipPath, destSQL string) (string, bool, error) {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", false, err
	}
	defer r.Close()

	var envContents string
	hasEnv := false

	for _, f := range r.File {
		switch f.Name {
		case "dump.sql":
			rc, err := f.Open()
			if err != nil {
				return "", false, err
			}
			out, err := os.OpenFile(destSQL, os.O_RDWR|os.O_CREATE|os.O_TRUNC, backupFilePerm)
			if err != nil {
				rc.Close()
				return "", false, err
			}
			_, err = io.Copy(out, rc)
			out.Close()
			rc.Close()
			if err != nil {
				return "", false, err
			}
		case ".env":
			rc, err := f.Open()
			if err != nil {
				return "", false, err
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return "", false, err
			}
			envContents = string(data)
			hasEnv = true
		}
	}
	return envContents, hasEnv, nil
}

// HasEnv 判断 zip 里有没有 .env。
func (z *OSBackupZip) HasEnv(zipPath string) bool {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return false
	}
	defer r.Close()
	for _, f := range r.File {
		if f.Name == ".env" {
			return true
		}
	}
	return false
}

// ReadEnv 读 zip 里 .env 原文。
func (z *OSBackupZip) ReadEnv(zipPath string) (string, bool, error) {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", false, err
	}
	defer r.Close()
	for _, f := range r.File {
		if f.Name == ".env" {
			rc, err := f.Open()
			if err != nil {
				return "", false, err
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return "", false, err
			}
			return string(data), true, nil
		}
	}
	return "", false, nil
}

// ---- BackupFileStore：磁盘操作 ----

// OSBackupFiles 是生产文件操作实现。
type OSBackupFiles struct {
	tmpDir string
}

// NewOSBackupFiles 构造生产实现（默认用系统临时目录下的 controlhub-backup）。
func NewOSBackupFiles() *OSBackupFiles {
	return &OSBackupFiles{tmpDir: filepath.Join(os.TempDir(), "controlhub-backup")}
}

// TmpDir 返回（并创建）备份临时目录。
//
// MkdirAll 不会收紧已存在目录的权限，所以建完再 Chmod 一次：老部署里遗留的
// 0755 目录（含 dump/.env 临时文件）也要一并收敛到 0700。
func (s *OSBackupFiles) TmpDir() (string, error) {
	if err := os.MkdirAll(s.tmpDir, backupDirPerm); err != nil {
		return "", fmt.Errorf("创建备份临时目录失败: %w", err)
	}
	if err := os.Chmod(s.tmpDir, backupDirPerm); err != nil {
		return "", fmt.Errorf("收紧备份临时目录权限失败: %w", err)
	}
	return s.tmpDir, nil
}

// WriteFile 写文件（dump/.env/上传的 SQL 等，含凭据，固定 0600）。
func (s *OSBackupFiles) WriteFile(path string, data []byte) error {
	return os.WriteFile(path, data, backupFilePerm)
}

// ReadFile 读文件。
func (s *OSBackupFiles) ReadFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

// Remove 删除文件。
func (s *OSBackupFiles) Remove(path string) error {
	return os.Remove(path)
}

// Exists 判断文件是否存在。
func (s *OSBackupFiles) Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Size 返回文件大小。
func (s *OSBackupFiles) Size(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// SHA256 计算文件哈希。
func (s *OSBackupFiles) SHA256(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// CopyFile 复制文件。
func (s *OSBackupFiles) CopyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_RDWR|os.O_CREATE|os.O_TRUNC, backupFilePerm)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}
