package main

// hash-password 子命令的口径测试：安装器用它生成初始管理员随机口令，
// 生成的哈希必须能被登录接口的 bcrypt 校验通过。

import (
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestHashPasswordRoundTrip(t *testing.T) {
	hash, err := hashPassword("testpass123")
	if err != nil {
		t.Fatalf("生成哈希失败: %v", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte("testpass123")); err != nil {
		t.Fatalf("正确密码校验失败: %v", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte("wrong-pass")); err == nil {
		t.Fatal("错误密码不应通过校验")
	}
}
