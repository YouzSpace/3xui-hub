package httpx

// Cap 校验测试：用 httptest 起一个假的 Cap 服务，验证请求形状和失败策略。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCapVerifyAccepted(t *testing.T) {
	var gotPath, gotToken string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotToken = body["token"]
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	defer srv.Close()

	ok, reason := VerifyCap(srv.URL+"/cap", "cap-token-abc")
	if !ok {
		t.Fatalf("应该通过，实际被拒: %s", reason)
	}
	if gotPath != "/cap/siteverify" {
		t.Fatalf("请求路径不对: %s", gotPath)
	}
	if gotToken != "cap-token-abc" {
		t.Fatalf("token 没传对: %q", gotToken)
	}
}

func TestCapVerifyRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"success":false}`))
	}))
	defer srv.Close()

	if ok, _ := VerifyCap(srv.URL, "bad-token"); ok {
		t.Fatal("服务端说 success=false 时不该放行")
	}
}

func TestCapFailurePolicies(t *testing.T) {
	// 服务 5xx / 网络不通 → 放行（不能把登录注册整条链路拖死）
	srv5xx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv5xx.Close()
	if ok, reason := VerifyCap(srv5xx.URL, "t"); !ok {
		t.Fatalf("5xx 应放行，实际被拒: %s", reason)
	}

	// 服务直接关掉 → 放行
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	if ok, reason := VerifyCap(deadURL, "t"); !ok {
		t.Fatalf("服务不可达应放行，实际被拒: %s", reason)
	}

	// token 空 → 拒
	if ok, _ := VerifyCap("http://127.0.0.1:1/cap", ""); ok {
		t.Fatal("token 空时不该放行")
	}

	// 没配 endpoint → 放行（功能未启用）
	if ok, _ := VerifyCap("", "t"); !ok {
		t.Fatal("没配 endpoint 时应放行")
	}
}
