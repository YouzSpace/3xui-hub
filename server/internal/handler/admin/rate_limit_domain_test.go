package admin

// 限流配置读写 API 的用例（安全改造 2026-12，任务 A5/A6）。
//
// 覆盖：
//  1. GET 返回全部 rate_* 键，缺失的补默认值；
//  2. PUT 非法值整单拒绝（开关非 0/1、参数非整数、参数超范围）；
//  3. PUT 合法值写入 site_configs，返回保存后的全量；
//  4. 开关关闭时参数允许写 0（契约 1.5）；
//  5. 保存后推进配置版本号（cache 失效的机制）。

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"controlhub-server/internal/httpx"

	"github.com/gin-gonic/gin"
)

// fakeRateStore 是内存版 site_configs（只实现限流域用到的两个方法）。
type fakeRateStore struct {
	vals map[string]string
	set  [][]KV
}

func newFakeRateStore() *fakeRateStore { return &fakeRateStore{vals: map[string]string{}} }

func (s *fakeRateStore) SiteConfigMany(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = s.vals[k]
	}
	return out, nil
}

func (s *fakeRateStore) SiteConfigSetMany(_ context.Context, kv []KV) error {
	s.set = append(s.set, kv)
	for _, item := range kv {
		if item.Value == nil {
			delete(s.vals, item.Key)
			continue
		}
		s.vals[item.Key] = *item.Value
	}
	return nil
}

func newRateDomain(t *testing.T) (*RateLimitDomain, *fakeRateStore) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	store := newFakeRateStore()
	return NewRateLimitDomain(store), store
}

// callRateLimits 发一次请求，返回状态码与解析后的响应体。
func callRateLimits(t *testing.T, d *RateLimitDomain, method, body string) (int, map[string]any) {
	t.Helper()
	r := gin.New()
	r.GET("/rate-limits", d.show)
	r.PUT("/rate-limits", d.save)

	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, "/rate-limits", nil)
	} else {
		req = httptest.NewRequest(method, "/rate-limits", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	var parsed map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &parsed)
	return rec.Code, parsed
}

// TestRateLimitsGetFillsDefaults：库里只有一项时，其余键全部按契约默认值补齐。
func TestRateLimitsGetFillsDefaults(t *testing.T) {
	d, store := newRateDomain(t)
	store.vals["rate_login_max_attempts"] = "7"

	code, body := callRateLimits(t, d, http.MethodGet, "")
	if code != http.StatusOK {
		t.Fatalf("GET 应 200，得到 %d", code)
	}
	if c, _ := body["code"].(float64); c != 0 {
		t.Fatalf("业务码应为 0，body=%v", body)
	}
	data, _ := body["data"].(map[string]any)
	if data == nil {
		t.Fatalf("响应缺少 data，body=%v", body)
	}
	// 库里有的用库值。
	if got := data["rate_login_max_attempts"]; got != "7" {
		t.Fatalf("rate_login_max_attempts 应为 7，得到 %v", got)
	}
	// 缺失的补默认值（抽查几个新键与开关）。
	checks := map[string]string{
		"rate_token_login_per_minute":              "30",
		"rate_payment_notify_per_minute":           "60",
		"rate_sub_reset_interval_hours":            "24",
		"rate_code_global_hourly":                  "200",
		"rate_admin_login_global_cooldown_seconds": "120",
		"rate_global_rps":                          "5",
		"rate_global_burst":                        "20",
		"rate_global_max_ips":                      "20000",
		"rate_login_enabled":                       "1",
		"rate_global_enabled":                      "1",
	}
	for k, want := range checks {
		if got, _ := data[k].(string); got != want {
			t.Fatalf("%s 默认值应为 %q，得到 %v", k, want, data[k])
		}
	}
	// 契约 1.3 的既有项也要在 GET 里出现（前端统一呈现）。
	if _, ok := data["rate_code_interval"]; !ok {
		t.Fatal("GET 应包含既有项 rate_code_interval")
	}
}

// TestRateLimitsPutRejectsInvalid：非法值整单拒绝，且不落库。
func TestRateLimitsPutRejectsInvalid(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"开关非 0/1", `{"rate_login_enabled":"2"}`},
		{"参数非整数", `{"rate_login_max_attempts":"abc"}`},
		{"参数超上限", `{"rate_global_rps":"1000001"}`},
		{"参数负数", `{"rate_register_ip_hourly":"-1"}`},
		{"开关开启时参数写 0", `{"rate_login_max_attempts":"0"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, store := newRateDomain(t)
			code, body := callRateLimits(t, d, http.MethodPut, tc.body)
			if code != http.StatusBadRequest {
				t.Fatalf("非法值应 400，得到 %d body=%v", code, body)
			}
			if len(store.set) != 0 {
				t.Fatalf("非法请求不应写入 site_configs，实际写入 %d 批", len(store.set))
			}
		})
	}
}

// TestRateLimitsPutSavesAndReturnsFull：合法值写入并返回保存后的全量。
func TestRateLimitsPutSavesAndReturnsFull(t *testing.T) {
	d, store := newRateDomain(t)
	body := `{"rate_login_max_attempts":"8","rate_token_login_per_minute":"12","rate_global_enabled":"0"}`
	code, resp := callRateLimits(t, d, http.MethodPut, body)
	if code != http.StatusOK {
		t.Fatalf("PUT 应 200，得到 %d body=%v", code, resp)
	}
	if got := store.vals["rate_login_max_attempts"]; got != "8" {
		t.Fatalf("未写入 rate_login_max_attempts=8，实际 %q", got)
	}
	if got := store.vals["rate_global_enabled"]; got != "0" {
		t.Fatalf("未写入 rate_global_enabled=0，实际 %q", got)
	}
	data, _ := resp["data"].(map[string]any)
	if data == nil || data["rate_login_max_attempts"] != "8" {
		t.Fatalf("PUT 应返回保存后的全量，body=%v", resp)
	}
}

// TestRateLimitsPutAllowsZeroWhenToggleOff：同一请求里把开关关掉 + 参数写 0 是合法的。
func TestRateLimitsPutAllowsZeroWhenToggleOff(t *testing.T) {
	d, store := newRateDomain(t)
	body := `{"rate_sub_reset_enabled":"0","rate_sub_reset_interval_hours":"0"}`
	code, resp := callRateLimits(t, d, http.MethodPut, body)
	if code != http.StatusOK {
		t.Fatalf("开关关闭时参数写 0 应允许，得到 %d body=%v", code, resp)
	}
	if got := store.vals["rate_sub_reset_interval_hours"]; got != "0" {
		t.Fatalf("应写入 0，实际 %q", got)
	}
}

// TestRateLimitsPutIgnoresUnknownKeys：未知键忽略，不报错、不写入。
func TestRateLimitsPutIgnoresUnknownKeys(t *testing.T) {
	d, store := newRateDomain(t)
	body := `{"rate_not_a_key":"5","rate_login_max_attempts":"6"}`
	code, resp := callRateLimits(t, d, http.MethodPut, body)
	if code != http.StatusOK {
		t.Fatalf("未知键应被忽略而非报错，得到 %d body=%v", code, resp)
	}
	if _, ok := store.vals["rate_not_a_key"]; ok {
		t.Fatal("未知键不应写入 site_configs")
	}
	if got := store.vals["rate_login_max_attempts"]; got != "6" {
		t.Fatalf("已知键应照常写入，实际 %q", got)
	}
}

// TestRateLimitsGetIncludesNewKeys：2026-12 重写新增的键也要在 GET 里出现。
func TestRateLimitsGetIncludesNewKeys(t *testing.T) {
	d, _ := newRateDomain(t)
	_, body := callRateLimits(t, d, http.MethodGet, "")
	data, _ := body["data"].(map[string]any)
	if data == nil {
		t.Fatalf("响应缺少 data，body=%v", body)
	}
	checks := map[string]string{
		"rate_ip_per_minute":    "300",
		"rate_ban_minutes":      "30",
		"rate_probe_per_minute": "20",
		"rate_preset":           "",
	}
	for k, want := range checks {
		if got, _ := data[k].(string); got != want {
			t.Fatalf("%s 默认值应为 %q，得到 %v", k, want, data[k])
		}
	}
}

// TestRateLimitsPutPresetAppliesValues：选模板时同时写入每分钟上限与封禁时长。
func TestRateLimitsPutPresetAppliesValues(t *testing.T) {
	cases := []struct {
		preset string
		perMin string
		banMin string
	}{
		{"loose", "600", "15"},
		{"standard", "300", "30"},
		{"strict", "120", "60"},
	}
	for _, tc := range cases {
		t.Run(tc.preset, func(t *testing.T) {
			d, store := newRateDomain(t)
			// 同一次提交里手填的上限应被模板覆盖（模板就是「一键套用」）。
			body := `{"rate_preset":"` + tc.preset + `","rate_ip_per_minute":"999"}`
			code, resp := callRateLimits(t, d, http.MethodPut, body)
			if code != http.StatusOK {
				t.Fatalf("PUT 应 200，得到 %d body=%v", code, resp)
			}
			if got := store.vals["rate_ip_per_minute"]; got != tc.perMin {
				t.Fatalf("模板 %s 的每分钟上限应为 %s，实际 %q", tc.preset, tc.perMin, got)
			}
			if got := store.vals["rate_ban_minutes"]; got != tc.banMin {
				t.Fatalf("模板 %s 的封禁时长应为 %s，实际 %q", tc.preset, tc.banMin, got)
			}
			if got := store.vals["rate_preset"]; got != tc.preset {
				t.Fatalf("模板键应为 %q，实际 %q", tc.preset, got)
			}
		})
	}
}

// TestRateLimitsPutRejectsBadPreset：未知模板整单拒绝。
func TestRateLimitsPutRejectsBadPreset(t *testing.T) {
	d, store := newRateDomain(t)
	code, resp := callRateLimits(t, d, http.MethodPut, `{"rate_preset":"paranoid"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("未知模板应 400，得到 %d body=%v", code, resp)
	}
	if len(store.set) != 0 {
		t.Fatalf("非法请求不应写入 site_configs，实际写入 %d 批", len(store.set))
	}
}

// TestRateLimitsPutClearsPreset：空模板值 = 未选模板，允许保存。
func TestRateLimitsPutClearsPreset(t *testing.T) {
	d, store := newRateDomain(t)
	store.vals["rate_preset"] = "strict"
	code, resp := callRateLimits(t, d, http.MethodPut, `{"rate_preset":""}`)
	if code != http.StatusOK {
		t.Fatalf("清空模板应允许，得到 %d body=%v", code, resp)
	}
	if got := store.vals["rate_preset"]; got != "" {
		t.Fatalf("模板应被清空，实际 %q", got)
	}
}

// TestRateLimitsPutBumpsConfigVersion：保存后配置版本号必须推进（两处 60s 缓存失效的机制）。
func TestRateLimitsPutBumpsConfigVersion(t *testing.T) {
	d, _ := newRateDomain(t)
	before := httpx.RateConfigVersion()
	callRateLimits(t, d, http.MethodPut, `{"rate_login_max_attempts":"9"}`)
	after := httpx.RateConfigVersion()
	if after <= before {
		t.Fatalf("保存后版本号应推进：before=%d after=%d", before, after)
	}
}
