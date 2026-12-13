package admin

// 第三方订阅的 SSRF 防护测试：写库前拒绝内网 URL；拉取前兜底再校验一次。

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// thirdPartySSRFStore 只实现本用例触达的方法；其余 NodeStore 方法不会调用。
type thirdPartySSRFStore struct {
	NodeStore
	sub         *ThirdPartySubRecord
	createCalls int
	saveCalls   int
	savedLinks  []string
	savedErr    string
}

func (s *thirdPartySSRFStore) ThirdPartySubByID(ctx context.Context, id uint64) (*ThirdPartySubRecord, error) {
	return s.sub, nil
}

func (s *thirdPartySSRFStore) CreateThirdPartySub(ctx context.Context, in ThirdPartySubInput) (*ThirdPartySubRecord, error) {
	s.createCalls++
	return &ThirdPartySubRecord{ID: 1, Name: in.Name, URL: in.URL, Enabled: in.Enabled}, nil
}

func (s *thirdPartySSRFStore) SaveThirdPartyFetch(ctx context.Context, id uint64, links []string, errMsg string) error {
	s.saveCalls++
	s.savedLinks = links
	s.savedErr = errMsg
	return nil
}

func newThirdPartySSRFDomain(store NodeStore) *NodeDomain {
	return &NodeDomain{
		store:  store,
		ops:    NewRealNodeOps(NodeConfig{}, nil, nil),
		logger: log.New(io.Discard, "", 0),
		now:    time.Now,
	}
}

func newThirdPartySSRFContext(t *testing.T, method, body string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(method, "/admin-api/nodes/third-party", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	return c, rec
}

// responseMsg 解出统一信封里的 msg（phpEncode 会把中文转成 \uXXXX）。
func responseMsg(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var env struct {
		Msg string `json:"msg"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是合法 JSON: %v (%s)", err, rec.Body.String())
	}
	return env.Msg
}

func TestThirdPartyStoreRejectsPrivateURL(t *testing.T) {
	store := &thirdPartySSRFStore{}
	d := newThirdPartySSRFDomain(store)
	c, rec := newThirdPartySSRFContext(t, http.MethodPost,
		`{"name":"evil","url":"http://127.0.0.1:2375/containers/json","enabled":true}`)

	d.thirdPartyStore(c)

	if store.createCalls != 0 {
		t.Fatalf("内网 URL 不应进入写库，实际 CreateThirdPartySub 调用了 %d 次", store.createCalls)
	}
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("HTTP 状态 = %d，期望 500", rec.Code)
	}
	if msg := responseMsg(t, rec); !strings.Contains(msg, "内网") {
		t.Fatalf("错误文案应说明内网地址，实际: %s", msg)
	}
}

func TestThirdPartyUpdateRejectsPrivateURL(t *testing.T) {
	store := &thirdPartySSRFStore{sub: &ThirdPartySubRecord{ID: 1, Name: "old", URL: "https://example.com/sub"}}
	d := newThirdPartySSRFDomain(store)
	c, rec := newThirdPartySSRFContext(t, http.MethodPut, `{"url":"http://192.168.1.10/sub"}`)
	c.Params = gin.Params{{Key: "sub", Value: "1"}}

	d.thirdPartyUpdate(c)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("HTTP 状态 = %d，期望 500", rec.Code)
	}
	if msg := responseMsg(t, rec); !strings.Contains(msg, "内网") {
		t.Fatalf("错误文案应说明内网地址，实际: %s", msg)
	}
}

func TestFetchThirdPartySubRejectsPrivateBeforeHTTP(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		_, _ = io.WriteString(w, "vless://uuid@example.com:443#JP1\n")
	}))
	defer srv.Close()

	store := &thirdPartySSRFStore{sub: &ThirdPartySubRecord{ID: 1, Name: "evil", URL: srv.URL}}
	d := newThirdPartySSRFDomain(store)
	c, _ := newThirdPartySSRFContext(t, http.MethodPost, "")

	if ok := d.fetchThirdPartySub(c, 1); !ok {
		t.Fatal("fetchThirdPartySub 应正常落库失败原因，而不是写错误响应")
	}
	if got := atomic.LoadInt32(&hits); got != 0 {
		t.Fatalf("私网 URL 不应发出 HTTP 请求，实际命中 %d 次", got)
	}
	if store.saveCalls != 1 {
		t.Fatalf("SaveThirdPartyFetch 调用 %d 次，期望 1", store.saveCalls)
	}
	if !strings.Contains(store.savedErr, "内网") {
		t.Fatalf("last_error 应记录内网拒绝原因，实际: %q", store.savedErr)
	}
	if len(store.savedLinks) != 0 {
		t.Fatalf("被拒绝时不应缓存任何链接，实际 %d 条", len(store.savedLinks))
	}
}
