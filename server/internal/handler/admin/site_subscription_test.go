package admin

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

type siteSettingsEnvelope struct {
	Code int               `json:"code"`
	Msg  string            `json:"msg"`
	Data map[string]string `json:"data"`
}

func newSiteSubscriptionTestRouter(t *testing.T) (*gin.Engine, *memDB) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db := newMemDB(map[string]string{})
	h := New(Deps{Store: NewSQLStore(db.open(t))})
	router := gin.New()
	h.Register(router.Group("/admin-api"))
	return router, db
}

func callSiteSettings(t *testing.T, router http.Handler, method string, body any) (*httptest.ResponseRecorder, siteSettingsEnvelope) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("序列化请求体失败: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, "/admin-api/subscription-settings", reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	var env siteSettingsEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是 JSON: %v，body=%s", err, rec.Body.String())
	}
	return rec, env
}

func TestSubscriptionSettingKeysIncludeRelayOriginHost(t *testing.T) {
	seen := make(map[string]bool, len(subscriptionSettingKeys))
	found := false
	for _, key := range subscriptionSettingKeys {
		if seen[key] {
			t.Fatalf("subscriptionSettingKeys 含重复键 %q", key)
		}
		seen[key] = true
		if key == "sub_relay_tunnel_origin_host" {
			found = true
		}
	}
	if !found {
		t.Fatal("subscriptionSettingKeys 缺少 sub_relay_tunnel_origin_host")
	}
}

func TestSubscriptionSettingsOriginHostSaveAndClear(t *testing.T) {
	router, db := newSiteSubscriptionTestRouter(t)

	w, env := callSiteSettings(t, router, http.MethodGet, nil)
	if w.Code != http.StatusOK || env.Code != 0 {
		t.Fatalf("GET 订阅设置失败: http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
	}
	if got, ok := env.Data["sub_relay_tunnel_origin_host"]; !ok || got != "" {
		t.Fatalf("默认 origin_host 应为空串，实际 ok=%v value=%q", ok, got)
	}

	for _, value := range []string{"2001:db8::20", "203.0.113.20", "origin.example.com"} {
		w, env = callSiteSettings(t, router, http.MethodPut, map[string]any{
			"sub_relay_tunnel_origin_host": value,
		})
		if w.Code != http.StatusOK || env.Code != 0 {
			t.Fatalf("PUT origin_host=%q 失败: http=%d code=%d msg=%s", value, w.Code, env.Code, env.Msg)
		}
		db.mu.Lock()
		stored := db.cfg["sub_relay_tunnel_origin_host"]
		db.mu.Unlock()
		if stored != value {
			t.Fatalf("origin_host 落库 = %q，期望 %q", stored, value)
		}

		_, listed := callSiteSettings(t, router, http.MethodGet, nil)
		if got := listed.Data["sub_relay_tunnel_origin_host"]; got != value {
			t.Fatalf("GET origin_host = %q，期望 %q", got, value)
		}
	}

	for _, clearValue := range []any{"", nil} {
		w, env = callSiteSettings(t, router, http.MethodPut, map[string]any{
			"sub_relay_tunnel_origin_host": clearValue,
		})
		if w.Code != http.StatusOK || env.Code != 0 {
			t.Fatalf("清空 origin_host=%#v 失败: http=%d code=%d msg=%s", clearValue, w.Code, env.Code, env.Msg)
		}
		db.mu.Lock()
		stored := db.cfg["sub_relay_tunnel_origin_host"]
		db.mu.Unlock()
		if stored != "" {
			t.Fatalf("清空后落库 = %q，期望空串", stored)
		}
	}
}

func TestSubscriptionSettingsOriginHostRejectsInvalidValues(t *testing.T) {
	cases := []struct {
		name  string
		value any
	}{
		{"scheme", "https://origin.example.com"},
		{"port", "origin.example.com:443"},
		{"path", "origin.example.com/path"},
		{"space", "origin example.com"},
		{"invalid IPv4", "999.999.999.999"},
		{"bool", false},
		{"number", 123},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			router, db := newSiteSubscriptionTestRouter(t)
			w, env := callSiteSettings(t, router, http.MethodPut, map[string]any{
				"sub_relay_tunnel_origin_host": tc.value,
			})
			if w.Code != http.StatusBadRequest || env.Code != 400 {
				t.Fatalf("应返回 400，实际 http=%d code=%d msg=%s", w.Code, env.Code, env.Msg)
			}
			db.mu.Lock()
			_, stored := db.cfg["sub_relay_tunnel_origin_host"]
			db.mu.Unlock()
			if stored {
				t.Fatal("非法 origin_host 不应落库")
			}
		})
	}
}
