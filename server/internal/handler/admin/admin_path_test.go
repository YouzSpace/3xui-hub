package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"controlhub-server/internal/httpx"

	"github.com/gin-gonic/gin"
)

// fakeAdminPathStore 是内存版 site_configs（写即可见）。
type fakeAdminPathStore struct {
	kv  map[string]string
	err error // 非 nil 时 SetMany 返回它，用于验「写库失败不动内存值」
}

func (s *fakeAdminPathStore) MailConfigMany(context.Context, []string) (map[string]string, error) {
	out := map[string]string{}
	for k, v := range s.kv {
		out[k] = v
	}
	return out, nil
}

func (s *fakeAdminPathStore) MailConfigSetMany(_ context.Context, kv map[string]string) error {
	if s.err != nil {
		return s.err
	}
	for k, v := range kv {
		s.kv[k] = v
	}
	return nil
}

// withAdminPath 让全局管理端路径在用例结束后恢复，避免串用例。
func withAdminPath(t *testing.T, p string) {
	t.Helper()
	prev := httpx.GetAdminPath()
	httpx.SetAdminPath(p)
	t.Cleanup(func() { httpx.SetAdminPath(prev) })
}

func newAdminPathRouter(d *AdminPathDomain) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	g := r.Group("/admin-api")
	d.Register(g)
	return r
}

func putPath(t *testing.T, r *gin.Engine, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/admin-api/admin-path", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestAdminPathDomain_Show(t *testing.T) {
	withAdminPath(t, "mypanel")
	d := NewAdminPathDomain(AdminPathDeps{Store: &fakeAdminPathStore{kv: map[string]string{}}})
	r := newAdminPathRouter(d)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/admin-api/admin-path", nil))

	var resp struct {
		Code int `json:"code"`
		Data struct {
			Path string `json:"path"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("响应不是 JSON: %v body=%s", err, w.Body.String())
	}
	if resp.Code != 0 || resp.Data.Path != "mypanel" {
		t.Fatalf("show = %+v, want code=0 path=mypanel", resp)
	}
}

func TestAdminPathDomain_Save(t *testing.T) {
	withAdminPath(t, "admin")
	store := &fakeAdminPathStore{kv: map[string]string{}}
	d := NewAdminPathDomain(AdminPathDeps{Store: store})
	r := newAdminPathRouter(d)

	w := putPath(t, r, `{"path":"mypanel"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("save 合法值 status = %d, want 200（body=%s）", w.Code, w.Body.String())
	}
	if store.kv[adminPathConfigKey] != "mypanel" {
		t.Fatalf("site_configs.admin_path = %q, want mypanel", store.kv[adminPathConfigKey])
	}
	if got := httpx.GetAdminPath(); got != "mypanel" {
		t.Fatalf("保存后 GetAdminPath() = %q, want mypanel", got)
	}

	// 改回 admin 恢复原状。
	w = putPath(t, r, `{"path":"admin"}`)
	if w.Code != http.StatusOK || httpx.GetAdminPath() != "admin" {
		t.Fatalf("改回 admin 失败：status=%d path=%q", w.Code, httpx.GetAdminPath())
	}
}

func TestAdminPathDomain_SaveInvalid(t *testing.T) {
	withAdminPath(t, "admin")
	store := &fakeAdminPathStore{kv: map[string]string{}}
	d := NewAdminPathDomain(AdminPathDeps{Store: store})
	r := newAdminPathRouter(d)

	bad := []string{
		`{"path":"Admin"}`,     // 大写
		`{"path":"a b"}`,       // 空格
		`{"path":"api"}`,       // 保留字
		`{"path":"admin-api"}`, // 保留字
		`{"path":"a"}`,         // 太短
		`{"path":""}`,          // 空
		`{}`,                   // 缺字段
	}
	for _, body := range bad {
		w := putPath(t, r, body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("非法值 %s status = %d, want 400（body=%s）", body, w.Code, w.Body.String())
		}
		if _, ok := store.kv[adminPathConfigKey]; ok {
			t.Errorf("非法值 %s 不应落库", body)
		}
		if httpx.GetAdminPath() != "admin" {
			t.Errorf("非法值 %s 不应改变生效路径，当前 %q", body, httpx.GetAdminPath())
		}
	}
}

// 写库失败时不能切换内存值：否则「重启后又变回去」，用户看到的和落库的不一致。
func TestAdminPathDomain_SaveStoreErrorKeepsOldPath(t *testing.T) {
	withAdminPath(t, "admin")
	d := NewAdminPathDomain(AdminPathDeps{Store: &fakeAdminPathStore{
		kv:  map[string]string{},
		err: errors.New("db down"),
	}})
	r := newAdminPathRouter(d)

	w := putPath(t, r, `{"path":"mypanel"}`)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("写库失败 status = %d, want 500", w.Code)
	}
	if got := httpx.GetAdminPath(); got != "admin" {
		t.Fatalf("写库失败后 GetAdminPath() = %q, want admin（不应切换）", got)
	}
}
