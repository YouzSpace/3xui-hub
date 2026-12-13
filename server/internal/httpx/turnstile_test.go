package httpx

// Turnstile 校验的单元测试。用 httptest 顶掉真实的 CF 端点，
// 覆盖「通过 / 明确拒绝 / 空 token / CF 挂了」四种分支 —— 失败策略是这里的核心契约。

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// withVerifyServer 把 TurnstileVerifyURL 指向本地假服务，测试结束还原。
func withVerifyServer(t *testing.T, status int, body string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("解析表单失败: %v", err)
		}
		if r.Form.Get("secret") == "" {
			t.Errorf("secret 没有传")
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	old := TurnstileVerifyURL
	TurnstileVerifyURL = srv.URL
	t.Cleanup(func() {
		TurnstileVerifyURL = old
		srv.Close()
	})
}

func TestVerifyTurnstile_NotConfigured(t *testing.T) {
	// 没配 secret：功能未启用，必须放行，否则老部署会被挡在门外
	if ok, _ := VerifyTurnstile("", "any-token", "1.2.3.4"); !ok {
		t.Fatal("未配置 secret 时应放行")
	}
}

func TestVerifyTurnstile_EmptyToken(t *testing.T) {
	// 配了 secret 但没带 token：说明前端没渲染 widget 或者被人绕了，必须拒
	if ok, reason := VerifyTurnstile("some-secret", "  ", "1.2.3.4"); ok {
		t.Fatal("token 为空时应拒绝")
	} else if reason != "empty-token" {
		t.Fatalf("reason 期望 empty-token，实际 %q", reason)
	}
}

func TestVerifyTurnstile_Success(t *testing.T) {
	withVerifyServer(t, 200, `{"success":true,"error-codes":[]}`)
	if ok, reason := VerifyTurnstile("secret", "good-token", "1.2.3.4"); !ok {
		t.Fatalf("CF 返回 success 应放行，reason=%q", reason)
	}
}

func TestVerifyTurnstile_Rejected(t *testing.T) {
	withVerifyServer(t, 200, `{"success":false,"error-codes":["invalid-input-response"]}`)
	ok, reason := VerifyTurnstile("secret", "bad-token", "1.2.3.4")
	if ok {
		t.Fatal("CF 返回 success=false 应拒绝")
	}
	if reason != "invalid-input-response" {
		t.Fatalf("reason 期望带错误码，实际 %q", reason)
	}
}

func TestVerifyTurnstile_DuplicateToken(t *testing.T) {
	// token 是一次性的，重放要能识别出来（给日志一个明确原因）
	withVerifyServer(t, 200, `{"success":false,"error-codes":["timeout-or-duplicate"]}`)
	if ok, reason := VerifyTurnstile("secret", "used-token", "1.2.3.4"); ok {
		t.Fatal("重放 token 应拒绝")
	} else if reason != "timeout-or-duplicate" {
		t.Fatalf("reason 期望 timeout-or-duplicate，实际 %q", reason)
	}
}

func TestVerifyTurnstile_ServerErrorFailsClosed(t *testing.T) {
	// 默认 fail-closed：CF 5xx 时拒绝，否则打挂 CF 就能绕过人机验证
	withVerifyServer(t, 502, `bad gateway`)
	if ok, reason := VerifyTurnstile("secret", "token", "1.2.3.4"); ok {
		t.Fatalf("CF 5xx 默认应拒绝，reason=%q", reason)
	}
}

func TestVerifyTurnstile_UnreachableFailsClosed(t *testing.T) {
	old := TurnstileVerifyURL
	// 指向一个必然连不上的地址
	TurnstileVerifyURL = "http://127.0.0.1:1/turnstile"
	t.Cleanup(func() { TurnstileVerifyURL = old })

	if ok, reason := VerifyTurnstile("secret", "token", "1.2.3.4"); ok {
		t.Fatalf("CF 不可达默认应拒绝，reason=%q", reason)
	}
}

func TestVerifyTurnstile_FailOpenOptIn(t *testing.T) {
	// 显式开启 CAPTCHA_FAIL_OPEN=1 才恢复放行
	t.Setenv("CAPTCHA_FAIL_OPEN", "1")
	withVerifyServer(t, 502, `bad gateway`)
	if ok, reason := VerifyTurnstile("secret", "token", "1.2.3.4"); !ok {
		t.Fatalf("CAPTCHA_FAIL_OPEN=1 时 CF 5xx 应放行，reason=%q", reason)
	}
	old := TurnstileVerifyURL
	TurnstileVerifyURL = "http://127.0.0.1:1/turnstile"
	t.Cleanup(func() { TurnstileVerifyURL = old })
	if ok, reason := VerifyTurnstile("secret", "token", "1.2.3.4"); !ok {
		t.Fatalf("CAPTCHA_FAIL_OPEN=1 时 CF 不可达应放行，reason=%q", reason)
	}
}

func TestConfigBool(t *testing.T) {
	// 后台表单可能存成任意一种写法，历史数据三种都出现过
	for _, v := range []string{"1", "true", "TRUE", "on", "yes", " true "} {
		if !ConfigBool(v) {
			t.Errorf("ConfigBool(%q) 应为 true", v)
		}
	}
	for _, v := range []string{"", "0", "false", "off", "no", "2"} {
		if ConfigBool(v) {
			t.Errorf("ConfigBool(%q) 应为 false", v)
		}
	}
}
