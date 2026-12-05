package domainops

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestWebRootPresentWritesFile(t *testing.T) {
	root := t.TempDir()
	p := NewWebRootProvider(root)
	const token = "abcDEF123-_token"
	const keyAuth = "keyAuth.value-xyz"

	if err := p.Present("example.com", token, keyAuth); err != nil {
		t.Fatalf("Present: %v", err)
	}
	file := filepath.Join(root, ".well-known", "acme-challenge", token)

	got, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("挑战文件未写入: %v", err)
	}
	if string(got) != keyAuth {
		t.Errorf("内容 = %q, want %q", got, keyAuth)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if perm := st.Mode().Perm(); perm != 0o644 {
			t.Errorf("权限 = %o, want 644", perm)
		}
	}
}

func TestWebRootCleanUpRemovesFile(t *testing.T) {
	root := t.TempDir()
	p := NewWebRootProvider(root)
	const token = "t0ken"
	if err := p.Present("example.com", token, "auth"); err != nil {
		t.Fatalf("Present: %v", err)
	}
	if err := p.CleanUp("example.com", token, "auth"); err != nil {
		t.Fatalf("CleanUp: %v", err)
	}
	file := filepath.Join(root, ".well-known", "acme-challenge", token)
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("挑战文件应被删除，stat err=%v", err)
	}
	// 再删一次：幂等，不报错。
	if err := p.CleanUp("example.com", token, "auth"); err != nil {
		t.Errorf("重复 CleanUp 应幂等: %v", err)
	}
}

func TestWebRootRejectsPathTraversalToken(t *testing.T) {
	p := NewWebRootProvider(t.TempDir())
	for _, tok := range []string{"", "../escape", "a/b", "a b", "a;b"} {
		if err := p.Present("example.com", tok, "x"); err == nil {
			t.Errorf("token %q 应被拒绝", tok)
		}
	}
}

func TestWebRootDefault(t *testing.T) {
	if got := NewWebRootProvider("").WebRoot; got != DefaultWebRoot {
		t.Errorf("空 webroot 应回落 %s，got %s", DefaultWebRoot, got)
	}
}
