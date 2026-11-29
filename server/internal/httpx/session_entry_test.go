package httpx

import (
	"testing"
	"time"
)

// 安全审计 6.5：会话必须记住「谁在哪台设备登录」，否则 token 被盗后无法察觉。
func TestSessionStoreKeepsIdentity(t *testing.T) {
	s := NewSessionStore()
	now := time.Now()

	s.Set("sid-abc", SessionEntry{
		AdminID:   7,
		IP:        "203.0.113.9",
		UA:        "Mozilla/5.0 (Edge/157)",
		CreatedAt: now,
		LastSeen:  now,
	})

	e, ok := s.Get("sid-abc")
	if !ok {
		t.Fatal("刚写入的会话读不到")
	}
	if e.AdminID != 7 {
		t.Fatalf("AdminID=%d，期望 7", e.AdminID)
	}
	if e.IP != "203.0.113.9" || e.UA != "Mozilla/5.0 (Edge/157)" {
		t.Fatalf("IP/UA 没记住: ip=%q ua=%q", e.IP, e.UA)
	}
	if !e.CreatedAt.Equal(now) {
		t.Fatalf("CreatedAt 不对: %v", e.CreatedAt)
	}

	// Touch 只改 LastSeen，其它字段不能被动
	later := now.Add(5 * time.Minute)
	s.Touch("sid-abc", later)
	e2, _ := s.Get("sid-abc")
	if !e2.LastSeen.Equal(later) {
		t.Fatalf("LastSeen 没更新: %v", e2.LastSeen)
	}
	if e2.IP != e.IP || e2.UA != e.UA || e2.AdminID != e.AdminID {
		t.Fatal("Touch 不该改动身份字段")
	}
	if !e2.CreatedAt.Equal(e.CreatedAt) {
		t.Fatal("Touch 不该改动 CreatedAt")
	}

	if s.Len() != 1 {
		t.Fatalf("Len=%d，期望 1", s.Len())
	}
	s.Del("sid-abc")
	if _, ok := s.Get("sid-abc"); ok {
		t.Fatal("Del 后还能读到")
	}
	if s.Len() != 0 {
		t.Fatalf("Del 后 Len=%d，期望 0", s.Len())
	}
}

// 日志里只允许出现 session id 的前 8 位（完整 id 就是凭据）。
func TestShortSessionIDNeverLeaksFullID(t *testing.T) {
	full := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	got := shortSessionID(full)
	if got == full {
		t.Fatal("日志里不能出现完整 session id")
	}
	if len(got) > 10 {
		t.Fatalf("截断后仍然太长: %q", got)
	}
	if got[:8] != full[:8] {
		t.Fatalf("前 8 位必须保留用于关联: %q", got)
	}
	// 短 id（异常数据）不能 panic
	if shortSessionID("abc") != "abc" {
		t.Fatal("短 id 应原样返回")
	}
}
