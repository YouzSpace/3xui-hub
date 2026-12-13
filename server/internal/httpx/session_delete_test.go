package httpx

// 管理员会话批量吊销：改密/改用户名/2FA 后踢掉其它设备；logout-all 全部踢掉。

import "testing"

func TestSessionStoreDeleteByAdmin(t *testing.T) {
	s := NewSessionStore()
	s.Set("a", SessionEntry{AdminID: 1})
	s.Set("b", SessionEntry{AdminID: 1})
	s.Set("c", SessionEntry{AdminID: 2})

	if n := s.DeleteByAdmin(1, "a"); n != 1 {
		t.Fatalf("保留当前会话时应删除 1 条，实际 %d", n)
	}
	if _, ok := s.Get("a"); !ok {
		t.Fatal("当前会话不应被删除")
	}
	if _, ok := s.Get("b"); ok {
		t.Fatal("同一管理员的其它会话应被删除")
	}
	if _, ok := s.Get("c"); !ok {
		t.Fatal("其它管理员的会话不应被删除")
	}

	if n := s.DeleteByAdmin(1, ""); n != 1 {
		t.Fatalf("全部吊销时应删除 1 条，实际 %d", n)
	}
	if _, ok := s.Get("a"); ok {
		t.Fatal("logout-all 应删除当前会话")
	}
}
