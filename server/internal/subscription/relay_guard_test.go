package subscription

// PanelGuard（8080 入口门禁）单测：只看两态状态码与正文，不连数据库。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// servePanelGuard 挂一个「门禁 + 业务 handler」的最小引擎并请求一次。
func servePanelGuard(t *testing.T, settings *RelaySettings) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/api/sub/:token", PanelGuard(settings), func(c *gin.Context) {
		c.String(http.StatusOK, "SUB-OK")
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/sub/tok", nil))
	return w
}

func TestPanelGuardAllowsWhenEnabled(t *testing.T) {
	w := servePanelGuard(t, newStaticRelaySettings(t, map[string]string{relayCfgPanel: "1"}))
	if w.Code != http.StatusOK {
		t.Fatalf("sub_panel_enabled=1 应放行（200），实际 %d body=%q", w.Code, w.Body.String())
	}
	if w.Body.String() != "SUB-OK" {
		t.Fatalf("放行后应执行订阅 handler，实际正文 %q", w.Body.String())
	}
}

func TestPanelGuardAllowsWhenKeyMissing(t *testing.T) {
	// 缺键 = 默认开启：老用户升级后 /api/sub/ 行为必须不变。
	w := servePanelGuard(t, newStaticRelaySettings(t, map[string]string{}))
	if w.Code != http.StatusOK || w.Body.String() != "SUB-OK" {
		t.Fatalf("缺省应放行（200 + SUB-OK），实际 %d body=%q", w.Code, w.Body.String())
	}
}

func TestPanelGuardAllowsWithNilSettings(t *testing.T) {
	w := servePanelGuard(t, nil)
	if w.Code != http.StatusOK || w.Body.String() != "SUB-OK" {
		t.Fatalf("settings 为 nil 时应放行，实际 %d body=%q", w.Code, w.Body.String())
	}
}

func TestPanelGuardBlocksWhenDisabled(t *testing.T) {
	w := servePanelGuard(t, newStaticRelaySettings(t, map[string]string{relayCfgPanel: "0"}))
	if w.Code != http.StatusForbidden {
		t.Fatalf("sub_panel_enabled=0 应 403，实际 %d", w.Code)
	}
	const want = "[403] panel subscription disabled"
	if got := w.Body.String(); got != want {
		t.Fatalf("403 正文必须精确为 %q，实际 %q", want, got)
	}
	if got := w.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/plain") {
		t.Fatalf("403 Content-Type 应为 text/plain，实际 %q", got)
	}
	// Abort 之后业务 handler 不能执行。
	if strings.Contains(w.Body.String(), "SUB-OK") {
		t.Fatal("门禁拒绝后不得继续执行订阅 handler")
	}
}
